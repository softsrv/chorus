//go:build integration

package app_test

import (
	"context"
	"fmt"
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
		{"setter record without a calendar", "failure_cause = 'calendar_not_found', failure_actor = 'family_calendar_setter'"},
		{"member record with a calendar", "failure_cause = 'invalid_grant', failure_actor = 'connecting_member', failure_calendar_id = 'cal'"},
		{"empty calendar id", "failure_cause = 'calendar_not_found', failure_actor = 'family_calendar_setter', failure_calendar_id = ''"},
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
		for _, cause := range []app.FailureCause{app.CauseRefreshTokenUnreadable, app.CauseInvalidGrant, app.CauseTokenUnauthorized, app.CauseCalendarListRefused, app.CauseCalendarForbidden, app.CauseCalendarNotFound} {
			for _, actor := range []app.FailureActor{app.ActorConnectingMember, app.ActorFamilyCalendarSetter} {
				// A setter record is about one calendar; a member's is about none.
				var calendarID any
				if actor == app.ActorFamilyCalendarSetter {
					calendarID = "fam-cal"
				}
				if _, err := pool.Exec(ctx, "UPDATE google_calendar_connections SET failure_cause = $2, failure_actor = $3, failure_calendar_id = $4 WHERE user_id = $1",
					user.ID, string(cause), string(actor), calendarID); err != nil {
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

// A calendar-scoped refusal never overwrites why an already broken connection
// broke: the record is kept until a reconnect. A token refusal on it keeps it
// too; and a setter-scoped record is first-cause-wins on a usable connection.
func TestIntegration_GoogleCalendarRecordRefusalFirstCauseWins(t *testing.T) {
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
	if _, err := gc.MarkBroken(ctx, conn, app.CauseInvalidGrant, app.ActorConnectingMember); err != nil {
		t.Fatalf("MarkBroken: %v", err)
	}
	for _, tc := range []struct {
		scope  string
		status int
	}{{"calendar", 404}, {"calendar", 403}, {"calendar_list", 403}, {"calendar", 401}, {"entry", 401}} {
		if err := gc.RecordRefusal(ctx, user.ID, conn.RefreshTokenEnc, tc.scope, "fam-cal", tc.status); err != nil {
			t.Fatalf("RecordRefusal(%s, %d): %v", tc.scope, tc.status, err)
		}
		c := calendarFailure(t, pool, user.ID)
		if !c.Broken || c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
			t.Errorf("after %s %d: broken=%v %+v/%+v, want broken invalid_grant / connecting_member", tc.scope, tc.status, c.Broken, c.FailureCause, c.FailureActor)
		}
	}

	// A usable connection takes the first setter-scoped record only.
	other := createPasswordlessUser(t, pool, "calrefusalsetter")
	seedCalendarData(t, pool, other.ID)
	if err := gc.RecordRefusal(ctx, other.ID, credOf(t, pool, other.ID), "calendar", "fam-cal", 404); err != nil {
		t.Fatalf("RecordRefusal 404: %v", err)
	}
	if err := gc.RecordRefusal(ctx, other.ID, credOf(t, pool, other.ID), "calendar", "fam-cal", 403); err != nil {
		t.Fatalf("RecordRefusal 403: %v", err)
	}
	c := calendarFailure(t, pool, other.ID)
	if c.Broken || c.FailureCause.String != "calendar_not_found" || c.FailureActor.String != "family_calendar_setter" {
		t.Errorf("setter record broken=%v %+v/%+v, want usable calendar_not_found / family_calendar_setter", c.Broken, c.FailureCause, c.FailureActor)
	}
	// A rate limit's status records nothing.
	third := createPasswordlessUser(t, pool, "calrefusalrate")
	seedCalendarData(t, pool, third.ID)
	for _, status := range []int{429, 500, 503} {
		if err := gc.RecordRefusal(ctx, third.ID, credOf(t, pool, third.ID), "calendar", "fam-cal", status); err != nil {
			t.Fatalf("RecordRefusal %d: %v", status, err)
		}
	}
	if c := calendarFailure(t, pool, third.ID); c.Broken || c.FailureCause.Valid || c.FailureActor.Valid {
		t.Errorf("after 429/500/503: broken=%v %+v/%+v, want nothing", c.Broken, c.FailureCause, c.FailureActor)
	}
}

// When the database write that records a cause fails, the caller gets the
// error, on the refresh path (markBroken) and on the refusal path, both the
// token's (markBroken) and the calendar's (RecordGoogleCalendarRefusal).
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

	// Scoped to this user's row so tests running beside it are untouched.
	name := "fail_calconn_" + user.ID.String()[:8]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.user_id = '%[2]s' AND (NEW.broken IS DISTINCT FROM OLD.broken OR NEW.failure_cause IS DISTINCT FROM OLD.failure_cause) THEN
    RAISE EXCEPTION 'injected record failure';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER %[1]s BEFORE UPDATE ON google_calendar_connections
  FOR EACH ROW EXECUTE FUNCTION %[1]s();`, name, user.ID)); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON google_calendar_connections; DROP FUNCTION IF EXISTS %[1]s();`, name)) //nolint:errcheck
	})

	if _, err := gc.MarkBroken(ctx, conn, app.CauseInvalidGrant, app.ActorConnectingMember); err == nil {
		t.Error("MarkBroken with a failing write returned no error")
	}
	if err := gc.RecordRefusal(ctx, user.ID, conn.RefreshTokenEnc, "calendar_list", "", 401); err == nil {
		t.Error("RecordRefusal of a token refusal with a failing write returned no error")
	}
	if err := gc.RecordRefusal(ctx, user.ID, conn.RefreshTokenEnc, "calendar", "fam-cal", 404); err == nil {
		t.Error("RecordRefusal of a calendar refusal with a failing write returned no error")
	}
	if c := calendarFailure(t, pool, user.ID); c.Broken || c.FailureCause.Valid || c.FailureActor.Valid {
		t.Errorf("a failed write left broken=%v %+v/%+v, want nothing", c.Broken, c.FailureCause, c.FailureActor)
	}
}
