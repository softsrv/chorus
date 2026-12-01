package middleware

import (
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/softsrv/chorus/internal/http/respond"
)

// Recover turns a panic in a handler into a logged 500 response instead of a
// dropped connection. http.ErrAbortHandler is re-panicked so net/http can
// abort the response as intended.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler { // net/http recognizes this sentinel by identity.
				panic(rec) //nolint:forbidigo // net/http must receive the exact abort sentinel.
			}
			slog.LogAttrs(r.Context(), slog.LevelError, "panic in handler",
				slog.Any("panic", rec),
				slog.String("stack", string(debug.Stack())),
			)
			respond.Error(r.Context(), w, http.StatusInternalServerError, "internal_error", "Something went wrong.")
		}()
		next.ServeHTTP(w, r)
	})
}
