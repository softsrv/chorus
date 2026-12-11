//go:build integration

package middleware_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/auth"
	"github.com/softsrv/chorus/internal/db"
	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/testnet"
)

// testDB connects to the database pointed to by TEST_DATABASE_URL and closes
// the pool when the test ends (the package's leak guard fails on a pool left
// open). Run integration tests with: make test-integration
func testDB(t *testing.T) *pgxpool.Pool {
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
	return pool
}

// newUser inserts a user (and removes it, with its sessions, when the test
// ends) with the given email verification state.
func newUser(t *testing.T, pool *pgxpool.Pool, verified bool) db.User {
	t.Helper()
	ctx := context.Background()
	q := db.New(pool)
	id := uuid.Must(uuid.NewV7())
	user, err := q.CreateUser(ctx, db.CreateUserParams{
		ID:          id,
		Email:       fmt.Sprintf("mw-%s@example.com", id),
		DisplayName: "Middleware Test",
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", user.ID) })
	if verified {
		if err := q.SetEmailVerified(ctx, user.ID); err != nil {
			t.Fatalf("SetEmailVerified: %v", err)
		}
		user.EmailVerified = true
	}
	return user
}

// newSession inserts a session (refresh token row) for the user that expires
// after ttl; a negative ttl makes it already expired.
func newSession(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, ttl time.Duration) uuid.UUID {
	t.Helper()
	_, hashed, err := auth.GenerateRefreshToken()
	if err != nil {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	sessionID := uuid.Must(uuid.NewV7())
	if _, err := db.New(pool).InsertRefreshToken(context.Background(), db.InsertRefreshTokenParams{
		ID: sessionID, UserID: userID, TokenHash: hashed,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(ttl), Valid: true},
	}); err != nil {
		t.Fatalf("InsertRefreshToken: %v", err)
	}
	return sessionID
}

func TestAuthMiddlewareSession(t *testing.T) {
	t.Parallel()
	pool := testDB(t)
	q := db.New(pool)

	user := newUser(t, pool, true)
	other := newUser(t, pool, true)
	liveSession := newSession(t, pool, user.ID, time.Hour)
	revokedSession := newSession(t, pool, user.ID, time.Hour)
	if err := q.RevokeRefreshToken(context.Background(), revokedSession); err != nil {
		t.Fatalf("RevokeRefreshToken: %v", err)
	}
	expiredSession := newSession(t, pool, user.ID, -time.Minute)
	otherUsersSession := newSession(t, pool, other.ID, time.Hour)

	var handlerRan bool
	protected := middleware.Authenticate(q, authTestSecret)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlerRan = true
			got, ok := middleware.UserFromContext(r.Context())
			if !ok || got.ID != user.ID {
				t.Errorf("user in context: got %v (ok=%v), want %v", got.ID, ok, user.ID)
			}
			if sid, ok := middleware.SessionIDFromContext(r.Context()); !ok || sid != liveSession {
				t.Errorf("session id in context: got %v, want %v", sid, liveSession)
			}
			w.WriteHeader(http.StatusOK)
		}),
	)

	cases := []struct {
		name     string
		scheme   string
		session  uuid.UUID
		wantCode int
	}{
		{name: "valid bearer passes through", scheme: "Bearer", session: liveSession, wantCode: http.StatusOK},
		{name: "scheme is case-insensitive", scheme: "bearer", session: liveSession, wantCode: http.StatusOK},
		{name: "unknown session", scheme: "Bearer", session: uuid.New(), wantCode: http.StatusUnauthorized},
		{name: "revoked session", scheme: "Bearer", session: revokedSession, wantCode: http.StatusUnauthorized},
		{name: "expired session row", scheme: "Bearer", session: expiredSession, wantCode: http.StatusUnauthorized},
		{name: "session of a different user", scheme: "Bearer", session: otherUsersSession, wantCode: http.StatusUnauthorized},
	}

	// Subtests run one after another: the handler closure records into
	// handlerRan.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handlerRan = false
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", tc.scheme+" "+makeTestToken(t, user.ID, tc.session, 15*time.Minute))
			rr := httptest.NewRecorder()
			protected.ServeHTTP(rr, req)

			if rr.Code != tc.wantCode {
				t.Fatalf("status: got %d, want %d", rr.Code, tc.wantCode)
			}
			if tc.wantCode == http.StatusOK {
				if !handlerRan {
					t.Error("protected handler did not run for a live session")
				}
				return
			}
			if handlerRan {
				t.Error("protected handler ran for a session that is not live")
			}
			if got := errorCode(t, rr); got != "unauthenticated" {
				t.Errorf("error code: got %q, want %q", got, "unauthenticated")
			}
			if rr.Header().Get("WWW-Authenticate") == "" {
				t.Error("expected WWW-Authenticate header on 401")
			}
		})
	}
}

func TestRequireEmailVerified(t *testing.T) {
	t.Parallel()
	pool := testDB(t)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := middleware.Authenticate(db.New(pool), authTestSecret)(middleware.RequireEmailVerified(ok))

	for _, verified := range []bool{true, false} {
		user := newUser(t, pool, verified)
		sessionID := newSession(t, pool, user.ID, time.Hour)

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+makeTestToken(t, user.ID, sessionID, time.Minute))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		want := http.StatusOK
		if !verified {
			want = http.StatusForbidden
		}
		if rr.Code != want {
			t.Errorf("verified=%v: got %d, want %d", verified, rr.Code, want)
		}
	}
}
