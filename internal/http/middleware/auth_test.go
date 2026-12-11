package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/auth"
	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/http/respond"
)

const authTestSecret = "auth-test-secret-that-is-at-least-32-bytes!!"

func makeTestToken(t *testing.T, userID, sessionID uuid.UUID, expiry time.Duration) string {
	t.Helper()
	tp, err := auth.IssueAccessToken(userID, sessionID, authTestSecret, expiry)
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	return tp.AccessToken
}

func errorCode(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	var body respond.ErrorBody
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body.Error.Code
}

// TestAuthRejectsBeforeSessionLookup covers the requests Authenticate refuses
// before it consults the session store. The store is nil, not a fake: a path
// that reached it would panic, so a pass shows the lookup is never made. The
// cases that need a session live in auth_integration_test.go against Postgres.
func TestAuthRejectsBeforeSessionLookup(t *testing.T) {
	t.Parallel()

	userID := uuid.New()
	sessionID := uuid.New()

	protected := middleware.Authenticate(nil, authTestSecret)(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("protected handler ran for a request that must be refused")
			w.WriteHeader(http.StatusOK)
		}),
	)

	cases := []struct {
		name    string
		header  func(*testing.T) string
		cookie  bool
		wantErr string
	}{
		{
			name:    "missing token",
			header:  func(t *testing.T) string { return "" },
			wantErr: "unauthenticated",
		},
		{
			name:    "cookies are ignored",
			header:  func(t *testing.T) string { return "" },
			cookie:  true,
			wantErr: "unauthenticated",
		},
		{
			name:    "expired token",
			header:  func(t *testing.T) string { return "Bearer " + makeTestToken(t, userID, sessionID, -time.Second) },
			wantErr: "token_expired",
		},
		{
			name: "wrong signing secret",
			header: func(t *testing.T) string {
				tp, err := auth.IssueAccessToken(userID, sessionID, "some-other-secret-that-is-32-bytes-long", time.Minute)
				if err != nil {
					t.Fatalf("issue test token: %v", err)
				}
				return "Bearer " + tp.AccessToken
			},
			wantErr: "unauthenticated",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if h := tc.header(t); h != "" {
				req.Header.Set("Authorization", h)
			}
			if tc.cookie {
				req.AddCookie(&http.Cookie{Name: "access_token", Value: makeTestToken(t, userID, sessionID, time.Minute)})
			}
			rr := httptest.NewRecorder()
			protected.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("status: got %d, want %d", rr.Code, http.StatusUnauthorized)
			}
			if got := errorCode(t, rr); got != tc.wantErr {
				t.Errorf("error code: got %q, want %q", got, tc.wantErr)
			}
			if rr.Header().Get("WWW-Authenticate") == "" {
				t.Error("expected WWW-Authenticate header on 401")
			}
		})
	}
}
