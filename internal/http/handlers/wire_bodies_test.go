package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The named bodies replaced map literals. Each case marshals the named type
// and the literal it replaced and requires identical bytes, so the wire format
// did not move.
func TestWireBodies_MatchFormerMapLiterals(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		named  any
		legacy any
	}{
		{
			name:   "register",
			named:  messageResponse{Message: "Check your email to verify your address, then sign in."},
			legacy: map[string]string{"message": "Check your email to verify your address, then sign in."},
		},
		{
			name:   "forgot password",
			named:  messageResponse{Message: "If that email is registered, a reset link has been sent."},
			legacy: map[string]string{"message": "If that email is registered, a reset link has been sent."},
		},
		{
			name:   "resend verification",
			named:  messageResponse{Message: "Verification email sent."},
			legacy: map[string]string{"message": "Verification email sent."},
		},
		{
			name:   "verify admin pin",
			named:  emptyBody{},
			legacy: map[string]any{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tc.named)
			if err != nil {
				t.Fatalf("marshal named: %v", err)
			}
			want, err := json.Marshal(tc.legacy)
			if err != nil {
				t.Fatalf("marshal legacy: %v", err)
			}
			if string(got) != string(want) {
				t.Fatalf("named body = %s, former literal = %s", got, want)
			}
		})
	}
}

// decodeEmptyBody decodes into emptyBody: no body or {} passes, any field is a
// 400.
func TestDecodeEmptyBody_UsesEmptyBody(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want bool
	}{
		{"empty object", `{}`, true},
		{"unknown field", `{"x":1}`, false},
		{"not an object", `[]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			if got := decodeEmptyBody(rec, req); got != tc.want {
				t.Fatalf("decodeEmptyBody(%s) = %v, want %v", tc.body, got, tc.want)
			}
			if !tc.want && rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}
