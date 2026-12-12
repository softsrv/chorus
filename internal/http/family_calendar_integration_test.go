//go:build integration

package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
	internalhttp "github.com/softsrv/chorus/internal/http"
	"github.com/softsrv/chorus/internal/testnet"
)

// googleRequest is one request the family-calendar stand-in received.
type googleRequest struct {
	Method string
	Path   string // escaped path, e.g. /calendars/Y%40group/events
	Query  url.Values
	Auth   string // the bearer token, without "Bearer "
	Body   string // the raw request body
}

type fakeGoogleCal struct {
	ID, Summary string
	Primary     bool
}

// fakeFamilyGoogle stands in for Google's token endpoint and the Calendar
// API: calendarList per access token, events per calendar id, single-event
// GET, and PATCH (merging the body into the stored entry, like Google) or
// PUT (replacing it). It records every request it receives.
type fakeFamilyGoogle struct {
	srv *httptest.Server

	mu           sync.Mutex
	requests     []googleRequest
	calendars    map[string][]fakeGoogleCal // access token → calendar list
	events       map[string][]map[string]any
	roles        map[string]string // calendar id → accessRole; default owner
	refreshError string            // "" = refresh succeeds
	patchStatus  int               // non-zero: PATCH answers this status
	patchBody    string            // ... with this body
	listStatus   int               // non-zero: events.list answers this status
	listBody     string            // ... with this body
	// Status knobs for the member's calendar list (/users/me/calendarList),
	// one calendar on it (calendarList/{id}, the access-role lookup) and a
	// single event's GET. Non-zero: that call answers the status and body.
	calListStatus, calGetStatus, eventGetStatus int
	calListBody, calGetBody, eventGetBody       string

	// staleTokens are access tokens every Calendar endpoint answers 401 on.
	staleTokens map[string]bool
	// refreshOwner maps a refresh token to the access token of the member it
	// belongs to: a token issued for it owns that member's calendars.
	refreshOwner   map[string]string
	staleRefreshed bool // tokens issued by /token are themselves stale
	refreshStatus  int  // non-zero: /token answers this status (no error code)
	// refreshHold, when set, parks every /token call (signalling
	// refreshEntered first) until it is closed; see parkRefresh.
	refreshHold    chan struct{}
	refreshEntered chan struct{}
	// calListHold, when set, parks every answer of the member's calendar list
	// (/users/me/calendarList) the same way, signalling calListEntered first.
	calListHold    chan struct{}
	calListEntered chan struct{}
	// holdExpired counts held requests that ended without a release.
	holdExpired int
}

// refreshHoldDeadline caps how long the fake parks a held request. It is
// shorter than the service's 10 s Google HTTP timeout, so the fake gives up
// before the client does and a held call that was never released is told
// apart from one the client abandoned: neither is mistaken for the refusal
// the test configured (see parkRefresh).
const refreshHoldDeadline = 8 * time.Second

// parkRefresh signals entered (never blocking) and then waits for hold to be
// closed. The wait is bounded: it also ends when the request is cancelled or
// after refreshHoldDeadline, so a test that failed before it closed hold
// never leaves server cleanup waiting forever. It reports false when the
// wait ended any way but the release: the caller must then answer 504
// instead of the configured response and count the expiry
// (fakeFamilyGoogle.holdExpired, failed by requireNoHoldExpired), so a held
// call that timed out cannot pass for one whose refusal was processed.
// Callers must not hold a lock the test needs while it waits.
func parkRefresh(r *http.Request, hold <-chan struct{}, entered chan<- struct{}) bool {
	select {
	case entered <- struct{}{}:
	default:
	}
	select {
	case <-hold:
		return true
	case <-r.Context().Done():
	case <-time.After(refreshHoldDeadline):
	}
	return false
}

// requireNoHoldExpired fails the test when a held request ended without the
// test releasing it.
func (f *fakeFamilyGoogle) requireNoHoldExpired(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	n := f.holdExpired
	f.mu.Unlock()
	if n != 0 {
		t.Errorf("%d held request(s) expired or were cancelled before the test released them: the held call's outcome proves nothing", n)
	}
}

func newFakeFamilyGoogle(t *testing.T) *fakeFamilyGoogle {
	t.Helper()
	f := &fakeFamilyGoogle{calendars: map[string][]fakeGoogleCal{}, events: map[string][]map[string]any{}, roles: map[string]string{},
		staleTokens: map[string]bool{}, refreshOwner: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { f.requireNoHoldExpired(t) })
	return f
}

func (f *fakeFamilyGoogle) serve(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Method == http.MethodPatch || r.Method == http.MethodPut {
		body, _ = io.ReadAll(r.Body)
	} else {
		_ = r.ParseForm()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.requests = append(f.requests, googleRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.Query(), Auth: auth, Body: string(body)})
	w.Header().Set("Content-Type", "application/json")
	const eventsPrefix = "/calendar/v3/calendars/"

	if strings.HasPrefix(r.URL.Path, "/calendar/v3/") && f.staleTokens[auth] {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/calendar/v3/users/me/calendarList/"):
		calID := strings.TrimPrefix(r.URL.Path, "/calendar/v3/users/me/calendarList/")
		if f.calGetStatus != 0 {
			w.WriteHeader(f.calGetStatus)
			_, _ = io.WriteString(w, f.calGetBody)
			return
		}
		if !f.owns(auth, calID) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": calID, "accessRole": f.role(calID)})
	case strings.HasPrefix(r.URL.Path, eventsPrefix) && strings.Contains(r.URL.Path, "/events/"):
		calID, eventID, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, eventsPrefix), "/events/")
		item := f.item(calID, eventID)
		if !f.owns(auth, calID) || item == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if f.eventGetStatus != 0 {
				w.WriteHeader(f.eventGetStatus)
				_, _ = io.WriteString(w, f.eventGetBody)
				return
			}
		case http.MethodPatch:
			if f.patchStatus != 0 {
				w.WriteHeader(f.patchStatus)
				_, _ = io.WriteString(w, f.patchBody)
				return
			}
			var patch map[string]any
			if err := json.Unmarshal(body, &patch); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			maps.Copy(item, patch)
		case http.MethodPut:
			var full map[string]any
			if err := json.Unmarshal(body, &full); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			clear(item)
			maps.Copy(item, full)
			item["id"] = eventID
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode(item)
	case r.Method == http.MethodPost && r.URL.Path == "/token":
		if hold, entered := f.refreshHold, f.refreshEntered; hold != nil {
			f.mu.Unlock()
			released := parkRefresh(r, hold, entered)
			f.mu.Lock()
			if !released {
				f.holdExpired++
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
		}
		if f.refreshStatus != 0 {
			w.WriteHeader(f.refreshStatus)
			return
		}
		if f.refreshError != "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":%q}`, f.refreshError)
			return
		}
		access := "refreshed-" + uuid.NewString()
		// A refreshed token owns what its member's stored token did.
		if owner, ok := f.refreshOwner[r.PostForm.Get("refresh_token")]; ok {
			f.calendars[access] = f.calendars[owner]
		}
		if f.staleRefreshed {
			f.staleTokens[access] = true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600})
	case r.Method == http.MethodPost && r.URL.Path == "/revoke":
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && r.URL.Path == "/calendar/v3/users/me/calendarList":
		if hold, entered := f.calListHold, f.calListEntered; hold != nil {
			f.mu.Unlock()
			released := parkRefresh(r, hold, entered)
			f.mu.Lock()
			if !released {
				f.holdExpired++
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
		}
		if f.calListStatus != 0 {
			w.WriteHeader(f.calListStatus)
			_, _ = io.WriteString(w, f.calListBody)
			return
		}
		cals, ok := f.calendars[auth]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		items := []map[string]any{}
		for _, c := range cals {
			items = append(items, map[string]any{"id": c.ID, "summary": c.Summary, "primary": c.Primary})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/calendar/v3/calendars/") && strings.HasSuffix(r.URL.Path, "/events"):
		calID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/calendar/v3/calendars/"), "/events")
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			_, _ = io.WriteString(w, f.listBody)
			return
		}
		owned := false
		for _, c := range f.calendars[auth] {
			owned = owned || c.ID == calID
		}
		if !owned {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		items := f.events[calID]
		if items == nil {
			items = []map[string]any{}
		}
		// Page in twos so the client must follow nextPageToken.
		start := 0
		if pt := r.URL.Query().Get("pageToken"); pt != "" {
			fmt.Sscanf(pt, "p%d", &start)
		}
		end := min(start+2, len(items))
		resp := map[string]any{"items": items[start:end], "accessRole": f.role(calID)}
		if end < len(items) {
			resp["nextPageToken"] = fmt.Sprintf("p%d", end)
		}
		_ = json.NewEncoder(w).Encode(resp)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeFamilyGoogle) owns(auth, calID string) bool {
	for _, c := range f.calendars[auth] {
		if c.ID == calID {
			return true
		}
	}
	return false
}

func (f *fakeFamilyGoogle) role(calID string) string {
	if r, ok := f.roles[calID]; ok {
		return r
	}
	return "owner"
}

// item returns the stored entry (callers hold mu).
func (f *fakeFamilyGoogle) item(calID, eventID string) map[string]any {
	for _, it := range f.events[calID] {
		if it["id"] == eventID {
			return it
		}
	}
	return nil
}

// entry returns a deep copy of a stored entry.
func (f *fakeFamilyGoogle) entry(calID, eventID string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out map[string]any
	b, _ := json.Marshal(f.item(calID, eventID))
	_ = json.Unmarshal(b, &out)
	return out
}

func (f *fakeFamilyGoogle) set(fn func(f *fakeFamilyGoogle)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// recorded returns the requests received so far.
func (f *fakeFamilyGoogle) recorded() []googleRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]googleRequest(nil), f.requests...)
}

// since returns the requests received after the first n.
func (f *fakeFamilyGoogle) since(n int) []googleRequest { return f.recorded()[n:] }

func eventRequests(reqs []googleRequest) []googleRequest {
	var out []googleRequest
	for _, r := range reqs {
		if strings.HasSuffix(r.Path, "/events") {
			out = append(out, r)
		}
	}
	return out
}

// newFamilyTestServer is the full router with Google Calendar (token, revoke
// and API endpoints) pointed at fake. Each configure adjusts the router
// config (for example RouteHook) before the router is built.
func newFamilyTestServer(t *testing.T, fake *fakeFamilyGoogle, configure ...func(*internalhttp.RouterConfig)) *calendarServer {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	pool, err := testnet.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	q := db.New(pool)
	mail := &mailbox{text: map[string]string{}}
	authSvc := app.NewAuthService(q, pool, mail, app.AuthServiceConfig{
		JWTSecret: secret, AccessExpiry: 15 * time.Minute, RefreshExpiry: 24 * time.Hour,
		BCryptCost: 4, PasswordMinLen: 8, AppBaseURL: "http://chorus.test", AppName: "QuestParty",
	})
	cleanupAuthEmail(t, authSvc)
	cipher, err := app.NewTokenCipher(calendarKey)
	if err != nil {
		t.Fatalf("NewTokenCipher: %v", err)
	}
	gc := app.NewGoogleCalendar(q, cipher, app.GoogleCalendarConfig{
		ClientID: "client-id", ClientSecret: "client-secret",
		TokenURL:   fake.srv.URL + "/token",
		RevokeURL:  fake.srv.URL + "/revoke",
		APIBaseURL: fake.srv.URL + "/calendar/v3",
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := internalhttp.RouterConfig{
		Queries: q, Pool: pool, AuthSvc: authSvc,
		UserSvc:        app.NewUserService(q),
		HouseholdSvc:   app.NewHouseholdService(q, pool),
		GoogleCalendar: gc,
		FamilyCalendar: app.NewFamilyCalendar(q, gc),
		JWTSecret:      secret,
	}
	for _, c := range configure {
		c(&cfg)
	}
	handler := internalhttp.NewRouter(ctx, cfg)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &calendarServer{testServer: &testServer{t: t, srv: srv, mail: mail, pool: pool}, cipher: cipher}
}

// familyMember is a signed-up user with an optional Google connection whose
// access token the stand-in knows.
type familyMember struct {
	tokens
	googleAccess string
}

// member signs up a user; with cals it also stores a Google connection whose
// access token lists exactly cals.
func (s *calendarServer) member(fake *fakeFamilyGoogle, name string, cals ...fakeGoogleCal) familyMember {
	s.t.Helper()
	m := familyMember{tokens: s.signUp(name)}
	if len(cals) > 0 {
		m.googleAccess = "access-" + name + "-" + uuid.NewString()
		s.seedConnection(m.User.ID, m.googleAccess, "refresh-"+name, "read_write", time.Now().Add(time.Hour), false)
		fake.set(func(f *fakeFamilyGoogle) {
			f.calendars[m.googleAccess] = cals
			f.refreshOwner["refresh-"+name] = m.googleAccess
		})
	}
	return m
}

// household creates a household whose one login is admin, and returns its
// API path. A household has exactly one login: any other user is an outsider
// to it.
func (s *calendarServer) household(admin familyMember) string {
	s.t.Helper()
	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", admin.AccessToken,
		map[string]string{"name": "Family", "timezone": "UTC"}, &h)
	return "/api/v1/households/" + h.ID.String()
}

// expectOutsider asserts that token, a login outside the household at hp,
// gets 404 not_found for method path.
func (s *calendarServer) expectOutsider(method, path, token string, body any) {
	s.t.Helper()
	var e apiError
	if code := s.do(method, path, token, body, &e); code != http.StatusNotFound || e.Error.Code != "not_found" {
		s.t.Errorf("outsider %s %s: %d %q, want 404 not_found", method, path, code, e.Error.Code)
	}
}

type familyStatus struct {
	Status       string `json:"status"`
	CalendarID   string `json:"calendar_id"`
	CalendarName string `json:"calendar_name"`
	SetBy        *struct {
		ID          uuid.UUID `json:"id"`
		DisplayName string    `json:"display_name"`
	} `json:"set_by"`
}

type familyEntry struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Start    string `json:"start"`
	End      string `json:"end"`
	AllDay   bool   `json:"all_day"`
	Location string `json:"location"`
}

// taggedEntry is a listed entry with its tag fields.
type taggedEntry struct {
	familyEntry
	Tags   []uuid.UUID `json:"tags"`
	CanTag bool        `json:"can_tag"`
}

type familyEntries struct {
	Status string        `json:"status"`
	Items  []familyEntry `json:"items"`
}

func (s *calendarServer) familyStatus(hp, token string) familyStatus {
	s.t.Helper()
	var st familyStatus
	s.expect(http.StatusOK, "GET", hp+"/calendar", token, nil, &st)
	return st
}

func (s *calendarServer) setFamily(hp, token, calendarID string) (int, familyStatus) {
	s.t.Helper()
	var st familyStatus
	code := s.do("PUT", hp+"/calendar", token, map[string]string{"calendar_id": calendarID}, &st)
	return code, st
}

var (
	novFrom = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	novTo   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func rangeQuery(from, to time.Time) string {
	return url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}.Encode()
}

func (s *calendarServer) entries(hp, token string, from, to time.Time) familyEntries {
	s.t.Helper()
	var out familyEntries
	s.expect(http.StatusOK, "GET", hp+"/events?"+rangeQuery(from, to), token, nil, &out)
	return out
}

func (s *calendarServer) familyRows(hp string) int {
	s.t.Helper()
	var n int
	id := strings.TrimPrefix(hp, "/api/v1/households/")
	if err := s.pool.QueryRow(context.Background(), "SELECT COUNT(*) FROM household_calendars WHERE household_id = $1", id).Scan(&n); err != nil {
		s.t.Fatalf("count household_calendars: %v", err)
	}
	return n
}

var (
	calX = fakeGoogleCal{ID: "x-primary@example.com", Summary: "Alice", Primary: true}
	calY = fakeGoogleCal{ID: "family-y@group.calendar.google.com", Summary: "Family"}
)

// CLM-1: a connected member lists their calendars and sets one as the family
// calendar; an id not on their list is refused and nothing changes; a
// primary-only list can be listed and set.
func TestFamilyCalendar_ListAndSet(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famlista", calX, calY)
	hp := s.household(a)

	var mine struct {
		Status string `json:"status"`
		Items  []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Primary bool   `json:"primary"`
		} `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar/calendars", a.AccessToken, nil, &mine)
	if mine.Status != "connected" || len(mine.Items) != 2 ||
		mine.Items[0].ID != calX.ID || !mine.Items[0].Primary || mine.Items[0].Name != "Alice" ||
		mine.Items[1].ID != calY.ID || mine.Items[1].Primary || mine.Items[1].Name != "Family" {
		t.Fatalf("my calendars = %+v, want X (primary) and Y", mine)
	}

	if st := s.familyStatus(hp, a.AccessToken); st.Status != "not_configured" || st.CalendarID != "" {
		t.Fatalf("initial status = %+v, want not_configured", st)
	}
	code, st := s.setFamily(hp, a.AccessToken, calY.ID)
	if code != http.StatusOK || st.CalendarID != calY.ID {
		t.Fatalf("set Y: %d %+v", code, st)
	}
	st = s.familyStatus(hp, a.AccessToken)
	if st.Status != "ok" || st.CalendarID != calY.ID || st.CalendarName != "Family" || st.SetBy == nil ||
		st.SetBy.ID != a.User.ID || st.SetBy.DisplayName != "famlista" {
		t.Fatalf("status after set = %+v, want ok, Y, set by A", st)
	}

	var e apiError
	if code := s.do("PUT", hp+"/calendar", a.AccessToken, map[string]string{"calendar_id": "z-not-mine@example.com"}, &e); code != http.StatusUnprocessableEntity || e.Error.Fields["calendar_id"] == "" {
		t.Errorf("set Z: %d %+v, want 422 with a calendar_id error", code, e)
	}
	if st := s.familyStatus(hp, a.AccessToken); st.CalendarID != calY.ID || st.SetBy == nil || st.SetBy.ID != a.User.ID {
		t.Errorf("status after refused Z = %+v, want still Y by A", st)
	}

	// A connection with only the primary calendar.
	p := s.member(fake, "famprimary", fakeGoogleCal{ID: "solo@example.com", Summary: "Solo", Primary: true})
	php := s.household(p)
	s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar/calendars", p.AccessToken, nil, &mine)
	if len(mine.Items) != 1 || mine.Items[0].ID != "solo@example.com" || !mine.Items[0].Primary {
		t.Fatalf("primary-only list = %+v", mine)
	}
	if code, st := s.setFamily(php, p.AccessToken, "solo@example.com"); code != http.StatusOK || st.Status != "ok" || st.CalendarID != "solo@example.com" {
		t.Errorf("set primary-only: %d %+v", code, st)
	}

	// The routes sit behind the verified-email wrapper.
	if _, err := s.pool.Exec(context.Background(), "UPDATE users SET email_verified = false WHERE id = $1", p.User.ID); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/v1/me/google-calendar/calendars"}, {"GET", php + "/calendar"},
		{"PUT", php + "/calendar"}, {"DELETE", php + "/calendar"}, {"GET", php + "/events?" + rangeQuery(novFrom, novTo)},
	} {
		e = apiError{}
		if code := s.do(rt.method, rt.path, p.AccessToken, map[string]string{"calendar_id": "solo@example.com"}, &e); code != http.StatusForbidden || e.Error.Code != "email_not_verified" {
			t.Errorf("unverified %s %s: %d %q, want 403 email_not_verified", rt.method, rt.path, code, e.Error.Code)
		}
	}
}

// CLM-2: the events route returns the chosen calendar's entries for the
// range (timed with location, all-day, recurring occurrences), requesting
// timeMin/timeMax = from/to with singleEvents=true; a 101-day range is 422
// with no Google request.
func TestFamilyCalendar_Entries(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famentries", calX, calY)
	hp := s.household(a)
	fake.set(func(f *fakeFamilyGoogle) {
		f.events[calY.ID] = []map[string]any{
			{"id": "timed1", "summary": "Soccer", "location": "Park",
				"start": map[string]any{"dateTime": "2026-11-05T18:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-05T19:30:00Z"}},
			{"id": "allday1", "summary": "Thanksgiving",
				"start": map[string]any{"date": "2026-11-26"}, "end": map[string]any{"date": "2026-11-27"}},
			{"id": "piano_20261110", "summary": "Piano", "recurringEventId": "piano",
				"start": map[string]any{"dateTime": "2026-11-10T16:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-10T17:00:00Z"}},
			{"id": "piano_20261117", "summary": "Piano", "recurringEventId": "piano",
				"start": map[string]any{"dateTime": "2026-11-17T16:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-17T17:00:00Z"}},
			{"id": "gone", "status": "cancelled", "start": map[string]any{"dateTime": "2026-11-20T16:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-20T17:00:00Z"}},
		}
	})
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}

	before := len(fake.recorded())
	got := s.entries(hp, a.AccessToken, novFrom, novTo)
	if got.Status != "ok" || len(got.Items) != 4 {
		t.Fatalf("entries = %+v, want ok with 4 entries", got)
	}
	want := []familyEntry{
		{ID: "timed1", Title: "Soccer", Start: "2026-11-05T18:00:00Z", End: "2026-11-05T19:30:00Z", Location: "Park"},
		{ID: "allday1", Title: "Thanksgiving", Start: "2026-11-26", End: "2026-11-27", AllDay: true},
		{ID: "piano_20261110", Title: "Piano", Start: "2026-11-10T16:00:00Z", End: "2026-11-10T17:00:00Z"},
		{ID: "piano_20261117", Title: "Piano", Start: "2026-11-17T16:00:00Z", End: "2026-11-17T17:00:00Z"},
	}
	for i, w := range want {
		if got.Items[i] != w {
			t.Errorf("entry %d = %+v, want %+v", i, got.Items[i], w)
		}
	}
	evReqs := eventRequests(fake.since(before))
	if len(evReqs) != 3 { // 5 items paged in twos
		t.Fatalf("events requests = %d, want 3 pages", len(evReqs))
	}
	for _, r := range evReqs {
		q := r.Query
		if r.Method != "GET" || q.Get("timeMin") != "2026-11-01T00:00:00Z" || q.Get("timeMax") != "2026-12-01T00:00:00Z" || q.Get("singleEvents") != "true" {
			t.Errorf("events request %s %s?%s: want GET with timeMin/timeMax = from/to and singleEvents=true", r.Method, r.Path, q.Encode())
		}
	}

	before = len(fake.recorded())
	var e apiError
	s.expect(http.StatusUnprocessableEntity, "GET", hp+"/events?"+rangeQuery(novFrom, novFrom.Add(101*24*time.Hour)), a.AccessToken, nil, &e)
	if e.Error.Fields["to"] == "" {
		t.Errorf("101-day range: %+v, want a to field error", e)
	}
	s.expect(http.StatusUnprocessableEntity, "GET", hp+"/events?"+rangeQuery(novTo, novFrom), a.AccessToken, nil, nil)
	if reqs := fake.since(before); len(reqs) != 0 {
		t.Errorf("invalid ranges reached Google: %+v", reqs)
	}
	s.expect(http.StatusOK, "GET", hp+"/events?"+rangeQuery(novFrom, novFrom.Add(100*24*time.Hour)), a.AccessToken, nil, nil)
}

// CLM-3: every entries request addresses only the stored calendar, never the
// connector's other or primary calendar; switching the family calendar to X
// makes the next fetch address X (positive control).
func TestFamilyCalendar_OnlyChosenCalendar(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famonlya", calX, calY)
	outsider := s.member(fake, "famonlyb")
	hp := s.household(a)
	fake.set(func(f *fakeFamilyGoogle) {
		f.events[calX.ID] = []map[string]any{{"id": "x-private", "summary": "X only",
			"start": map[string]any{"dateTime": "2026-11-03T10:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-03T11:00:00Z"}}}
		f.events[calY.ID] = []map[string]any{{"id": "y-family", "summary": "Y family",
			"start": map[string]any{"dateTime": "2026-11-04T10:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-04T11:00:00Z"}}}
	})
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}

	before := len(fake.recorded())
	for range 2 {
		got := s.entries(hp, a.AccessToken, novFrom, novTo)
		if got.Status != "ok" || len(got.Items) != 1 || got.Items[0].ID != "y-family" {
			t.Errorf("entries = %+v, want only y-family", got)
		}
	}
	// A login outside the household sees nothing and reaches no Google call.
	s.expectOutsider("GET", hp+"/events?"+rangeQuery(novFrom, novTo), outsider.AccessToken, nil)
	wantPath := "/calendar/v3/calendars/" + url.PathEscape(calY.ID) + "/events"
	evReqs := eventRequests(fake.since(before))
	if len(evReqs) != 2 {
		t.Fatalf("events requests = %d, want 2", len(evReqs))
	}
	for _, r := range evReqs {
		if r.Path != wantPath || strings.Contains(r.Path, "primary") || strings.Contains(r.Path, url.PathEscape(calX.ID)) {
			t.Errorf("events request path %q, want only %q", r.Path, wantPath)
		}
	}

	// Positive control: the setter switches to X.
	if code, _ := s.setFamily(hp, a.AccessToken, calX.ID); code != http.StatusOK {
		t.Fatalf("set X: %d", code)
	}
	before = len(fake.recorded())
	got := s.entries(hp, a.AccessToken, novFrom, novTo)
	if len(got.Items) != 1 || got.Items[0].ID != "x-private" {
		t.Errorf("entries after switching to X = %+v, want x-private", got)
	}
	evReqs = eventRequests(fake.since(before))
	if len(evReqs) != 1 || evReqs[0].Path != "/calendar/v3/calendars/"+url.PathEscape(calX.ID)+"/events" {
		t.Errorf("events requests after switch = %+v, want one to X", evReqs)
	}
}

// CLM-4: QuestParty has no route to create, change or delete an entry, and the
// stand-in sees only GET requests on events across list, status and set.
func TestFamilyCalendar_NoWriteRoutes(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famnowrite", calX, calY)
	hp := s.household(a)
	fake.set(func(f *fakeFamilyGoogle) {
		f.events[calY.ID] = []map[string]any{{"id": "e1", "summary": "Soccer",
			"start": map[string]any{"dateTime": "2026-11-05T18:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-05T19:00:00Z"}}}
	})
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}
	s.familyStatus(hp, a.AccessToken)
	s.entries(hp, a.AccessToken, novFrom, novTo)

	body := map[string]any{"title": "New", "starts_at": "2026-11-05T18:00:00Z", "ends_at": "2026-11-05T19:00:00Z"}
	for _, rt := range []struct{ method, path string }{
		{"POST", hp + "/events"},
		{"GET", hp + "/events/e1"},
		{"PUT", hp + "/events/e1"},
		{"PATCH", hp + "/events/e1"},
		{"DELETE", hp + "/events/e1"},
		{"DELETE", hp + "/events"},
	} {
		code := s.do(rt.method, rt.path, a.AccessToken, body, nil)
		if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status %d, want 404 or 405", rt.method, rt.path, code)
		}
	}
	reqs := fake.recorded()
	if len(eventRequests(reqs)) == 0 {
		t.Fatal("no events request was made; the GET-only assertion would be vacuous")
	}
	for _, r := range reqs {
		if strings.Contains(r.Path, "/calendar/v3/") && r.Method != http.MethodGet {
			t.Errorf("Calendar API request %s %s, want only GET", r.Method, r.Path)
		}
	}
}

// CLM-5: with no family calendar, status and events report not_configured
// with no entries and the stand-in records no request.
func TestFamilyCalendar_NotConfigured(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	connected := s.member(fake, "famnotcfga", calX)
	outsider := s.member(fake, "famnotcfgb")
	hp := s.household(connected)

	before := len(fake.recorded())
	if st := s.familyStatus(hp, connected.AccessToken); st.Status != "not_configured" || st.CalendarID != "" || st.SetBy != nil {
		t.Errorf("status = %+v, want bare not_configured", st)
	}
	got := s.entries(hp, connected.AccessToken, novFrom, novTo)
	if got.Status != "not_configured" || got.Items == nil || len(got.Items) != 0 {
		t.Errorf("entries = %+v, want not_configured with []", got)
	}
	s.expectOutsider("GET", hp+"/calendar", outsider.AccessToken, nil)
	s.expectOutsider("GET", hp+"/events?"+rangeQuery(novFrom, novTo), outsider.AccessToken, nil)
	if reqs := fake.since(before); len(reqs) != 0 {
		t.Errorf("stand-in recorded %d requests, want 0: %+v", len(reqs), reqs)
	}
}

// CLM-6: an empty month is ok with [] (not not_configured), and the next
// month's range shifts timeMin/timeMax.
func TestFamilyCalendar_EmptyMonth(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famempty", calY)
	hp := s.household(a)
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}

	before := len(fake.recorded())
	status, raw := s.doRaw("GET", hp+"/events?"+rangeQuery(novFrom, novTo), a.AccessToken, nil)
	if status != http.StatusOK || !strings.Contains(raw, `"items":[]`) || !strings.Contains(raw, `"status":"ok"`) {
		t.Fatalf("empty month: %d %s, want ok with items []", status, raw)
	}
	decFrom, decTo := novTo, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := s.entries(hp, a.AccessToken, decFrom, decTo); got.Status != "ok" || len(got.Items) != 0 {
		t.Errorf("next month = %+v, want ok []", got)
	}
	evReqs := eventRequests(fake.since(before))
	if len(evReqs) != 2 {
		t.Fatalf("events requests = %d, want 2", len(evReqs))
	}
	if evReqs[0].Query.Get("timeMin") != "2026-11-01T00:00:00Z" || evReqs[1].Query.Get("timeMin") != "2026-12-01T00:00:00Z" ||
		evReqs[1].Query.Get("timeMax") != "2027-01-01T00:00:00Z" {
		t.Errorf("timeMin/timeMax = %v / %v, want November then December", evReqs[0].Query, evReqs[1].Query)
	}
}

// CLM-8: only the household's login, who set the family calendar, can change
// or clear it. With one login per household, the only other login is an
// outsider: it gets 404 and the stored value stays.
func TestFamilyCalendar_OnlySetterChanges(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "famsettera", calX, calY)
	calW := fakeGoogleCal{ID: "w-bob@example.com", Summary: "Bob", Primary: true}
	b := s.member(fake, "famsetterb", calW)
	hp := s.household(a)
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}
	stillAY := func(when string) {
		t.Helper()
		st := s.familyStatus(hp, a.AccessToken)
		if st.CalendarID != calY.ID || st.SetBy == nil || st.SetBy.ID != a.User.ID {
			t.Errorf("%s: status = %+v, want (A, Y)", when, st)
		}
	}

	s.expectOutsider("PUT", hp+"/calendar", b.AccessToken, map[string]string{"calendar_id": calW.ID})
	stillAY("after B's set")
	s.expectOutsider("DELETE", hp+"/calendar", b.AccessToken, nil)
	stillAY("after B's clear")

	if code, st := s.setFamily(hp, a.AccessToken, calX.ID); code != http.StatusOK || st.CalendarID != calX.ID {
		t.Fatalf("A changes to X: %d %+v", code, st)
	}
	if st := s.familyStatus(hp, a.AccessToken); st.CalendarID != calX.ID || st.SetBy.ID != a.User.ID {
		t.Errorf("after A's change: %+v, want (A, X)", st)
	}
	s.expect(http.StatusNoContent, "DELETE", hp+"/calendar", a.AccessToken, nil, nil)
	if st := s.familyStatus(hp, a.AccessToken); st.Status != "not_configured" {
		t.Errorf("after A's clear: %+v, want not_configured", st)
	}
	if n := s.familyRows(hp); n != 0 {
		t.Errorf("rows after clear = %d", n)
	}
	// Once cleared, an outsider still cannot set it; the login can.
	s.expectOutsider("PUT", hp+"/calendar", b.AccessToken, map[string]string{"calendar_id": calW.ID})
	if n := s.familyRows(hp); n != 0 {
		t.Errorf("rows after outsider set = %d", n)
	}
	if code, st := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK || st.SetBy.ID != a.User.ID {
		t.Errorf("A sets after clear: %d %+v", code, st)
	}
}

// CLM-9: the family calendar is cleared, by the database alone, when its
// setter disconnects Google or deletes their account.
func TestFamilyCalendar_ClearedWithSetter(t *testing.T) {
	// Each case gets its own server: sign-up is rate limited per instance.
	cases := []struct {
		name     string
		calendar bool // whether Google is contacted by the action itself
		deleted  bool // whether the household goes with the account
		act      func(s *calendarServer, a familyMember)
	}{
		{"disconnect", true, false, func(s *calendarServer, a familyMember) {
			s.expect(http.StatusOK, "DELETE", "/api/v1/me/google-calendar", a.AccessToken, nil, nil)
		}},
		{"account deleted", false, true, func(s *calendarServer, a familyMember) {
			s.expect(http.StatusNoContent, "DELETE", "/api/v1/me", a.AccessToken, map[string]string{"password": "correct-password-123"}, nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeFamilyGoogle(t)
			s := newFamilyTestServer(t, fake)
			a := s.member(fake, "famcleara", calY)
			hp := s.household(a)
			if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
				t.Fatalf("set Y: %d", code)
			}
			if n := s.familyRows(hp); n != 1 {
				t.Fatalf("rows before = %d", n)
			}

			before := len(fake.recorded())
			tc.act(s, a)
			reqs := fake.since(before)
			for _, r := range reqs {
				// Disconnect itself revokes at Google; nothing else may call it.
				if !(tc.calendar && r.Path == "/revoke") {
					t.Errorf("%s made Google request %s %s", tc.name, r.Method, r.Path)
				}
			}
			if n := s.familyRows(hp); n != 0 {
				t.Errorf("rows after %s = %d, want 0", tc.name, n)
			}
			if tc.deleted {
				var n int
				id := strings.TrimPrefix(hp, "/api/v1/households/")
				if err := s.pool.QueryRow(context.Background(), "SELECT COUNT(*) FROM households WHERE id = $1", id).Scan(&n); err != nil || n != 0 {
					t.Errorf("household after account deletion: count %d err %v, want deleted", n, err)
				}
				return
			}
			before = len(fake.recorded())
			if st := s.familyStatus(hp, a.AccessToken); st.Status != "not_configured" {
				t.Errorf("status after %s = %+v, want not_configured", tc.name, st)
			}
			if got := s.entries(hp, a.AccessToken, novFrom, novTo); got.Status != "not_configured" {
				t.Errorf("entries after %s = %+v, want not_configured", tc.name, got)
			}
			if reqs := fake.since(before); len(reqs) != 0 {
				t.Errorf("not_configured reads made %d Google requests", len(reqs))
			}
		})
	}
}

// Google error bodies shared by the refusal tables. INTERNAL-SENTINEL is the
// text that must never reach a client.
const (
	rateLimit403    = `{"error":{"code":403,"message":"INTERNAL-SENTINEL","errors":[{"domain":"usageLimits","reason":"rateLimitExceeded"}]}}`
	userRateLimit   = `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"userRateLimitExceeded"}]}}`
	dailyLimit403   = `{"error":{"code":403,"message":"INTERNAL-SENTINEL","errors":[{"domain":"usageLimits","reason":"dailyLimitExceeded"}]}}`
	quotaExceeded   = `{"error":{"code":403,"errors":[{"domain":"usageLimits","reason":"quotaExceeded"}]}}`
	forbiddenReason = `{"error":{"code":403,"message":"INTERNAL-SENTINEL","errors":[{"domain":"global","reason":"forbidden"}]}}`
	insufficient403 = `{"error":{"code":403,"message":"INTERNAL-SENTINEL","errors":[{"domain":"global","reason":"insufficientPermissions"}]}}`
)

// failureCodes are every cause and owner code the connection can store. None
// may appear in a response: they are stored, not shown.
var failureCodes = []string{
	"legacy_unknown", "refresh_token_unreadable", "refresh_grant_rejected", "token_unauthorized",
	"calendar_list_refused", "connection_owner", "broken_cause", "broken_owner",
	"calendar_forbidden", "calendar_not_found", "family_calendar_setter",
	"refusal_cause", "refusal_owner", "refusal_credential",
	"INTERNAL-SENTINEL", "google calendar api",
}
