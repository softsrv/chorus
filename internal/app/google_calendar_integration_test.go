//go:build integration

package app_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/auth"
	"github.com/softsrv/chorus/internal/db"
)

// seedCalendarData stores a calendar connection for userID.
func seedCalendarData(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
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
	if err := pool.QueryRow(context.Background(), `SELECT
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
	ctx := context.Background()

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
	conn, err := db.New(pool).GetGoogleCalendarConnectionByUser(context.Background(), userID)
	if err != nil {
		t.Fatalf("read connection: %v", err)
	}
	return conn
}

func expireCalendarToken(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), userID); err != nil {
		t.Fatalf("expire token: %v", err)
	}
}

// A stored refresh token that cannot be decrypted (the row was sealed under
// another key) is recorded as broken with cause refresh_token_unreadable and
// the connecting member as the one who has to act.
func TestIntegration_GoogleCalendarUnreadableRefreshTokenRecorded(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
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
	if _, err := pool.Exec(context.Background(),
		"UPDATE google_calendar_connections SET broken = true WHERE user_id = $1", user.ID); err != nil {
		t.Fatalf("seed legacy broken row: %v", err)
	}
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})
	st, err := gc.Status(context.Background(), user.ID)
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
	ctx := context.Background()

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
	ctx := context.Background()
	user := createPasswordlessUser(t, pool, "calfirstcause")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})

	if broken, err := gc.MarkBroken(ctx, user.ID, app.CauseInvalidGrant, app.ActorConnectingMember); err != nil || !broken {
		t.Fatalf("first MarkBroken = %v, %v, want true, nil", broken, err)
	}
	broken, err := gc.MarkBroken(ctx, user.ID, app.CauseRefreshTokenUnreadable, app.ActorFamilyCalendarSetter)
	if err != nil || !broken {
		t.Fatalf("second MarkBroken = %v, %v, want true, nil", broken, err)
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
		t.Errorf("row broken=%v %+v/%+v, want the first record invalid_grant / connecting_member", c.Broken, c.FailureCause, c.FailureActor)
	}
}

// Overlapping writers on one healthy row: the first guarded update is held
// open in a transaction while a second markBroken with another cause waits on
// the row lock. Once the first commits, the second re-checks broken = false,
// writes nothing and the first committed cause and actor are what stay.
func TestIntegration_GoogleCalendarFirstCauseWinsConcurrently(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	user := createPasswordlessUser(t, pool, "calconcurrent")
	seedCalendarData(t, pool, user.ID)
	cipher, _ := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	gc := app.NewGoogleCalendar(db.New(pool), cipher, app.GoogleCalendarConfig{ClientID: "id", ClientSecret: "secret"})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	n, err := db.New(tx).MarkGoogleCalendarConnectionBroken(ctx, db.MarkGoogleCalendarConnectionBrokenParams{
		UserID:       user.ID,
		FailureCause: pgtype.Text{String: string(app.CauseInvalidGrant), Valid: true},
		FailureActor: pgtype.Text{String: string(app.ActorConnectingMember), Valid: true},
	})
	if err != nil || n != 1 {
		t.Fatalf("first guarded update = %d, %v, want 1 row", n, err)
	}

	type result struct {
		broken bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		broken, err := gc.MarkBroken(ctx, user.ID, app.CauseRefreshTokenUnreadable, app.ActorFamilyCalendarSetter)
		done <- result{broken, err}
	}()

	// Wait, bounded, until the second writer is blocked on the first's row lock.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			AND query LIKE '%failure_actor%'`).Scan(&waiting); err != nil {
			t.Fatalf("poll lock waiters: %v", err)
		}
		if waiting > 0 {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("second MarkBroken finished (%v, %v) before the first committed, so the writers did not overlap", r.broken, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("second MarkBroken never blocked on the first writer's row lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit first writer: %v", err)
	}
	select {
	case r := <-done:
		if r.err != nil || !r.broken {
			t.Errorf("second MarkBroken = %v, %v, want true, nil", r.broken, r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second MarkBroken did not finish after the first committed")
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
		t.Errorf("row broken=%v %+v/%+v, want the committed first record invalid_grant / connecting_member", c.Broken, c.FailureCause, c.FailureActor)
	}
}

// Several writers with different causes released together on one healthy
// row: exactly one update takes effect, and the stored cause and actor are
// that writer's pair, never a later writer's or a mix of two.
func TestIntegration_GoogleCalendarFirstCauseWinsAmongManyWriters(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	user := createPasswordlessUser(t, pool, "calmanywriters")
	seedCalendarData(t, pool, user.ID)
	q := db.New(pool)

	type pair struct{ cause, actor string }
	pairs := []pair{
		{"refresh_token_unreadable", "connecting_member"},
		{"invalid_grant", "connecting_member"},
		{"token_refused", "connecting_member"},
		{"calendar_not_found", "family_calendar_setter"},
		{"calendar_access_denied", "family_calendar_setter"},
	}
	rows := make([]int64, len(pairs))
	errs := make([]error, len(pairs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, p := range pairs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rows[i], errs[i] = q.MarkGoogleCalendarConnectionBroken(ctx, db.MarkGoogleCalendarConnectionBrokenParams{
				UserID:       user.ID,
				FailureCause: pgtype.Text{String: p.cause, Valid: true},
				FailureActor: pgtype.Text{String: p.actor, Valid: true},
			})
		}()
	}
	close(start)
	wg.Wait()

	winner, total := -1, int64(0)
	for i := range pairs {
		if errs[i] != nil {
			t.Fatalf("writer %d: %v", i, errs[i])
		}
		total += rows[i]
		if rows[i] == 1 {
			winner = i
		}
	}
	if total != 1 {
		t.Fatalf("rows changed per writer = %v, want exactly one writer to take effect", rows)
	}
	c := calendarFailure(t, pool, user.ID)
	if !c.Broken || c.FailureCause.String != pairs[winner].cause || c.FailureActor.String != pairs[winner].actor {
		t.Errorf("row broken=%v %+v/%+v, want the winner's %+v", c.Broken, c.FailureCause, c.FailureActor, pairs[winner])
	}
}
