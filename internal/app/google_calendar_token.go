package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/oauth2"

	"github.com/softsrv/chorus/internal/db"
)

// errRefreshTransient means Google could not be reached or answered with a
// temporary failure; the connection is left as it was.
var errRefreshTransient = errors.New("google calendar: token refresh failed transiently")

// mintedToken is an access token Google issued from a refresh, not yet
// stored: enc is its ciphertext and expiry its expiry. It is stored only by
// persistMinted, so a caller that is about to make a Calendar call with it
// can leave the connection row as it was when that call turns out refused and
// the refusal cannot be recorded.
type mintedToken struct {
	enc    []byte
	expiry pgtype.Timestamptz
}

// refresh is mint followed by storing the minted token: for a caller that
// makes no Calendar call with it.
func (g *GoogleCalendar) refresh(ctx context.Context, conn db.GoogleCalendarConnection) (string, CalendarStatus, error) {
	token, minted, status, err := g.mint(ctx, conn)
	if err != nil || minted == nil {
		return token, status, err
	}
	n, err := g.persistMinted(ctx, conn.UserID, conn.RefreshTokenEnc, minted)
	if err != nil {
		return "", CalendarStatus{}, err
	}
	if n == 0 {
		// The connection was replaced or deleted during the exchange: the
		// token minted from the old grant is not used. Report the current
		// row without refreshing again.
		current, err := g.q.GetGoogleCalendarConnectionByUser(ctx, conn.UserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", CalendarStatus{Status: CalendarNotConnected}, nil
		}
		if err != nil {
			return "", CalendarStatus{}, fmt.Errorf("get connection after stale refresh: %w", err)
		}
		return "", calendarConnectionStatus(current), nil
	}
	return token, status, nil
}

// mint trades the stored refresh token for a new access token and returns it
// (minted is nil when there is none) with the connection status. A terminal
// failure may return the status of a replacement connection, but never a
// token from the stale refresh. Transient failures leave the row untouched
// and return errRefreshTransient. mint writes nothing but a terminal mark.
func (g *GoogleCalendar) mint(ctx context.Context, conn db.GoogleCalendarConnection) (string, *mintedToken, CalendarStatus, error) {
	refreshToken, err := g.cipher.Decrypt(conn.RefreshTokenEnc)
	if err != nil {
		// Unreadable under the current key: only a reconnect can fix it.
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: stored refresh token unreadable", slog.Any("error", err))
		status, err := g.markBroken(ctx, conn, CauseRefreshTokenUnreadable)
		return "", nil, status, err
	}
	httpCtx := context.WithValue(ctx, oauth2.HTTPClient, g.client)
	tok, err := g.oauth.TokenSource(httpCtx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" &&
			(re.Response == nil || re.Response.StatusCode < http.StatusInternalServerError) {
			slog.LogAttrs(ctx, slog.LevelInfo, "google calendar: refresh rejected, marking broken")
			status, err := g.markBroken(ctx, conn, CauseRefreshGrantRejected)
			return "", nil, status, err
		}
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: refresh failed, will retry later", slog.Any("error", err))
		return "", nil, CalendarStatus{}, errRefreshTransient
	}
	accessEnc, err := g.cipher.Encrypt(tok.AccessToken)
	if err != nil {
		return "", nil, CalendarStatus{}, fmt.Errorf("encrypt access token: %w", err)
	}
	return tok.AccessToken, &mintedToken{enc: accessEnc, expiry: expiryTimestamp(tok.Expiry)}, calendarConnectionStatus(conn), nil
}

// persistMinted stores a minted access token on userID's connection, only
// while refreshEnc is still its credential: a reconnect that replaced it
// leaves the replacement's tokens alone. It returns the rows written; zero
// means the credential was replaced or the connection deleted.
func (g *GoogleCalendar) persistMinted(ctx context.Context, userID uuid.UUID, refreshEnc []byte, m *mintedToken) (int64, error) {
	n, err := g.q.UpdateGoogleCalendarAccessToken(ctx, db.UpdateGoogleCalendarAccessTokenParams{
		UserID:          userID,
		AccessTokenEnc:  m.enc,
		TokenExpiry:     m.expiry,
		RefreshTokenEnc: refreshEnc,
	})
	if err != nil {
		return 0, fmt.Errorf("update access token: %w", err)
	}
	return n, nil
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
