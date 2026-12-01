package handlers

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// DBPinger is satisfied by *pgxpool.Pool.
type DBPinger interface {
	Ping(ctx context.Context) error
}

// HandleLiveness always returns 200 OK. Used for container liveness probes.
func HandleLiveness(w http.ResponseWriter, r *http.Request) {
	writeHealth(r.Context(), w, http.StatusOK, map[string]string{"status": "ok"})
}

// HandleReadiness pings the database. Returns 503 if unreachable.
func HandleReadiness(pool DBPinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		if err := pool.Ping(ctx); err != nil {
			slog.LogAttrs(r.Context(), slog.LevelError, "readiness: database ping failed", slog.Any("error", err))
			writeHealth(r.Context(), w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "database unreachable"})
			return
		}
		writeHealth(r.Context(), w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func writeHealth(ctx context.Context, w http.ResponseWriter, status int, body map[string]string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// The status is already committed; do not attempt a second response.
		slog.LogAttrs(ctx, slog.LevelError, "write health response failed", slog.Int("status", status), slog.Any("error", err))
	}
}
