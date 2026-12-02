//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/auth"
	"github.com/softsrv/chorus/internal/db"
)

// calendarCtx bounds every database call a helper or test here makes, so a
// stuck statement fails the test instead of hanging it.
func calendarCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// seedCalendarData stores a calendar connection for userID.
func seedCalendarData(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	ctx := calendarCtx(t)
	cipher, err := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	ae, _ := cipher.Encrypt("access")
	re, _ := cipher.Encrypt("refresh")
	q := db.New(pool)
	if _, err := q.UpsertGoogleCalendarConnection(ctx, db.UpsertGoogleCalendarConnectionParams{
		ID: uuid.Must(uuid.NewV7()), UserID: userID, AccessTokenEnc: ae, RefreshTokenEnc: re,
		TokenExpiry: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}, AccessLevel: "read_write",
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if n := calendarRows(t, pool, userID); n != 1 {
		t.Fatalf("seeded rows = %d, want 1", n)
	}
}

// calendarRows counts userID's connection rows.
func calendarRows(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(calendarCtx(t), `SELECT
		(SELECT COUNT(*) FROM google_calendar_connections WHERE user_id = $1)`, userID).Scan(&n); err != nil {
		t.Fatalf("count calendar rows: %v", err)
	}
	return n
}

// CLM-11: deleting an account removes its calendar connection and pending
// calendar state, on both the password and the passwordless paths.
func TestIntegration_DeleteAccountRemovesGoogleCalendar(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	svc := testAuthService(t, pool, mailer)
	ctx := calendarCtx(t)

	t.Run("password account", func(t *testing.T) {
		res := registerVerified(t, pool, svc, mailer, "caldelete")
		seedCalendarData(t, pool, res.User.ID)
		if err := svc.DeleteAccount(ctx, res.User.ID, uuid.Nil, "correct-password-123", ""); err != nil {
			t.Fatalf("DeleteAccount: %v", err)
		}
		if n := calendarRows(t, pool, res.User.ID); n != 0 {
			t.Errorf("calendar rows after delete = %d, want 0", n)
		}
	})

	t.Run("passwordless account", func(t *testing.T) {
		user := createPasswordlessUser(t, pool, "caldeletegoogle")
		seedCalendarData(t, pool, user.ID)
		_, hashed, err := auth.GenerateRefreshToken()
		if err != nil {
			t.Fatalf("GenerateRefreshToken: %v", err)
		}
		sessionID := uuid.Must(uuid.NewV7())
		if _, err := db.New(pool).InsertRefreshToken(ctx, db.InsertRefreshTokenParams{
			ID: sessionID, UserID: user.ID, TokenHash: hashed,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		}); err != nil {
			t.Fatalf("InsertRefreshToken: %v", err)
		}
		if err := svc.DeleteAccount(ctx, user.ID, sessionID, "", user.Email); err != nil {
			t.Fatalf("DeleteAccount: %v", err)
		}
		if n := calendarRows(t, pool, user.ID); n != 0 {
			t.Errorf("calendar rows after delete = %d, want 0", n)
		}
	})
}

func calendarFailure(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) db.GoogleCalendarConnection {
	t.Helper()
	conn, err := db.New(pool).GetGoogleCalendarConnectionByUser(calendarCtx(t), userID)
	if err != nil {
		t.Fatalf("read connection: %v", err)
	}
	return conn
}

// credOf is the stored refresh token of userID's connection: the credential a
// refused call made with it would report.
func credOf(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) []byte {
	t.Helper()
	return calendarFailure(t, pool, userID).RefreshTokenEnc
}

func expireCalendarToken(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(calendarCtx(t),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), userID); err != nil {
		t.Fatalf("expire token: %v", err)
	}
}

// A stored refresh token that cannot be decrypted (the row was sealed under
// another key) is recorded as broken with cause refresh_token_unreadable and
// the connection owner as the one who has to act.
func TestIntegration_GoogleCalendarUnreadableRefreshTokenRecorded(t *testing.T) {
	pool := testDB(t)
	ctx := calendarCtx(t)
	user := createPasswordlessUser(t, pool, "calunreadable")
	seedCalendarData(t, pool, user.ID) // sealed under the key seedCalendarData uses
	expireCalendarToken(t, pool, user.ID)

	otherKey, err := app.NewTokenCipher([]byte("fedcba9876543210fedcba9876543210"))
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	gc := app.NewGoogleCalendar(db.New(pool), otherKey, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})
	st, err := gc.Status(ctx, user.ID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Status != app.CalendarBroken {
		t.Errorf("status = %+v, want broken", st)
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.BrokenCause.String != app.CauseRefreshTokenUnreadable || c.BrokenOwner.String != "connection_owner" {
		t.Errorf("row broken=%v %+v/%+v, want broken refresh_token_unreadable / connection_owner", c.Broken, c.BrokenCause, c.BrokenOwner)
	}
}

// The first recorded cause stays until a reconnect: a second failure on an
// already broken connection changes neither cause nor owner, and still
// reports broken without an error.
func TestIntegration_GoogleCalendarFirstCauseWins(t *testing.T) {
	pool := testDB(t)
	ctx := calendarCtx(t)
	user := createPasswordlessUser(t, pool, "calfirstcause")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})

	conn, err := db.New(pool).GetGoogleCalendarConnectionByUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	if st, err := gc.MarkBroken(ctx, conn, app.CauseRefreshGrantRejected); err != nil || st.Status != app.CalendarBroken {
		t.Fatalf("first MarkBroken = %+v, %v, want broken, nil", st, err)
	}
	st, err := gc.MarkBroken(ctx, conn, app.CauseTokenUnauthorized)
	if err != nil || st.Status != app.CalendarBroken {
		t.Fatalf("second MarkBroken = %+v, %v, want broken, nil", st, err)
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected || c.BrokenOwner.String != "connection_owner" {
		t.Errorf("row broken=%v %+v/%+v, want the first record refresh_grant_rejected / connection_owner", c.Broken, c.BrokenCause, c.BrokenOwner)
	}
}

// A failure seen on a credential a reconnect has since replaced marks
// nothing: the replacement stays usable with no record, and reports its own
// state rather than broken.
func TestIntegration_GoogleCalendarMarkBrokenSkipsReplacedCredential(t *testing.T) {
	pool := testDB(t)
	ctx := calendarCtx(t)
	user := createPasswordlessUser(t, pool, "calstalemark")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})
	q := db.New(pool)
	stale, err := q.GetGoogleCalendarConnectionByUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	// Reconnect with a new refresh token (same plaintext would still differ
	// by nonce).
	ae, _ := cipher.Encrypt("access2")
	re, _ := cipher.Encrypt("refresh2")
	if _, err := q.UpsertGoogleCalendarConnection(ctx, db.UpsertGoogleCalendarConnectionParams{
		ID: uuid.Must(uuid.NewV7()), UserID: user.ID, AccessTokenEnc: ae, RefreshTokenEnc: re,
		TokenExpiry: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}, AccessLevel: "read_write",
	}); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	st, err := gc.MarkBroken(ctx, stale, app.CauseRefreshGrantRejected)
	if err != nil || st.Status != app.CalendarConnected {
		t.Fatalf("MarkBroken on a replaced credential = %+v, %v, want connected, nil", st, err)
	}
	c := calendarFailure(t, pool, user.ID)
	if c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid {
		t.Errorf("replacement broken=%v %+v/%+v, want not broken, nothing recorded", c.Broken, c.BrokenCause, c.BrokenOwner)
	}
}

// Only a lasting refusal of the token is recorded, and never over an earlier
// cause: on an already broken connection a 401 and a calendar-list 403 keep
// the first record. Rate limits and outages record nothing, nor does a 403
// or 404 on the family calendar or one of its entries.
func TestIntegration_GoogleCalendarRecordRefusal(t *testing.T) {
	pool := testDB(t)
	ctx := calendarCtx(t)
	user := createPasswordlessUser(t, pool, "calrefusalfirst")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})

	conn, err := db.New(pool).GetGoogleCalendarConnectionByUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	if _, err := gc.MarkBroken(ctx, conn, app.CauseRefreshGrantRejected); err != nil {
		t.Fatalf("MarkBroken: %v", err)
	}
	for _, tc := range []struct {
		scope  string
		status int
	}{{"calendar_list", 401}, {"calendar_list", 403}, {"calendar_list", 404}, {"family_calendar", 401}} {
		if err := gc.RecordRefusal(ctx, user.ID, conn.RefreshTokenEnc, tc.scope, tc.status); err != nil {
			t.Fatalf("RecordRefusal(%s, %d): %v", tc.scope, tc.status, err)
		}
		c := calendarFailure(t, pool, user.ID)
		if !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected || c.BrokenOwner.String != "connection_owner" {
			t.Errorf("after %s %d: broken=%v %+v/%+v, want broken refresh_grant_rejected / connection_owner", tc.scope, tc.status, c.Broken, c.BrokenCause, c.BrokenOwner)
		}
	}

	for _, tc := range []struct {
		scope  string
		status int
	}{{"calendar_list", 429}, {"calendar_list", 500}, {"calendar_list", 503}, {"family_calendar", 403}, {"family_calendar", 404}, {"family_calendar", 410}, {"family_calendar", 500}} {
		other := createPasswordlessUser(t, pool, "calrefusalnone")
		seedCalendarData(t, pool, other.ID)
		if err := gc.RecordRefusal(ctx, other.ID, credOf(t, pool, other.ID), tc.scope, tc.status); err != nil {
			t.Fatalf("RecordRefusal(%s, %d): %v", tc.scope, tc.status, err)
		}
		if c := calendarFailure(t, pool, other.ID); c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid {
			t.Errorf("after %s %d: broken=%v %+v/%+v, want nothing", tc.scope, tc.status, c.Broken, c.BrokenCause, c.BrokenOwner)
		}
	}

	// A first 401 and a first calendar-list 404 are recorded with their cause.
	for _, tc := range []struct {
		scope  string
		status int
		cause  string
	}{{"family_calendar", 401, app.CauseTokenUnauthorized}, {"calendar_list", 404, app.CauseCalendarListRefused}} {
		other := createPasswordlessUser(t, pool, "calrefusalrecord")
		seedCalendarData(t, pool, other.ID)
		if err := gc.RecordRefusal(ctx, other.ID, credOf(t, pool, other.ID), tc.scope, tc.status); err != nil {
			t.Fatalf("RecordRefusal(%s, %d): %v", tc.scope, tc.status, err)
		}
		if c := calendarFailure(t, pool, other.ID); !c.Broken || c.BrokenCause.String != tc.cause || c.BrokenOwner.String != "connection_owner" {
			t.Errorf("after %s %d: broken=%v %+v/%+v, want broken %s / connection_owner", tc.scope, tc.status, c.Broken, c.BrokenCause, c.BrokenOwner, tc.cause)
		}
	}
}

// When the database write that records a cause fails, the caller gets the
// error, on the refresh path and on the refusal path (both use markBroken),
// and the row is left as it was.
func TestIntegration_GoogleCalendarRecordWriteFailureReturned(t *testing.T) {
	pool := testDB(t)
	ctx := calendarCtx(t)
	user := createPasswordlessUser(t, pool, "calwritefail")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})
	conn, err := db.New(pool).GetGoogleCalendarConnectionByUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("get connection: %v", err)
	}
	failRecordWrites(t, pool, user.ID)

	if _, err := gc.MarkBroken(ctx, conn, app.CauseRefreshGrantRejected); err == nil {
		t.Error("MarkBroken with a failing write returned no error")
	}
	if err := gc.RecordRefusal(ctx, user.ID, conn.RefreshTokenEnc, "calendar_list", 401); err == nil {
		t.Error("RecordRefusal of a token refusal with a failing write returned no error")
	}
	if c := calendarFailure(t, pool, user.ID); c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid {
		t.Errorf("a failed write left broken=%v %+v/%+v, want nothing", c.Broken, c.BrokenCause, c.BrokenOwner)
	}
}
