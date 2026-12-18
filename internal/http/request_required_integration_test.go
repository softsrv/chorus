//go:build integration

package http_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// cleanupExec runs one DELETE (or other statement) when the test ends. It uses
// its own bounded context: Go cancels t.Context() before cleanups run, which
// would fail the statement and leave the rows behind. A failure is reported.
func (s *testServer) cleanupExec(sql string, args ...any) {
	s.t.Helper()
	s.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			s.t.Errorf("cleanup %q: %v", sql, err)
		}
	})
}

// probe is one route in one user state, ready to send: a server that really
// serves it and a baseline body the server accepts.
type probe struct {
	s       *testServer
	method  string
	path    string
	token   string
	headers map[string]string
	body    map[string]any
}

// send sends the probe's body without key ("" drops nothing) and returns the
// answer: status, error code and a 422's field map.
func (p probe) send(drop string) (int, string, map[string]string) {
	body := maps.Clone(p.body)
	delete(body, drop)
	var e apiError
	status := p.s.doWithHeaders(p.method, p.path, p.token, p.headers, body, &e)
	return status, e.Error.Code, e.Error.Fields
}

// TestRequestRequired ties every request key's required-ness to the server.
// For each declared route and user state it builds a fresh server, sends a
// baseline body that must be accepted, then for every key sends the body
// without it on another fresh server and judges the answer against the
// declaration (requiredProblem): an exact status, error code and, for a 422,
// field when the key is declared rejected, and a 2xx when it is declared
// accepted. The declarations must cover exactly the generated routes and
// types (caseSetProblems) and agree with the marks API_REQUIRED publishes
// (markProblems). A fresh server per probe is built with the subtest's t, so
// its pool closes with it and no rate limit carries over.
func TestRequestRequired(t *testing.T) {
	routes, types, required := readContract(t)
	for _, p := range caseSetProblems(routes, types, requiredDecls) {
		t.Error(p)
	}
	for _, p := range markProblems(required, routes, requiredDecls) {
		t.Error(p)
	}
	setups := requiredSetups()
	for _, dl := range requiredDecls {
		if _, ok := setups[dl.id()]; !ok {
			t.Fatalf("%s has no setup", dl.id())
		}
	}
	if len(setups) != len(requiredDecls) {
		t.Fatalf("%d setups for %d declarations", len(setups), len(requiredDecls))
	}

	for _, dl := range requiredDecls {
		setup := setups[dl.id()]
		t.Run(dl.id(), func(t *testing.T) {
			t.Run("baseline", func(t *testing.T) {
				p := setup(t)
				status, code, _ := p.send("")
				if msg := baselineProblem(dl.id(), status, code); msg != "" {
					t.Fatal(msg)
				}
			})
			for _, key := range slices.Sorted(maps.Keys(dl.keys)) {
				t.Run(key, func(t *testing.T) {
					p := setup(t)
					if _, ok := p.body[key]; !ok {
						t.Fatalf("%s: the baseline body has no key %q", dl.id(), key)
					}
					status, code, fields := p.send(key)
					if msg := requiredProblem(dl.id()+" "+key, dl.keys[key].rej, status, code, fields); msg != "" {
						t.Error(msg)
					}
				})
			}
			// The baseline body carries exactly the keys the declaration probes.
			if p := setup(t); !slices.Equal(slices.Sorted(maps.Keys(p.body)), slices.Sorted(maps.Keys(dl.keys))) {
				t.Errorf("%s: baseline keys %v, declared keys %v", dl.id(),
					slices.Sorted(maps.Keys(p.body)), slices.Sorted(maps.Keys(dl.keys)))
			}
		})
	}
}

const testPassword = "correct-password-123"

func tomorrow(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format(time.DateOnly) }

// home is a signed-in, verified admin with one household.
type home struct {
	s   *testServer
	tok tokens
	hp  string
	id  uuid.UUID
}

func newHome(t *testing.T) home {
	t.Helper()
	s := newTestServer(t)
	tok := s.signUp("required")
	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", tok.AccessToken,
		map[string]string{"name": "Required Home", "timezone": "UTC"}, &h)
	s.deleteHouseholdAfter(h.ID)
	return home{s: s, tok: tok, hp: "/api/v1/households/" + h.ID.String(), id: h.ID}
}

func (h home) member(name, pin string) uuid.UUID {
	h.s.t.Helper()
	body := map[string]any{"name": name}
	if pin != "" {
		body["pin"] = pin
	}
	var m struct{ ID uuid.UUID }
	h.s.expect(http.StatusCreated, "POST", h.hp+"/family-members", h.tok.AccessToken, body, &m)
	return m.ID
}

func (h home) quest(body map[string]any) uuid.UUID {
	h.s.t.Helper()
	var q struct{ ID uuid.UUID }
	h.s.expect(http.StatusCreated, "POST", h.hp+"/quests", h.tok.AccessToken, body, &q)
	return q.ID
}

func (h home) reward() uuid.UUID {
	h.s.t.Helper()
	var r struct{ ID uuid.UUID }
	h.s.expect(http.StatusCreated, "POST", h.hp+"/rewards", h.tok.AccessToken, map[string]any{"description": "Treat", "cost": 0}, &r)
	return r.ID
}

func (h home) probe(method, path string, body map[string]any) probe {
	return probe{s: h.s, method: method, path: h.hp + path, token: h.tok.AccessToken, body: body}
}

func libraryID(s *testServer, token, path string) uuid.UUID {
	s.t.Helper()
	var lib struct {
		Items []struct{ ID uuid.UUID } `json:"items"`
	}
	s.expect(http.StatusOK, "GET", path, token, nil, &lib)
	if len(lib.Items) == 0 {
		s.t.Fatalf("%s is empty", path)
	}
	return lib.Items[0].ID
}

// registered is a verified password account and its email.
func registered(s *testServer, name string) (tokens, string) {
	s.t.Helper()
	email := fmt.Sprintf("%s-%s@example.com", name, uuid.NewString()[:8])
	s.cleanupExec("DELETE FROM users WHERE email = $1", email)
	s.expect(http.StatusAccepted, "POST", "/api/v1/auth/register", "",
		map[string]any{"email": email, "password": testPassword, "display_name": name}, nil)
	var tok tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/verify-email", "", map[string]any{"token": s.mail.token(s.t, email)}, &tok)
	return tok, email
}

func questBody(name string, extra map[string]any) map[string]any {
	b := map[string]any{"name": name}
	maps.Copy(b, extra)
	return b
}

// requiredSetups builds, per declaration id, the probe for that route and
// state. Each call returns a fresh server, user and data.
func requiredSetups() map[string]func(*testing.T) probe {
	out := map[string]func(*testing.T) probe{}
	add := func(route, variant string, f func(*testing.T) probe) { out[route+" | "+variant] = f }
	nobody := func(s *testServer, method, path string, body map[string]any) probe {
		return probe{s: s, method: method, path: path, body: body}
	}
	rb := "/api/v1/households/{householdID}"

	add("POST /api/v1/auth/forgot-password", "registered email", func(t *testing.T) probe {
		s := newTestServer(t)
		_, email := registered(s, "forgot")
		return nobody(s, "POST", "/api/v1/auth/forgot-password", map[string]any{"email": email})
	})
	add("POST /api/v1/auth/google", "valid id token", func(t *testing.T) probe {
		s := newGoogleTestServer(t, googleOpts{keys: newFakeGoogleKeys(t)})
		claims := idClaims("sub-"+uuid.NewString(), fmt.Sprintf("g-%s@example.com", uuid.NewString()[:8]))
		return nobody(s, "POST", "/api/v1/auth/google", map[string]any{"id_token": signID(t, claims), "device_name": "Phone", "timezone": "UTC"})
	})
	add("POST /api/v1/auth/login", "password account", func(t *testing.T) probe {
		s := newTestServer(t)
		_, email := registered(s, "login")
		return nobody(s, "POST", "/api/v1/auth/login", map[string]any{"email": email, "password": testPassword, "device_name": "Laptop"})
	})
	add("POST /api/v1/auth/refresh", "live refresh token", func(t *testing.T) probe {
		s := newTestServer(t)
		tok, _ := registered(s, "refresh")
		return nobody(s, "POST", "/api/v1/auth/refresh", map[string]any{"refresh_token": tok.RefreshToken, "device_name": "Laptop"})
	})
	add("POST /api/v1/auth/register", "new account", func(t *testing.T) probe {
		s := newTestServer(t)
		email := fmt.Sprintf("reg-%s@example.com", uuid.NewString()[:8])
		s.cleanupExec("DELETE FROM users WHERE email = $1", email)
		return nobody(s, "POST", "/api/v1/auth/register", map[string]any{"email": email, "password": testPassword, "display_name": "Reg", "timezone": "UTC"})
	})
	add("POST /api/v1/auth/reset-password", "mailed token", func(t *testing.T) probe {
		s := newTestServer(t)
		_, email := registered(s, "reset")
		before := s.mail.snapshot(email)
		s.expect(http.StatusAccepted, "POST", "/api/v1/auth/forgot-password", "", map[string]any{"email": email}, nil)
		return nobody(s, "POST", "/api/v1/auth/reset-password", map[string]any{"token": s.mail.nextToken(t, email, before), "password": "reset-password-789"})
	})
	add("POST /api/v1/auth/verify-email", "mailed token", func(t *testing.T) probe {
		s := newTestServer(t)
		email := fmt.Sprintf("ver-%s@example.com", uuid.NewString()[:8])
		s.cleanupExec("DELETE FROM users WHERE email = $1", email)
		s.expect(http.StatusAccepted, "POST", "/api/v1/auth/register", "", map[string]any{"email": email, "password": testPassword, "display_name": "Ver"}, nil)
		return nobody(s, "POST", "/api/v1/auth/verify-email", map[string]any{"token": s.mail.token(t, email), "device_name": "Laptop"})
	})
	add("POST /api/v1/households", "signed in", func(t *testing.T) probe {
		s := newTestServer(t)
		tok := s.signUp("household")
		s.cleanupExec("DELETE FROM households WHERE id IN (SELECT household_id FROM household_members WHERE user_id = $1)", tok.User.ID)
		return probe{s: s, method: "POST", path: "/api/v1/households", token: tok.AccessToken, body: map[string]any{"name": "New Home", "timezone": "UTC"}}
	})
	add("POST "+rb+"/admin-pin/verify", "admin pin set", func(t *testing.T) probe {
		h := newHome(t)
		h.s.expect(http.StatusOK, "PUT", h.hp+"/admin-pin", h.tok.AccessToken, map[string]any{"pin": "1234"}, nil)
		return h.probe("POST", "/admin-pin/verify", map[string]any{"pin": "1234"})
	})
	comboFixture := func(method string) func(*testing.T) probe {
		return func(t *testing.T) probe {
			h := newHome(t)
			q1 := h.quest(questBody("Combo one", map[string]any{"points": 1}))
			q2 := h.quest(questBody("Combo two", map[string]any{"points": 1}))
			body := map[string]any{"name": "Combo", "bonus_points": 1, "quest_ids": []uuid.UUID{q1, q2}}
			if method == "POST" {
				return h.probe("POST", "/combos", body)
			}
			var c struct{ ID uuid.UUID }
			h.s.expect(http.StatusCreated, "POST", h.hp+"/combos", h.tok.AccessToken, body, &c)
			return h.probe("PUT", "/combos/"+c.ID.String(), body)
		}
	}
	add("POST "+rb+"/combos", "two quests", comboFixture("POST"))
	add("PUT "+rb+"/combos/{comboID}", "two quests", comboFixture("PUT"))
	add("POST "+rb+"/family-members", "signed in", func(t *testing.T) probe {
		return newHome(t).probe("POST", "/family-members", map[string]any{"name": "Kid", "pin": "1234"})
	})
	mb := rb + "/family-members/{memberID}"
	add("POST "+mb+"/points-adjustments", "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/family-members/"+h.member("Kid", "").String()+"/points-adjustments", map[string]any{"points": 5, "reason": "Helped"})
	})
	add("POST "+mb+"/verify", "member without a PIN", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/family-members/"+h.member("Kid", "").String()+"/verify", map[string]any{"pin": ""})
	})
	add("POST "+mb+"/verify", "member with a PIN", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/family-members/"+h.member("Kid", "1234").String()+"/verify", map[string]any{"pin": "1234"})
	})
	add("POST "+rb+"/quest-schedules", "quest and member", func(t *testing.T) probe {
		h := newHome(t)
		q := h.quest(questBody("Scheduled", map[string]any{"points": 1}))
		return h.probe("POST", "/quest-schedules", map[string]any{"quest_id": q, "member_id": h.member("Kid", ""), "date": tomorrow(1), "repeat": false})
	})
	add("POST "+rb+"/quests/from-library", "library quest", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/quests/from-library", map[string]any{"library_id": libraryID(h.s, h.tok.AccessToken, "/api/v1/quest-library")})
	})
	// The member actions: a quest the kid can accept, or has accepted.
	action := func(verb string, accepted bool) func(*testing.T) probe {
		return func(t *testing.T) probe {
			h := newHome(t)
			kid := h.member("Kid", "")
			q := h.quest(questBody("Chore", map[string]any{"points": 1}))
			if accepted {
				h.s.expect(http.StatusOK, "POST", h.hp+"/quests/"+q.String()+"/accept", h.tok.AccessToken, map[string]any{"member_id": kid}, nil)
			}
			body := map[string]any{"member_id": kid, "pin": nil}
			if verb == "done" {
				// An ordinary quest: the shown word is not checked.
				body["word"] = nil
			}
			return h.probe("POST", "/quests/"+q.String()+"/"+verb, body)
		}
	}
	qb := rb + "/quests/{questID}"
	add("POST "+qb+"/accept", "available quest", action("accept", false))
	add("POST "+qb+"/abandon", "accepted quest", action("abandon", true))
	add("POST "+qb+"/done", "accepted quest", action("done", true))
	add("POST "+qb+"/share", "shareable accepted quest", func(t *testing.T) probe {
		h := newHome(t)
		kid, other := h.member("Kid", ""), h.member("Sibling", "")
		q := h.quest(questBody("Together", map[string]any{"points": 2, "shareable": true}))
		h.s.expect(http.StatusOK, "POST", h.hp+"/quests/"+q.String()+"/accept", h.tok.AccessToken, map[string]any{"member_id": kid}, nil)
		return h.probe("POST", "/quests/"+q.String()+"/share",
			map[string]any{"member_id": kid, "pin": nil, "target_member_id": other, "target_pin": nil})
	})
	add("POST "+rb+"/rewards", "signed in", func(t *testing.T) probe {
		return newHome(t).probe("POST", "/rewards", map[string]any{"description": "Ice cream", "cost": 5})
	})
	add("POST "+rb+"/rewards/from-library", "library reward", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/rewards/from-library", map[string]any{"library_id": libraryID(h.s, h.tok.AccessToken, "/api/v1/reward-library")})
	})
	add("POST "+rb+"/rewards/{rewardID}/redeem", "free reward", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/rewards/"+h.reward().String()+"/redeem", map[string]any{"member_id": h.member("Kid", ""), "pin": nil})
	})
	add("POST "+rb+"/vacations", "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("POST", "/vacations", map[string]any{"start_date": tomorrow(1), "end_date": tomorrow(2), "member_ids": []uuid.UUID{h.member("Kid", "")}})
	})
	add("POST /api/v1/me/google-calendar/connect", "calendar enabled", func(t *testing.T) probe {
		s := newCalendarTestServer(t, newFakeCalendarGoogle(t))
		tok := s.signUp("calconnect")
		return probe{s: s.testServer, method: "POST", path: "/api/v1/me/google-calendar/connect", token: tok.AccessToken,
			body: map[string]any{"code": "code-" + uuid.NewString(), "platform": "web"}}
	})
	add("POST /api/v1/me/password", "password account", func(t *testing.T) probe {
		s := newTestServer(t)
		tok, _ := registered(s, "chpass")
		return probe{s: s, method: "POST", path: "/api/v1/me/password", token: tok.AccessToken,
			body: map[string]any{"current_password": testPassword, "new_password": "another-password-456"}}
	})
	add("PUT /api/v1/me", "signed in", func(t *testing.T) probe {
		s := newTestServer(t)
		tok := s.signUp("profile")
		return probe{s: s, method: "PUT", path: "/api/v1/me", token: tok.AccessToken, body: map[string]any{"display_name": "Renamed"}}
	})
	add("DELETE /api/v1/me", "password account", func(t *testing.T) probe {
		s := newTestServer(t)
		tok, email := registered(s, "delpw")
		return probe{s: s, method: "DELETE", path: "/api/v1/me", token: tok.AccessToken, body: map[string]any{"password": testPassword, "email": email}}
	})
	add("DELETE /api/v1/me", "Google-only account", func(t *testing.T) probe {
		s := newTestServer(t)
		u := s.signUpPasswordless("delgoogle")
		return probe{s: s, method: "DELETE", path: "/api/v1/me", token: u.AccessToken, body: map[string]any{"password": "", "email": u.Email}}
	})
	add("PUT "+rb, "admin", func(t *testing.T) probe {
		h := newHome(t)
		return probe{s: h.s, method: "PUT", path: h.hp, token: h.tok.AccessToken, body: map[string]any{"name": "Renamed Home", "timezone": "UTC"}}
	})
	add("PUT "+rb+"/admin-pin", "no admin pin yet", func(t *testing.T) probe {
		return newHome(t).probe("PUT", "/admin-pin", map[string]any{"pin": "1234"})
	})
	add("PUT "+rb+"/calendar", "connected calendar", func(t *testing.T) probe {
		fake := newFakeFamilyGoogle(t)
		s := newFamilyTestServer(t, fake)
		mom := s.member(fake, "reqcal", calY)
		return probe{s: s.testServer, method: "PUT", path: s.household(mom) + "/calendar", token: mom.AccessToken,
			body: map[string]any{"calendar_id": calY.ID}}
	})
	add("PUT "+rb+"/calendar/entries/{eventID}/tags", "tagged entry", func(t *testing.T) probe {
		s, _, mom, _, hp, momID, _ := tagFixture(t)
		return probe{s: s.testServer, method: "PUT", path: tagRoute(hp, "E"), token: mom.AccessToken,
			body: map[string]any{"tags": []uuid.UUID{momID}}}
	})
	add("PUT "+mb, "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String(), map[string]any{"name": "Renamed Kid"})
	})
	add("PUT "+mb+"/avatar", "set an avatar", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String()+"/avatar",
			map[string]any{"buddy": app.AvatarBuddies[0], "color": app.AvatarColors[0]})
	})
	add("PUT "+mb+"/avatar", "clear the avatar", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String()+"/avatar", map[string]any{"buddy": nil, "color": nil})
	})
	add("PUT "+mb+"/birthday", "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String()+"/birthday", map[string]any{"birthday": "2016-05-01"})
	})
	add("PUT "+mb+"/word-age", "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String()+"/word-age", map[string]any{"word_age": 10})
	})
	add("PUT "+mb+"/pin", "member", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/family-members/"+h.member("Kid", "").String()+"/pin", map[string]any{"pin": "1234"})
	})
	add("PUT "+rb+"/rewards/{rewardID}", "reward", func(t *testing.T) probe {
		h := newHome(t)
		return h.probe("PUT", "/rewards/"+h.reward().String(), map[string]any{"description": "Bigger treat", "cost": 3})
	})
	add("PUT "+rb+"/word-of-the-day", "enabled for a kid", func(t *testing.T) probe {
		h := newHome(t)
		kid := h.member("Kid", "")
		h.s.expect(http.StatusOK, "PUT", h.hp+"/family-members/"+kid.String()+"/birthday", h.tok.AccessToken, map[string]any{"birthday": "2016-05-01"}, nil)
		return h.probe("PUT", "/word-of-the-day", map[string]any{"enabled": true, "member_ids": []uuid.UUID{kid}, "points": 1, "streak_bonus": 1})
	})
	add("PUT "+rb+"/word-of-the-day", "disabled", func(t *testing.T) probe {
		return newHome(t).probe("PUT", "/word-of-the-day", map[string]any{"enabled": false, "member_ids": []uuid.UUID{}, "points": 0, "streak_bonus": 0})
	})

	// The quest create and update routes share their bodies.
	questProbe := func(method, variant string) func(*testing.T) probe {
		return func(t *testing.T) probe {
			h := newHome(t)
			var body map[string]any
			switch variant {
			case "plain":
				body = map[string]any{"name": "Chore", "points": 1, "repeat_days": 1, "notes": "n", "shareable": false,
					"teamwork_bonus": 0, "streak_bonus": 0, "min_age": 0, "max_age": 10, "for_member_id": h.member("Kid", "")}
			case "event window":
				body = map[string]any{"name": "Party", "event_start_date": tomorrow(1), "event_end_date": tomorrow(2)}
			default:
				body = map[string]any{"name": "Party", "event_start_date": tomorrow(1)}
			}
			if method == "POST" {
				return h.probe("POST", "/quests", body)
			}
			q := h.quest(questBody("Stored", map[string]any{"points": 1}))
			return h.probe("PUT", "/quests/"+q.String(), body)
		}
	}
	for _, variant := range []string{"plain", "event window", "one-day event"} {
		add("POST "+rb+"/quests", variant, questProbe("POST", variant))
		add("PUT "+qb, variant, questProbe("PUT", variant))
	}
	return out
}
