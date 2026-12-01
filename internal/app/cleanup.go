package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/softsrv/chorus/internal/db"
)

// RunTokenCleanup runs the token maintenance job at startup and then daily at
// 03:00. It blocks until ctx is cancelled.
func RunTokenCleanup(ctx context.Context, q *db.Queries) {
	CleanupTokens(ctx, q)

	for {
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}

		CleanupTokens(ctx, q)
	}
}

// CleanupTokens deletes expired and stale auth tokens
// and logs the number of rows removed from each.
// Exported so tests and debug endpoints can trigger a run directly.
func CleanupTokens(ctx context.Context, q *db.Queries) {
	slog.LogAttrs(ctx, slog.LevelInfo, "running token cleanup")

	n1, err := q.DeleteExpiredRefreshTokens(ctx)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "token cleanup: delete expired refresh tokens", slog.Any("error", err))
	}
	n2, err := q.DeleteStalePasswordResetTokens(ctx)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "token cleanup: delete stale password reset tokens", slog.Any("error", err))
	}
	n3, err := q.DeleteStaleVerificationCodes(ctx)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "token cleanup: delete stale verification codes", slog.Any("error", err))
	}

	slog.LogAttrs(ctx, slog.LevelInfo, "token cleanup complete",
		slog.Int64("refresh_tokens_deleted", n1),
		slog.Int64("reset_tokens_deleted", n2),
		slog.Int64("verification_codes_deleted", n3),
	)
}
