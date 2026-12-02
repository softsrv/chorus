//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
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
	calGetStatus  int            // /users/me/calendarList/{id} (the access-role lookup), 0 = 200
	eventsStatus  map[string]int // calendar id -> events status, 0 = 200
	cals          map[string]string
	hold          *refusalHold // the next events request waits on it, once
	getHold       *refusalHold // the next access-role lookup waits on it, once
	listHold      *refusalHold // the next calendar-list call waits on it, once
	noRefresh     bool         // the code exchange sends no refresh token (a repeat consent)
	holdExpired   int          // held requests that ended without a release (see park)
}

// refusalHoldDeadline caps how long the fake parks a held request. It is
// shorter than the service's 10 s Google HTTP timeout (googleHTTPTimeout), so
// the fake gives up before the client does: a held call that outlived its
// release can then only have ended by this watchdog, never by the client's own
// timeout, and either one is reported by requireNoHoldExpired.
const refusalHoldDeadline = 8 * time.Second

// park signals that the held request arrived, then waits for its release. It
// reports false when the request was cancelled or the watchdog fired instead:
// the caller then answers 504 (never the configured refusal), so an expired
// hold cannot pass for a refusal the service processed, and the expiry is
// counted for requireNoHoldExpired. It is called with f.mu not held.
func (f *refusalGoogle) park(ctx context.Context, h *refusalHold) bool {
	close(h.entered)
	select {
	case <-h.release:
		return true
	case <-ctx.Done():
	case <-time.After(refusalHoldDeadline):
	}
	f.mu.Lock()
	f.holdExpired++
	f.mu.Unlock()
	return false
}

// requireNoHoldExpired fails the test when any held request expired or was
// cancelled before the test released it: the call it held was then never
// answered with the configured refusal, so nothing was proven about it.
func (f *refusalGoogle) requireNoHoldExpired(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	n := f.holdExpired
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("%d held request(s) expired or were cancelled before the test released them: the held call's refusal was never processed", n)
	}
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
		denied, listStatus, getStatus, hold, noRefresh := f.refreshDenied, f.calListStatus, f.calGetStatus, f.hold, f.noRefresh
		var getHold, listHold *refusalHold
		if r.Method == http.MethodGet && r.URL.Path == "/users/me/calendarList" {
			listHold = f.listHold
			f.listHold = nil
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/calendarList/") {
			getHold = f.getHold
			f.getHold = nil
		}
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
		case r.URL.Path == "/token" && r.Method == http.MethodPost && r.FormValue("grant_type") == "authorization_code":
			// Connect's code exchange: a new access and refresh token.
			resp := map[string]any{
				"access_token": "connected-access", "token_type": "Bearer", "expires_in": 3600,
				"scope": "https://www.googleapis.com/auth/calendar.calendarlist.readonly https://www.googleapis.com/auth/calendar.events",
			}
			if !noRefresh {
				resp["refresh_token"] = "connected-refresh"
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.URL.Path == "/tokeninfo":
			// Every token belongs to the one account: the same-account check passes.
			_ = json.NewEncoder(w).Encode(map[string]string{"sub": "account-a"})
		case r.URL.Path == "/token":
			if denied {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "minted", "token_type": "Bearer", "expires_in": 3600})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/calendarList/"):
			if getHold != nil {
				if !f.park(r.Context(), getHold) {
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
			}
			if getStatus != 0 {
				w.WriteHeader(getStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/users/me/calendarList/"), "accessRole": "owner"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/calendarList":
			if listHold != nil {
				if !f.park(r.Context(), listHold) {
					w.WriteHeader(http.StatusGatewayTimeout)
					return
				}
			}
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
				if !f.park(r.Context(), hold) {
					w.WriteHeader(http.StatusGatewayTimeout)
					return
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
	t.Cleanup(func() { f.requireNoHoldExpired(t) })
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
		ClientID: "id", ClientSecret: "secret", TokenURL: f.srv.URL + "/token", RevokeURL: f.srv.URL + "/revoke", TokenInfoURL: f.srv.URL + "/tokeninfo", APIBaseURL: f.srv.URL,
	})
	fx := &refusalFixture{t: t, pool: pool, google: f, gc: gc, fam: app.NewFamilyCalendar(q, gc), user: createPasswordlessUser(t, pool, prefix), cipher: cipher}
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
	if c := fx.row(); c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid {
		fx.t.Errorf("%s: row broken=%v %+v/%+v, want usable with nothing recorded", what, c.Broken, c.BrokenCause, c.BrokenOwner)
	}
}

// failRecordWrites makes every update of this user's row that changes broken
// or the broken cause fail, as a database error would.
func failRecordWrites(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	name := "fail_calrec_" + strings.ReplaceAll(userID.String(), "-", "")
	if _, err := pool.Exec(calendarCtx(t), fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.user_id = '%[2]s' AND (NEW.broken IS DISTINCT FROM OLD.broken OR NEW.broken_cause IS DISTINCT FROM OLD.broken_cause) THEN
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

// A 401 on a call made with a credential that a reconnect replaced while the
// call was in flight records nothing on the reconnected row: it is no error
// either. The Calendar call is held open (bounded), the reconnect
// completes, then the old call answers.
func TestIntegration_CalendarRefusalOfReplacedCredentialRecordsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"401 would break the connection", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An expired token: the call's token is fresh, so a 401 is final.
			fx := newRefusalFixture(t, "calrace", false)
			h := fx.household("Race", "cal-a")
			fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = tc.status })
			fx.connect("access", "refresh", true)
			selBefore := fx.selectionRow(h)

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
			if got := fx.selectionRow(h); got != selBefore {
				t.Errorf("the old credential's refusal changed the selection row:\n before %s\n after  %s", selBefore, got)
			}
			want, _ := fx.cipher.Decrypt(fx.row().RefreshTokenEnc)
			if want != "refresh2" {
				t.Errorf("stored refresh token %q, want the reconnect's", want)
			}
		})
	}
}

// A reconnect that sends no refresh token keeps the stored refresh token (the
// normal case after the first consent). The reconnected row must still be a
// different credential to a call that began before it: that call's refusal
// (a 401 on a fresh token, a refusal of the calendar list, a 404 of the
// family calendar) records nothing on the reconnected row and does not
// latch the member out of reconnecting. Each case holds the call open at
// Google (bounded), runs the real Connect with the refresh token omitted,
// then releases the refusal.
func TestIntegration_RefusalAfterReconnectWithoutRefreshTokenRecordsNothing(t *testing.T) {
	// call runs the refused call: it parks at Google on hold, which is
	// installed by arm, and answers once released.
	for _, tc := range []struct {
		name string
		arm  func(f *refusalGoogle, hold *refusalHold)
		call func(fx *refusalFixture, h uuid.UUID) (string, error)
	}{
		{"events listing 401", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 401; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"events listing 404", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 404; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"events listing 403", func(f *refusalGoogle, hold *refusalHold) { f.eventsStatus["cal-a"] = 403; f.hold = hold },
			func(fx *refusalFixture, h uuid.UUID) (string, error) {
				res, err := fx.listing(h)
				return res.Status, err
			}},
		{"calendar list 401", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 401; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
		{"calendar list 403", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 403; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
		{"calendar list 404", func(f *refusalGoogle, hold *refusalHold) { f.calListStatus = 404; f.listHold = hold },
			func(fx *refusalFixture, _ uuid.UUID) (string, error) {
				res, err := fx.fam.ListMyCalendars(calendarCtx(fx.t), fx.user.ID)
				return res.Status, err
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newRefusalFixture(t, "recnorefresh", false)
			h := fx.household("Reconnect", "cal-a")
			// Expired, so the call's token is fresh and a 401 is final.
			fx.connect("access", "refresh", true)
			before := fx.row()
			selBefore := fx.selectionRow(h)

			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
			var once sync.Once
			release := func() { once.Do(func() { close(hold.release) }) }
			t.Cleanup(release)
			fx.google.set(func(f *refusalGoogle) { tc.arm(f, hold) })
			type answer struct {
				status string
				err    error
			}
			done := make(chan answer, 1)
			go func() {
				status, err := tc.call(fx, h)
				done <- answer{status, err}
			}()
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the Calendar call never started")
			}

			// The real reconnect: the code exchange sends no refresh token, so
			// Connect keeps the stored one.
			fx.google.set(func(f *refusalGoogle) { f.noRefresh = true })
			if st, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil || st.Status != app.CalendarConnected {
				t.Fatalf("Connect without a refresh token = %+v, %v, want connected", st, err)
			}
			replacement := fx.row()
			if got, _ := fx.cipher.Decrypt(replacement.RefreshTokenEnc); got != "refresh" {
				t.Fatalf("reconnected refresh token = %q, want the kept one", got)
			}
			if string(replacement.RefreshTokenEnc) == string(before.RefreshTokenEnc) {
				t.Fatal("a reconnect that kept the refresh token left its ciphertext unchanged, so a call on the old credential cannot be told from the new one")
			}
			selReconnected := fx.selectionRow(h)

			release()
			// The held call must have been answered with its refusal, after
			// the reconnect committed: it saw the refusal (status broken, as
			// before recording existed), and no error. A call that timed out
			// or was cut off answers with an error (the fake answers 504 when
			// its hold expires, and requireNoHoldExpired fails on it), so it
			// cannot pass for a refusal the stale-credential guard rejected.
			select {
			case got := <-done:
				if got.err != nil || got.status != app.CalendarBroken {
					t.Fatalf("held call answered %q, %v, want %q and no error: its refusal was not processed against the replaced credential", got.status, got.err, app.CalendarBroken)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the held call never returned")
			}
			fx.google.requireNoHoldExpired(t)
			if after := fx.row(); !reflect.DeepEqual(after, replacement) {
				t.Errorf("the old credential's refusal changed the reconnected row:\n before %+v\n after  %+v", replacement, after)
			}
			fx.requireClean("after the old credential's refusal")
			if got := fx.selectionRow(h); got != selReconnected || got != selBefore {
				t.Errorf("the old credential's refusal changed the selection row:\n before %s\n after  %s", selBefore, got)
			}
			// Not latched: another reconnect without a refresh token still works.
			if st, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil || st.Status != app.CalendarConnected {
				t.Errorf("second Connect without a refresh token = %+v, %v, want connected", st, err)
			}
		})
	}
}

// A failing record write reaches the caller of the real entrypoint, and
// leaves the row as it was: a refresh Google rejects, a listing refused with
// 401 and a calendar-list 401.
func TestIntegration_CalendarRecordWriteFailureReachesCallers(t *testing.T) {
	t.Run("refresh rejected (invalid_grant)", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailrefresh", false)
		h := fx.household("R", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.refreshDenied = true })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed mark of a rejected refresh", h, before, selBefore)
		if _, err := fx.gc.Status(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("Status with a failing mark returned no error")
		}
	})
	t.Run("listing 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist401", true)
		h := fx.household("L", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing mark, want an error", res)
		}
		// The token the refresh minted was refused and not recorded: it must
		// not have been stored either (access ciphertext and expiry included).
		fx.requireRowsUnchanged("after a failed mark of a 401", h, before, selBefore)
	})
	t.Run("calendar list 401", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfaillist", false)
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.calListStatus = 401 })
		failRecordWrites(t, fx.pool, fx.user.ID)
		before := fx.row()
		_, err := fx.fam.ListMyCalendars(calendarCtx(t), fx.user.ID)
		if err == nil || errors.Is(err, app.ErrGoogleUnavailable) {
			t.Fatalf("ListMyCalendars error = %v, want the write failure", err)
		}
		fx.requireRowsUnchanged("after a failed mark of a calendar-list 401", uuid.Nil, before, "none")
	})
	t.Run("selection record after a refresh", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailselrefresh", false)
		h := fx.household("S", "cal-a")
		fx.connect("access", "refresh", true)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing selection write, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed selection record on a refreshed token", h, before, selBefore)
	})
	t.Run("selection clear after a refresh", func(t *testing.T) {
		fx := newRefusalFixture(t, "calfailclrrefresh", false)
		h := fx.household("C", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		fx.connect("access", "refresh", true)
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		failSelectionWrites(t, fx.pool, fx.user.ID)
		before, selBefore := fx.row(), fx.selectionRow(h)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing clear, want an error", res)
		}
		fx.requireRowsUnchanged("after a failed clear on a refreshed token", h, before, selBefore)
	})
	t.Run("a good call stores the refreshed token", func(t *testing.T) {
		fx := newRefusalFixture(t, "calgoodstores", false)
		h := fx.household("G", "cal-a")
		fx.connect("access", "refresh", true)
		before := fx.row()
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("listing = %+v, %v, want ok", res, err)
		}
		after := fx.row()
		if string(after.AccessTokenEnc) == string(before.AccessTokenEnc) || !after.TokenExpiry.Time.After(time.Now()) {
			t.Errorf("a successful call did not store the refreshed token: expiry %v", after.TokenExpiry.Time)
		}
		if got, _ := fx.cipher.Decrypt(after.AccessTokenEnc); got != "minted" {
			t.Errorf("stored access token = %q, want the refreshed one", got)
		}
	})
}

// selection reads what the household's calendar selection stores.
func (fx *refusalFixture) selection(h uuid.UUID) (cause, owner *string, cred []byte, rows int) {
	fx.t.Helper()
	err := fx.pool.QueryRow(calendarCtx(fx.t), `SELECT
		(SELECT count(*) FROM household_calendars WHERE household_id = $1),
		(SELECT refusal_cause FROM household_calendars WHERE household_id = $1),
		(SELECT refusal_owner FROM household_calendars WHERE household_id = $1),
		(SELECT refusal_credential FROM household_calendars WHERE household_id = $1)`, h).Scan(&rows, &cause, &owner, &cred)
	if err != nil {
		fx.t.Fatalf("read selection: %v", err)
	}
	return cause, owner, cred, rows
}

// requireSelection asserts the household's selection stores cause (with the
// setter owner and the fingerprint of the setter's current credential), or,
// for "", no refusal. A household with no selection row at all is "none".
func (fx *refusalFixture) requireSelection(what string, h uuid.UUID, cause string) {
	fx.t.Helper()
	gotCause, gotOwner, gotCred, rows := fx.selection(h)
	switch cause {
	case "":
		if gotCause != nil || gotOwner != nil || gotCred != nil {
			fx.t.Errorf("%s: selection = %v/%v/%x, want no refusal", what, gotCause, gotOwner, gotCred)
		}
	case "none":
		if rows != 0 {
			fx.t.Errorf("%s: household has %d selection rows, want none", what, rows)
		}
	default:
		fp := app.CredentialFingerprint(fx.row().RefreshTokenEnc)
		if gotCause == nil || *gotCause != cause || gotOwner == nil || *gotOwner != app.OwnerFamilyCalendarSetter || string(gotCred) != string(fp) {
			fx.t.Errorf("%s: selection = %v/%v/%x, want %s/family_calendar_setter/%x", what, gotCause, gotOwner, gotCred, cause, fp)
		}
	}
}

// seedRefusal writes a refusal straight onto the household's selection (the
// way the service would), under the setter's current credential.
func (fx *refusalFixture) seedRefusal(h uuid.UUID, cause string) {
	fx.t.Helper()
	if _, err := fx.pool.Exec(calendarCtx(fx.t), `UPDATE household_calendars
		SET refusal_cause = $2, refusal_owner = 'family_calendar_setter', refusal_credential = $3 WHERE household_id = $1`,
		h, cause, app.CredentialFingerprint(fx.row().RefreshTokenEnc)); err != nil {
		fx.t.Fatalf("seed refusal: %v", err)
	}
}

func (fx *refusalFixture) calendarOf(h uuid.UUID) string {
	fx.t.Helper()
	var id string
	if err := fx.pool.QueryRow(calendarCtx(fx.t), `SELECT calendar_id FROM household_calendars WHERE household_id = $1`, h).Scan(&id); err != nil {
		fx.t.Fatalf("read selected calendar: %v", err)
	}
	return id
}

// selectionID is the identity of the household's current selection.
func (fx *refusalFixture) selectionID(h uuid.UUID) uuid.UUID {
	fx.t.Helper()
	var id uuid.UUID
	if err := fx.pool.QueryRow(calendarCtx(fx.t), `SELECT id FROM household_calendars WHERE household_id = $1`, h).Scan(&id); err != nil {
		fx.t.Fatalf("read selection id: %v", err)
	}
	return id
}

// selectionRow is the household's whole selection row as JSON, to prove it
// stayed exactly as it was.
func (fx *refusalFixture) selectionRow(h uuid.UUID) string {
	fx.t.Helper()
	var out string
	if err := fx.pool.QueryRow(calendarCtx(fx.t), `SELECT coalesce((SELECT to_jsonb(c)::text FROM household_calendars c WHERE household_id = $1), 'none')`, h).Scan(&out); err != nil {
		fx.t.Fatalf("read selection row: %v", err)
	}
	return out
}

// requireRowsUnchanged asserts the whole connection row (tokens, expiry,
// flags, timestamps) and the household's whole selection row are exactly what
// they were: a failed write must not leave a half-applied change.
func (fx *refusalFixture) requireRowsUnchanged(what string, h uuid.UUID, connBefore db.GoogleCalendarConnection, selBefore string) {
	fx.t.Helper()
	if after := fx.row(); !reflect.DeepEqual(after, connBefore) {
		fx.t.Errorf("%s: the connection row changed:\n before %+v\n after  %+v", what, connBefore, after)
	}
	if after := fx.selectionRow(h); after != selBefore {
		fx.t.Errorf("%s: the selection row changed:\n before %s\n after  %s", what, selBefore, after)
	}
}

// markBroken breaks the user's connection with a cause, as a failed refresh does.
func (fx *refusalFixture) markBroken() {
	fx.t.Helper()
	if _, err := fx.gc.MarkBroken(calendarCtx(fx.t), fx.row(), app.CauseRefreshGrantRejected); err != nil {
		fx.t.Fatalf("mark broken: %v", err)
	}
}

// failSelectionWrites makes every update of this user's selections that
// changes a refusal column fail, as a database error would.
func failSelectionWrites(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) {
	t.Helper()
	name := "fail_selrec_" + strings.ReplaceAll(userID.String(), "-", "")
	if _, err := pool.Exec(calendarCtx(t), fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.set_by = '%[2]s' AND (NEW.refusal_cause IS DISTINCT FROM OLD.refusal_cause
      OR NEW.refusal_credential IS DISTINCT FROM OLD.refusal_credential) THEN
    RAISE EXCEPTION 'injected selection write failure';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER %[1]s BEFORE UPDATE ON household_calendars
  FOR EACH ROW EXECUTE FUNCTION %[1]s();`, name, userID)); err != nil {
		t.Fatalf("install failing selection trigger: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON household_calendars; DROP FUNCTION IF EXISTS %[1]s();`, name)) //nolint:errcheck
	})
}

// failSelectionWriteOf makes every update of the one selection id that changes
// a refusal column fail, as a database error would, while other selections
// update normally.
func failSelectionWriteOf(t *testing.T, pool *pgxpool.Pool, selection uuid.UUID) {
	t.Helper()
	name := "fail_selone_" + strings.ReplaceAll(selection.String(), "-", "")
	if _, err := pool.Exec(calendarCtx(t), fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.id = '%[2]s' AND NEW.refusal_cause IS DISTINCT FROM OLD.refusal_cause THEN
    RAISE EXCEPTION 'injected selection write failure';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER %[1]s BEFORE UPDATE ON household_calendars
  FOR EACH ROW EXECUTE FUNCTION %[1]s();`, name, selection)); err != nil {
		t.Fatalf("install failing selection trigger: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON household_calendars; DROP FUNCTION IF EXISTS %[1]s();`, name)) //nolint:errcheck
	})
}

// A refusal of the household's calendar is stored on the selection under the
// setter's current credential: the first cause stays for that credential, a
// later refusal under a replaced credential replaces it, a refusal about a
// calendar that is not the selection is dropped, and a broken connection
// keeps its own cause and gets no selection refusal.
func TestIntegration_SelectionRefusalFirstCauseAndReplacedCredential(t *testing.T) {
	t.Run("first cause wins, then a newer credential replaces it", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfirst", false)
		h := fx.household("First", "cal-a")
		sel := fx.selectionID(h)
		ctx := calendarCtx(t)
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("first 404", h, app.CauseCalendarNotFound)
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a 403 after the 404 under one credential", h, app.CauseCalendarNotFound)
		fx.requireClean("a selection refusal never marks the connection")

		old := fx.row().RefreshTokenEnc
		fx.connect("access2", "refresh2", false)
		// A late answer for the replaced credential is dropped, not recorded.
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, old, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		cause, _, cred, _ := fx.selection(h)
		if cause == nil || *cause != app.CauseCalendarNotFound || string(cred) != string(app.CredentialFingerprint(old)) {
			t.Errorf("a late refusal of the replaced credential changed the selection to %v/%x", cause, cred)
		}
		// The current credential's refusal replaces the one held under the old.
		if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 403); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal of the current credential over a replaced one", h, app.CauseCalendarForbidden)
		// A good call with the replaced credential clears nothing.
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, old); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a good call of the replaced credential", h, app.CauseCalendarForbidden)
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, fx.row().RefreshTokenEnc); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a good call of the current credential", h, "")
	})
	t.Run("a refusal about a replaced selection is dropped", func(t *testing.T) {
		fx := newRefusalFixture(t, "selother", false)
		h := fx.household("Other", "cal-a")
		old := fx.selectionID(h)
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatal(err)
		}
		if err := fx.gc.RecordSelectionRefusal(calendarCtx(t), old, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal about the cal-a selection after Set to cal-b", h, "")
		if err := fx.gc.RecordSelectionRefusal(calendarCtx(t), uuid.New(), fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", 404); err != nil {
			t.Fatal(err)
		}
		fx.requireSelection("a refusal about a selection that never existed", h, "")
	})
	t.Run("a broken connection keeps its cause and gets no selection refusal", func(t *testing.T) {
		fx := newRefusalFixture(t, "selbroken", false)
		h := fx.household("Broken", "cal-a")
		sel := fx.selectionID(h)
		fx.markBroken()
		ctx := calendarCtx(t)
		for _, status := range []int{403, 404} {
			if err := fx.gc.RecordSelectionRefusal(ctx, sel, fx.user.ID, fx.row().RefreshTokenEnc, "family_calendar", status); err != nil {
				t.Fatal(err)
			}
		}
		fx.requireSelection("refusals while the connection is broken", h, "")
		if c := fx.row(); !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected || c.BrokenOwner.String != "connection_owner" {
			t.Errorf("connection = broken %v %+v/%+v, want it kept as refresh_grant_rejected / connection_owner", c.Broken, c.BrokenCause, c.BrokenOwner)
		}
		// A good call that clears a selection refusal never touches the cause.
		if err := fx.gc.ClearSelectionRefusal(ctx, sel, fx.row().RefreshTokenEnc); err != nil {
			t.Fatal(err)
		}
		if c := fx.row(); !c.Broken || c.BrokenCause.String != app.CauseRefreshGrantRejected {
			t.Errorf("a selection clear changed the connection: broken %v %+v", c.Broken, c.BrokenCause)
		}
	})
}

// heldListing starts a listing of h whose Calendar call Google holds open
// (bounded), runs during while it is open, then releases it and returns the
// listing's answer.
func (fx *refusalFixture) heldListing(h uuid.UUID, during func()) (app.HouseholdEntries, error) {
	fx.t.Helper()
	hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
	released := false
	release := func() {
		if !released {
			released = true
			close(hold.release)
		}
	}
	fx.t.Cleanup(release)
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
		release()
		fx.t.Fatal("the Calendar call never started")
	}
	during()
	release()
	select {
	case r := <-done:
		return r.res, r.err
	case <-time.After(10 * time.Second):
		fx.t.Fatal("the listing never returned")
		return app.HouseholdEntries{}, nil
	}
}

// A refusal about a calendar that stopped being the household's selection
// while the listing was in flight records nothing; the household's next
// refusal is recorded and its next good listing clears it. A re-pick of the
// same calendar keeps the selection, so a late refusal about it lands on it.
func TestIntegration_CalendarRefusalAfterSelectionChangedRecordsNothing(t *testing.T) {
	// After a change of selection to cal-b: B's 403 is recorded, then cleared
	// by B's next good listing.
	nextRefusalCycle := func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
		t.Helper()
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-b"] = 403 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarBroken {
			t.Fatalf("listing of B = %+v, %v, want broken", res, err)
		}
		fx.requireSelection("B's 403", h, app.CauseCalendarForbidden)
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-b"] = 0 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("good listing of B = %+v, %v, want ok", res, err)
		}
		fx.requireSelection("B's good listing", h, "")
	}
	setup := func(t *testing.T, prefix string) (*refusalFixture, uuid.UUID) {
		fx := newRefusalFixture(t, prefix, false)
		h := fx.household("Race", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		return fx, h
	}
	expectBroken := func(t *testing.T, res app.HouseholdEntries, err error) {
		t.Helper()
		if err != nil || res.Status != app.FamilyCalendarBroken {
			t.Errorf("held listing answered %+v, %v, want what it saw: broken", res, err)
		}
	}

	t.Run("Set to another calendar", func(t *testing.T) {
		fx, h := setup(t, "selraceset")
		res, err := fx.heldListing(h, func() {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
				t.Errorf("Set cal-b: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about A after Set to B", h, "")
		if got := fx.calendarOf(h); got != "cal-b" {
			t.Errorf("selected calendar = %s, want cal-b", got)
		}
		nextRefusalCycle(t, fx, h)
	})
	t.Run("Clear", func(t *testing.T) {
		fx, h := setup(t, "selraceclear")
		res, err := fx.heldListing(h, func() {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about A after Clear", h, "none")
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatalf("Set cal-b: %v", err)
		}
		fx.requireSelection("new selection after a Clear", h, "")
		nextRefusalCycle(t, fx, h)
	})
	t.Run("household delete", func(t *testing.T) {
		fx, h := setup(t, "selracedelete")
		other := fx.household("Other", "cal-b")
		res, err := fx.heldListing(h, func() {
			if err := app.NewHouseholdService(db.New(fx.pool), fx.pool).Delete(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Delete household: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 after the household was deleted", h, "none")
		var anyRefusal int
		if err := fx.pool.QueryRow(calendarCtx(t), `SELECT count(*) FROM household_calendars WHERE set_by = $1 AND refusal_cause IS NOT NULL`, fx.user.ID).Scan(&anyRefusal); err != nil || anyRefusal != 0 {
			t.Errorf("selections of the setter with a refusal = %d (%v), want none", anyRefusal, err)
		}
		fx.requireSelection("the setter's other household", other, "")
	})
	t.Run("same-calendar re-pick", func(t *testing.T) {
		fx, h := setup(t, "selracerepick")
		res, err := fx.heldListing(h, func() {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		})
		expectBroken(t, res, err)
		// The re-pick kept the selection row, so a late refusal about the
		// same calendar lands on the fresh selection: expected.
		fx.requireSelection("late 404 about A after a re-pick of A", h, app.CauseCalendarNotFound)
		// A good listing of the same calendar then clears it.
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 0 })
		if res, err := fx.listing(h); err != nil || res.Status != app.FamilyCalendarOK {
			t.Fatalf("good listing = %+v, %v", res, err)
		}
		fx.requireSelection("good listing after the re-pick", h, "")
	})
	// A -> B -> A through the upsert, and Clear then re-select A, are both a
	// new selection to a call about the first A.
	t.Run("A to B to A", func(t *testing.T) {
		fx, h := setup(t, "selraceaba")
		res, err := fx.heldListing(h, func() {
			for _, cal := range []string{"cal-b", "cal-a"} {
				if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, cal); err != nil {
					t.Errorf("Set %s: %v", cal, err)
				}
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about the first A after A to B to A", h, "")
		if got := fx.calendarOf(h); got != "cal-a" {
			t.Errorf("selected calendar = %s, want cal-a again", got)
		}
	})
	t.Run("Clear then re-select A", func(t *testing.T) {
		fx, h := setup(t, "selraceclearreselect")
		res, err := fx.heldListing(h, func() {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		})
		expectBroken(t, res, err)
		fx.requireSelection("late 404 about the first A after Clear and re-select", h, "")
	})
	// The access-role lookup of a tag change, held at Google while the
	// selection changes underneath it.
	for _, tc := range []struct {
		name   string
		during func(t *testing.T, fx *refusalFixture, h uuid.UUID)
		want   string
	}{
		{"Set to another calendar", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
				t.Errorf("Set cal-b: %v", err)
			}
		}, ""},
		{"Clear then re-select A", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if err := fx.fam.Clear(calendarCtx(t), fx.user.ID, h); err != nil {
				t.Errorf("Clear: %v", err)
			}
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		}, ""},
		{"A to B to A", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			for _, cal := range []string{"cal-b", "cal-a"} {
				if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, cal); err != nil {
					t.Errorf("Set %s: %v", cal, err)
				}
			}
		}, ""},
		{"same-calendar re-pick", func(t *testing.T, fx *refusalFixture, h uuid.UUID) {
			if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-a"); err != nil {
				t.Errorf("Set cal-a again: %v", err)
			}
		}, app.CauseCalendarNotFound},
	} {
		t.Run("access-role lookup "+tc.name, func(t *testing.T) {
			fx, h := setup(t, "selraceaccess"+strings.ToLower(strings.ReplaceAll(tc.name, " ", "")))
			fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 404 })
			hold := &refusalHold{entered: make(chan struct{}), release: make(chan struct{})}
			fx.google.set(func(f *refusalGoogle) { f.getHold = hold })
			var once sync.Once
			release := func() { once.Do(func() { close(hold.release) }) }
			t.Cleanup(release)
			// The tag request starts first and is parked at the lookup; its
			// own deadline bounds it.
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := fx.fam.SetEntryTags(ctx, fx.user.ID, h, "e1", nil)
				done <- err
			}()
			select {
			case <-hold.entered:
			case <-time.After(10 * time.Second):
				release()
				t.Fatal("the access-role lookup never started")
			}
			tc.during(t, fx, h)
			release()
			select {
			case err := <-done:
				if !errors.Is(err, app.ErrEntryGone) {
					t.Errorf("tag = %v, want entry gone as before", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the tag request never returned")
			}
			fx.requireSelection("lookup 404 held across: "+tc.name, h, tc.want)
			fx.requireClean("a selection refusal never marks the connection")
		})
	}
	t.Run("access-role lookup on the current selection", func(t *testing.T) {
		fx, h := setup(t, "selraceaccesscur")
		fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 404; f.eventsStatus["cal-a"] = 0 })
		if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h, "cal-b"); err != nil {
			t.Fatal(err)
		}
		_, err := fx.fam.SetEntryTags(calendarCtx(t), fx.user.ID, h, "e1", nil)
		if !errors.Is(err, app.ErrEntryGone) {
			t.Fatalf("tag = %v, want entry gone as before", err)
		}
		fx.requireSelection("lookup 404 on the current selection", h, app.CauseCalendarNotFound)
	})
}

// A reconnect clears the member's broken flag, cause and owner and the
// refusals on all of their selections, and no one else's.
func TestIntegration_ReconnectClearsSelectionRefusals(t *testing.T) {
	fx := newRefusalFixture(t, "selreconnect", false)
	h1 := fx.household("One", "cal-a")
	h2 := fx.household("Two", "cal-b")
	bystander := newRefusalFixture(t, "selbystander", false)
	hb := bystander.household("Bystander", "cal-a")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarForbidden)
	bystander.seedRefusal(hb, app.CauseCalendarNotFound)
	fx.markBroken()

	if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	fx.requireClean("after the reconnect")
	fx.requireSelection("household one after a reconnect", h1, "")
	fx.requireSelection("household two after a reconnect", h2, "")
	bystander.requireSelection("another member's selection", hb, app.CauseCalendarNotFound)
}

// When the database write that records or clears a selection refusal fails,
// the caller gets an error on every path and the rows stay as they were; on
// Connect the connection write has already committed, the selection rows stay
// as they were, and a second Connect clears them.
func TestIntegration_SelectionRefusalWriteFailureReachesCallers(t *testing.T) {
	t.Run("listing 404 record", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfaillist", false)
		h := fx.household("L", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.eventsStatus["cal-a"] = 404 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("listing = %+v with a failing write, want an error", res)
		}
		fx.requireSelection("after a failed record", h, "")
		fx.requireClean("after a failed record")
	})
	t.Run("access-role lookup 403 record", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailtag", false)
		h := fx.household("T", "cal-a")
		fx.google.set(func(f *refusalGoogle) { f.calGetStatus = 403 })
		failSelectionWrites(t, fx.pool, fx.user.ID)
		_, err := fx.fam.SetEntryTags(calendarCtx(t), fx.user.ID, h, "e1", nil)
		if err == nil || errors.Is(err, app.ErrForbidden) {
			t.Fatalf("tag = %v, want the write failure, not the answer a Google 403 gets", err)
		}
		fx.requireSelection("after a failed record", h, "")
	})
	t.Run("clear after a good listing", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailclear", false)
		h := fx.household("C", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		failSelectionWrites(t, fx.pool, fx.user.ID)
		if res, err := fx.listing(h); err == nil {
			t.Fatalf("good listing = %+v with a failing clear, want an error", res)
		}
		fx.requireSelection("after a failed clear", h, app.CauseCalendarNotFound)
	})
	t.Run("token refusals still reach Status and ListMyCalendars and Connect", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconn", false)
		h := fx.household("K", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarForbidden)
		fx.connect("access", "refresh", true)
		fx.seedRefusal(h, app.CauseCalendarForbidden)
		fx.google.set(func(f *refusalGoogle) { f.refreshDenied = true })
		failRecordWrites(t, fx.pool, fx.user.ID)
		if _, err := fx.gc.Status(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("Status with a failing mark returned no error")
		}
		if _, err := fx.fam.ListMyCalendars(calendarCtx(t), fx.user.ID); err == nil {
			t.Error("ListMyCalendars with a failing mark returned no error")
		}
		fx.requireSelection("selection after failed connection writes", h, app.CauseCalendarForbidden)
	})
	t.Run("Connect's selection clear is all or nothing", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconnect", false)
		h1 := fx.household("X", "cal-a")
		h2 := fx.household("Z", "cal-b")
		fx.seedRefusal(h1, app.CauseCalendarNotFound)
		fx.seedRefusal(h2, app.CauseCalendarForbidden)
		fx.markBroken()
		// Only the second selection's clear fails: the first one's would have
		// taken effect by then if the clears were separate statements.
		failSelectionWriteOf(t, fx.pool, fx.selectionID(h2))
		before := fx.row()
		sel1Before, sel2Before := fx.selectionRow(h1), fx.selectionRow(h2)
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err == nil {
			t.Fatal("Connect with a failing selection clear returned no error")
		}
		// The reconnect committed: new tokens, healthy, no cause.
		c := fx.row()
		if c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid || string(c.RefreshTokenEnc) == string(before.RefreshTokenEnc) {
			t.Errorf("connection after Connect = broken %v %+v/%+v, want reconnected and healthy", c.Broken, c.BrokenCause, c.BrokenOwner)
		}
		// Neither selection changed: the failed clear is all or nothing.
		if got := fx.selectionRow(h1); got != sel1Before {
			t.Errorf("first selection changed by a failed clear:\n before %s\n after  %s", sel1Before, got)
		}
		if got := fx.selectionRow(h2); got != sel2Before {
			t.Errorf("second selection changed by a failed clear:\n before %s\n after  %s", sel2Before, got)
		}
		// Once writes work again a second Connect clears both.
		if _, err := fx.pool.Exec(calendarCtx(t), `DROP TRIGGER fail_selone_`+strings.ReplaceAll(fx.selectionID(h2).String(), "-", "")+` ON household_calendars`); err != nil {
			t.Fatalf("drop trigger: %v", err)
		}
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err != nil {
			t.Fatalf("second Connect: %v", err)
		}
		fx.requireSelection("first selection after the second Connect", h1, "")
		fx.requireSelection("second selection after the second Connect", h2, "")
	})
	t.Run("Connect's connection write", func(t *testing.T) {
		fx := newRefusalFixture(t, "selfailconnectconn", false)
		h := fx.household("Y", "cal-a")
		fx.seedRefusal(h, app.CauseCalendarNotFound)
		fx.markBroken()
		failRecordWrites(t, fx.pool, fx.user.ID)
		before := fx.row()
		if _, err := fx.gc.Connect(calendarCtx(t), fx.user.ID, "code", "web"); err == nil {
			t.Fatal("Connect with a failing connection write returned no error")
		}
		if c := fx.row(); !c.Broken || string(c.RefreshTokenEnc) != string(before.RefreshTokenEnc) {
			t.Errorf("a failed reconnect changed the connection: broken %v", c.Broken)
		}
		fx.requireSelection("a failed reconnect", h, app.CauseCalendarNotFound)
	})
}

// Deleting a household removes its selection and with it the refusal, by the
// ON DELETE CASCADE of household_calendars (migration 000007): no statement
// and no lock of its own. The setter's connection and another household's
// selection refusal are untouched.
func TestIntegration_HouseholdDeleteRemovesSelectionRefusal(t *testing.T) {
	fx := newRefusalFixture(t, "seldelete", false)
	h1 := fx.household("Gone", "cal-a")
	h2 := fx.household("Kept", "cal-b")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarForbidden)
	connBefore := fx.row()

	if err := app.NewHouseholdService(db.New(fx.pool), fx.pool).Delete(calendarCtx(t), fx.user.ID, h1); err != nil {
		t.Fatalf("Delete household: %v", err)
	}
	fx.requireSelection("the deleted household", h1, "none")
	var n int
	if err := fx.pool.QueryRow(calendarCtx(t), `SELECT count(*) FROM household_calendars WHERE calendar_id = 'cal-a' AND set_by = $1`, fx.user.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows about the deleted household's calendar = %d (%v), want none", n, err)
	}
	fx.requireSelection("another household's refusal", h2, app.CauseCalendarForbidden)
	if c := fx.row(); c.Broken != connBefore.Broken || string(c.RefreshTokenEnc) != string(connBefore.RefreshTokenEnc) || c.BrokenCause != connBefore.BrokenCause {
		t.Errorf("the setter's connection changed: %+v", c)
	}
}

// A good listing and a Set of one household touch only that household's
// selection, even when another household of the same setter selected the same
// calendar id.
func TestIntegration_SelectionClearTouchesOnlyItsHousehold(t *testing.T) {
	fx := newRefusalFixture(t, "selown", false)
	h1 := fx.household("One", "cal-a")
	h2 := fx.household("Two", "cal-a")
	fx.seedRefusal(h1, app.CauseCalendarNotFound)
	fx.seedRefusal(h2, app.CauseCalendarNotFound)

	if res, err := fx.listing(h1); err != nil || res.Status != app.FamilyCalendarOK {
		t.Fatalf("listing h1 = %+v, %v", res, err)
	}
	fx.requireSelection("h1 after its good listing", h1, "")
	fx.requireSelection("h2 after h1's good listing", h2, app.CauseCalendarNotFound)

	fx.seedRefusal(h1, app.CauseCalendarForbidden)
	if _, err := fx.fam.Set(calendarCtx(t), fx.user.ID, h1, "cal-b"); err != nil {
		t.Fatalf("Set h1: %v", err)
	}
	fx.requireSelection("h1 after Set", h1, "")
	fx.requireSelection("h2 after h1's Set", h2, app.CauseCalendarNotFound)
	fx.requireClean("a selection clear never touches the connection")
}

// Account deletion locks the selections first (the sole-member household
// cascade) and the connection second (the user delete). Set and Clear take
// no lock of their own and no connection-first lock, so with the deleting
// transaction held open between those two statements, a concurrent Set and
// Clear finish within their deadline with no deadlock once it commits, and
// the account's refusal is gone.
func TestIntegration_AccountDeletionVersusSetAndClear(t *testing.T) {
	for _, name := range []string{"Set", "Clear"} {
		t.Run(name, func(t *testing.T) {
			fx := newRefusalFixture(t, "seldeleteacct"+strings.ToLower(name), false)
			h := fx.household("Acct", "cal-a")
			fx.seedRefusal(h, app.CauseCalendarNotFound)

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			tx, err := fx.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck // already committed on the success path
			qtx := db.New(fx.pool).WithTx(tx)
			// The statements AuthService.DeleteAccount runs, in its order.
			if err := qtx.DeleteSoleMemberHouseholds(ctx, fx.user.ID); err != nil {
				t.Fatalf("delete sole-member households: %v", err)
			}

			done := make(chan error, 1)
			go func() {
				if name == "Set" {
					_, err := fx.fam.Set(ctx, fx.user.ID, h, "cal-b")
					done <- err
					return
				}
				done <- fx.fam.Clear(ctx, fx.user.ID, h)
			}()
			// Wait until the call is blocked on the open transaction.
			blocked := false
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
				var n int
				if err := fx.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
					t.Fatalf("read activity: %v", err)
				}
				if n > 0 {
					blocked = true
					break
				}
			}
			if !blocked {
				t.Error("the call never blocked on the deleting transaction, so the interleaving was not exercised")
			}
			if err := qtx.DeleteUserByID(ctx, fx.user.ID); err != nil {
				t.Fatalf("delete user: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			select {
			case err := <-done:
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					t.Errorf("%s deadlocked with account deletion: %v", name, err)
				}
				if errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("%s did not finish within its deadline: %v", name, err)
				}
			case <-ctx.Done():
				t.Fatalf("%s did not return within its deadline", name)
			}
			var n int
			if err := fx.pool.QueryRow(context.Background(), `SELECT count(*) FROM household_calendars WHERE set_by = $1`, fx.user.ID).Scan(&n); err != nil || n != 0 {
				t.Errorf("selection rows of the deleted account = %d (%v), want none", n, err)
			}
		})
	}
}
