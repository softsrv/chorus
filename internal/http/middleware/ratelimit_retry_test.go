package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterRetryBudget(t *testing.T) {
	// This test owns the process-wide logger until all its serial subtests finish.
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(RequestIDLogHandler(slog.NewJSONHandler(&logs, nil))))
	t.Cleanup(func() { slog.SetDefault(previous) })

	assertRefusal := func(t *testing.T, rr *httptest.ResponseRecorder, status int, code, retryAfter string) {
		t.Helper()
		if rr.Code != status || rr.Header().Get("Retry-After") != retryAfter {
			t.Errorf("got status %d with Retry-After %q, want %d with %q", rr.Code, rr.Header().Get("Retry-After"), status, retryAfter)
		}
		var body struct{ Error struct{ Code string } }
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if body.Error.Code != code {
			t.Errorf("got error code %q, want %q", body.Error.Code, code)
		}
	}

	const exhaustionMessage = "rate limiter: slot replacement budget exhausted"
	for _, wrapper := range []struct {
		name   string
		wrap   func(*RateLimiter, http.Handler) http.Handler
		refund bool
	}{
		{"Middleware", (*RateLimiter).Middleware, false},
		{"FailuresOnly", (*RateLimiter).FailuresOnly, true},
	} {
		t.Run(wrapper.name, func(t *testing.T) {
			setup := func(t *testing.T) (*RateLimiter, *http.Request, func() *httptest.ResponseRecorder, *int) {
				logs.Reset()
				rl := NewRateLimiter(t.Context(), 1, time.Minute, func(r *http.Request) string { return r.URL.Path })
				req := httptest.NewRequest(http.MethodPost, "/limited", nil)
				ExpireWindow(rl, req)
				calls := 0
				h := RequestID(wrapper.wrap(rl, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls++
					w.WriteHeader(http.StatusNoContent)
				})))
				return rl, req, func() *httptest.ResponseRecorder {
					rr := httptest.NewRecorder()
					h.ServeHTTP(rr, req)
					return rr
				}, &calls
			}

			t.Run("four conflicts refuse without a fifth attempt", func(t *testing.T) {
				rl, req, serve, calls := setup(t)
				attempts := 0
				rl.beforeSlotCAS = func() {
					attempts++
					// Replace the pointer after Load, so the real CAS loses. A fifth
					// CAS would be uncontested and open a fresh window under quota.
					if attempts <= 4 {
						ExpireWindow(rl, req)
					}
				}

				rr := serve()
				if attempts != 4 || *calls != 0 {
					t.Errorf("got %d CAS attempts and %d downstream calls, want 4 and 0", attempts, *calls)
				}
				assertRefusal(t, rr, http.StatusTooManyRequests, "rate_limited", "1")

				var warning struct {
					Level     string `json:"level"`
					Message   string `json:"msg"`
					RequestID string `json:"request_id"`
				}
				decoder := json.NewDecoder(&logs)
				if err := decoder.Decode(&warning); err != nil {
					t.Fatalf("decode exhaustion warning: %v", err)
				}
				if id := rr.Header().Get("X-Request-ID"); warning.Level != "WARN" || warning.Message != exhaustionMessage || id == "" || warning.RequestID != id {
					t.Errorf("got log %+v, want exhaustion WARN with response request ID %q", warning, id)
				}
				if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
					t.Errorf("expected exactly one log record; second decode returned %v", err)
				}
			})

			t.Run("one conflict recovers", func(t *testing.T) {
				rl, req, serve, calls := setup(t)
				attempts := 0
				rl.beforeSlotCAS = func() {
					attempts++
					if attempts == 1 {
						ExpireWindow(rl, req)
					}
				}

				if rr := serve(); rr.Code != http.StatusNoContent || attempts != 2 || *calls != 1 {
					t.Fatalf("got status %d, %d CAS attempts and %d downstream calls, want 204, 2 and 1", rr.Code, attempts, *calls)
				}
				if wrapper.refund {
					if rr := serve(); rr.Code != http.StatusNoContent || attempts != 2 || *calls != 2 {
						t.Errorf("request after refund: got status %d, %d total CAS attempts and %d total downstream calls, want 204, 2 and 2", rr.Code, attempts, *calls)
					}
				}
				if bytes.Contains(logs.Bytes(), []byte(exhaustionMessage)) {
					t.Errorf("unexpected exhaustion warning after recovery: %s", logs.String())
				}
			})

			for _, invalid := range []struct {
				name  string
				value any
			}{
				{"wrong type", "invalid entry"},
				{"typed nil", (*entry)(nil)},
			} {
				t.Run(invalid.name+" after conflict is refused", func(t *testing.T) {
					rl, req, serve, calls := setup(t)
					attempts := 0
					rl.beforeSlotCAS = func() {
						attempts++
						if attempts == 1 {
							SetRateLimitTestSlot(rl, req, invalid.value)
						}
					}

					assertRefusal(t, serve(), http.StatusInternalServerError, "internal_error", "")
					if attempts != 1 || *calls != 0 {
						t.Errorf("got %d CAS attempts and %d downstream calls, want 1 and 0", attempts, *calls)
					}
					if got, loaded := rl.store.Load(rl.keyFunc(req)); !loaded || got != invalid.value {
						t.Error("refusal must leave the invalid slot in place")
					}
				})
			}
		})
	}
}
