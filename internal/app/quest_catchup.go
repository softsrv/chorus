package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

// catchUpHousehold brings one household's quests up to date at now before a
// request reads them or a member accepts one: when a schedule is due it runs
// the household's midnight pass (rolloverHousehold, which also returns held
// quests past their deadline to the pool); otherwise, when a hold has run
// past its deadline, it applies the end-of-day rule to the household alone
// (expireHouseholdClaims). With nothing due it is one indexed read and
// writes nothing.
//
// This is what keeps a household current; RunQuestExpiry and
// RunQuestRollover are the hourly backstop for households nobody opens. So
// the server needs no clock-driven work for a household to be right when
// someone looks at it, and an idle server leaves the database idle.
//
// The caller has already checked that the user belongs to the household, so
// a request can only ever catch up its own household. Both writes re-check
// under their locks, so catching up concurrently with another request, the
// backstop or a schedule made for today never assigns or releases twice.
func catchUpHousehold(ctx context.Context, q *db.Queries, pool pgxBeginner, householdID uuid.UUID, now time.Time) error {
	state, err := q.GetHouseholdCatchUp(ctx, db.GetHouseholdCatchUpParams{
		Now: pgtype.Timestamptz{Time: now, Valid: true}, HouseholdID: householdID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get household catch-up: %w", err)
	}
	if state.RolloverDue {
		if _, err := rolloverHousehold(ctx, q, pool, householdID, now); err != nil {
			return fmt.Errorf("roll over: %w", err)
		}
		return nil
	}
	if state.ClaimsLapsed {
		return expireHouseholdClaims(ctx, q, pool, householdID, now)
	}
	return nil
}

// expireHouseholdClaims applies the end-of-day rule (INT-0176) to one
// household at now, in one transaction: every member row of the household is
// locked in id order before any quest row (member first, as Accept,
// lockQuestMembers and FamilyService.Remove lock), then every held quest past
// its deadline goes back to the pool exactly as the expiry sweep leaves it.
func expireHouseholdClaims(ctx context.Context, q *db.Queries, pool pgxBeginner, householdID uuid.UUID, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := q.WithTx(tx)
	if _, err := qtx.LockHouseholdMembers(ctx, householdID); err != nil {
		return fmt.Errorf("lock members: %w", err)
	}
	if _, err := qtx.ExpireHouseholdQuestClaims(ctx, db.ExpireHouseholdQuestClaimsParams{
		HouseholdID: householdID, Now: pgtype.Timestamptz{Time: now, Valid: true},
	}); err != nil {
		return fmt.Errorf("expire quest claims: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// catchUp runs catchUpHousehold for a request. A failure is logged and the
// request goes on: done and share already refuse a hold past its deadline
// themselves, and the backstop retries, so a failed catch-up can only show a
// stale hold, never let one be used.
func catchUp(ctx context.Context, q *db.Queries, pool pgxBeginner, householdID uuid.UUID) {
	if err := catchUpHousehold(ctx, q, pool, householdID, time.Now()); err != nil {
		if ctx.Err() != nil {
			return
		}
		slog.LogAttrs(ctx, slog.LevelError, "quest catch-up", slog.Any("household_id", householdID), slog.Any("error", err))
	}
}
