//go:build integration

package http_test

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/http/handlers"
)

// observedRoutes collects every API route request the integration tests make
// (each router is built through newObservedRouter). At the end of the run,
// after every test passed, TestMain reports each request or response type
// that differs from handlers.APIRoutes, and, for an unfiltered non-short run
// with a database, every table route never answered 2xx or never seen
// decoding its declared request type (claims 1.8 and 1.12). A run with no
// database observes nothing and passes as it skipped before (CL-144).
var observedRoutes = &routeCollector{}

func init() {
	finishChecks = append(finishChecks, func() []string {
		return observedRoutes.Problems(handlers.APIRoutes,
			coverageRequired(runFilter(), testing.Short(), os.Getenv("TEST_DATABASE_URL")))
	})
}

// TestRouteContractCoverage answers 2xx, with a real body where the route
// reads one, each table route no other integration test answers 2xx (or
// sends a body to), so the end-of-run check sees every route's real types.
func TestRouteContractCoverage(t *testing.T) {
	s := newTestServer(t)

	t.Run("account", func(t *testing.T) {
		u := s.signUp("covaccount")
		var me struct {
			Email string `json:"email"`
		}
		s.expect(http.StatusOK, "PUT", "/api/v1/me", u.AccessToken, map[string]string{"display_name": "Covered"}, &me)

		// A second session, so one that is not the caller's can be revoked.
		var second tokens
		s.expect(http.StatusOK, "POST", "/api/v1/auth/login", "",
			map[string]string{"email": me.Email, "password": "correct-password-123"}, &second)
		var sessions struct {
			Items []struct {
				ID      uuid.UUID `json:"id"`
				Current bool      `json:"current"`
			} `json:"items"`
		}
		s.expect(http.StatusOK, "GET", "/api/v1/me/sessions", second.AccessToken, nil, &sessions)
		other := uuid.Nil
		for _, session := range sessions.Items {
			if !session.Current {
				other = session.ID
			}
		}
		if other == uuid.Nil {
			t.Fatalf("sessions %+v: no session other than the caller's", sessions.Items)
		}
		s.expect(http.StatusNoContent, "DELETE", "/api/v1/me/sessions/"+other.String(), second.AccessToken, nil, nil)

		s.expect(http.StatusNoContent, "POST", "/api/v1/me/password", second.AccessToken,
			map[string]string{"current_password": "correct-password-123", "new_password": "another-password-456"}, nil)

		// Forgot and reset: the reset mail replaces the verification mail
		// in the mailbox, so clear it first and read the new token.
		s.mail.mu.Lock()
		delete(s.mail.text, me.Email)
		s.mail.mu.Unlock()
		s.expect(http.StatusAccepted, "POST", "/api/v1/auth/forgot-password", "", map[string]string{"email": me.Email}, nil)
		s.expect(http.StatusNoContent, "POST", "/api/v1/auth/reset-password", "",
			map[string]string{"token": s.mail.token(t, me.Email), "password": "reset-password-789"}, nil)
	})

	t.Run("resend verification", func(t *testing.T) {
		u := s.signUp("covresend")
		if _, err := s.pool.Exec(context.Background(), "UPDATE users SET email_verified = false WHERE id = $1", u.User.ID); err != nil {
			t.Fatalf("unverify: %v", err)
		}
		s.expect(http.StatusAccepted, "POST", "/api/v1/me/resend-verification", u.AccessToken, nil, nil)
	})

	t.Run("households, members, word of the day, quests and rewards", func(t *testing.T) {
		u := s.signUp("covhousehold")
		var h struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", "/api/v1/households", u.AccessToken,
			map[string]string{"name": "Coverage Home", "timezone": "UTC"}, &h)
		s.deleteHouseholdAfter(h.ID)
		hp := "/api/v1/households/" + h.ID.String()
		s.expect(http.StatusOK, "GET", hp, u.AccessToken, nil, nil)
		s.expect(http.StatusOK, "PUT", hp, u.AccessToken, map[string]string{"name": "Coverage House", "timezone": "UTC"}, nil)

		var kid struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", hp+"/family-members", u.AccessToken, map[string]string{"name": "Kid", "pin": "1234"}, &kid)
		mp := hp + "/family-members/" + kid.ID.String()
		memberPin := map[string]string{"X-Member-PIN": "1234"}
		s.expectWithHeaders(http.StatusOK, "PUT", mp+"/avatar", u.AccessToken, memberPin,
			map[string]any{"buddy": "🦊", "color": "grape"}, nil)

		s.expect(http.StatusOK, "GET", hp+"/word-of-the-day", u.AccessToken, nil, nil)
		s.expect(http.StatusOK, "PUT", hp+"/word-of-the-day", u.AccessToken,
			map[string]any{"enabled": false, "member_ids": []uuid.UUID{}, "points": nil, "streak_bonus": nil}, nil)

		// Accept a quest, then let it go.
		var quest struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", hp+"/quests", u.AccessToken, map[string]any{"name": "Feed the cat"}, &quest)
		qp := hp + "/quests/" + quest.ID.String()
		action := map[string]any{"member_id": kid.ID, "pin": "1234"}
		s.expect(http.StatusOK, "POST", qp+"/accept", u.AccessToken, action, nil)
		s.expect(http.StatusOK, "POST", qp+"/abandon", u.AccessToken, action, nil)

		// Approve and reject read an empty JSON object when one is sent.
		redeem := func(desc string) string {
			t.Helper()
			var reward struct{ ID uuid.UUID }
			s.expect(http.StatusCreated, "POST", hp+"/rewards", u.AccessToken, map[string]any{"description": desc, "cost": 0}, &reward)
			var red struct{ ID uuid.UUID }
			s.expect(http.StatusCreated, "POST", hp+"/rewards/"+reward.ID.String()+"/redeem", u.AccessToken, action, &red)
			return hp + "/reward-redemptions/" + red.ID.String()
		}
		s.expect(http.StatusOK, "POST", redeem("Sticker")+"/approve", u.AccessToken, map[string]any{}, nil)
		s.expect(http.StatusOK, "POST", redeem("Stamp")+"/reject", u.AccessToken, map[string]any{}, nil)

		// Clearing the PIN last: the actions above used it.
		s.expect(http.StatusOK, "DELETE", mp+"/pin", u.AccessToken, nil, nil)

		s.expect(http.StatusNoContent, "DELETE", hp, u.AccessToken, nil, nil)
	})
}
