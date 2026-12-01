//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// refusalGoogle is a Calendar API and token endpoint stand-in whose answers
// the test sets per call, and whose first events request can be held open.
type refusalGoogle struct {
	srv *httptest.Server

	mu            sync.Mutex
	refreshDenied bool           // /token answers invalid_grant
	calListStatus int            // /users/me/calendarList, 0 = 200
	eventsStatus  map[string]int // calendar id -> events status, 0 = 200
	cals          map[string]string
	hold          *refusalHold // the next events request waits on it, once
}

// refusalHold stops one events request until release is closed.
type refusalHold struct {
	entered chan struct{}
	release chan struct{}
}

func newRefusalGoogle(t *testing.T) *refusalGoogle {
	t.Helper()
	f := &refusalGoogle{eventsStatus: map[string]int{}, cals: map[string]string{"cal-a": "A", "cal-b": "B"}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		denied, listStatus, hold := f.refreshDenied, f.calListStatus, f.hold
		var evStatus int
		var calID string
		isEvents := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/calendars/") && strings.HasSuffix(r.URL.Path, "/events")
		if isEvents {
			calID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/calendars/"), "/events")
			evStatus = f.eventsStatus[calID]
			f.hold = nil
		}
		cals := map[string]string{}
		for k, v := range f.cals {
			cals[k] = v
		}
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			if denied {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "minted", "token_type": "Bearer", "expires_in": 3600})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/calendarList":
			if listStatus != 0 {
				w.WriteHeader(listStatus)
				return
			}
			items := []map[string]any{}
			for id, name := range cals {
				items = append(items, map[string]any{"id": id, "summary": name})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case isEvents:
			if hold != nil {
				close(hold.entered)
				select {
				case <-hold.release:
				case <-time.After(15 * time.Second):
				}
			}
			if evStatus != 0 {
				w.WriteHeader(evStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "accessRole": "owner"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *refusalGoogle) set(fn func(*refusalGoogle)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// refusalFixture is one login with a stored connection (expired or not) and
// the service talking to the stand-in.
type refusalFixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	google *refusalGoogle
	gc     *app.GoogleCalendar
	fam    *app.FamilyCalendar
	user   db.User
	cipher *app.TokenCipher
}

func newRefusalFixture(t *testing.T, prefix string, expired bool) *refusalFixture {
	t.Helper()
	pool := testDB(t)
	cipher, err := app.NewTokenCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	f := newRefusalGoogle(t)
	q := db.New(pool)
	gc := app.NewGoogleCalendar(q, cipher, app.GoogleCalendarConfig{
		ClientID: "id", ClientSecret: "secret", TokenURL: f.srv.URL + "/token", RevokeURL: f.srv.URL + "/revoke", APIBaseURL: f.srv.URL,
	})
	fx := &refusalFixture{t: t, pool: pool, google: f, gc: gc, fam: app.NewFamilyCalendar(q, pool, gc), user: createPasswordlessUser(t, pool, prefix), cipher: cipher}
	fx.connect("access", "refresh", expired)
	return fx
}

// connect stores (or replaces, as a reconnect does) the user's connection.
func (fx *refusalFixture) connect(access, refresh string, expired bool) {
	fx.t.Helper()
	ae, _ := fx.cipher.Encrypt(access)
	re, _ := fx.cipher.Encrypt(refresh)
	expiry := time.Now().Add(time.Hour)
	if expired {
		expiry = time.Now().Add(-time.Hour)
	}
	if _, err := db.New(fx.pool).UpsertGoogleCalendarConnection(calendarCtx(fx.t), db.UpsertGoogleCalendarConnectionParams{
		ID: uuid.Must(uuid.NewV7()), UserID: fx.user.ID, AccessTokenEnc: ae, RefreshTokenEnc: re,
		TokenExpiry: pgtype.Timestamptz{Time: expiry, Valid: true}, AccessLevel: "read_write",
	}); err != nil {
		fx.t.Fatalf("connect: %v", err)
	}
}

func (fx *refusalFixture) row() db.GoogleCalendarConnection {
	return calendarFailure(fx.t, fx.pool, fx.user.ID)
}

// household creates a household for the user and makes cal its family calendar.
func (fx *refusalFixture) household(name, cal string) uuid.UUID {
	fx.t.Helper()
	ctx := calendarCtx(fx.t)
	h, err := app.NewHouseholdService(db.New(fx.pool), fx.pool).Create(ctx, fx.user.ID, app.HouseholdInput{Name: name, Timezone: "UTC"})
	if err != nil {
		fx.t.Fatalf("create household %s: %v", name, err)
	}
	if _, err := fx.fam.Set(ctx, fx.user.ID, h.ID, cal); err != nil {
		fx.t.Fatalf("set %s: %v", cal, err)
	}
	return h.ID
}

func (fx *refusalFixture) listing(h uuid.UUID) (app.HouseholdEntries, error) {
	now := time.Now()
	return fx.fam.ListEntries(calendarCtx(fx.t), fx.user.ID, h, now, now.Add(24*time.Hour))
}

// requireClean asserts the row is usable with nothing recorded.
func (fx *refusalFixture) requireClean(what string) {
	fx.t.Helper()
	if c := fx.row(); c.Broken || c.FailureCause.Valid || c.FailureActor.Valid || c.FailureCalendarID.Valid {
		fx.t.Errorf("%s: row broken=%v %+v/%+v/%+v, want usable with nothing recorded", what, c.Broken, c.FailureCause, c.FailureActor, c.FailureCalendarID)
	}
}

// requireRecord asserts a usable row with a setter record about cal.
func (fx *refusalFixture) requireRecord(what, cause, cal string) {
	fx.t.Helper()
	c := fx.row()
	if c.Broken || c.FailureCause.String != cause || c.FailureActor.String != "family_calendar_setter" || c.FailureCalendarID.String != cal {
		fx.t.Errorf("%s: row broken=%v %+v/%+v/%+v, want usable %s / family_calendar_setter / %s", what, c.Broken, c.FailureCause, c.FailureActor, c.FailureCalendarID, cause, cal)
	}
}

// failRecordWrites makes every update of this user's row that changes broken
// or the failure record fail, as a database error would.
func failRecordWrites(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	name := "fail_calrec_" + strings.ReplaceAll(userID.String(), "-", "")
	if _, err := pool.Exec(calendarCtx(t), fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.user_id = '%[2]s' AND (NEW.broken IS DISTINCT FROM OLD.broken OR NEW.failure_cause IS DISTINCT FROM OLD.failure_cause) THEN
    RAISE EXCEPTION 'injected record failure';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER %[1]s BEFORE UPDATE ON google_calendar_connections
  FOR EACH ROW EXECUTE FUNCTION %[1]s();`, name, userID)); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON google_calendar_connections; DROP FUNCTION IF EXISTS %[1]s();`, name)) //nolint:errcheck
	})
}

// A refusal of a call made with a credential that a reconnect replaced while
// the call was in flight records nothing on the reconnected row: it is no
// error either. The Calendar call is held open (bounded), the reconnect
// completes, then the old call answers.
func TestIntegration_CalendarRefusalOfReplacedCredentialRecordsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"401 would break the connection", 401},
		{"404 would record for the setter", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An expired token: the call's token is fresh, so a 401 is final.
			fx := newRefusalFixture(t, "calrace", false)
			h := fx.household("Race", "cal-a")
			fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = tc.status })
			fx.connect("access", "refresh", true)

			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
			fx.google.set(func(f *refusalGoogle) { f.hold = hold })
			type result struct {
				res app.HouseholdEntries
				err error
			}
			done := make(chan result, 1)
			go func() {
				res, err := fx.listing(h)
				done <- result{res, err}
			}()
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				close(hold.release)
				t.Fatal("the Calendar call never started")
			}
			// The reconnect lands while the old credential's call is open.
			fx.connect("access2", "refresh2", false)
			close(hold.release)
			var r result
			select {
			case r = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the listing never returned")
			}
			if r.err != nil {
				t.Fatalf("listing returned %v, want a refusal answered as before", r.err)
			}
			if r.res.Status != app.FamilyCalendarBroken {
				t.Errorf("listing status %q, want broken (what the old call saw)", r.res.Status)
			}
			fx.requireClean("after the old credential's refusal")
			want, _ := fx.cipher.Decrypt(fx.row().RefreshTokenEnc)
			if want != "refresh2" {
				t.Errorf("stored refresh token %q, want the reconnect's", want)
			}
		})
	}
}

// A record about one household's calendar is not erased by a success on
// another calendar, whether a listing or a Set; a success on the same
// calendar clears it.
func TestIntegration_CalendarRefusalClearedOnlyBySameCalendar(t *testing.T) {
	fx := newRefusalFixture(t, "calmulti", false)
	a := fx.household("A", "cal-a")
	b := fx.household("B", "cal-b")
	ctx := calendarCtx(t)

	fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
	if res, err := fx.listing(a); err != nil || res.Status != app.FamilyCalendarBroken {
		t.Fatalf("A listing = %+v, %v, want broken", res, err)
	}
	fx.requireRecord("after A's 404", "calendar_not_found", "cal-a")

	if res, err := fx.listing(b); err != nil || res.Status != app.FamilyCalendarOK {
		t.Fatalf("B listing = %+v, %v, want ok", res, err)
	}
	fx.requireRecord("after B's successful listing", "calendar_not_found", "cal-a")
	if _, err := fx.fam.Set(ctx, fx.user.ID, b, "cal-b"); err != nil {
		t.Fatalf("B set: %v", err)
	}
	fx.requireRecord("after B's Set", "calendar_not_found", "cal-a")

	fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 0 })
	if res, err := fx.listing(a); err != nil || res.Status != app.FamilyCalendarOK {
		t.Fatalf("A listing again = %+v, %v, want ok", res, err)
	}
	fx.requireClean("after A's own success")
}

// Set saves the selection and clears the record about it in one transaction:
// when the clear fails the error surfaces and the previous selection and the
// previous record are both still there.
func TestIntegration_FamilyCalendarSetIsAtomicWithClear(t *testing.T) {
	fx := newRefusalFixture(t, "calsetatomic", false)
	h := fx.household("Atomic", "cal-a")
	ctx := calendarCtx(t)
	if _, err := fx.pool.Exec(ctx, `UPDATE google_calendar_connections
		SET failure_cause = 'calendar_not_found', failure_actor = 'family_calendar_setter', failure_calendar_id = 'cal-b' WHERE user_id = $1`, fx.user.ID); err != nil {
		t.Fatalf("seed record: %v", err)
	}
	failRecordWrites(t, fx.pool, fx.user.ID)

	if _, err := fx.fam.Set(ctx, fx.user.ID, h, "cal-b"); err == nil {
		t.Fatal("Set with a failing clear returned no error")
	}
	var sel string
	if err := fx.pool.QueryRow(ctx, `SELECT calendar_id FROM household_calendars WHERE household_id = $1`, h).Scan(&sel); err != nil || sel != "cal-a" {
		t.Errorf("selection after a failed Set = %q, %v, want the previous cal-a", sel, err)
	}
	fx.requireRecord("after a failed Set", "calendar_not_found", "cal-b")
}

// A failing record write reaches the caller of the real entrypoint, and
// leaves the row as it was: a refresh Google rejects, a listing refused with
// 404 (the calendar's record), a listing's own clear, and a calendar-list 401.
func TestIntegration_CalendarRecordWriteFailureReachesCallers(t *testing.T) {
	t.Run("refresh rejected (invalid_grant)", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailrefresh", false)
		h := fx.household("R", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.refreshDenied = true })
		failRecordWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		fx.requireClean("after a failed mark of a rejected refresh")
		if _, err := fx.gc.Status(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("Status with a failing mark returned no error")
		}
	})
	t.Run("listing 404", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist404", false)
		h := fx.household("L", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing record write, want an error", res)
		}
		fx.requireClean("after a failed record of a 404")
	})
	t.Run("listing 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist401", true)
		h := fx.household("L", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		fx.requireClean("after a failed mark of a 401")
	})
	t.Run("listing clear", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailclear", false)
		h := fx.household("C", "cal-a")
		if _, err := fx.pool.Exec(calendarCtx(t), `UPDATE google_calendar_connections
			SET failure_cause = 'calendar_forbidden', failure_actor = 'family_calendar_setter', failure_calendar_id = 'cal-a' WHERE user_id = $1`, fx.user.ID); err != nil {
			t.Fatalf("seed record: %v", err)
		}
		failRecordWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing clear, want an error", res)
		}
		fx.requireRecord("after a failed clear", "calendar_forbidden", "cal-a")
	})
	t.Run("calendar list 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist", false)
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.calListStatus = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		_, err := fx.fam.ListMyCalendars(calendarCtx(t), fx.user.ID)
		if err == nil || errors.Is(err, app.ErrGoogleUnavailable) {
			t.Fatalf("ListMyCalendars error = %v, want the write failure", err)
		}
		fx.requireClean("after a failed mark of a calendar-list 401")
	})
}
