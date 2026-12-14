//go:build integration

package http_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// wireDo sends body exactly as given (no body at all when it is "") through
// the real router and returns the status, headers and the unmodified
// response bytes.
func wireDo(t *testing.T, s *testServer, method, path, token, body string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, s.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, b
}

// expectAccepted requires a success status for a body the route accepted
// before its request type was named.
func expectAccepted(t *testing.T, s *testServer, want int, method, path, token, body string) []byte {
	t.Helper()
	status, _, b := wireDo(t, s, method, path, token, body)
	if status != want {
		t.Fatalf("%s %s %s: status %d, want %d; body %s", method, path, body, status, want, b)
	}
	return b
}

// expectUnknownFieldRefused requires the strict decoder's refusal of a body
// carrying a field its request type does not declare.
func expectUnknownFieldRefused(t *testing.T, s *testServer, method, path, token, body string) {
	t.Helper()
	status, _, b := wireDo(t, s, method, path, token, body)
	var e apiError
	_ = json.Unmarshal(b, &e)
	if status != http.StatusBadRequest || e.Error.Code != "invalid_json" || !strings.Contains(e.Error.Message, "unknown field") {
		t.Fatalf("%s %s %s: status %d body %s, want 400 invalid_json unknown field", method, path, body, status, b)
	}
}

// registerVerified registers email through the API and returns the verified
// session's tokens, with the mailbox emptied for email afterwards.
func registerVerified(t *testing.T, s *testServer, email, password string) tokens {
	t.Helper()
	s.cleanupEmail(email)
	s.expect(http.StatusAccepted, "POST", "/api/v1/auth/register", "",
		map[string]string{"email": email, "password": password, "display_name": "Wire"}, nil)
	var tok tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/verify-email", "",
		map[string]string{"token": s.mail.token(t, email)}, &tok)
	s.mail.mu.Lock()
	delete(s.mail.text, email)
	s.mail.mu.Unlock()
	return tok
}

// Claim 1.5: the four responses that were map literals answer, through the
// real router, services and database, with the status, content type and the
// exact bytes respond.JSON wrote for the former literal, trailing LF
// included. Nothing is trimmed or normalized.
func TestWireBodies_ResponsesKeepTheirBytes(t *testing.T) {
	s := newTestServer(t)
	const ct = "application/json; charset=utf-8"
	check := func(t *testing.T, label string, status int, h http.Header, body []byte, wantStatus int, want string) {
		t.Helper()
		if status != wantStatus || h.Get("Content-Type") != ct || string(body) != want {
			t.Errorf("%s: %d %q %q, want %d %q %q", label, status, h.Get("Content-Type"), body, wantStatus, ct, want)
		}
	}

	email := fmt.Sprintf("wirebytes-%s@example.com", uuid.NewString()[:8])
	s.cleanupEmail(email)
	status, h, body := wireDo(t, s, "POST", "/api/v1/auth/register", "",
		`{"email":"`+email+`","password":"correct-password-123","display_name":"Wire","timezone":"UTC"}`)
	check(t, "register", status, h, body, http.StatusAccepted,
		"{\"message\":\"Check your email to verify your address, then sign in.\"}\n")

	status, h, body = wireDo(t, s, "POST", "/api/v1/auth/forgot-password", "", `{"email":"`+email+`"}`)
	check(t, "forgot password", status, h, body, http.StatusAccepted,
		"{\"message\":\"If that email is registered, a reset link has been sent.\"}\n")

	u := s.signUp("wireresend")
	if _, err := s.pool.Exec(t.Context(), "UPDATE users SET email_verified = false WHERE id = $1", u.User.ID); err != nil {
		t.Fatalf("unverify: %v", err)
	}
	status, h, body = wireDo(t, s, "POST", "/api/v1/me/resend-verification", u.AccessToken, "")
	check(t, "resend verification", status, h, body, http.StatusAccepted,
		"{\"message\":\"Verification email sent.\"}\n")

	admin := s.signUp("wireadminpin")
	var hh struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", admin.AccessToken, map[string]string{"name": "Wire Home"}, &hh)
	s.deleteHouseholdAfter(hh.ID)
	hp := "/api/v1/households/" + hh.ID.String()
	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", admin.AccessToken, map[string]string{"pin": "4321"}, nil)
	status, h, body = wireDo(t, s, "POST", hp+"/admin-pin/verify", admin.AccessToken, `{"pin":"4321"}`)
	check(t, "verify admin pin", status, h, body, http.StatusOK, "{}\n")
	expectUnknownFieldRefused(t, s, "POST", hp+"/admin-pin/verify", admin.AccessToken, `{"pin":"4321","x":1}`)
}

// Claim 1.4: each renamed request body, sent through its real handler via
// the router, is still accepted with the payload its client sends, and a
// body with an undeclared field is still the strict decoder's 400.
func TestWireBodies_AccountRequestsThroughTheirHandlers(t *testing.T) {
	s := newTestServer(t)
	email := fmt.Sprintf("wirereq-%s@example.com", uuid.NewString()[:8])
	const pw = "correct-password-123"
	tok := registerVerified(t, s, email, pw)

	// register: the unknown field is refused before any account is made.
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/register", "",
		`{"email":"x-`+email+`","password":"`+pw+`","display_name":"W","timezone":"UTC","x":1}`)

	// verify-email with a device name, as the app sends it.
	other := fmt.Sprintf("wireverify-%s@example.com", uuid.NewString()[:8])
	s.cleanupEmail(other)
	s.expect(http.StatusAccepted, "POST", "/api/v1/auth/register", "",
		map[string]string{"email": other, "password": pw, "display_name": "V"}, nil)
	vt := s.mail.token(t, other)
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/verify-email", "", `{"token":"`+vt+`","x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", "/api/v1/auth/verify-email", "", `{"token":"`+vt+`","device_name":"Ann's phone"}`)

	// login and refresh.
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/login", "", `{"email":"`+email+`","password":"`+pw+`","x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", "/api/v1/auth/login", "", `{"email":"`+email+`","password":"`+pw+`","device_name":"Ann's phone"}`)
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/refresh", "", `{"refresh_token":"`+tok.RefreshToken+`","x":1}`)
	var refreshed tokens
	if err := json.Unmarshal(expectAccepted(t, s, http.StatusOK, "POST", "/api/v1/auth/refresh", "",
		`{"refresh_token":"`+tok.RefreshToken+`","device_name":"Ann's phone"}`), &refreshed); err != nil || refreshed.AccessToken == "" {
		t.Fatalf("refresh body: %+v, %v", refreshed, err)
	}

	// forgot-password, then reset-password exactly as web/app/js/auth.js
	// resetView sends it: {token, password}.
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/forgot-password", "", `{"email":"`+email+`","x":1}`)
	expectAccepted(t, s, http.StatusAccepted, "POST", "/api/v1/auth/forgot-password", "", `{"email":"`+email+`"}`)
	rt := s.mail.token(t, email)
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/reset-password", "", `{"token":"`+rt+`","password":"new-password-456","x":1}`)
	expectAccepted(t, s, http.StatusNoContent, "POST", "/api/v1/auth/reset-password", "", `{"token":"`+rt+`","password":"new-password-456"}`)
	var fresh tokens
	s.expect(http.StatusOK, "POST", "/api/v1/auth/login", "", map[string]string{"email": email, "password": "new-password-456"}, &fresh)
	access := fresh.AccessToken

	// PUT /me, POST /me/password, DELETE /me.
	expectUnknownFieldRefused(t, s, "PUT", "/api/v1/me", access, `{"display_name":"Ann B","x":1}`)
	expectAccepted(t, s, http.StatusOK, "PUT", "/api/v1/me", access, `{"display_name":"Ann B"}`)
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/me/password", access, `{"current_password":"new-password-456","new_password":"third-password-789","x":1}`)
	expectAccepted(t, s, http.StatusNoContent, "POST", "/api/v1/me/password", access, `{"current_password":"new-password-456","new_password":"third-password-789"}`)
	expectUnknownFieldRefused(t, s, "DELETE", "/api/v1/me", access, `{"password":"third-password-789","x":1}`)
	expectAccepted(t, s, http.StatusNoContent, "DELETE", "/api/v1/me", access, `{"password":"third-password-789","email":""}`)
}

// Claim 1.4, Google sign-in (googleSignInRequest): the body the dev client
// sends, {id_token, device_name, timezone}, is accepted; an undeclared field
// is refused.
func TestWireBodies_GoogleSignInRequest(t *testing.T) {
	keys := newFakeGoogleKeys(t)
	s := newGoogleTestServer(t, googleOpts{keys: keys})
	email := "wiregoogle-" + uuid.NewString()[:8] + "@example.com"
	s.cleanupEmail(email)
	id := signID(t, idClaims("sub-"+uuid.NewString(), email))
	expectUnknownFieldRefused(t, s, "POST", "/api/v1/auth/google", "", `{"id_token":"`+id+`","x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", "/api/v1/auth/google", "",
		`{"id_token":"`+id+`","device_name":"Sam's Laptop","timezone":"UTC"}`)
}

// Claim 1.4, Calendar connect (calendarConnectRequest): {code, platform} as
// the dev client sends it is accepted; an undeclared field is refused.
func TestWireBodies_CalendarConnectRequest(t *testing.T) {
	fake := newFakeCalendarGoogle(t)
	s := newCalendarTestServer(t, fake)
	u := s.signUp("wirecal")
	expectUnknownFieldRefused(t, s.testServer, "POST", "/api/v1/me/google-calendar/connect", u.AccessToken, `{"code":"c-1","x":1}`)
	expectAccepted(t, s.testServer, http.StatusOK, "POST", "/api/v1/me/google-calendar/connect", u.AccessToken, `{"code":"code-wire","platform":"web"}`)
}

// Claim 1.4, decodeEmptyBody (emptyBody) on all four approve and reject
// routes: a zero-length body is accepted, and a body with a field is the
// strict decoder's 400.
func TestWireBodies_EmptyBodyRoutes(t *testing.T) {
	s := newTestServer(t)
	admin := s.signUp("wireempty")
	tok := admin.AccessToken
	var hh, kid struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", tok, map[string]string{"name": "Empty Home"}, &hh)
	s.deleteHouseholdAfter(hh.ID)
	hp := "/api/v1/households/" + hh.ID.String()
	s.expect(http.StatusCreated, "POST", hp+"/family-members", tok, map[string]string{"name": "Kid"}, &kid)

	completion := func(name string) string {
		t.Helper()
		var q struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", hp+"/quests", tok, map[string]any{"name": name, "points": 2}, &q)
		action := map[string]any{"member_id": kid.ID}
		s.expect(http.StatusOK, "POST", hp+"/quests/"+q.ID.String()+"/accept", tok, action, nil)
		s.expect(http.StatusOK, "POST", hp+"/quests/"+q.ID.String()+"/done", tok, action, nil)
		var pending struct {
			Items []struct {
				CompletionID uuid.UUID `json:"completion_id"`
			} `json:"items"`
		}
		s.expect(http.StatusOK, "GET", hp+"/quests/pending", tok, nil, &pending)
		if len(pending.Items) != 1 {
			t.Fatalf("pending = %+v, want one", pending.Items)
		}
		return hp + "/quest-completions/" + pending.Items[0].CompletionID.String()
	}
	redemption := func(desc string) string {
		t.Helper()
		var rw, red struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", hp+"/rewards", tok, map[string]any{"description": desc, "cost": 1}, &rw)
		s.expect(http.StatusCreated, "POST", hp+"/rewards/"+rw.ID.String()+"/redeem", tok, map[string]any{"member_id": kid.ID}, &red)
		return hp + "/reward-redemptions/" + red.ID.String()
	}

	c1 := completion("Wire approve")
	expectUnknownFieldRefused(t, s, "POST", c1+"/approve", tok, `{"x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", c1+"/approve", tok, "")
	c2 := completion("Wire reject")
	expectUnknownFieldRefused(t, s, "POST", c2+"/reject", tok, `{"x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", c2+"/reject", tok, "")

	s.expect(http.StatusOK, "POST", hp+"/family-members/"+kid.ID.String()+"/points-adjustments", tok, map[string]any{"points": 10, "reason": "wire"}, nil)
	r1 := redemption("Wire approve reward")
	expectUnknownFieldRefused(t, s, "POST", r1+"/approve", tok, `{"x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", r1+"/approve", tok, "")
	r2 := redemption("Wire reject reward")
	expectUnknownFieldRefused(t, s, "POST", r2+"/reject", tok, `{"x":1}`)
	expectAccepted(t, s, http.StatusOK, "POST", r2+"/reject", tok, "")
}
