package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/auth"
	"github.com/softsrv/chorus/internal/db"
	"github.com/softsrv/chorus/internal/http/middleware"
)

const wireTestSecret = "wire-bodies-test-secret-at-least-32-bytes!!"

// wireAuthService answers the AuthHandler calls the 202 message routes make.
// Every other method is the nil embedded interface: a call to one panics.
type wireAuthService struct {
	authServicer
}

func (wireAuthService) Register(context.Context, string, string, string, string) error {
	return nil
}

func (wireAuthService) RequestPasswordReset(context.Context, string) error {
	return nil
}

// wireAccountService answers MeHandler.ResendVerification.
type wireAccountService struct {
	accountAuthServicer
}

func (wireAccountService) ResendVerification(context.Context, uuid.UUID) error { return nil }

// wireFamilyService answers FamilyMemberHandler.VerifyAdminPin.
type wireFamilyService struct {
	familyServicer
}

func (wireFamilyService) VerifyAdminPin(context.Context, uuid.UUID, uuid.UUID, string) error {
	return nil
}

// wireUserFetcher stands in for the session store so Authenticate attaches a
// user to the request, as it does in production.
type wireUserFetcher struct{}

func (wireUserFetcher) GetUserForSession(_ context.Context, arg db.GetUserForSessionParams) (db.User, error) {
	return db.User{ID: arg.UserID, EmailVerified: true}, nil
}

// authenticated wraps h in the real Authenticate middleware and sets a valid
// bearer token on req.
func authenticated(t *testing.T, h http.HandlerFunc, req *http.Request) http.Handler {
	t.Helper()
	tp, err := auth.IssueAccessToken(uuid.New(), uuid.New(), wireTestSecret, time.Minute)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+tp.AccessToken)
	return middleware.Authenticate(wireUserFetcher{}, wireTestSecret)(h)
}

// The named bodies replaced map literals. Each case drives the real handler
// and requires the HTTP status, content type and body the former literal
// produced, so the wire format did not move.
func TestWireBodies_HandlersRespondAsFormerMapLiterals(t *testing.T) {
	t.Parallel()

	authH := NewAuthHandler(wireAuthService{}, 0)
	meH := NewMeHandler(wireAccountService{}, nil)
	famH := NewFamilyMemberHandler(wireFamilyService{})

	cases := []struct {
		name       string
		handler    func(t *testing.T, req *http.Request) http.Handler
		body       string
		pathValues map[string]string
		wantStatus int
		legacy     any
	}{
		{
			name:       "register",
			handler:    func(*testing.T, *http.Request) http.Handler { return http.HandlerFunc(authH.Register) },
			body:       `{"email":"a@example.com","password":"correct horse battery","display_name":"A","timezone":"UTC"}`,
			wantStatus: http.StatusAccepted,
			legacy:     map[string]string{"message": "Check your email to verify your address, then sign in."},
		},
		{
			name:       "forgot password",
			handler:    func(*testing.T, *http.Request) http.Handler { return http.HandlerFunc(authH.ForgotPassword) },
			body:       `{"email":"a@example.com"}`,
			wantStatus: http.StatusAccepted,
			legacy:     map[string]string{"message": "If that email is registered, a reset link has been sent."},
		},
		{
			name: "resend verification",
			handler: func(t *testing.T, req *http.Request) http.Handler {
				return authenticated(t, meH.ResendVerification, req)
			},
			wantStatus: http.StatusAccepted,
			legacy:     map[string]string{"message": "Verification email sent."},
		},
		{
			name: "verify admin pin",
			handler: func(t *testing.T, req *http.Request) http.Handler {
				return authenticated(t, famH.VerifyAdminPin, req)
			},
			body:       `{"pin":"4321"}`,
			pathValues: map[string]string{"householdID": uuid.NewString()},
			wantStatus: http.StatusOK,
			legacy:     map[string]any{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			for k, v := range tc.pathValues {
				req.SetPathValue(k, v)
			}
			rec := httptest.NewRecorder()
			tc.handler(t, req).ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.wantStatus, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", ct)
			}
			want, err := json.Marshal(tc.legacy)
			if err != nil {
				t.Fatalf("marshal legacy: %v", err)
			}
			if got := strings.TrimSuffix(rec.Body.String(), "\n"); got != string(want) {
				t.Fatalf("response body = %s, former literal = %s", got, want)
			}
		})
	}
}

// Each renamed request body still accepts the payload its route took before
// the rename: every field of the previous payload decodes, through the
// handlers' strict decoder, into the named field the handler reads.
func TestWireBodies_RequestTypesAcceptFormerPayloads(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		payload string
		dst     func() any
		want    any
	}{
		{
			name:    "register",
			payload: `{"email":"a@example.com","password":"pw-123456","display_name":"Ann","timezone":"Europe/Paris"}`,
			dst:     func() any { return &registerRequest{} },
			want:    &registerRequest{Email: "a@example.com", Password: "pw-123456", DisplayName: "Ann", Timezone: "Europe/Paris"},
		},
		{
			name:    "login",
			payload: `{"email":"a@example.com","password":"pw-123456","device_name":"Ann's phone"}`,
			dst:     func() any { return &loginRequest{} },
			want:    &loginRequest{Email: "a@example.com", Password: "pw-123456", DeviceName: "Ann's phone"},
		},
		{
			name:    "refresh",
			payload: `{"refresh_token":"rt-abc","device_name":"Ann's phone"}`,
			dst:     func() any { return &refreshRequest{} },
			want:    &refreshRequest{RefreshToken: "rt-abc", DeviceName: "Ann's phone"},
		},
		{
			name:    "verify email",
			payload: `{"token":"vt-abc","device_name":"Ann's phone"}`,
			dst:     func() any { return &verifyEmailRequest{} },
			want:    &verifyEmailRequest{Token: "vt-abc", DeviceName: "Ann's phone"},
		},
		{
			name:    "forgot password",
			payload: `{"email":"a@example.com"}`,
			dst:     func() any { return &forgotPasswordRequest{} },
			want:    &forgotPasswordRequest{Email: "a@example.com"},
		},
		{
			name:    "reset password",
			payload: `{"token":"rst-abc","password":"new-pw-123456"}`,
			dst:     func() any { return &resetPasswordRequest{} },
			want:    &resetPasswordRequest{Token: "rst-abc", Password: "new-pw-123456"},
		},
		{
			name:    "update profile",
			payload: `{"display_name":"Ann B"}`,
			dst:     func() any { return &updateProfileRequest{} },
			want:    &updateProfileRequest{DisplayName: "Ann B"},
		},
		{
			name:    "change password",
			payload: `{"current_password":"old-pw","new_password":"new-pw-123456"}`,
			dst:     func() any { return &changePasswordRequest{} },
			want:    &changePasswordRequest{CurrentPassword: "old-pw", NewPassword: "new-pw-123456"},
		},
		{
			name:    "delete account",
			payload: `{"password":"pw-123456","email":"a@example.com"}`,
			dst:     func() any { return &deleteAccountRequest{} },
			want:    &deleteAccountRequest{Password: "pw-123456", Email: "a@example.com"},
		},
		{
			name:    "verify admin pin",
			payload: `{"pin":"4321"}`,
			dst:     func() any { return &adminPinRequest{} },
			want:    &adminPinRequest{PIN: "4321"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			got := tc.dst()
			if !decodeJSON(rec, req, got) {
				t.Fatalf("decodeJSON(%s) refused the former payload: %d %s", tc.payload, rec.Code, rec.Body)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decoded = %+v, want %+v", got, tc.want)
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
