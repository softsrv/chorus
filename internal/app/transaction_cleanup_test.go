package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type rollbackFunc func(context.Context) error

func (f rollbackFunc) Rollback(ctx context.Context) error { return f(ctx) }

func TestRollbackTransaction(t *testing.T) {
	serviceErr := errors.New("operation was refused")
	rollbackErr := errors.New("connection dropped during rollback")
	for _, tc := range []struct {
		name         string
		cleanupErr   error
		operationErr error
	}{
		{name: "success", operationErr: serviceErr},
		{name: "already committed", cleanupErr: pgx.ErrTxClosed},
		{name: "wrapped transaction closed", cleanupErr: fmt.Errorf("cleanup: %w", pgx.ErrTxClosed)},
		{name: "failed cleanup after service error", cleanupErr: rollbackErr, operationErr: serviceErr},
		{name: "failed cleanup after success", cleanupErr: rollbackErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			ctx := t.Context()
			calls := 0
			tx := rollbackFunc(func(got context.Context) error {
				calls++
				if got != ctx {
					t.Error("rollback did not receive the operation context")
				}
				return tc.cleanupErr
			})
			operation := func() error {
				defer rollbackTransaction(ctx, tx)
				return tc.operationErr
			}
			if err := operation(); err != tc.operationErr {
				t.Errorf("operation error = %v, want %v", err, tc.operationErr)
			}
			if calls != 1 {
				t.Errorf("rollbacks = %d, want 1", calls)
			}
			got := logs.String()
			if tc.cleanupErr == rollbackErr {
				if !strings.Contains(got, "transaction rollback failed") || !strings.Contains(got, rollbackErr.Error()) {
					t.Errorf("missing rollback cause in diagnostic: %s", got)
				}
			} else if got != "" {
				t.Errorf("expected quiet cleanup, got %s", got)
			}
		})
	}
}
