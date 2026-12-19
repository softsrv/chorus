//go:build integration

package http_test

import (
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/http/handlers"

	internalhttp "github.com/softsrv/chorus/internal/http"
)

// routeRecorder collects what RouterConfig.RouteHook reports. The hook runs
// on the server's goroutines, so every access goes through mu.
type routeRecorder struct {
	mu  sync.Mutex
	obs map[string][]internalhttp.RouteObservation
}

func newRouteRecorder() *routeRecorder {
	return &routeRecorder{obs: map[string][]internalhttp.RouteObservation{}}
}

func (r *routeRecorder) hook(o internalhttp.RouteObservation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.obs[o.Pattern] = append(r.obs[o.Pattern], o)
}

// successes returns the observations of pattern that answered below 400: the
// trace records success bodies only, so errors carry no types to compare.
func (r *routeRecorder) successes(pattern string) []internalhttp.RouteObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []internalhttp.RouteObservation
	for _, o := range r.obs[pattern] {
		if o.Status < http.StatusBadRequest {
			out = append(out, o)
		}
	}
	return out
}

// typesMatch compares what a request decoded or wrote with the row's type:
// nil means nothing, a type means exactly that one type.
func typesMatch(got []reflect.Type, want reflect.Type) bool {
	if want == nil {
		return len(got) == 0
	}
	return len(got) == 1 && got[0] == want
}

func typeName(t reflect.Type) string {
	if t == nil {
		return "nothing"
	}
	return t.String()
}

// routeProblems compares every success of every row with the row's types and
// names each row that was never answered with one. No row is exempt.
func routeProblems(rec *routeRecorder, table []handlers.RouteTypes) []string {
	var problems []string
	for _, row := range table {
		obs := rec.successes(row.Pattern)
		if len(obs) == 0 {
			problems = append(problems, fmt.Sprintf("%s: never answered with a success, so its types were not observed", row.Pattern))
			continue
		}
		for _, o := range obs {
			if !typesMatch(o.Decoded, row.Request) {
				problems = append(problems, fmt.Sprintf("%s (%d): decoded %v, the table declares %s", row.Pattern, o.Status, o.Decoded, typeName(row.Request)))
			}
			if !typesMatch(o.Wrote, row.Response) {
				problems = append(problems, fmt.Sprintf("%s (%d): wrote %v, the table declares %s", row.Pattern, o.Status, o.Wrote, typeName(row.Response)))
			}
		}
	}
	return problems
}

// withHook is the configure hook that records every route observation.
func (r *routeRecorder) withHook() func(*internalhttp.RouterConfig) {
	return func(cfg *internalhttp.RouterConfig) { cfg.RouteHook = r.hook }
}

// TestRouteTableMatchesObservedTypes drives every row of handlers.APIRoutes
// to a success through the real router, the Google-backed rows through the
// servers that wire Google fakes, all recording into one observation set.
func TestRouteTableMatchesObservedTypes(t *testing.T) {
	rec := newRouteRecorder()
	s := newTestServerWith(t, rec.withHook())

	driveAccountRoutes(t, s)
	driveFamilyRoutes(t, s)
	driveGoogleSignInRoute(t, rec)
	driveCalendarConnectionRoutes(t, rec)
	driveFamilyCalendarRoutes(t, rec)

	if problems := routeProblems(rec, handlers.APIRoutes); len(problems) > 0 {
		sort.Strings(problems)
		t.Errorf("routes whose observed types differ from handlers.APIRoutes, or that were never reached:\n%s", strings.Join(problems, "\n"))
	}
}

// driveGoogleSignInRoute drives POST /auth/google with a token the fake
// Google key set signs.
func driveGoogleSignInRoute(t *testing.T, rec *routeRecorder) {
	t.Helper()
	s := newGoogleTestServer(t, googleOpts{keys: newFakeGoogleKeys(t)}, rec.withHook())
	email := fmt.Sprintf("covergoogle-%s@example.com", uuid.NewString()[:8])
	s.cleanupEmail(email)
	status, tok, body := s.googleSignIn(signID(t, idClaims("sub-"+uuid.NewString(), email)), "Cover")
	if status != http.StatusOK || tok.AccessToken == "" {
		t.Fatalf("POST /auth/google: status %d, body %q", status, body)
	}
}

// driveCalendarConnectionRoutes drives connect and disconnect of a member's
// Google Calendar against the fake token endpoints.
func driveCalendarConnectionRoutes(t *testing.T, rec *routeRecorder) {
	t.Helper()
	s := newCalendarTestServer(t, newFakeCalendarGoogle(t), rec.withHook())
	u := s.signUp("covercalconn")
	if st := s.connectFlow(u.AccessToken); st.Status != "connected" {
		t.Fatalf("connect = %+v, want connected", st)
	}
	s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar", u.AccessToken, nil, nil)
	s.expect(http.StatusOK, "DELETE", "/api/v1/me/google-calendar", u.AccessToken, nil, nil)
}

// driveFamilyCalendarRoutes lists a member's calendars, sets, reads, tags
// and clears the household's family calendar against the fake Google.
func driveFamilyCalendarRoutes(t *testing.T, rec *routeRecorder) {
	t.Helper()
	fake := newFakeFamilyGoogle(t)
	s := newFamilyTestServer(t, fake, rec.withHook())
	mom := s.member(fake, "covermom", calY)
	hp := s.household(mom)
	hid, err := uuid.Parse(strings.TrimPrefix(hp, "/api/v1/households/"))
	if err != nil {
		t.Fatalf("parse household id: %v", err)
	}
	momID := s.addFamilyMember(hid, "Mom")
	fake.set(func(f *fakeFamilyGoogle) { f.events[calY.ID] = []map[string]any{dentist()} })

	s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar/calendars", mom.AccessToken, nil, nil)
	s.expect(http.StatusOK, "GET", hp+"/calendar", mom.AccessToken, nil, nil)
	s.expect(http.StatusOK, "PUT", hp+"/calendar", mom.AccessToken, map[string]string{"calendar_id": calY.ID}, nil)
	s.expect(http.StatusOK, "GET", hp+"/events?"+rangeQuery(novFrom, novTo), mom.AccessToken, nil, nil)
	s.expect(http.StatusOK, "PUT", tagRoute(hp, "E"), mom.AccessToken, map[string]any{"tags": []uuid.UUID{momID}}, nil)
	s.expect(http.StatusNoContent, "DELETE", hp+"/calendar", mom.AccessToken, nil, nil)
}

type idOnly struct {
	ID uuid.UUID `json:"id"`
}

// snapshot is the last mail sent to the address, so nextToken can tell a
// newer one from it.
func (m *mailbox) snapshot(to string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.text[to]
}

// nextToken waits for a mail to the address that differs from before, and
// returns the token in it.
func (m *mailbox) nextToken(t *testing.T, to, before string) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if m.snapshot(to) != before {
			return m.token(t, to)
		}
	}
	t.Fatalf("no new mail sent to %s", to)
	return ""
}

// driveAccountRoutes walks the auth and account routes. Per-IP limits cap
// one server: register 5/h (used 2), verify-email 10/h (1), forgot-password
// 5/h (1), reset-password 10/h (1), login 10 per 15 minutes (4).
func driveAccountRoutes(t *testing.T, s *testServer) {
	t.Helper()
	s.expect(http.StatusOK, "GET", "/api/v1/auth/config", "", nil, nil)

	// A: registered and verified (register, verify-email).
	a := s.signUp("covera")
	var me struct {
		Email string `json:"email"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/me", a.AccessToken, nil, &me)
	s.expect(http.StatusOK, "PUT", "/api/v1/me", a.AccessToken, map[string]string{"display_name": "Cover A"}, nil)
	s.expect(http.StatusOK, "GET", "/api/v1/me/google-calendar", a.AccessToken, nil, nil)

	// A second session, so one can be revoked.
	var second tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/login", "",
		map[string]string{"email": me.Email, "password": "correct-password-123", "device_name": "Second"}, &second)
	var sessions struct {
		Items []struct {
			ID      uuid.UUID `json:"id"`
			Current bool      `json:"current"`
		} `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/me/sessions", a.AccessToken, nil, &sessions)
	for _, it := range sessions.Items {
		if !it.Current {
			s.expect(http.StatusNoContent, "DELETE", "/api/v1/me/sessions/"+it.ID.String(), a.AccessToken, nil, nil)
			break
		}
	}
	s.expect(http.StatusNoContent, "POST", "/api/v1/me/password", a.AccessToken,
		map[string]string{"current_password": "correct-password-123", "new_password": "another-password-456"}, nil)

	// B: registered, not verified (register). Each mail is awaited before the
	// next is requested, so nextToken never reads an earlier mail's token.
	emailB := fmt.Sprintf("coverb-%s@example.com", uuid.NewString()[:8])
	s.cleanupExec("DELETE FROM users WHERE email = $1", emailB)
	s.expect(http.StatusAccepted, "POST", "/api/v1/auth/register", "",
		map[string]string{"email": emailB, "password": "correct-password-123", "display_name": "Cover B", "timezone": "UTC"}, nil)
	s.mail.token(t, emailB)
	var b tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/login", "",
		map[string]string{"email": emailB, "password": "correct-password-123", "device_name": "B"}, &b)
	before := s.mail.snapshot(emailB)
	s.expect(http.StatusAccepted, "POST", "/api/v1/me/resend-verification", b.AccessToken, nil, nil)
	s.mail.nextToken(t, emailB, before)
	s.expect(http.StatusOK, "POST", "/api/v1/auth/refresh", "", map[string]string{"refresh_token": b.RefreshToken}, nil)

	before = s.mail.snapshot(emailB)
	s.expect(http.StatusAccepted, "POST", "/api/v1/auth/forgot-password", "", map[string]string{"email": emailB}, nil)
	s.expect(http.StatusNoContent, "POST", "/api/v1/auth/reset-password", "",
		map[string]string{"token": s.mail.nextToken(t, emailB, before), "password": "reset-password-789"}, nil)
	var b2 tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/login", "",
		map[string]string{"email": emailB, "password": "reset-password-789", "device_name": "B again"}, &b2)
	s.expect(http.StatusNoContent, "POST", "/api/v1/auth/logout", b2.AccessToken, nil, nil)

	// A passwordless account confirms its email to delete itself.
	p := s.signUpPasswordless("coverp")
	s.expect(http.StatusNoContent, "DELETE", "/api/v1/me", p.AccessToken, map[string]string{"email": p.Email}, nil)
}

// driveFamilyRoutes walks the household routes as a verified admin.
func driveFamilyRoutes(t *testing.T, s *testServer) {
	t.Helper()
	u := s.signUp("coverfam")
	tok := u.AccessToken
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format(time.DateOnly) }

	// Households: the extra one is created, read, renamed and deleted.
	s.expect(http.StatusOK, "GET", "/api/v1/households", tok, nil, nil)
	var extra idOnly
	s.expect(http.StatusCreated, "POST", "/api/v1/households", tok, map[string]string{"name": "Extra", "timezone": "UTC"}, &extra)
	xp := "/api/v1/households/" + extra.ID.String()
	s.expect(http.StatusOK, "GET", xp, tok, nil, nil)
	s.expect(http.StatusOK, "PUT", xp, tok, map[string]string{"name": "Extra two", "timezone": "UTC"}, nil)
	s.expect(http.StatusNoContent, "DELETE", xp, tok, nil, nil)

	var list struct {
		Items []idOnly `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/households", tok, nil, &list)
	if len(list.Items) != 1 {
		t.Fatalf("households = %+v, want the one provisioned at sign-up", list.Items)
	}
	hp := "/api/v1/households/" + list.Items[0].ID.String()
	s.deleteHouseholdAfter(list.Items[0].ID)

	// Family members.
	var ava, zed, pip, temp idOnly
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Ava"}, &ava)
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Zed"}, &zed)
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Pip", "pin": "1234"}, &pip)
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Temp"}, &temp)
	s.expect(http.StatusOK, "GET", hp+"/family-members", tok, nil, nil)
	s.expect(http.StatusOK, "GET", hp+"/family-members/"+ava.ID.String(), tok, nil, nil)
	s.expect(http.StatusOK, "PUT", hp+"/family-members/"+ava.ID.String(), tok, map[string]string{"name": "Ava R"}, nil)
	pp := hp + "/family-members/" + pip.ID.String()
	s.expect(http.StatusOK, "PUT", pp+"/pin", tok, map[string]string{"pin": "4321"}, nil)
	s.expect(http.StatusOK, "POST", pp+"/verify", tok, map[string]string{"pin": "4321"}, nil)
	s.expect(http.StatusOK, "DELETE", pp+"/pin", tok, nil, nil)
	s.expect(http.StatusOK, "PUT", pp+"/avatar", tok, map[string]any{"buddy": nil, "color": nil}, nil)
	s.expect(http.StatusOK, "PUT", pp+"/birthday", tok, map[string]string{"birthday": "2015-04-02"}, nil)
	s.expect(http.StatusOK, "PUT", pp+"/word-age", tok, map[string]any{"word_age": 10}, nil)
	s.expect(http.StatusOK, "GET", hp+"/family-members/birthdays", tok, nil, nil)
	ap := hp + "/family-members/" + ava.ID.String()
	s.expect(http.StatusOK, "POST", ap+"/points-adjustments", tok, map[string]any{"points": 120}, nil)
	s.expect(http.StatusOK, "GET", ap+"/points-history", tok, nil, nil)
	s.expect(http.StatusOK, "GET", ap+"/stars-per-day", tok, nil, nil)
	s.expect(http.StatusNoContent, "DELETE", hp+"/family-members/"+temp.ID.String(), tok, nil, nil)

	// Quests.
	var lib struct {
		Items []idOnly `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/quest-library", tok, nil, &lib)
	if len(lib.Items) == 0 {
		t.Fatal("quest library is empty")
	}
	var q1, q2, q3, adopted idOnly
	s.expect(http.StatusCreated, "POST", hp+"/quests", tok, map[string]any{"name": "Walk the dog", "points": 15}, &q1)
	s.expect(http.StatusCreated, "POST", hp+"/quests", tok, map[string]any{"name": "Dishes", "points": 10}, &q2)
	s.expect(http.StatusCreated, "POST", hp+"/quests", tok,
		map[string]any{"name": "Wash the car", "points": 30, "shareable": true, "teamwork_bonus": 5}, &q3)
	s.expect(http.StatusCreated, "POST", hp+"/quests/from-library", tok, map[string]any{"library_id": lib.Items[0].ID}, &adopted)
	s.expect(http.StatusOK, "GET", hp+"/quests", tok, nil, nil)
	s.expect(http.StatusOK, "GET", hp+"/quests/pending", tok, nil, nil)
	qp := hp + "/quests/" + q1.ID.String()
	s.expect(http.StatusOK, "GET", qp, tok, nil, nil)
	s.expect(http.StatusOK, "PUT", qp, tok, map[string]any{"name": "Walk the dog twice", "points": 20, "repeat_days": 1}, nil)
	member := map[string]any{"member_id": ava.ID}
	s.expect(http.StatusOK, "POST", qp+"/accept", tok, member, nil)
	s.expect(http.StatusOK, "POST", qp+"/abandon", tok, member, nil)
	s.expect(http.StatusOK, "POST", qp+"/accept", tok, member, nil)
	s.expect(http.StatusOK, "POST", qp+"/done", tok, member, nil)
	q2p := hp + "/quests/" + q2.ID.String()
	s.expect(http.StatusOK, "POST", q2p+"/accept", tok, member, nil)
	s.expect(http.StatusOK, "POST", q2p+"/done", tok, member, nil)
	var pending struct {
		Items []struct {
			CompletionID uuid.UUID `json:"completion_id"`
		} `json:"items"`
	}
	s.expect(http.StatusOK, "GET", hp+"/quests/pending", tok, nil, &pending)
	if len(pending.Items) != 2 {
		t.Fatalf("pending completions = %+v, want 2", pending.Items)
	}
	s.expect(http.StatusOK, "POST", hp+"/quest-completions/"+pending.Items[0].CompletionID.String()+"/approve", tok, map[string]any{}, nil)
	s.expect(http.StatusOK, "POST", hp+"/quest-completions/"+pending.Items[1].CompletionID.String()+"/reject", tok, map[string]any{}, nil)
	q3p := hp + "/quests/" + q3.ID.String()
	s.expect(http.StatusOK, "POST", q3p+"/accept", tok, member, nil)
	s.expect(http.StatusOK, "POST", q3p+"/share", tok, map[string]any{"member_id": ava.ID, "target_member_id": zed.ID}, nil)

	// Combos use two of the quests.
	var combo idOnly
	s.expect(http.StatusCreated, "POST", hp+"/combos", tok, map[string]any{"name": "Duo", "bonus_points": 25, "quest_ids": []uuid.UUID{q1.ID, q2.ID}}, &combo)
	s.expect(http.StatusOK, "GET", hp+"/combos", tok, nil, nil)
	cp := hp + "/combos/" + combo.ID.String()
	s.expect(http.StatusOK, "GET", cp, tok, nil, nil)
	s.expect(http.StatusOK, "PUT", cp, tok, map[string]any{"name": "Trio", "bonus_points": 30, "quest_ids": []uuid.UUID{q1.ID, q2.ID}}, nil)
	s.expect(http.StatusNoContent, "DELETE", cp, tok, nil, nil)

	s.expect(http.StatusOK, "GET", hp+"/word-of-the-day", tok, nil, nil)
	s.expect(http.StatusOK, "PUT", hp+"/word-of-the-day", tok, map[string]any{"enabled": false}, nil)

	// Schedules and vacations.
	var sched, vac idOnly
	s.expect(http.StatusCreated, "POST", hp+"/quest-schedules", tok,
		map[string]any{"quest_id": q1.ID, "member_id": ava.ID, "date": day(2)}, &sched)
	s.expect(http.StatusOK, "GET", hp+"/quest-schedules", tok, nil, nil)
	s.expect(http.StatusOK, "GET", ap+"/upcoming-quests", tok, nil, nil)
	s.expect(http.StatusNoContent, "DELETE", hp+"/quest-schedules/"+sched.ID.String(), tok, nil, nil)
	s.expect(http.StatusCreated, "POST", hp+"/vacations", tok,
		map[string]any{"start_date": day(1), "end_date": day(2), "member_ids": []uuid.UUID{ava.ID}}, &vac)
	s.expect(http.StatusOK, "GET", hp+"/vacations", tok, nil, nil)
	s.expect(http.StatusNoContent, "DELETE", hp+"/vacations/"+vac.ID.String(), tok, nil, nil)

	// Quests that were only read or shared are removed last.
	s.expect(http.StatusNoContent, "DELETE", hp+"/quests/"+adopted.ID.String(), tok, nil, nil)

	// Rewards and redemptions.
	var rlib struct {
		Items []idOnly `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/reward-library", tok, nil, &rlib)
	if len(rlib.Items) == 0 {
		t.Fatal("reward library is empty")
	}
	var r1, r2 idOnly
	s.expect(http.StatusCreated, "POST", hp+"/rewards", tok, map[string]any{"description": "Ice cream", "cost": 50}, &r1)
	s.expect(http.StatusCreated, "POST", hp+"/rewards/from-library", tok, map[string]any{"library_id": rlib.Items[0].ID}, &r2)
	s.expect(http.StatusOK, "GET", hp+"/rewards", tok, nil, nil)
	rp := hp + "/rewards/" + r1.ID.String()
	s.expect(http.StatusOK, "GET", rp, tok, nil, nil)
	s.expect(http.StatusOK, "PUT", rp, tok, map[string]any{"description": "Ice cream sundae", "cost": 50}, nil)
	s.expect(http.StatusCreated, "POST", rp+"/redeem", tok, member, nil)
	s.expect(http.StatusOK, "GET", ap+"/reward-redemptions/pending", tok, nil, nil)
	var rpending struct {
		Items []idOnly `json:"items"`
	}
	s.expect(http.StatusOK, "GET", hp+"/reward-redemptions/pending", tok, nil, &rpending)
	if len(rpending.Items) != 1 {
		t.Fatalf("pending redemptions = %+v, want 1", rpending.Items)
	}
	s.expect(http.StatusOK, "POST", hp+"/reward-redemptions/"+rpending.Items[0].ID.String()+"/approve", tok, map[string]any{}, nil)
	s.expect(http.StatusOK, "GET", ap+"/reward-history", tok, nil, nil)
	s.expect(http.StatusCreated, "POST", rp+"/redeem", tok, member, nil)
	rpending.Items = nil
	s.expect(http.StatusOK, "GET", hp+"/reward-redemptions/pending", tok, nil, &rpending)
	if len(rpending.Items) != 1 {
		t.Fatalf("pending redemptions = %+v, want 1", rpending.Items)
	}
	s.expect(http.StatusOK, "POST", hp+"/reward-redemptions/"+rpending.Items[0].ID.String()+"/reject", tok, map[string]any{}, nil)
	s.expect(http.StatusNoContent, "DELETE", hp+"/rewards/"+r2.ID.String(), tok, nil, nil)

	// The admin PIN comes last: once set, every write needs it.
	s.expect(http.StatusOK, "GET", hp+"/admin-pin", tok, nil, nil)
	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", tok, map[string]string{"pin": "2468"}, nil)
	s.expect(http.StatusOK, "POST", hp+"/admin-pin/verify", tok, map[string]string{"pin": "2468"}, nil)
	s.expectWithHeaders(http.StatusNoContent, "DELETE", hp+"/admin-pin", tok, map[string]string{"X-Admin-PIN": "2468"}, nil, nil)
}
