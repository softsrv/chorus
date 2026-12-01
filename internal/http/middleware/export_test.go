package middleware

import (
	"net/http"
	"time"
)

// SetRateLimitTestSlot replaces the real slot for r with a test value.
func SetRateLimitTestSlot(rl *RateLimiter, r *http.Request, value any) {
	rl.store.Store(rl.keyFunc(r), value)
}

// ExpireWindow replaces the entry r is keyed to with one whose window has
// already expired and whose budget is fully spent, so a test can force a
// window reset deterministically instead of sleeping past a short window.
func ExpireWindow(rl *RateLimiter, r *http.Request) {
	e := &entry{expiresAt: time.Now().Add(-time.Second)}
	e.count.Store(rl.limit)
	rl.store.Store(rl.keyFunc(r), e)
}

// SetNilRateLimitTestSlot stores a boxed typed nil, distinct from a nil interface.
func SetNilRateLimitTestSlot(rl *RateLimiter, r *http.Request) {
	SetRateLimitTestSlot(rl, r, (*entry)(nil))
}

// SweepRateLimitTestSlots invokes the same pass as the background ticker.
func SweepRateLimitTestSlots(rl *RateLimiter, now time.Time) {
	rl.sweepOnce(now)
}

// HasRateLimitTestSlot reports whether a request's slot is present.
func HasRateLimitTestSlot(rl *RateLimiter, r *http.Request) bool {
	_, ok := rl.store.Load(rl.keyFunc(r))
	return ok
}
