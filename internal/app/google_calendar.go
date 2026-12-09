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
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/softsrv/chorus/internal/db"
)

const (
	googleRevokeURL = "https://oauth2.googleapis.com/revoke"
	// googleTokenInfoURL reports which account (sub) an access token belongs to.
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	// googleCalendarAPIURL is the Calendar API v3 base. QuestParty reads calendar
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

// The fixed causes stored in household_calendars.refusal_cause (migration
// 000030): Google refused the household's selected calendar, not the token.
// Their owner is always the family-calendar setter.
const (
	CauseCalendarForbidden = "calendar_forbidden"
	CauseCalendarNotFound  = "calendar_not_found"
)

// Who has to act on a recorded refusal, as refusalFor reports it. The
// connection owner is stored by MarkGoogleCalendarConnectionBroken, the
// family-calendar setter by RecordHouseholdCalendarRefusal.
const (
	OwnerConnectionOwner      = "connection_owner"
	OwnerFamilyCalendarSetter = "family_calendar_setter"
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

// GoogleCalendar connects a QuestParty user's Google Calendar: storing the tokens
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
		// Keep the refresh token but store it under a new ciphertext (AES-GCM
		// takes a fresh random nonce each time). The ciphertext is the
		// credential's identity everywhere a write is guarded on it (mark
		// broken, store a minted token, the selection fingerprint, the
		// readback after a refresh), so every reconnect must change it:
		// reusing the stored bytes would let a call that began on the old
		// credential still mark, annotate or overwrite the reconnected row.
		storedRefresh, err := g.cipher.Decrypt(existing.RefreshTokenEnc)
		if err != nil {
			return CalendarStatus{}, fmt.Errorf("decrypt stored refresh token: %w", err)
		}
		if refreshEnc, err = g.cipher.Encrypt(storedRefresh); err != nil {
			return CalendarStatus{}, fmt.Errorf("encrypt refresh token: %w", err)
		}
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
	// A reconnect leaves no setter-scoped refusal on the member's calendar
	// selections either: one statement, so every selection is cleared or none
	// is. It is a separate statement from the upsert, never one transaction
	// with it: account deletion deletes the selections first (the
	// sole-member household cascade, AuthService.DeleteAccount) and the
	// connection second (the user delete), so a transaction here that took
	// the connection first would invert that order and could deadlock. The
	// clear is idempotent: if it fails the connection is already reconnected,
	// the caller gets the error, and the next Connect clears the selections.
	if _, err := g.q.ClearHouseholdCalendarRefusalsBySetter(ctx, userID); err != nil {
		return CalendarStatus{}, fmt.Errorf("clear selection refusals: %w", err)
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
	if err != nil {
		return "", t.access, err
	}
	// No Calendar call follows, so nothing can refuse the token: store it.
	if err := g.settle(ctx, callOutcome{cred: t.refreshEnc, userID: userID, minted: t.minted}); err != nil {
		return "", t.access, err
	}
	return t.token, t.access, nil
}

// callToken is an access token ready for one Calendar API call, with what
// belongs to it: the access level, whether it is fresh (it came from a
// refresh in this call), refreshEnc, the stored refresh token of the
// connection row the token was read or minted from, and minted, the fresh
// token not yet stored. refreshEnc identifies the credential: a write about
// how a call made with this token went is only valid while that credential
// is still the stored one.
type callToken struct {
	token      string
	access     string
	fresh      bool
	refreshEnc []byte
	minted     *mintedToken
}

// callOutcome is what withToken hands back about the last attempt: cred, the
// refresh token of the connection row its token came from (nil when no
// attempt was made), and minted, the access token that attempt freshly
// refreshed and nothing has stored yet.
type callOutcome struct {
	cred   []byte
	userID uuid.UUID
	minted *mintedToken
}

// settle stores the access token a call was made with, when that call
// freshly refreshed it. It is the last step of a call, after the call's
// outcome was recorded or cleared: if recording fails the caller returns that
// error first and the connection row stays exactly as it was. It writes only
// while the credential is still the stored one.
func (g *GoogleCalendar) settle(ctx context.Context, o callOutcome) error {
	if o.minted == nil {
		return nil
	}
	_, err := g.persistMinted(ctx, o.userID, o.cred, o.minted)
	return err
}

// connection returns userID's access token for a Calendar API call. A stored
// token is reused unless it has expired, cannot be read, or forceRefresh is
// set. A refreshed token is returned in callToken.minted and not stored: the
// caller settles it once the call succeeded. The errors are
// errCalendarNotConnected, errCalendarBroken and errGoogleUnavailable (a
// transient refresh failure).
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
	token, minted, status, err := g.mint(ctx, conn)
	switch {
	case errors.Is(err, errRefreshTransient):
		return callToken{access: conn.AccessLevel}, errGoogleUnavailable
	case err != nil:
		return callToken{access: conn.AccessLevel}, err
	case status.Status == CalendarNotConnected:
		return callToken{}, errCalendarNotConnected
	case status.Status == CalendarBroken:
		return callToken{access: status.Access}, errCalendarBroken
	case token == "" || minted == nil:
		return callToken{access: status.Access}, errGoogleUnavailable
	}
	// The exchange ran with the row as read above. A reconnect that replaced
	// the credential meanwhile owns the row now: the minted token belongs to
	// the old grant and is dropped, and the call uses the replacement's own
	// token and access level together.
	cur, err := g.q.GetGoogleCalendarConnectionByUser(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return callToken{}, errCalendarNotConnected
		}
		return callToken{}, fmt.Errorf("get connection after refresh: %w", err)
	}
	if !bytes.Equal(cur.RefreshTokenEnc, conn.RefreshTokenEnc) {
		return replacementToken(cur, g.cipher)
	}
	// Same credential, but another request may have broken it while the
	// exchange ran: no Calendar request goes out for a broken connection, and
	// the minted token is dropped.
	if cur.Broken {
		return callToken{access: cur.AccessLevel}, errCalendarBroken
	}
	return callToken{token: token, access: status.Access, fresh: true, refreshEnc: conn.RefreshTokenEnc, minted: minted}, nil
}

// replacementToken is the token for a call whose credential was replaced
// during its refresh: nothing when the replacement is broken, its own stored
// token while that is usable, otherwise a transient failure (the next call
// reads the replacement afresh).
func replacementToken(cur db.GoogleCalendarConnection, cipher *TokenCipher) (callToken, error) {
	if cur.Broken {
		return callToken{access: cur.AccessLevel}, errCalendarBroken
	}
	if !accessTokenExpired(cur) {
		if token, err := cipher.Decrypt(cur.AccessTokenEnc); err == nil && token != "" {
			return callToken{token: token, access: cur.AccessLevel, refreshEnc: cur.RefreshTokenEnc}, nil
		}
	}
	return callToken{access: cur.AccessLevel}, errGoogleUnavailable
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
// It also returns the callOutcome of the last attempt: the credential its
// token came from (the retry's, after a forced refresh; the replacement's,
// when a reconnect replaced the credential during a refresh), which the
// caller hands to recordRefusal or clearRefusal so a write never lands on a
// credential the call was not made with, and the refreshed token, which the
// caller stores with settle once the call succeeded and its outcome is
// recorded. The outcome is zero when no attempt was made.
func (g *GoogleCalendar) withToken(ctx context.Context, userID uuid.UUID, fn func(token, access string) error) (callOutcome, error) {
	t, err := g.connection(ctx, userID, false)
	if err != nil {
		return callOutcome{}, err
	}
	err = fn(t.token, t.access)
	var apiErr *googleAPIError
	if t.fresh || !errors.As(err, &apiErr) || apiErr.status != http.StatusUnauthorized {
		return callOutcome{cred: t.refreshEnc, userID: userID, minted: t.minted}, err
	}
	slog.InfoContext(ctx, "google calendar: stored access token refused, refreshing once")
	t, err = g.connection(ctx, userID, true)
	if err != nil {
		return callOutcome{}, err
	}
	return callOutcome{cred: t.refreshEnc, userID: userID, minted: t.minted}, fn(t.token, t.access)
}
