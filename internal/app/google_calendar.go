package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/oauth2"

	"github.com/softsrv/chorus/internal/db"
)

const (
	googleRevokeURL = "https://oauth2.googleapis.com/revoke"
	// googleTokenInfoURL reports which account (sub) an access token belongs to.
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	// googleCalendarAPIURL is the Calendar API v3 base. Chorus reads calendar
	// lists and entries from it; its only write is a PATCH of an entry's
	// title (summary) when a member tags the entry.
	googleCalendarAPIURL = "https://www.googleapis.com/calendar/v3"
)

// Google Calendar scopes. Connect asks for exactly these two: the calendar
// list (to pick a calendar) and read/write access to events.
const (
	ScopeCalendarListReadonly = "https://www.googleapis.com/auth/calendar.calendarlist.readonly"
	ScopeCalendarEvents       = "https://www.googleapis.com/auth/calendar.events"

	scopeCalendarPrefix = "https://www.googleapis.com/auth/calendar"
	scopeCalendarFull   = "https://www.googleapis.com/auth/calendar"
)

const (
	// accessTokenSkew refreshes a little before the recorded expiry so a token
	// isn't handed out moments before Google stops accepting it.
	accessTokenSkew = time.Minute
)

// Connection statuses and access levels reported by Status.
const (
	CalendarNotConnected = "not_connected"
	CalendarConnected    = "connected"
	CalendarBroken       = "broken"

	CalendarReadWrite = "read_write"
	CalendarReadOnly  = "read_only"
)

// The fixed causes stored in google_calendar_connections.broken_cause, never
// Google's text. They mirror the CHECK in migrations 000028 and 000029; the
// owner (who has to act) is always the connection owner, fixed by the
// MarkGoogleCalendarConnectionBroken query.
const (
	CauseRefreshTokenUnreadable = "refresh_token_unreadable"
	CauseRefreshGrantRejected   = "refresh_grant_rejected"
	CauseTokenUnauthorized      = "token_unauthorized"
	CauseCalendarListRefused    = "calendar_list_refused"
)

// googleCalendarScopes are the calendar scopes the SDK client asks for, which
// grantedAccess recognises.
var googleCalendarScopes = []string{ScopeCalendarListReadonly, ScopeCalendarEvents}

// ErrGoogleCalendarFailed is the single generic outcome for every failed code
// exchange or connect failure. The cause is only logged, never shown.
var ErrGoogleCalendarFailed = errors.New("google calendar connect failed")

// GoogleCalendarConfig configures GoogleCalendar. The URL fields default to
// Google's endpoints when empty so tests can point the flow at a fake.
type GoogleCalendarConfig struct {
	ClientID     string
	ClientSecret string
	TokenURL     string
	RevokeURL    string
	TokenInfoURL string // default googleTokenInfoURL
	APIBaseURL   string // Calendar API v3 base; default googleCalendarAPIURL
	HTTPClient   *http.Client
}

// CalendarStatus is a user's connection state. Access is empty when not
// connected.
type CalendarStatus struct {
	Status string
	Access string
}

// GoogleCalendar connects a Chorus user's Google Calendar: storing the tokens
// encrypted, one connection per user.
type GoogleCalendar struct {
	q            *db.Queries
	cipher       *TokenCipher
	oauth        oauth2.Config
	revokeURL    string
	tokenInfoURL string
	apiURL       string
	client       *http.Client
}

// NewGoogleCalendar builds the calendar connection service.
func NewGoogleCalendar(q *db.Queries, cipher *TokenCipher, cfg GoogleCalendarConfig) *GoogleCalendar {
	tokenURL := cfg.TokenURL
	if tokenURL == "" {
		tokenURL = googleTokenURL
	}
	revokeURL := cfg.RevokeURL
	if revokeURL == "" {
		revokeURL = googleRevokeURL
	}
	tokenInfoURL := cfg.TokenInfoURL
	if tokenInfoURL == "" {
		tokenInfoURL = googleTokenInfoURL
	}
	apiURL := strings.TrimRight(cfg.APIBaseURL, "/")
	if apiURL == "" {
		apiURL = googleCalendarAPIURL
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: googleHTTPTimeout}
	}
	return &GoogleCalendar{
		q:      q,
		cipher: cipher,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Scopes:       googleCalendarScopes,
			Endpoint: oauth2.Endpoint{
				TokenURL:  tokenURL,
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		revokeURL:    revokeURL,
		tokenInfoURL: tokenInfoURL,
		apiURL:       apiURL,
		client:       client,
	}
}

// Connect exchanges a one-time server auth code from Google SDK (web, iOS or
// Android) for tokens using the web client's ID and secret, storing the access
// and refresh tokens encrypted as one connection for the user.
// platform is optional: absent or "web" exchanges with redirect_uri="postmessage";
// "ios" or "android" exchanges with an empty redirect_uri.
// Any other platform value or exchange failure maps to ErrGoogleCalendarFailed.
func (g *GoogleCalendar) Connect(ctx context.Context, userID uuid.UUID, code, platform string) (CalendarStatus, error) {
	if strings.TrimSpace(code) == "" {
		return CalendarStatus{}, ErrGoogleCalendarFailed
	}

	cfg := g.oauth
	switch platform {
	case "", "web":
		cfg.RedirectURL = "postmessage"
	case "ios", "android":
		cfg.RedirectURL = ""
	default:
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: invalid platform", slog.String("platform", platform))
		return CalendarStatus{}, ErrGoogleCalendarFailed
	}

	httpCtx := context.WithValue(ctx, oauth2.HTTPClient, g.client)
	tok, err := cfg.Exchange(httpCtx, code)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: exchange code failed", slog.Any("error", withoutURL(err)))
		return CalendarStatus{}, ErrGoogleCalendarFailed
	}

	granted, scopeOK := tok.Extra("scope").(string)
	access, accessOK := grantedAccess(granted)
	if !scopeOK || !accessOK {
		// Nothing usable was granted: give the token back and store nothing.
		g.revoke(ctx, tok.AccessToken)
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: no calendar scope granted", slog.String("granted", granted))
		return CalendarStatus{}, ErrGoogleCalendarFailed
	}

	// Local failures (encryption, database, id generation) are not the
	// caller's code being bad: they return a wrapped error, which the
	// handler answers with the generic 500.
	accessEnc, err := g.cipher.Encrypt(tok.AccessToken)
	if err != nil {
		return CalendarStatus{}, fmt.Errorf("encrypt access token: %w", err)
	}

	var refreshEnc []byte
	if tok.RefreshToken != "" {
		if refreshEnc, err = g.cipher.Encrypt(tok.RefreshToken); err != nil {
			return CalendarStatus{}, fmt.Errorf("encrypt refresh token: %w", err)
		}
	} else {
		// Google only sends a refresh token on first consent. Without one the
		// connection can't outlive the access token, so it needs a stored
		// refresh token that still works (a broken row's does not) and that
		// belongs to the same Google account as the new access token: a
		// reconnect with a different account must never pair one account's
		// access token with another's refresh token.
		existing, err := g.q.GetGoogleCalendarConnectionByUser(ctx, userID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: no refresh token returned and none stored")
				return CalendarStatus{}, ErrGoogleCalendarFailed
			}
			return CalendarStatus{}, fmt.Errorf("get connection: %w", err)
		}
		if existing.Broken {
			slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: no refresh token returned and the stored one is broken")
			return CalendarStatus{}, ErrGoogleCalendarFailed
		}
		if !g.sameGoogleAccount(ctx, tok.AccessToken, existing.RefreshTokenEnc) {
			slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: no refresh token returned and the stored one is not proven to be the same Google account")
			return CalendarStatus{}, ErrGoogleCalendarFailed
		}
		refreshEnc = existing.RefreshTokenEnc
	}

	id, err := uuid.NewV7()
	if err != nil {
		return CalendarStatus{}, fmt.Errorf("generate connection id: %w", err)
	}
	if _, err := g.q.UpsertGoogleCalendarConnection(ctx, db.UpsertGoogleCalendarConnectionParams{
		ID:              id,
		UserID:          userID,
		AccessTokenEnc:  accessEnc,
		RefreshTokenEnc: refreshEnc,
		TokenExpiry:     expiryTimestamp(tok.Expiry),
		AccessLevel:     access,
	}); err != nil {
		return CalendarStatus{}, fmt.Errorf("upsert connection: %w", err)
	}

	return CalendarStatus{Status: CalendarConnected, Access: access}, nil
}

// sameGoogleAccount reports whether newAccess and the stored refresh token
// belong to the same Google account. It mints an access token from the
// stored refresh token and compares the subject Google's tokeninfo reports
// for each. Any failure, or an empty subject, is "not proven": fail closed.
func (g *GoogleCalendar) sameGoogleAccount(ctx context.Context, newAccess string, storedRefreshEnc []byte) bool {
	storedRefresh, err := g.cipher.Decrypt(storedRefreshEnc)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: stored refresh token unreadable", slog.Any("error", err))
		return false
	}
	httpCtx := context.WithValue(ctx, oauth2.HTTPClient, g.client)
	oldTok, err := g.oauth.TokenSource(httpCtx, &oauth2.Token{RefreshToken: storedRefresh}).Token()
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: stored refresh token refused", slog.Any("error", withoutURL(err)))
		return false
	}
	newSub, err := g.tokenSubject(ctx, newAccess)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: tokeninfo for new token", slog.Any("error", err))
		return false
	}
	oldSub, err := g.tokenSubject(ctx, oldTok.AccessToken)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: tokeninfo for stored token", slog.Any("error", err))
		return false
	}
	return newSub != "" && newSub == oldSub
}

// closeGoogleResponse reports cleanup failures without exposing request details.
func closeGoogleResponse(ctx context.Context, body io.Closer, operation string) {
	if err := body.Close(); err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "close Google response body failed", slog.String("operation", operation))
	}
}

// tokenSubject asks Google's tokeninfo endpoint which account (sub) an
// access token was issued to. The token travels in a POST form body, never
// the URL, and no returned error carries the request: the caller logs it.
func (g *GoogleCalendar) tokenSubject(ctx context.Context, accessToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.tokenInfoURL,
		strings.NewReader(url.Values{"access_token": {accessToken}}.Encode()))
	if err != nil {
		return "", errors.New("build tokeninfo request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("tokeninfo request failed: %w", withoutURL(err))
	}
	defer closeGoogleResponse(ctx, resp.Body, "tokeninfo")
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tokeninfo status %d", resp.StatusCode)
	}
	var out struct {
		Sub string `json:"sub"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", fmt.Errorf("decode tokeninfo: %w", err)
	}
	if out.Sub == "" {
		return "", errors.New("tokeninfo has no sub")
	}
	return out.Sub, nil
}

// urlFreeError is a *url.Error with its URL dropped: net/http puts the full
// request URL in its transport errors, and a URL can carry a credential.
type urlFreeError struct {
	op  string
	err error
}

func (e *urlFreeError) Error() string { return e.op + ": " + e.err.Error() }
func (e *urlFreeError) Unwrap() error { return e.err }

// withoutURL returns err with its URL gone: when err holds a *url.Error, the
// result is that error's method and (URL-free) cause only, and any wrapper
// text around it, which may quote the URL, is dropped too.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return &urlFreeError{op: ue.Op, err: withoutURL(ue.Err)}
	}
	return err
}

// grantedAccess decides the access level from the scope field of the token
// response: the scopes Google actually granted, which granular consent can
// make narrower than the request. Both the calendar list and read/write
// events → read_write; any other calendar scope → read_only; no calendar scope
// at all → not usable. An absent scope field is treated as nothing granted:
// Google always sends it, and assuming the request was granted in full is
// the mistake this check exists to prevent.
func grantedAccess(scope string) (string, bool) {
	var list, events, anyCalendar bool
	for _, s := range strings.Fields(scope) {
		switch s {
		case scopeCalendarFull:
			list, events = true, true
		case ScopeCalendarEvents:
			events = true
		case ScopeCalendarListReadonly, scopeCalendarPrefix + ".calendarlist", scopeCalendarPrefix + ".readonly":
			list = true
		}
		if s == scopeCalendarFull || strings.HasPrefix(s, scopeCalendarPrefix+".") {
			anyCalendar = true
		}
	}
	switch {
	case list && events:
		return CalendarReadWrite, true
	case anyCalendar:
		return CalendarReadOnly, true
	default:
		return "", false
	}
}

// Status reports userID's connection. An expired access token triggers a
// refresh; an unusable refresh token marks the connection broken, whereas
// a transient failure leaves the connection as it was.
func (g *GoogleCalendar) Status(ctx context.Context, userID uuid.UUID) (CalendarStatus, error) {
	conn, err := g.q.GetGoogleCalendarConnectionByUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CalendarStatus{Status: CalendarNotConnected}, nil
		}
		return CalendarStatus{}, fmt.Errorf("get connection: %w", err)
	}
	if !conn.Broken && accessTokenExpired(conn) {
		_, status, err := g.refresh(ctx, conn)
		if !errors.Is(err, errRefreshTransient) {
			return status, err
		}
	}
	return calendarConnectionStatus(conn), nil
}

func calendarConnectionStatus(conn db.GoogleCalendarConnection) CalendarStatus {
	status := CalendarConnected
	if conn.Broken {
		status = CalendarBroken
	}
	return CalendarStatus{Status: status, Access: conn.AccessLevel}
}

func accessTokenExpired(conn db.GoogleCalendarConnection) bool {
	return conn.TokenExpiry.Valid && time.Now().Add(accessTokenSkew).After(conn.TokenExpiry.Time)
}

// errRefreshTransient means Google could not be reached or answered with a
// temporary failure; the connection is left as it was.
var errRefreshTransient = errors.New("google calendar: token refresh failed transiently")

// refresh trades the stored refresh token for a new access token and returns
// it with the connection status. A terminal failure may return the status
// of a replacement connection, but never a token from the stale refresh.
// Transient failures leave the row untouched and return errRefreshTransient.
func (g *GoogleCalendar) refresh(ctx context.Context, conn db.GoogleCalendarConnection) (string, CalendarStatus, error) {
	refreshToken, err := g.cipher.Decrypt(conn.RefreshTokenEnc)
	if err != nil {
		// Unreadable under the current key: only a reconnect can fix it.
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: stored refresh token unreadable", slog.Any("error", err))
		status, err := g.markBroken(ctx, conn, CauseRefreshTokenUnreadable)
		return "", status, err
	}
	httpCtx := context.WithValue(ctx, oauth2.HTTPClient, g.client)
	tok, err := g.oauth.TokenSource(httpCtx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" &&
			(re.Response == nil || re.Response.StatusCode < http.StatusInternalServerError) {
			slog.LogAttrs(ctx, slog.LevelInfo, "google calendar: refresh rejected, marking broken")
			status, err := g.markBroken(ctx, conn, CauseRefreshGrantRejected)
			return "", status, err
		}
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: refresh failed, will retry later", slog.Any("error", err))
		return "", CalendarStatus{}, errRefreshTransient
	}
	accessEnc, err := g.cipher.Encrypt(tok.AccessToken)
	if err != nil {
		return "", CalendarStatus{}, fmt.Errorf("encrypt access token: %w", err)
	}
	if _, err := g.q.UpdateGoogleCalendarAccessToken(ctx, db.UpdateGoogleCalendarAccessTokenParams{
		UserID:         conn.UserID,
		AccessTokenEnc: accessEnc,
		TokenExpiry:    expiryTimestamp(tok.Expiry),
	}); err != nil {
		return "", CalendarStatus{}, fmt.Errorf("update access token: %w", err)
	}
	return tok.AccessToken, calendarConnectionStatus(conn), nil
}

// markBroken stores the connection as broken with cause and the connection
// owner as who has to act. It only writes while the row is not yet broken, so
// the first recorded cause stays until a reconnect, and only on the
// credential conn holds (UserID and RefreshTokenEnc are all it reads), so a
// reconnect that replaced it is never marked.
func (g *GoogleCalendar) markBroken(ctx context.Context, conn db.GoogleCalendarConnection, cause string) (CalendarStatus, error) {
	n, err := g.q.MarkGoogleCalendarConnectionBroken(ctx, db.MarkGoogleCalendarConnectionBrokenParams{
		UserID: conn.UserID, RefreshTokenEnc: conn.RefreshTokenEnc,
		BrokenCause: pgtype.Text{String: cause, Valid: true},
	})
	if err != nil {
		return CalendarStatus{}, fmt.Errorf("mark broken: %w", err)
	}
	if n != 0 {
		return CalendarStatus{Status: CalendarBroken, Access: conn.AccessLevel}, nil
	}

	// The credentials were superseded or removed. Report the current row
	// without refreshing again or returning a token from a stale snapshot.
	current, err := g.q.GetGoogleCalendarConnectionByUser(ctx, conn.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return CalendarStatus{Status: CalendarNotConnected}, nil
	}
	if err != nil {
		return CalendarStatus{}, fmt.Errorf("get connection after stale mark: %w", err)
	}
	return calendarConnectionStatus(current), nil
}

// Disconnect deletes userID's connection and asks Google to revoke its grant.
// The revoke is best-effort: the connection is gone either way.
func (g *GoogleCalendar) Disconnect(ctx context.Context, userID uuid.UUID) error {
	conn, err := g.q.DeleteGoogleCalendarConnectionByUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("delete connection: %w", err)
	}
	// Revoking the refresh token revokes the whole grant.
	token, err := g.cipher.Decrypt(conn.RefreshTokenEnc)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: stored refresh token unreadable; skipping revoke", slog.Any("error", err))
		return nil
	}
	g.revoke(ctx, token)
	return nil
}

// revoke asks Google to revoke token. Failures are logged and ignored.
func (g *GoogleCalendar) revoke(ctx context.Context, token string) {
	if token == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.revokeURL,
		strings.NewReader(url.Values{"token": {token}}.Encode()))
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: build revoke request", slog.Any("error", err))
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: revoke request failed", slog.Any("error", err))
		return
	}
	closeGoogleResponse(ctx, resp.Body, "token revocation")
	if resp.StatusCode != http.StatusOK {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: revoke refused", slog.Int("status", resp.StatusCode))
	}
}

func expiryTimestamp(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// ── Calendar API access ───────────────────────────────────────────────────────
//
// Chorus reads the calendar list (to pick a family calendar), events.list and
// events.get (to show and tag entries). Its one write is patchEventSummary: a
// PATCH whose body carries only the entry's summary, so start, end, location,
// description and attendees are never sent. There is deliberately no insert,
// delete, move, quickAdd or full-body update.

var (
	// errCalendarNotConnected means the user has no stored connection.
	errCalendarNotConnected = errors.New("google calendar not connected")
	// errCalendarBroken means the stored connection can't be used until the
	// user reconnects (refresh rejected, or Google refused the token).
	errCalendarBroken = errors.New("google calendar connection broken")
	// errGoogleUnavailable means Google could not be reached or failed
	// temporarily; nothing was changed.
	errGoogleUnavailable = errors.New("google calendar temporarily unavailable")
)

const (
	// calendarAPIPageSize and calendarAPIMaxPages bound one listing.
	calendarAPIPageSize = 250
	calendarAPIMaxPages = 10
)

// GoogleCalendarInfo is one calendar from a user's Google calendar list.
type GoogleCalendarInfo struct {
	ID      string
	Name    string
	Primary bool
}

// GoogleEntry is one entry (event occurrence) of a Google calendar. Start and
// End are RFC 3339 for timed entries and YYYY-MM-DD when AllDay. Editable is
// what Google reports for the token's owner: the calendar's accessRole is
// writer or owner and the entry is not locked.
type GoogleEntry struct {
	ID       string
	Title    string
	Start    string
	End      string
	AllDay   bool
	Location string
	Editable bool
}

// canEditEntry is Google's editability rule for one entry of a calendar.
func canEditEntry(accessRole string, locked bool) bool {
	return (accessRole == "writer" || accessRole == "owner") && !locked
}

// validAccessToken returns a usable, decrypted access token for userID,
// refreshing an expired one. It returns errCalendarNotConnected,
// errCalendarBroken (the row is, or has just been, marked broken) or
// errGoogleUnavailable (a transient refresh failure). It makes no Calendar
// API call, so it never learns that Google refused a stored token; a caller
// that does call the API uses withToken.
func (g *GoogleCalendar) validAccessToken(ctx context.Context, userID uuid.UUID) (string, error) {
	token, _, err := g.validConnection(ctx, userID)
	return token, err
}

// validConnection is validAccessToken that also returns the connection's
// access level (CalendarReadWrite or CalendarReadOnly). A stored token that
// has not expired is returned as it is, so Google may still refuse it.
func (g *GoogleCalendar) validConnection(ctx context.Context, userID uuid.UUID) (string, string, error) {
	t, err := g.connection(ctx, userID, false)
	return t.token, t.access, err
}

// callToken is an access token ready for one Calendar API call, with what
// belongs to it: the access level, whether it is fresh (it came from
// refresh() in this call), and refreshEnc, the stored refresh token of the
// connection row the token was read or minted from. refreshEnc identifies the
// credential: a write about how a call made with this token went is only
// valid while that credential is still the stored one.
type callToken struct {
	token      string
	access     string
	fresh      bool
	refreshEnc []byte
}

// connection returns userID's access token for a Calendar API call. A stored
// token is reused unless it has expired, cannot be read, or forceRefresh is
// set. The errors are errCalendarNotConnected, errCalendarBroken and
// errGoogleUnavailable (a transient refresh failure).
func (g *GoogleCalendar) connection(ctx context.Context, userID uuid.UUID, forceRefresh bool) (callToken, error) {
	conn, err := g.q.GetGoogleCalendarConnectionByUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return callToken{}, errCalendarNotConnected
		}
		return callToken{}, fmt.Errorf("get connection: %w", err)
	}
	if conn.Broken {
		return callToken{access: conn.AccessLevel}, errCalendarBroken
	}
	if !forceRefresh && !accessTokenExpired(conn) {
		if token, err := g.cipher.Decrypt(conn.AccessTokenEnc); err == nil && token != "" {
			return callToken{token: token, access: conn.AccessLevel, refreshEnc: conn.RefreshTokenEnc}, nil
		}
		// An unreadable access token is replaced by refreshing.
	}
	token, status, err := g.refresh(ctx, conn)
	switch {
	case errors.Is(err, errRefreshTransient):
		return callToken{access: conn.AccessLevel}, errGoogleUnavailable
	case err != nil:
		return callToken{access: conn.AccessLevel}, err
	case status.Status == CalendarNotConnected:
		return callToken{}, errCalendarNotConnected
	case status.Status == CalendarBroken:
		return callToken{access: status.Access}, errCalendarBroken
	case token == "":
		return callToken{access: status.Access}, errGoogleUnavailable
	}
	return callToken{token: token, access: status.Access, fresh: true, refreshEnc: conn.RefreshTokenEnc}, nil
}

// withToken runs fn with userID's access token and access level. When fn
// fails with a 401 on a token that was not refreshed in this call (a stored,
// unexpired one Google no longer accepts), the token is refreshed once and fn
// runs once more with the new one; that result is returned. Never more than
// one retry. fn must return Google's *googleAPIError unmapped, and may run
// twice, so it must be safe to repeat. The connection's own errors
// (errCalendarNotConnected, errCalendarBroken, errGoogleUnavailable) come
// back as connection returns them, also from the forced refresh.
//
// It also returns the refresh token of the connection row the last attempt's
// token came from (the retry's, after a forced refresh; the replacement's,
// when a reconnect replaced the credential during a refresh). A caller that
// records how the call went hands it back to recordRefusal or clearRefusal,
// so a write never lands on a credential the call was not made with. It is
// nil when no attempt was made.
func (g *GoogleCalendar) withToken(ctx context.Context, userID uuid.UUID, fn func(token, access string) error) ([]byte, error) {
	t, err := g.connection(ctx, userID, false)
	if err != nil {
		return nil, err
	}
	err = fn(t.token, t.access)
	var apiErr *googleAPIError
	if t.fresh || !errors.As(err, &apiErr) || apiErr.status != http.StatusUnauthorized {
		return t.refreshEnc, err
	}
	slog.InfoContext(ctx, "google calendar: stored access token refused, refreshing once")
	t, err = g.connection(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	return t.refreshEnc, fn(t.token, t.access)
}

// googleAPIError is a non-2xx answer from the Calendar API. rateLimited is
// set when Google's error reason says the request was rate limited (Google
// reports some rate limits as 403). Nothing else of Google's body is kept.
type googleAPIError struct {
	status      int
	rateLimited bool
}

func (e *googleAPIError) Error() string {
	return fmt.Sprintf("google calendar api: status %d", e.status)
}

// transientByGoogle reports whether Google's answer is a temporary failure
// (429, any 5xx, or a 403 whose reason is a rate limit): nothing is wrong
// with the token or the calendar, and a retry may succeed.
func transientByGoogle(err error) bool {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.rateLimited || apiErr.status == http.StatusTooManyRequests || apiErr.status >= 500
}

// refusedByGoogle reports whether Google refused the token or the calendar
// (401, 403 or 404, but not a rate-limit 403): something only the connecting
// member can fix.
func refusedByGoogle(err error) bool {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) || apiErr.rateLimited {
		return false
	}
	switch apiErr.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// refusalScope is what a Calendar API call was aimed at, which decides what
// a refusal means: a 403 or 404 on the token owner's own calendar list is a
// refusal of the token, but the same status on the family calendar or one of
// its entries says nothing about the token.
type refusalScope int

const (
	// scopeCalendarList is a call on the token owner's own calendar list
	// (listing it): a 401, 403 or 404 is a refusal of the token.
	scopeCalendarList refusalScope = iota
	// scopeFamilyCalendar is a call on the family calendar or one of its
	// entries (events listing, event GET or PATCH): only a 401 says anything
	// about the connection.
	scopeFamilyCalendar
)

// refusalFor maps a refused Calendar API call to the fixed cause to store,
// from where the call was aimed and the answer's status alone, never Google's
// text. ok is false for anything that is not a lasting refusal of the token:
// a rate limit, 429, 5xx, a network error, or a status the scope says nothing
// about.
func refusalFor(scope refusalScope, err error) (cause string, ok bool) {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) || transientByGoogle(err) {
		return "", false
	}
	if apiErr.status == http.StatusUnauthorized {
		return CauseTokenUnauthorized, true
	}
	if scope == scopeCalendarList && (apiErr.status == http.StatusForbidden || apiErr.status == http.StatusNotFound) {
		return CauseCalendarListRefused, true
	}
	return "", false
}

// recordRefusal marks userID's connection broken with the cause refusalFor
// gives, when err is a lasting refusal of the token. cred is the refresh
// token withToken returned: the credential the refused call was made with.
// The write is conditioned on it, so a reconnect that replaced the credential
// while the call was in flight is left untouched, and that is not an error.
// The first recorded cause stays until a reconnect. Anything else is no
// write. A failed write is returned.
func (g *GoogleCalendar) recordRefusal(ctx context.Context, userID uuid.UUID, cred []byte, scope refusalScope, err error) error {
	cause, ok := refusalFor(scope, err)
	if !ok {
		return nil
	}
	// markBroken reads only the user and the credential of conn.
	_, merr := g.markBroken(ctx, db.GoogleCalendarConnection{UserID: userID, RefreshTokenEnc: cred}, cause)
	return merr
}

// googleRateLimited reports whether a Calendar API error body names a rate
// limit or quota reason. Only the reason codes are read; the body is never passed on.
func googleRateLimited(body io.Reader) bool {
	var out struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&out); err != nil {
		return false
	}
	for _, e := range out.Error.Errors {
		switch e.Reason {
		// Google's usageLimits family: per-user and per-project rate limits
		// and the daily / project quota. All are temporary; none means the
		// token or the calendar is refused.
		case "rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded", "quotaExceeded":
			return true
		}
	}
	return false
}

// apiGet sends one authorized GET to the Calendar API and decodes the JSON
// answer into out.
func (g *GoogleCalendar) apiGet(ctx context.Context, token, path string, query url.Values, out any) error {
	return g.apiDo(ctx, http.MethodGet, token, path, query, nil, out)
}

// apiDo sends one authorized request to the Calendar API, with body (when
// non-nil) as its JSON payload, and decodes a 2xx JSON answer into out. A
// non-2xx answer is a *googleAPIError carrying only the status and, for a
// 403, whether Google's reason was a rate limit; Google's text is never read
// into an error.
func (g *GoogleCalendar) apiDo(ctx context.Context, method, token, path string, query url.Values, body, out any) error {
	target := g.apiURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode calendar request: %w", err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return fmt.Errorf("build calendar request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: api request failed", slog.Any("error", err))
		return errGoogleUnavailable
	}
	defer closeGoogleResponse(ctx, resp.Body, "calendar API")
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &googleAPIError{status: resp.StatusCode}
		if resp.StatusCode == http.StatusForbidden {
			apiErr.rateLimited = googleRateLimited(resp.Body)
		}
		return apiErr
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode calendar response: %w", err)
	}
	return nil
}

// eventPath is the Calendar API path of one entry of calendarID.
func eventPath(calendarID, eventID string) string {
	return "/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID)
}

// calendarAccessRole returns the token owner's accessRole on calendarID
// (owner, writer, reader or freeBusyReader), from their calendar list.
func (g *GoogleCalendar) calendarAccessRole(ctx context.Context, token, calendarID string) (string, error) {
	var out struct {
		AccessRole string `json:"accessRole"`
	}
	if err := g.apiGet(ctx, token, "/users/me/calendarList/"+url.PathEscape(calendarID), nil, &out); err != nil {
		return "", err
	}
	return out.AccessRole, nil
}

// getEvent reads one entry of calendarID: its current title and whether the
// token's owner may edit it.
func (g *GoogleCalendar) getEvent(ctx context.Context, token, calendarID, eventID string) (GoogleEntry, error) {
	role, err := g.calendarAccessRole(ctx, token, calendarID)
	if err != nil {
		return GoogleEntry{}, err
	}
	var it struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Summary string `json:"summary"`
		Locked  bool   `json:"locked"`
	}
	if err := g.apiGet(ctx, token, eventPath(calendarID, eventID), nil, &it); err != nil {
		return GoogleEntry{}, err
	}
	if it.Status == "cancelled" {
		return GoogleEntry{}, &googleAPIError{status: http.StatusGone}
	}
	return GoogleEntry{ID: it.ID, Title: it.Summary, Editable: canEditEntry(role, it.Locked)}, nil
}

// eventSummaryPatch is the whole body of a tag change: only the summary.
type eventSummaryPatch struct {
	Summary string `json:"summary"`
}

// patchEventSummary changes only the title of one entry and returns the title
// Google stored.
func (g *GoogleCalendar) patchEventSummary(ctx context.Context, token, calendarID, eventID, summary string) (string, error) {
	var out struct {
		Summary string `json:"summary"`
	}
	if err := g.apiDo(ctx, http.MethodPatch, token, eventPath(calendarID, eventID), nil, eventSummaryPatch{Summary: summary}, &out); err != nil {
		return "", err
	}
	return out.Summary, nil
}

// listCalendars returns the calendars on the token owner's calendar list.
func (g *GoogleCalendar) listCalendars(ctx context.Context, token string) ([]GoogleCalendarInfo, error) {
	out := []GoogleCalendarInfo{}
	pageToken := ""
	for range calendarAPIMaxPages {
		q := url.Values{"maxResults": {strconv.Itoa(calendarAPIPageSize)}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var page struct {
			Items []struct {
				ID              string `json:"id"`
				Summary         string `json:"summary"`
				SummaryOverride string `json:"summaryOverride"`
				Primary         bool   `json:"primary"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.apiGet(ctx, token, "/users/me/calendarList", q, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.ID == "" {
				continue
			}
			name := it.SummaryOverride
			if name == "" {
				name = it.Summary
			}
			out = append(out, GoogleCalendarInfo{ID: it.ID, Name: name, Primary: it.Primary})
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return out, nil
}

// listEvents returns the entries of calendarID overlapping [from, to), with
// recurring entries expanded into their occurrences. The calendar id always
// comes from the caller; there is no default calendar.
func (g *GoogleCalendar) listEvents(ctx context.Context, token, calendarID string, from, to time.Time) ([]GoogleEntry, error) {
	out := []GoogleEntry{}
	path := "/calendars/" + url.PathEscape(calendarID) + "/events"
	pageToken := ""
	for range calendarAPIMaxPages {
		q := url.Values{
			"timeMin":      {from.UTC().Format(time.RFC3339)},
			"timeMax":      {to.UTC().Format(time.RFC3339)},
			"singleEvents": {"true"},
			"orderBy":      {"startTime"},
			"maxResults":   {strconv.Itoa(calendarAPIPageSize)},
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var page struct {
			AccessRole string `json:"accessRole"`
			Items      []struct {
				ID       string     `json:"id"`
				Status   string     `json:"status"`
				Summary  string     `json:"summary"`
				Location string     `json:"location"`
				Locked   bool       `json:"locked"`
				Start    googleWhen `json:"start"`
				End      googleWhen `json:"end"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.apiGet(ctx, token, path, q, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.Status == "cancelled" {
				continue
			}
			e := GoogleEntry{ID: it.ID, Title: it.Summary, Location: it.Location, Editable: canEditEntry(page.AccessRole, it.Locked)}
			if it.Start.Date != "" {
				e.AllDay = true
				e.Start, e.End = it.Start.Date, it.End.Date
			} else {
				e.Start, e.End = it.Start.DateTime, it.End.DateTime
			}
			out = append(out, e)
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return out, nil
}

// googleWhen is an event start or end: date for all-day entries, dateTime
// otherwise.
type googleWhen struct {
	Date     string `json:"date"`
	DateTime string `json:"dateTime"`
}
