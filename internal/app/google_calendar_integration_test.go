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

func expireCalendarToken(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(calendarCtx(t),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), userID); err != nil {
		t.Fatalf("expire token: %v", err)
	}
}

// A stored refresh token that cannot be decrypted (the row was sealed under
// another key) is recorded as broken with cause refresh_token_unreadable and
// the connecting member as the one who has to act.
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
	if !c.Broken || c.FailureCause.String != "refresh_token_unreadable" || c.FailureActor.String != "connecting_member" {
		t.Errorf("row broken=%v %+v/%+v, want broken refresh_token_unreadable / connecting_member", c.Broken, c.FailureCause, c.FailureActor)
	}
}

// A connection broken before migration 000028 has no cause and no actor; it
// still reads as broken.
func TestIntegration_GoogleCalendarLegacyBrokenRowReadsBroken(t *testing.T) {
	pool := testDB(t)
	user := createPasswordlessUser(t, pool, "callegacy")
	seedCalendarData(t, pool, user.ID)
	if _, err := pool.Exec(calendarCtx(t),
		"UPDATE google_calendar_connections SET broken = true WHERE user_id = $1", user.ID); err != nil {
		t.Fatalf("seed legacy broken row: %v", err)
	}
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})
	st, err := gc.Status(calendarCtx(t), user.ID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Status != app.CalendarBroken || st.Access != "read_write" {
		t.Errorf("status = %+v, want broken read_write", st)
	}
	if c := calendarFailure(t, pool, user.ID); c.FailureCause.Valid || c.FailureActor.Valid {
		t.Errorf("legacy row has a record %+v/%+v, want null", c.FailureCause, c.FailureActor)
	}
}

// The CHECKs are the fixed code sets: free text, an unknown actor and a lone
// cause or actor are all refused by the database.
func TestIntegration_GoogleCalendarFailureChecksRefuse(t *testing.T) {
	pool := testDB(t)
	user := createPasswordlessUser(t, pool, "calchecks")
	seedCalendarData(t, pool, user.ID)
	ctx := calendarCtx(t)

	for _, tc := range []struct{ name, set string }{
		{"free text cause", "failure_cause = 'Token has been expired or revoked.', failure_actor = 'connecting_member'"},
		{"unknown actor", "failure_cause = 'invalid_grant', failure_actor = 'an admin'"},
		{"cause only", "failure_cause = 'invalid_grant'"},
		{"actor only", "failure_actor = 'connecting_member'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, "UPDATE google_calendar_connections SET "+tc.set+" WHERE user_id = $1", user.ID); err == nil {
				t.Errorf("UPDATE SET %s succeeded, want a CHECK violation", tc.set)
			}
			if c := calendarFailure(t, pool, user.ID); c.FailureCause.Valid || c.FailureActor.Valid {
				t.Errorf("row kept %+v/%+v after a refused update", c.FailureCause, c.FailureActor)
			}
		})
	}
	t.Run("every fixed pair is accepted", func(t *testing.T) {
		for _, cause := range []app.FailureCause{app.CauseRefreshTokenUnreadable, app.CauseInvalidGrant, app.CauseTokenRefused, app.CauseCalendarNotFound, app.CauseCalendarAccessDenied} {
			for _, actor := range []app.FailureActor{app.ActorConnectingMember, app.ActorFamilyCalendarSetter} {
				if _, err := pool.Exec(ctx, "UPDATE google_calendar_connections SET failure_cause = $2, failure_actor = $3 WHERE user_id = $1",
					user.ID, string(cause), string(actor)); err != nil {
					t.Errorf("%s/%s refused: %v", cause, actor, err)
				}
			}
		}
	})
}

// The first recorded cause stays until a reconnect: a second failure on an
// already broken connection changes neither cause nor actor, and still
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
	if broken, err := gc.MarkBroken(ctx, conn, app.CauseInvalidGrant, app.ActorConnectingMember); err != nil || !broken {
		t.Fatalf("first MarkBroken = %v, %v, want true, nil", broken, err)
	}
	broken, err := gc.MarkBroken(ctx, conn, app.CauseRefreshTokenUnreadable, app.ActorFamilyCalendarSetter)
	if err != nil || !broken {
		t.Fatalf("second MarkBroken = %v, %v, want true, nil", broken, err)
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
		t.Errorf("row broken=%v %+v/%+v, want the first record invalid_grant / connecting_member", c.Broken, c.FailureCause, c.FailureActor)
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
	broken, err := gc.MarkBroken(ctx, stale, app.CauseInvalidGrant, app.ActorConnectingMember)
	if err != nil || broken {
		t.Fatalf("MarkBroken on a replaced credential = %v, %v, want false, nil", broken, err)
	}
	c := calendarFailure(t, pool, user.ID)
	if c.Broken || c.FailureCause.Valid || c.FailureActor.Valid {
		t.Errorf("replacement broken=%v %+v/%+v, want not broken, nothing recorded", c.Broken, c.FailureCause, c.FailureActor)
	}
}
