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
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
	internalhttp "github.com/softsrv/chorus/internal/http"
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
}

func newFakeFamilyGoogle(t *testing.T) *fakeFamilyGoogle {
	t.Helper()
	f := &fakeFamilyGoogle{calendars: map[string][]fakeGoogleCal{}, events: map[string][]map[string]any{}, roles: map[string]string{},
		staleTokens: map[string]bool{}, refreshOwner: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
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
			parkRefresh(r, hold, entered)
			f.mu.Lock()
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
// and API endpoints) pointed at fake.
func newFamilyTestServer(t *testing.T, fake *fakeFamilyGoogle) *calendarServer {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	q := db.New(pool)
	mail := &mailbox{text: map[string]string{}}
	authSvc := app.NewAuthService(q, pool, mail, app.AuthServiceConfig{
		JWTSecret: secret, AccessExpiry: 15 * time.Minute, RefreshExpiry: 24 * time.Hour,
		BCryptCost: 4, PasswordMinLen: 8, AppBaseURL: "http://chorus.test", AppName: "Chorus",
	})
	t.Cleanup(authSvc.Shutdown)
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
	handler := internalhttp.NewRouter(ctx, internalhttp.RouterConfig{
		Queries: q, Pool: pool, AuthSvc: authSvc,
		UserSvc:        app.NewUserService(q),
		HouseholdSvc:   app.NewHouseholdService(q, pool),
		GoogleCalendar: gc,
		FamilyCalendar: app.NewFamilyCalendar(q, pool, gc),
		JWTSecret:      secret,
	})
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

// CLM-4: Chorus has no route to create, change or delete an entry, and the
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

// failureCodes are every cause and actor code the connection can store. None
// may appear in a response: they are stored, not shown.
var failureCodes = []string{
	"invalid_grant", "refresh_token_unreadable", "token_unauthorized", "calendar_list_refused",
	"calendar_forbidden", "calendar_not_found", "connecting_member", "family_calendar_setter",
	"failure_cause", "failure_actor", "INTERNAL-SENTINEL", "google calendar api",
}

// requireNoCodeLeak asserts body carries no stored code and none of Google's text.
func requireNoCodeLeak(t *testing.T, what, body string) {
	t.Helper()
	for _, c := range failureCodes {
		if strings.Contains(body, c) {
			t.Errorf("%s response leaks %q: %s", what, c, body)
		}
	}
}

// requireFailure asserts what the connection stores: cause and actor "" mean
// null. A setter-scoped record is about the family calendar calY and carries
// it; every other record carries no calendar.
func requireFailure(t *testing.T, s *calendarServer, userID uuid.UUID, broken bool, cause, actor string) {
	t.Helper()
	c := s.connection(userID)
	if c.Broken != broken || c.FailureCause.String != cause || c.FailureCause.Valid != (cause != "") ||
		c.FailureActor.String != actor || c.FailureActor.Valid != (actor != "") {
		t.Errorf("connection = broken %v cause %+v actor %+v, want broken %v cause %q actor %q",
			c.Broken, c.FailureCause, c.FailureActor, broken, cause, actor)
	}
	wantCal := ""
	if actor == "family_calendar_setter" {
		wantCal = calY.ID
	}
	if c.FailureCalendarID.String != wantCal || c.FailureCalendarID.Valid != (wantCal != "") {
		t.Errorf("connection failure calendar = %+v, want %q", c.FailureCalendarID, wantCal)
	}
}

// expireToken makes userID's stored access token expired, so the next call
// refreshes first and its token is fresh.
func (s *calendarServer) expireToken(userID uuid.UUID) {
	s.t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), userID); err != nil {
		s.t.Fatal(err)
	}
}

// listingFixture is a fresh server, fake and connection: setter, the
// household's one login (a unique index allows no second), has Y as the
// family calendar with one entry on it. outsider has a connection of their
// own and no part in the household: a refusal of the setter's calendar must
// never be written to their row.
func listingFixture(t *testing.T) (*calendarServer, *fakeFamilyGoogle, familyMember, familyMember, string) {
	t.Helper()
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	setter := s.member(fake, "reclistset", calY)
	outsider := s.member(fake, "reclistout", calX)
	hp := s.household(setter)
	fake.set(func(f *fakeFamilyGoogle) {
		f.events[calY.ID] = []map[string]any{{"id": "e1", "summary": "Soccer",
			"start": map[string]any{"dateTime": "2026-11-05T18:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-05T19:00:00Z"}}}
	})
	if code, _ := s.setFamily(hp, setter.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}
	return s, fake, setter, outsider, hp
}

// A rate-limit 403, a 429, a 5xx or a network error on the events listing is
// temporary: 503 with Retry-After, nothing recorded and the connection not
// broken. A 401 on a token Google just issued (or the retry's) is a refusal
// of the token: broken, token_unauthorized, connecting_member. A 404 or plain
// 403 is about the family calendar: recorded on the setter's connection
// (row.SetBy, never another login's), which stays usable. In every case the
// client sees what it saw before recording existed, and no code or Google
// text. Each case has its own server, member and connection.
func TestFamilyCalendar_ListingRateLimitNotBroken(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		fresh        bool // the setter's token is expired, so the call refreshes first
		network      bool // Google is unreachable
		want         int
		code, family string
		broken       bool
		cause, actor string
		eventCalls   int // events requests the first listing makes (0: not checked)
	}{
		{name: "403 rateLimitExceeded", status: 403, body: rateLimit403, want: 503, code: "google_unavailable"},
		{name: "403 userRateLimitExceeded", status: 403, body: userRateLimit, want: 503, code: "google_unavailable"},
		{name: "403 dailyLimitExceeded", status: 403, body: dailyLimit403, want: 503, code: "google_unavailable"},
		{name: "403 quotaExceeded", status: 403, body: quotaExceeded, want: 503, code: "google_unavailable"},
		{name: "429", status: 429, body: "INTERNAL-SENTINEL", want: 503, code: "google_unavailable"},
		{name: "503", status: 503, body: "INTERNAL-SENTINEL", want: 503, code: "google_unavailable"},
		{name: "network error", network: true, want: 503, code: "google_unavailable"},
		{name: "403 insufficientPermissions", status: 403, body: insufficient403, want: 200, family: "broken", cause: "calendar_forbidden", actor: "family_calendar_setter"},
		{name: "403 forbidden", status: 403, body: forbiddenReason, want: 200, family: "broken", cause: "calendar_forbidden", actor: "family_calendar_setter"},
		{name: "404", status: 404, body: "INTERNAL-SENTINEL", want: 200, family: "broken", cause: "calendar_not_found", actor: "family_calendar_setter"},
		{name: "401 on the retry's token", status: 401, body: "INTERNAL-SENTINEL", want: 200, family: "broken", broken: true, cause: "token_unauthorized", actor: "connecting_member", eventCalls: 2},
		{name: "401 on a fresh token", status: 401, body: "INTERNAL-SENTINEL", fresh: true, want: 200, family: "broken", broken: true, cause: "token_unauthorized", actor: "connecting_member", eventCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake, setter, outsider, hp := listingFixture(t)
			if tc.fresh {
				s.expireToken(setter.User.ID)
				fake.set(func(f *fakeFamilyGoogle) { f.staleRefreshed = true })
			}
			fake.set(func(f *fakeFamilyGoogle) { f.listStatus, f.listBody = tc.status, tc.body })
			if tc.network {
				fake.srv.Close()
			}
			n := len(fake.recorded())
			resp := s.doResp("GET", hp+"/events?"+rangeQuery(novFrom, novTo), setter.AccessToken, nil)
			if resp.status != tc.want {
				t.Fatalf("events: %d %s, want %d", resp.status, resp.body, tc.want)
			}
			requireNoCodeLeak(t, "events", resp.body)
			if tc.code != "" {
				var e apiError
				_ = json.Unmarshal([]byte(resp.body), &e)
				if e.Error.Code != tc.code || resp.retryAfter == "" {
					t.Errorf("events: code %q Retry-After %q, want %q with Retry-After", e.Error.Code, resp.retryAfter, tc.code)
				}
			} else {
				var got familyEntries
				_ = json.Unmarshal([]byte(resp.body), &got)
				if got.Status != tc.family || got.Items == nil || len(got.Items) != 0 {
					t.Errorf("events = %s, want status %q with an empty list", resp.body, tc.family)
				}
			}
			// The setter's row is the one written, never an outsider's.
			requireFailure(t, s, setter.User.ID, tc.broken, tc.cause, tc.actor)
			requireFailure(t, s, outsider.User.ID, false, "", "")
			if tc.network {
				return
			}
			reqs := fake.since(n)
			if tc.eventCalls != 0 {
				if got := len(eventRequests(reqs)); got != tc.eventCalls || tokenRequests(reqs) != 1 {
					t.Errorf("requests = %+v, want %d events calls and one /token", reqs, tc.eventCalls)
				}
			}

			// A broken connection contacts Google not at all; a usable one
			// still does.
			n = len(fake.recorded())
			resp = s.doResp("GET", hp+"/events?"+rangeQuery(novFrom, novTo), setter.AccessToken, nil)
			again := fake.since(n)
			switch {
			case tc.broken:
				var got familyEntries
				_ = json.Unmarshal([]byte(resp.body), &got)
				if resp.status != http.StatusOK || got.Status != "broken" || len(again) != 0 {
					t.Errorf("listing a broken connection: %d %s with %d Google requests, want 200 broken and none", resp.status, resp.body, len(again))
				}
			case tc.cause != "" || tc.code != "":
				if len(eventRequests(again)) != 1 {
					t.Errorf("a usable connection made %+v on the next listing, want one events request", again)
				}
			}
		})
	}
}

// A successful Set by the setter and a successful events listing clear a
// stale setter-scoped record on a connection that is not broken. They never
// clear a broken connection's record or a connecting member's.
func TestFamilyCalendar_SuccessClearsSetterRecord(t *testing.T) {
	seed := func(t *testing.T, s *calendarServer, userID uuid.UUID, broken bool, cause, actor string) {
		t.Helper()
		// A setter-scoped record is about the family calendar calY.
		var calendarID any
		if actor == "family_calendar_setter" {
			calendarID = calY.ID
		}
		if _, err := s.pool.Exec(context.Background(),
			"UPDATE google_calendar_connections SET broken = $2, failure_cause = $3, failure_actor = $4, failure_calendar_id = $5 WHERE user_id = $1",
			userID, broken, cause, actor, calendarID); err != nil {
			t.Fatalf("seed record: %v", err)
		}
	}
	for _, cause := range []string{"calendar_not_found", "calendar_forbidden"} {
		t.Run("listing clears "+cause, func(t *testing.T) {
			s, _, setter, _, hp := listingFixture(t)
			seed(t, s, setter.User.ID, false, cause, "family_calendar_setter")
			if got := s.entries(hp, setter.AccessToken, novFrom, novTo); got.Status != "ok" || len(got.Items) != 1 {
				t.Fatalf("entries = %+v, want ok with the entry", got)
			}
			requireFailure(t, s, setter.User.ID, false, "", "")
		})
		t.Run("set clears "+cause, func(t *testing.T) {
			fake := newFakeFamilyGoogle(t)
			s := newFamilyTestServer(t, fake)
			m := s.member(fake, "reclearset", calX, calY)
			hp := s.household(m)
			seed(t, s, m.User.ID, false, cause, "family_calendar_setter")
			if code, st := s.setFamily(hp, m.AccessToken, calY.ID); code != http.StatusOK || st.CalendarID != calY.ID {
				t.Fatalf("set Y: %d %+v", code, st)
			}
			requireFailure(t, s, m.User.ID, false, "", "")
		})
	}

	t.Run("a connecting member's record stays", func(t *testing.T) {
		s, _, setter, _, hp := listingFixture(t)
		seed(t, s, setter.User.ID, false, "token_unauthorized", "connecting_member")
		if got := s.entries(hp, setter.AccessToken, novFrom, novTo); got.Status != "ok" {
			t.Fatalf("entries = %+v, want ok", got)
		}
		if code, _ := s.setFamily(hp, setter.AccessToken, calY.ID); code != http.StatusOK {
			t.Fatalf("set Y: %d", code)
		}
		requireFailure(t, s, setter.User.ID, false, "token_unauthorized", "connecting_member")
	})

	t.Run("a broken connection's record stays", func(t *testing.T) {
		s, fake, setter, _, hp := listingFixture(t)
		seed(t, s, setter.User.ID, true, "invalid_grant", "connecting_member")
		n := len(fake.recorded())
		if got := s.entries(hp, setter.AccessToken, novFrom, novTo); got.Status != "broken" {
			t.Fatalf("entries = %+v, want broken", got)
		}
		var e apiError
		if code := s.do("PUT", hp+"/calendar", setter.AccessToken, map[string]string{"calendar_id": calY.ID}, &e); code != http.StatusUnprocessableEntity {
			t.Errorf("set on a broken connection: %d, want 422", code)
		}
		if reqs := fake.since(n); len(reqs) != 0 {
			t.Errorf("broken connection contacted Google: %+v", reqs)
		}
		requireFailure(t, s, setter.User.ID, true, "invalid_grant", "connecting_member")

		// The SQL guard itself: even a setter-scoped record on a broken row
		// is not cleared.
		seed(t, s, setter.User.ID, true, "calendar_forbidden", "family_calendar_setter")
		var cred []byte
		if err := s.pool.QueryRow(context.Background(), "SELECT refresh_token_enc FROM google_calendar_connections WHERE user_id = $1", setter.User.ID).Scan(&cred); err != nil {
			t.Fatalf("read credential: %v", err)
		}
		if n, err := db.New(s.pool).ClearGoogleCalendarRefusal(context.Background(), db.ClearGoogleCalendarRefusalParams{
			UserID: setter.User.ID, RefreshTokenEnc: cred, FailureCalendarID: pgtype.Text{String: calY.ID, Valid: true},
		}); err != nil || n != 0 {
			t.Errorf("ClearGoogleCalendarRefusal on a broken row = %d, %v, want 0, nil", n, err)
		}
		requireFailure(t, s, setter.User.ID, true, "calendar_forbidden", "family_calendar_setter")
	})
}

// The member's own calendar list (ListMyCalendars and Set): a 401 on a token
// Google just issued (or the retry's), or a 403 or 404 on the list, is a
// refusal of the token, so the connection is broken with a cause for the
// connecting member and the client sees what it saw before. A rate limit, 429,
// 5xx or network error records nothing. Each case has its own server, member
// and connection.
func TestFamilyCalendar_CalendarListRefusal(t *testing.T) {
	const reconnect = "reconnect Google Calendar on your Account page first"
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		fresh        bool
		network      bool
		transient    bool
		cause, actor string
	}{
		{name: "403 rateLimitExceeded", status: 403, body: rateLimit403, transient: true},
		{name: "403 quotaExceeded", status: 403, body: quotaExceeded, transient: true},
		{name: "429", status: 429, body: "INTERNAL-SENTINEL", transient: true},
		{name: "503", status: 503, body: "INTERNAL-SENTINEL", transient: true},
		{name: "network error", network: true, transient: true},
		{name: "403 forbidden", status: 403, body: forbiddenReason, cause: "calendar_list_refused", actor: "connecting_member"},
		{name: "403 insufficientPermissions", status: 403, body: insufficient403, cause: "calendar_list_refused", actor: "connecting_member"},
		{name: "404", status: 404, body: "INTERNAL-SENTINEL", cause: "calendar_list_refused", actor: "connecting_member"},
		{name: "401 on the retry's token", status: 401, body: "INTERNAL-SENTINEL", cause: "token_unauthorized", actor: "connecting_member"},
		{name: "401 on a fresh token", status: 401, body: "INTERNAL-SENTINEL", fresh: true, cause: "token_unauthorized", actor: "connecting_member"},
	} {
		for _, via := range []string{"list", "set"} {
			t.Run(via+" "+tc.name, func(t *testing.T) {
				fake := newFakeFamilyGoogle(t)
				s := newFamilyTestServer(t, fake)
				m := s.member(fake, "recallist"+via, calX, calY)
				hp := s.household(m)
				if tc.fresh {
					s.expireToken(m.User.ID)
					fake.set(func(f *fakeFamilyGoogle) { f.staleRefreshed = true })
				}
				fake.set(func(f *fakeFamilyGoogle) { f.calListStatus, f.calListBody = tc.status, tc.body })
				if tc.network {
					fake.srv.Close()
				}
				n := len(fake.recorded())
				var resp rawResponse
				if via == "list" {
					resp = s.doResp("GET", "/api/v1/me/google-calendar/calendars", m.AccessToken, nil)
				} else {
					resp = s.doResp("PUT", hp+"/calendar", m.AccessToken, map[string]string{"calendar_id": calY.ID})
				}
				requireNoCodeLeak(t, via, resp.body)
				var e apiError
				_ = json.Unmarshal([]byte(resp.body), &e)
				switch {
				case tc.transient:
					if resp.status != http.StatusServiceUnavailable || e.Error.Code != "google_unavailable" || resp.retryAfter == "" {
						t.Errorf("%s: %d %s Retry-After %q, want 503 google_unavailable with Retry-After", via, resp.status, resp.body, resp.retryAfter)
					}
				case via == "list":
					var mine struct {
						Status string `json:"status"`
						Items  []any  `json:"items"`
					}
					_ = json.Unmarshal([]byte(resp.body), &mine)
					if resp.status != http.StatusOK || mine.Status != "broken" || mine.Items == nil || len(mine.Items) != 0 {
						t.Errorf("list: %d %s, want 200 broken with an empty list", resp.status, resp.body)
					}
				default:
					if resp.status != http.StatusUnprocessableEntity || e.Error.Fields["calendar_id"] != reconnect {
						t.Errorf("set: %d %s, want 422 %q", resp.status, resp.body, reconnect)
					}
				}
				requireFailure(t, s, m.User.ID, tc.cause != "", tc.cause, tc.actor)
				if via == "set" && s.familyRows(hp) != 0 {
					t.Error("a refused set stored a family calendar")
				}
				if tc.cause == "" || tc.network {
					return
				}
				// Now broken: nothing reaches Google.
				n = len(fake.recorded())
				s.doResp("GET", "/api/v1/me/google-calendar/calendars", m.AccessToken, nil)
				if reqs := fake.since(n); len(reqs) != 0 {
					t.Errorf("broken connection contacted Google: %+v", reqs)
				}
			})
		}
	}
}

// CLM-11: with the setter's token expired and the refresh rejected
// (invalid_grant), status and events report broken, with no /events request
// and no 5xx.
func TestFamilyCalendar_BrokenConnection(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	a := s.member(fake, "fambrokena", calY)
	outsider := s.member(fake, "fambrokenb")
	hp := s.household(a)
	fake.set(func(f *fakeFamilyGoogle) {
		f.events[calY.ID] = []map[string]any{{"id": "e1", "summary": "Soccer",
			"start": map[string]any{"dateTime": "2026-11-05T18:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-05T19:00:00Z"}}}
	})
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}
	if _, err := s.pool.Exec(context.Background(),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), a.User.ID); err != nil {
		t.Fatal(err)
	}
	fake.set(func(f *fakeFamilyGoogle) { f.refreshError = "invalid_grant" })

	before := len(fake.recorded())
	status, raw := s.doRaw("GET", hp+"/events?"+rangeQuery(novFrom, novTo), a.AccessToken, nil)
	var got familyEntries
	_ = json.Unmarshal([]byte(raw), &got)
	if status != http.StatusOK || got.Status != "broken" || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("entries: %d %s, want 200 broken with []", status, raw)
	}
	reqs := fake.since(before)
	if len(reqs) != 1 || reqs[0].Path != "/token" {
		t.Errorf("requests = %+v, want only the refused refresh", reqs)
	}
	if c := s.connection(a.User.ID); !c.Broken {
		t.Error("A's connection not marked broken")
	} else if c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
		t.Errorf("A's failure = %+v/%+v, want invalid_grant / connecting_member", c.FailureCause, c.FailureActor)
	}

	// Already broken: no refresh, no events, still broken.
	before = len(fake.recorded())
	if st := s.familyStatus(hp, a.AccessToken); st.Status != "broken" || st.CalendarID != calY.ID {
		t.Errorf("status = %+v, want broken (still Y)", st)
	}
	if got := s.entries(hp, a.AccessToken, novFrom, novTo); got.Status != "broken" || len(got.Items) != 0 {
		t.Errorf("entries again = %+v, want broken []", got)
	}
	s.expectOutsider("GET", hp+"/events?"+rangeQuery(novFrom, novTo), outsider.AccessToken, nil)
	if reqs := fake.since(before); len(reqs) != 0 {
		t.Errorf("broken connection still contacted Google: %+v", reqs)
	}
}

// staleMember is a member whose stored, unexpired access token Google now
// refuses with 401 on every Calendar endpoint; a refresh issues a good one.
func (s *calendarServer) staleMember(fake *fakeFamilyGoogle, name string, cals ...fakeGoogleCal) familyMember {
	s.t.Helper()
	m := s.member(fake, name, cals...)
	fake.set(func(f *fakeFamilyGoogle) { f.staleTokens[m.googleAccess] = true })
	return m
}

// tokenRequests counts the refreshes among reqs.
func tokenRequests(reqs []googleRequest) int {
	n := 0
	for _, r := range reqs {
		if r.Path == "/token" {
			n++
		}
	}
	return n
}

// calendarRequests are reqs that went to the Calendar API, not /token.
func calendarRequests(reqs []googleRequest) []googleRequest {
	var out []googleRequest
	for _, r := range reqs {
		if strings.HasPrefix(r.Path, "/calendar/v3/") {
			out = append(out, r)
		}
	}
	return out
}

// requireNoFailure asserts the connection is usable and records nothing.
func requireNoFailure(t *testing.T, s *calendarServer, userID uuid.UUID) {
	t.Helper()
	if c := s.connection(userID); c.Broken || c.FailureCause.Valid || c.FailureActor.Valid {
		t.Errorf("connection = broken %v cause %+v actor %+v, want usable with nothing recorded", c.Broken, c.FailureCause, c.FailureActor)
	}
}

// A 401 on a stored, unexpired access token is answered by one forced
// refresh and one retried call: the events listing, the member's calendar
// list (list and set) succeed, and the connection stays usable with nothing
// recorded.
func TestFamilyCalendar_StaleTokenRefreshedAndRetried(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	event := map[string]any{"id": "e1", "summary": "Soccer",
		"start": map[string]any{"dateTime": "2026-11-05T18:00:00Z"}, "end": map[string]any{"dateTime": "2026-11-05T19:00:00Z"}}

	t.Run("events listing", func(t *testing.T) {
		a := s.member(fake, "stalelista", calY)
		hp := s.household(a)
		fake.set(func(f *fakeFamilyGoogle) { f.events[calY.ID] = []map[string]any{event} })
		if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
			t.Fatalf("set Y: %d", code)
		}
		fake.set(func(f *fakeFamilyGoogle) { f.staleTokens[a.googleAccess] = true })

		n := len(fake.recorded())
		got := s.entries(hp, a.AccessToken, novFrom, novTo)
		if got.Status != "ok" || len(got.Items) != 1 {
			t.Fatalf("entries = %+v, want ok with the entry", got)
		}
		reqs := fake.since(n)
		events := eventRequests(reqs)
		if tokenRequests(reqs) != 1 || len(events) != 2 ||
			events[0].Auth != a.googleAccess || !strings.HasPrefix(events[1].Auth, "refreshed-") {
			t.Errorf("requests = %+v, want one /token and the listing retried once with the refreshed token", reqs)
		}
		requireNoFailure(t, s, a.User.ID)
	})

	t.Run("my calendars and set", func(t *testing.T) {
		a := s.staleMember(fake, "stalesetb", calX, calY)
		n := len(fake.recorded())
		var mine struct {
			Status string `json:"status"`
			Items  []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar/calendars", a.AccessToken, nil, &mine)
		reqs := fake.since(n)
		if mine.Status != "connected" || len(mine.Items) != 2 {
			t.Fatalf("my calendars = %+v, want connected with two", mine)
		}
		cals := calendarRequests(reqs)
		if tokenRequests(reqs) != 1 || len(cals) != 2 || cals[0].Auth != a.googleAccess || !strings.HasPrefix(cals[1].Auth, "refreshed-") {
			t.Errorf("list requests = %+v, want one /token and one retried call", reqs)
		}
		requireNoFailure(t, s, a.User.ID)

		// A second stale connection for Set (the retry above stored a
		// refreshed token for the first).
		b := s.staleMember(fake, "stalesetc", calX, calY)
		bhp := s.household(b)
		n = len(fake.recorded())
		if code, st := s.setFamily(bhp, b.AccessToken, calY.ID); code != http.StatusOK || st.CalendarID != calY.ID {
			t.Fatalf("set Y: %d %+v", code, st)
		}
		reqs = fake.since(n)
		cals = calendarRequests(reqs)
		if tokenRequests(reqs) != 1 || len(cals) != 2 || cals[0].Auth != b.googleAccess || !strings.HasPrefix(cals[1].Auth, "refreshed-") {
			t.Errorf("set requests = %+v, want one /token and one retried call", reqs)
		}
		requireNoFailure(t, s, b.User.ID)
	})

	t.Run("fresh token 401 is not retried", func(t *testing.T) {
		a := s.member(fake, "stalefresha", calY)
		hp := s.household(a)
		if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
			t.Fatalf("set Y: %d", code)
		}
		// Expired, so the call refreshes first; the token it gets is refused.
		if _, err := s.pool.Exec(context.Background(),
			"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), a.User.ID); err != nil {
			t.Fatal(err)
		}
		fake.set(func(f *fakeFamilyGoogle) { f.staleRefreshed = true })
		defer fake.set(func(f *fakeFamilyGoogle) { f.staleRefreshed = false })
		n := len(fake.recorded())
		if got := s.entries(hp, a.AccessToken, novFrom, novTo); got.Status != "broken" {
			t.Errorf("entries status %q, want broken", got.Status)
		}
		reqs := fake.since(n)
		if tokenRequests(reqs) != 1 || len(calendarRequests(reqs)) != 1 {
			t.Errorf("requests = %+v, want one /token and one Calendar request, no retry", reqs)
		}
	})

	t.Run("stale then invalid_grant is broken", func(t *testing.T) {
		a := s.member(fake, "staleinvalid", calY)
		hp := s.household(a)
		if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
			t.Fatalf("set Y: %d", code)
		}
		fake.set(func(f *fakeFamilyGoogle) { f.staleTokens[a.googleAccess] = true; f.refreshError = "invalid_grant" })
		defer fake.set(func(f *fakeFamilyGoogle) { f.refreshError = "" })
		n := len(fake.recorded())
		if got := s.entries(hp, a.AccessToken, novFrom, novTo); got.Status != "broken" {
			t.Errorf("entries status %q, want broken", got.Status)
		}
		reqs := fake.since(n)
		if tokenRequests(reqs) != 1 || len(calendarRequests(reqs)) != 1 {
			t.Errorf("requests = %+v, want one stale call and one refused refresh", reqs)
		}
		if c := s.connection(a.User.ID); !c.Broken || c.FailureCause.String != "invalid_grant" || c.FailureActor.String != "connecting_member" {
			t.Errorf("connection = broken %v %+v/%+v, want broken invalid_grant / connecting_member", c.Broken, c.FailureCause, c.FailureActor)
		}
	})

	t.Run("stale then transient refresh is unavailable", func(t *testing.T) {
		a := s.member(fake, "staletransient", calY)
		hp := s.household(a)
		if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
			t.Fatalf("set Y: %d", code)
		}
		fake.set(func(f *fakeFamilyGoogle) {
			f.staleTokens[a.googleAccess] = true
			f.refreshStatus = http.StatusInternalServerError
		})
		defer fake.set(func(f *fakeFamilyGoogle) { f.refreshStatus = 0 })
		resp := s.doResp("GET", hp+"/events?"+rangeQuery(novFrom, novTo), a.AccessToken, nil)
		var e apiError
		_ = json.Unmarshal([]byte(resp.body), &e)
		if resp.status != http.StatusServiceUnavailable || e.Error.Code != "google_unavailable" {
			t.Errorf("events: %d %s, want 503 google_unavailable", resp.status, resp.body)
		}
		requireNoFailure(t, s, a.User.ID)
	})
}

// reconnectDuring runs do while m's refresh exchange is parked at Google and,
// before releasing it, replaces m's connection with one at level whose access
// token owns cals. m's stored token is expired first, so do must refresh. The
// hold is bounded: released on every exit of the test, and by the fake's own
// deadline.
func (s *calendarServer) reconnectDuring(t *testing.T, fake *fakeFamilyGoogle, m familyMember, cals []fakeGoogleCal, level string, do func() rawResponse) rawResponse {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), m.User.ID); err != nil {
		t.Fatal(err)
	}
	hold, entered := make(chan struct{}), make(chan struct{}, 1)
	var once sync.Once
	release := func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	fake.set(func(f *fakeFamilyGoogle) { f.refreshHold, f.refreshEntered = hold, entered })
	defer fake.set(func(f *fakeFamilyGoogle) { f.refreshHold, f.refreshEntered = nil, nil })

	done := make(chan rawResponse, 1)
	go func() { done <- do() }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the refresh exchange never started")
	}
	replacement := "replacement-access-" + uuid.NewString()
	fake.set(func(f *fakeFamilyGoogle) { f.calendars[replacement] = cals })
	s.seedConnection(m.User.ID, replacement, "refresh-replacement", level, time.Now().Add(time.Hour), false)
	release()
	select {
	case res := <-done:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("the call never answered")
		return rawResponse{}
	}
}

// A member who reconnects with read_only while a refresh exchange of their
// read_write connection is in flight: the call uses the replacement's token
// and its access level together. The listing marks no entry taggable, and a
// tag change is forbidden before any Calendar request.
func TestFamilyCalendar_ReconnectDuringRefreshKeepsReplacementAccess(t *testing.T) {
	t.Run("listing", func(t *testing.T) {
		s, fake, mom, _, hp, _, _ := tagFixture(t)
		n := len(fake.recorded())
		res := s.reconnectDuring(t, fake, mom, []fakeGoogleCal{calY}, "read_only", func() rawResponse {
			return s.doResp("GET", hp+"/events?"+rangeQuery(novFrom, novTo), mom.AccessToken, nil)
		})
		var got taggedEntries
		if err := json.Unmarshal([]byte(res.body), &got); err != nil || res.status != http.StatusOK {
			t.Fatalf("listing: %d %s (%v)", res.status, res.body, err)
		}
		if got.Status != "ok" || len(got.Items) != 1 {
			t.Fatalf("entries = %+v, want ok with the entry", got)
		}
		if e := got.find("E"); e.CanTag {
			t.Errorf("entry E can_tag = true, want false for the replacement's read_only connection")
		}
		events := eventRequests(fake.since(n))
		if len(events) != 1 || !strings.HasPrefix(events[0].Auth, "replacement-access-") {
			t.Errorf("listing requests = %+v, want one with the replacement's token", events)
		}
		if c := s.connection(mom.User.ID); c.AccessLevel != "read_only" || c.Broken {
			t.Errorf("connection = %s broken %v, want the replacement's read_only", c.AccessLevel, c.Broken)
		}
	})

	t.Run("tag change", func(t *testing.T) {
		s, fake, mom, _, hp, momID, _ := tagFixture(t)
		n := len(fake.recorded())
		res := s.reconnectDuring(t, fake, mom, []fakeGoogleCal{calY}, "read_only", func() rawResponse {
			return s.tagResp(hp, mom.AccessToken, "E", momID)
		})
		if res.status != http.StatusForbidden {
			t.Errorf("tag: %d %s, want 403", res.status, res.body)
		}
		reqs := fake.since(n)
		if cals := calendarRequests(reqs); len(cals) != 0 {
			t.Errorf("forbidden tag reached the Calendar API with %+v, want none", cals)
		}
		if got := fake.entry(calY.ID, "E")["summary"]; got != "Dentist" {
			t.Errorf("summary at Google = %v, want unchanged 'Dentist'", got)
		}
	})
}
