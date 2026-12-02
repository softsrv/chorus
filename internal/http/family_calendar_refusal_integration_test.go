//go:build integration

package http_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// requireNoCodeLeak asserts body carries no stored code and none of Google's text.
func requireNoCodeLeak(t *testing.T, what, body string) {
	t.Helper()
	for _, c := range failureCodes {
		if strings.Contains(body, c) {
			t.Errorf("%s response leaks %q: %s", what, c, body)
		}
	}
}

// requireFailure asserts what the connection stores: cause "" means no cause
// and no owner (null), anything else the cause with the connection owner.
func requireFailure(t *testing.T, s *calendarServer, userID uuid.UUID, broken bool, cause string) {
	t.Helper()
	owner := ""
	if cause != "" {
		owner = "connection_owner"
	}
	c := s.connection(userID)
	if c.Broken != broken || c.BrokenCause.String != cause || c.BrokenCause.Valid != (cause != "") ||
		c.BrokenOwner.String != owner || c.BrokenOwner.Valid != (owner != "") {
		t.Errorf("connection = broken %v cause %+v owner %+v, want broken %v cause %q owner %q",
			c.Broken, c.BrokenCause, c.BrokenOwner, broken, cause, owner)
	}
}

// requireSelection asserts what the household's calendar selection stores for
// the family-calendar setter: cause "" means no cause, owner and credential
// (null); anything else the cause with the owner family_calendar_setter and
// the sha256 of the setter's current stored refresh token.
func requireSelection(t *testing.T, s *calendarServer, hp string, setterID uuid.UUID, cause string) {
	t.Helper()
	var gotCause, gotOwner *string
	var gotCred []byte
	id := strings.TrimPrefix(hp, "/api/v1/households/")
	if err := s.pool.QueryRow(context.Background(),
		"SELECT refusal_cause, refusal_owner, refusal_credential FROM household_calendars WHERE household_id = $1", id).
		Scan(&gotCause, &gotOwner, &gotCred); err != nil {
		t.Fatalf("read the selection: %v", err)
	}
	if cause == "" {
		if gotCause != nil || gotOwner != nil || gotCred != nil {
			t.Errorf("selection = %v/%v/%x, want no refusal", gotCause, gotOwner, gotCred)
		}
		return
	}
	sum := sha256.Sum256(s.connection(setterID).RefreshTokenEnc)
	if gotCause == nil || *gotCause != cause || gotOwner == nil || *gotOwner != "family_calendar_setter" || string(gotCred) != string(sum[:]) {
		t.Errorf("selection = %v/%v/%x, want %s/family_calendar_setter/%x", gotCause, gotOwner, gotCred, cause, sum)
	}
}

// rowsJSON is userID's whole connection row and household hp's whole selection
// row as JSON ("none" for a missing one): the state a call that must change
// nothing is compared against.
func (s *calendarServer) rowsJSON(userID uuid.UUID, hp string) (conn, sel string) {
	s.t.Helper()
	id := strings.TrimPrefix(hp, "/api/v1/households/")
	if err := s.pool.QueryRow(context.Background(), `SELECT
		coalesce((SELECT to_jsonb(c)::text FROM google_calendar_connections c WHERE user_id = $1), 'none'),
		coalesce((SELECT to_jsonb(h)::text FROM household_calendars h WHERE household_id = $2), 'none')`, userID, id).Scan(&conn, &sel); err != nil {
		s.t.Fatalf("read rows: %v", err)
	}
	return conn, sel
}

// requireRowsUnchanged asserts neither the connection row nor the selection
// row differ from before.
func (s *calendarServer) requireRowsUnchanged(what string, userID uuid.UUID, hp, connBefore, selBefore string) {
	s.t.Helper()
	conn, sel := s.rowsJSON(userID, hp)
	if conn != connBefore {
		s.t.Errorf("%s: the connection row changed:\n before %s\n after  %s", what, connBefore, conn)
	}
	if sel != selBefore {
		s.t.Errorf("%s: the selection row changed:\n before %s\n after  %s", what, selBefore, sel)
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
// of the token: broken, token_unauthorized, on the setter's connection
// (row.SetBy, never another login's). A 404 or plain 403 is about the family
// calendar, not the token: it is stored on the household's selection
// (calendar_not_found or calendar_forbidden, for the setter) and the
// connection stays usable and unmarked; a later good listing clears it. In every case the client sees what it saw before recording
// existed, and no code or Google text. Each case has its own server, member
// and connection.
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
		cause        string
		selection    string // the refusal stored on the household's selection
		eventCalls   int    // events requests the first listing makes (0: not checked)
	}{
		{name: "403 rateLimitExceeded", status: 403, body: rateLimit403, want: 503, code: "google_unavailable"},
		{name: "403 userRateLimitExceeded", status: 403, body: userRateLimit, want: 503, code: "google_unavailable"},
		{name: "403 dailyLimitExceeded", status: 403, body: dailyLimit403, want: 503, code: "google_unavailable"},
		{name: "403 quotaExceeded", status: 403, body: quotaExceeded, want: 503, code: "google_unavailable"},
		{name: "429", status: 429, body: "INTERNAL-SENTINEL", want: 503, code: "google_unavailable"},
		{name: "503", status: 503, body: "INTERNAL-SENTINEL", want: 503, code: "google_unavailable"},
		{name: "network error", network: true, want: 503, code: "google_unavailable"},
		{name: "403 insufficientPermissions", status: 403, body: insufficient403, want: 200, family: "broken", selection: "calendar_forbidden"},
		{name: "403 forbidden", status: 403, body: forbiddenReason, want: 200, family: "broken", selection: "calendar_forbidden"},
		{name: "404", status: 404, body: "INTERNAL-SENTINEL", want: 200, family: "broken", selection: "calendar_not_found"},
		{name: "401 on the retry's token", status: 401, body: "INTERNAL-SENTINEL", want: 200, family: "broken", broken: true, cause: "token_unauthorized", eventCalls: 2},
		{name: "401 on a fresh token", status: 401, body: "INTERNAL-SENTINEL", fresh: true, want: 200, family: "broken", broken: true, cause: "token_unauthorized", eventCalls: 1},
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
			connBefore, selBefore := s.rowsJSON(setter.User.ID, hp)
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
			requireFailure(t, s, setter.User.ID, tc.broken, tc.cause)
			requireFailure(t, s, outsider.User.ID, false, "")
			requireSelection(t, s, hp, setter.User.ID, tc.selection)
			if !tc.broken && tc.selection == "" {
				// Nothing is recorded: the whole connection and selection rows
				// are exactly what they were, not only their cause columns.
				s.requireRowsUnchanged(tc.name, setter.User.ID, hp, connBefore, selBefore)
			}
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
			default:
				if len(eventRequests(again)) != 1 {
					t.Errorf("a usable connection made %+v on the next listing, want one events request", again)
				}
			}
			// The refusal of the calendar stays on the selection, the first
			// cause kept, until a good listing clears it.
			requireSelection(t, s, hp, setter.User.ID, tc.selection)
			if tc.selection == "" {
				return
			}
			fake.set(func(f *fakeFamilyGoogle) { f.listStatus, f.listBody = 0, "" })
			if got := s.entries(hp, setter.AccessToken, novFrom, novTo); got.Status != "ok" {
				t.Fatalf("listing after Google recovered = %+v, want ok", got)
			}
			requireSelection(t, s, hp, setter.User.ID, "")
		})
	}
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
		name      string
		status    int
		body      string
		fresh     bool
		network   bool
		transient bool
		cause     string
	}{
		{name: "403 rateLimitExceeded", status: 403, body: rateLimit403, transient: true},
		{name: "403 quotaExceeded", status: 403, body: quotaExceeded, transient: true},
		{name: "429", status: 429, body: "INTERNAL-SENTINEL", transient: true},
		{name: "503", status: 503, body: "INTERNAL-SENTINEL", transient: true},
		{name: "network error", network: true, transient: true},
		{name: "403 forbidden", status: 403, body: forbiddenReason, cause: "calendar_list_refused"},
		{name: "403 insufficientPermissions", status: 403, body: insufficient403, cause: "calendar_list_refused"},
		{name: "404", status: 404, body: "INTERNAL-SENTINEL", cause: "calendar_list_refused"},
		{name: "401 on the retry's token", status: 401, body: "INTERNAL-SENTINEL", cause: "token_unauthorized"},
		{name: "401 on a fresh token", status: 401, body: "INTERNAL-SENTINEL", fresh: true, cause: "token_unauthorized"},
	} {
		for _, via := range []string{"list", "set"} {
			t.Run(via+" "+tc.name, func(t *testing.T) {
				fake := newFakeFamilyGoogle(t)
				s := newFamilyTestServer(t, fake)
				m := s.member(fake, "recallist"+via, calX, calY)
				hp := s.household(m)
				if tc.transient {
					// A clean selection to prove a temporary error leaves
					// untouched: both rows are compared after the call.
					if code, _ := s.setFamily(hp, m.AccessToken, calY.ID); code != http.StatusOK {
						t.Fatalf("seed selection: %d", code)
					}
				}
				connBefore, selBefore := s.rowsJSON(m.User.ID, hp)
				if tc.fresh {
					s.expireToken(m.User.ID)
					connBefore, selBefore = s.rowsJSON(m.User.ID, hp)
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
				requireFailure(t, s, m.User.ID, tc.cause != "", tc.cause)
				if tc.transient {
					s.requireRowsUnchanged(via+" "+tc.name, m.User.ID, hp, connBefore, selBefore)
				} else if via == "set" && s.familyRows(hp) != 0 {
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
	} else if c.BrokenCause.String != "refresh_grant_rejected" || c.BrokenOwner.String != "connection_owner" {
		t.Errorf("A's failure = %+v/%+v, want refresh_grant_rejected / connection_owner", c.BrokenCause, c.BrokenOwner)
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
	if c := s.connection(userID); c.Broken || c.BrokenCause.Valid || c.BrokenOwner.Valid {
		t.Errorf("connection = broken %v cause %+v owner %+v, want usable with nothing recorded", c.Broken, c.BrokenCause, c.BrokenOwner)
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

	// Registration is limited to 5 per hour per server: the cases below get
	// a server of their own.
	fake2 := newFakeFamilyGoogle(t)
	s2 := newFamilyTestServer(t, fake2)
	t.Run("stale then invalid_grant is broken", func(t *testing.T) {
		fake, s := fake2, s2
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
		if c := s.connection(a.User.ID); !c.Broken || c.BrokenCause.String != "refresh_grant_rejected" || c.BrokenOwner.String != "connection_owner" {
			t.Errorf("connection = broken %v %+v/%+v, want broken refresh_grant_rejected / connection_owner", c.Broken, c.BrokenCause, c.BrokenOwner)
		}
	})

	t.Run("stale then transient refresh is unavailable", func(t *testing.T) {
		fake, s := fake2, s2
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

// A connection that another request breaks, on the very credential a refresh
// is minting from, while that refresh is parked at Google: the refresh then
// succeeds, but the connection reads back broken, so no Calendar request is
// made and the call answers broken (as a broken connection always does).
func TestFamilyCalendar_BrokenDuringRefreshSendsNoCalendarRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(s *calendarServer, hp string, m familyMember, id uuid.UUID) rawResponse
		want func(t *testing.T, res rawResponse)
	}{
		{"listing", func(s *calendarServer, hp string, m familyMember, _ uuid.UUID) rawResponse {
			return s.doResp("GET", hp+"/events?"+rangeQuery(novFrom, novTo), m.AccessToken, nil)
		}, func(t *testing.T, res rawResponse) {
			var got taggedEntries
			if err := json.Unmarshal([]byte(res.body), &got); err != nil || res.status != http.StatusOK || got.Status != "broken" || len(got.Items) != 0 {
				t.Errorf("listing: %d %s (%v), want 200 broken with no items", res.status, res.body, err)
			}
		}},
		{"tag change", func(s *calendarServer, hp string, m familyMember, id uuid.UUID) rawResponse {
			return s.tagResp(hp, m.AccessToken, "E", id)
		}, func(t *testing.T, res rawResponse) {
			if res.status != http.StatusForbidden {
				t.Errorf("tag: %d %s, want 403 as for a broken connection", res.status, res.body)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, fake, mom, _, hp, momID, _ := tagFixture(t)
			if _, err := s.pool.Exec(context.Background(),
				"UPDATE google_calendar_connections SET token_expiry = $1 WHERE user_id = $2", time.Now().Add(-time.Hour), mom.User.ID); err != nil {
				t.Fatal(err)
			}
			hold, entered := make(chan struct{}), make(chan struct{}, 1)
			var once sync.Once
			release := func() { once.Do(func() { close(hold) }) }
			t.Cleanup(release)
			fake.set(func(f *fakeFamilyGoogle) { f.refreshHold, f.refreshEntered = hold, entered })
			defer fake.set(func(f *fakeFamilyGoogle) { f.refreshHold, f.refreshEntered = nil, nil })

			n := len(fake.recorded())
			done := make(chan rawResponse, 1)
			go func() { done <- tc.do(s, hp, mom, momID) }()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the refresh exchange never started")
			}
			// Another request breaks the same credential while the refresh is parked.
			if _, err := s.pool.Exec(context.Background(),
				`UPDATE google_calendar_connections SET broken = true, broken_cause = 'refresh_grant_rejected', broken_owner = 'connection_owner' WHERE user_id = $1`, mom.User.ID); err != nil {
				t.Fatal(err)
			}
			release()
			select {
			case res := <-done:
				tc.want(t, res)
			case <-time.After(10 * time.Second):
				t.Fatal("the call never answered")
			}
			if cals := calendarRequests(fake.since(n)); len(cals) != 0 {
				t.Errorf("Calendar requests after the connection read back broken = %+v, want none", cals)
			}
			if got := fake.entry(calY.ID, "E")["summary"]; got != "Dentist" {
				t.Errorf("summary at Google = %v, want unchanged 'Dentist'", got)
			}
			if c := s.connection(mom.User.ID); !c.Broken || c.BrokenCause.String != "refresh_grant_rejected" {
				t.Errorf("connection = broken %v %+v, want it kept broken", c.Broken, c.BrokenCause)
			}
		})
	}
}

// requestWithin sends one request that is cancelled after d, from any
// goroutine (it never calls t.Fatal): the answer, or the error that ended it.
func (s *calendarServer) requestWithin(d time.Duration, method, path, token string, body any) (int, string, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, "", err
		}
		rdr = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.srv.URL+path, rdr)
	if err != nil {
		return 0, "", err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

// While a Set is between its calendar-list call and its save, Disconnect
// commits: the Set answers what it answered before refusals were recorded, a
// generic 500 from the connection foreign key (not a 422 validation error,
// not a deadlock), within its own request deadline. Every request here has a
// deadline, the held Set included.
func TestFamilyCalendar_SetDuringDisconnectAnswers500(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	calY := fakeGoogleCal{ID: "family-y@group.calendar.google.com", Summary: "Family"}
	a := s.member(fake, "setdisc", calY)
	hp := s.household(a)

	held, entered := make(chan struct{}), make(chan struct{}, 1)
	fake.set(func(f *fakeFamilyGoogle) { f.calListHold, f.calListEntered = held, entered })
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)

	type answer struct {
		code int
		body string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		code, body, err := s.requestWithin(20*time.Second, "PUT", hp+"/calendar", a.AccessToken, map[string]string{"calendar_id": calY.ID})
		done <- answer{code, body, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the Set never reached Google's calendar list")
	}
	// Disconnect commits while the Set waits on Google.
	if code, body, err := s.requestWithin(10*time.Second, "DELETE", "/api/v1/me/google-calendar", a.AccessToken, nil); err != nil || code != http.StatusOK {
		t.Fatalf("Disconnect = %d %s (%v), want 200", code, body, err)
	}
	release()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("the Set did not answer within its request deadline: %v", got.err)
		}
		if got.code != http.StatusInternalServerError || strings.Contains(got.body, "validation") {
			t.Errorf("Set that lost the race to Disconnect = %d %s, want a generic 500", got.code, got.body)
		}
		requireNoCodeLeak(t, "Set during Disconnect", got.body)
	case <-time.After(25 * time.Second):
		t.Fatal("the Set did not return")
	}
	if n := s.familyRows(hp); n != 0 {
		t.Errorf("selection rows after the lost race = %d, want 0", n)
	}
	if code, _, err := s.requestWithin(10*time.Second, "DELETE", hp+"/calendar", a.AccessToken, nil); err != nil || code != http.StatusNoContent {
		t.Errorf("Clear after Disconnect = %d (%v), want 204", code, err)
	}
}

// Clear and Disconnect overlap on the selection row: a transaction holds the
// row while both requests are sent, and only once both sessions wait on it
// does it commit. Both answer what they answered before refusals were
// recorded: Clear 204 and Disconnect 200, within their request deadlines,
// whichever deletes the row first, and nothing is left behind.
func TestFamilyCalendar_ClearDuringDisconnectAnswersAsBefore(t *testing.T) {
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake)
	calY := fakeGoogleCal{ID: "family-y@group.calendar.google.com", Summary: "Family"}
	a := s.member(fake, "cleardisc", calY)
	hp := s.household(a)
	if code, _ := s.setFamily(hp, a.AccessToken, calY.ID); code != http.StatusOK {
		t.Fatalf("set Y: %d", code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	hold, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background()) //nolint:errcheck // committed below on the success path
	if _, err := hold.Exec(ctx, "SELECT 1 FROM household_calendars WHERE household_id = $1 FOR UPDATE", strings.TrimPrefix(hp, "/api/v1/households/")); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		code int
		body string
		err  error
	}
	clear, disc := make(chan answer, 1), make(chan answer, 1)
	go func() {
		code, body, err := s.requestWithin(20*time.Second, "DELETE", hp+"/calendar", a.AccessToken, nil)
		clear <- answer{code, body, err}
	}()
	go func() {
		code, body, err := s.requestWithin(20*time.Second, "DELETE", "/api/v1/me/google-calendar", a.AccessToken, nil)
		disc <- answer{code, body, err}
	}()
	blocked := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n >= 2 {
			blocked = true
			break
		}
	}
	if !blocked {
		t.Error("Clear and Disconnect were not both waiting on the selection, so they did not overlap")
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]chan answer{"Clear": clear, "Disconnect": disc} {
		want := http.StatusNoContent
		if name == "Disconnect" {
			want = http.StatusOK
		}
		select {
		case got := <-ch:
			if got.err != nil || got.code != want {
				t.Errorf("%s = %d %s (%v), want %d", name, got.code, got.body, got.err, want)
			}
		case <-time.After(25 * time.Second):
			t.Errorf("%s did not return within its deadline", name)
		}
	}
	if n := s.familyRows(hp); n != 0 {
		t.Errorf("selection rows after Clear and Disconnect = %d, want 0", n)
	}
	if n := s.connectionCount(a.User.ID); n != 0 {
		t.Errorf("connections after Disconnect = %d, want 0", n)
	}
}
