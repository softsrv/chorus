//go:build integration

package app_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

func TestIntegration_ComboQuestDeleteRace(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	q := db.New(pool)
	base := &comboWorld{
		ctx: t.Context(), pool: pool, q: q,
		quests: app.NewQuestService(q, pool), combos: app.NewComboService(q, pool),
		admin: registerVerified(t, pool, testAuthService(t, pool, mailer), mailer, "comborace").User.ID,
	}

	for _, operation := range []string{"Create", "Update"} {
		t.Run(operation, func(t *testing.T) {
			w := newComboWorld(t, base, "Combo race "+operation)
			valid := w.chore("First proposed chore", 5)
			// The deleted quest must not be an old link: the concurrent delete
			// would otherwise cascade into a row locked by Update.
			deleted := w.chore("Second proposed chore", 5)
			var comboID uuid.UUID
			if operation == "Update" {
				oldA := w.chore("First original chore", 5)
				oldB := w.chore("Second original chore", 5)
				comboID = w.combo("Original combo", 10, oldA, oldB)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			beforeCombos, beforeLinks := readComboRaceState(t, ctx, q, w.h.ID)
			if operation == "Create" && (len(beforeCombos) != 0 || len(beforeLinks) != 0) {
				t.Fatal("expected an empty household before Create")
			}
			if operation == "Update" && (len(beforeCombos) != 1 || len(beforeLinks) != 2) {
				t.Fatal("expected the original combo with two links before Update")
			}

			race := &comboQuestDeleteRace{pool: pool, householdID: w.h.ID, questID: deleted}
			svc := app.NewComboService(q, race)
			in := app.ComboInput{Name: "Proposed combo", BonusPoints: num(20), QuestIDs: []uuid.UUID{valid, deleted}}
			var err error
			if operation == "Create" {
				_, err = svc.Create(ctx, w.admin, w.h.ID, in, "")
			} else {
				_, err = svc.Update(ctx, w.admin, w.h.ID, comboID, in, "")
			}

			if race.linksInserted != 1 {
				t.Errorf("successful inserts before the FK failure = %d, want 1", race.linksInserted)
			}
			var pgErr *pgconn.PgError
			if !errors.As(race.failedInsert, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "combo_quests_household_id_quest_id_fkey" {
				t.Errorf("failed insert = %v, want PostgreSQL's quest-side FK violation", race.failedInsert)
			}
			if !errors.Is(err, app.ErrNotFound) {
				t.Errorf("%s error = %v, want ErrNotFound", operation, err)
			}
			afterCombos, afterLinks := readComboRaceState(t, ctx, q, w.h.ID)
			if !reflect.DeepEqual(afterCombos, beforeCombos) {
				t.Errorf("combo rows after rollback = %+v, want %+v", afterCombos, beforeCombos)
			}
			if !slices.Equal(afterLinks, beforeLinks) {
				t.Errorf("combo links after rollback = %+v, want %+v", afterLinks, beforeLinks)
			}
		})
	}
}

func readComboRaceState(t *testing.T, ctx context.Context, q *db.Queries, householdID uuid.UUID) ([]db.Combo, []db.ListHouseholdComboQuestsRow) {
	t.Helper()
	combos, err := q.ListHouseholdCombos(ctx, householdID)
	if err != nil {
		t.Fatalf("list combo rows: %v", err)
	}
	links, err := q.ListHouseholdComboQuests(ctx, householdID)
	if err != nil {
		t.Fatalf("list combo links: %v", err)
	}
	return combos, links
}

// comboQuestDeleteRace deletes the second proposed quest on a separate
// connection, while the combo transaction is still open. Waiting for the
// autocommit DELETE makes the interleaving deterministic without sleeps.
type comboQuestDeleteRace struct {
	pool          *pgxpool.Pool
	householdID   uuid.UUID
	questID       uuid.UUID
	linksInserted int
	failedInsert  error
}

func (r *comboQuestDeleteRace) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &comboQuestDeleteTx{Tx: tx, race: r}, nil
}

type comboQuestDeleteTx struct {
	pgx.Tx
	race *comboQuestDeleteRace
}

func (tx *comboQuestDeleteTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if !strings.HasPrefix(sql, "-- name: InsertComboQuest :exec") {
		return tx.Tx.Exec(ctx, sql, args...)
	}

	r := tx.race
	questID, ok := args[2].(uuid.UUID)
	if !ok {
		return pgconn.CommandTag{}, fmt.Errorf("unexpected combo quest insert ID type %T", args[2])
	}
	if questID != r.questID {
		tag, err := tx.Tx.Exec(ctx, sql, args...)
		if err == nil {
			r.linksInserted++
		}
		return tag, err
	}
	if r.linksInserted != 1 {
		return pgconn.CommandTag{}, fmt.Errorf("expected one successful combo quest insert before the delete, got %d", r.linksInserted)
	}
	deleted, err := r.pool.Exec(ctx, `DELETE FROM household_quests WHERE household_id = $1 AND id = $2`, r.householdID, r.questID)
	if err != nil {
		return pgconn.CommandTag{}, fmt.Errorf("delete quest from separate connection: %w", err)
	}
	if deleted.RowsAffected() != 1 {
		return pgconn.CommandTag{}, fmt.Errorf("deleted %d quests, want 1", deleted.RowsAffected())
	}
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	r.failedInsert = err
	return tag, err
}
