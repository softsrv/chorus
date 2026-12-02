package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// rollbackTransaction is deferred immediately after Begin. Commit or an
// earlier rollback closes the transaction; anything else needs reporting,
// but cleanup must not replace the service operation's outcome.
func rollbackTransaction(ctx context.Context, tx interface{ Rollback(context.Context) error }) {
	if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		slog.LogAttrs(ctx, slog.LevelError, "transaction rollback failed", slog.Any("error", err))
	}
}
