//go:build integration

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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
