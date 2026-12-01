//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/db"
)

// completionSeed is one quest_completions row to insert; runCount nil leaves
// streak_run_count out of the INSERT, as the binary before 000027 does.
type completionSeed struct {
	id          uuid.UUID
	doneAt      time.Time
	status      string
	streakCount int
	runCount    *int
}

type backfillWorld struct {
	t                 *testing.T
	ctx               context.Context
	pool              *pgxpool.Pool
	hh, quest, member uuid.UUID
}

// newBackfillWorld is a scratch schema migrated through version through, with
// a UTC household, a daily quest worth a streak bonus and one member.
func newBackfillWorld(t *testing.T, through int, name string) *backfillWorld {
	t.Helper()
	admin := testDB(t)
	pairs := loadMigrationPairs(t)
	idx := -1
	for i, p := range pairs {
		if p.version == through {
			idx = i
		}
	}
	if idx == -1 {
		t.Fatalf("migration %06d not found", through)
	}
	pool := scratchSchema(t, admin, scratchSchemaPrefix+name)
	applyUps(t, pool, pairs[:idx+1])
	w := &backfillWorld{t: t, ctx: context.Background(), pool: pool,
		hh: uuid.New(), quest: uuid.New(), member: uuid.New()}
	w.exec("household", `INSERT INTO households (id, name, timezone) VALUES ($1, 'Backfill', 'UTC')`, w.hh)
	w.exec("quest", `INSERT INTO household_quests (id, household_id, name, points, repeat_days, streak_bonus) VALUES ($1, $2, 'Dishes', 1, 1, 5)`, w.quest, w.hh)
	w.exec("member", `INSERT INTO family_members (id, household_id, name, points) VALUES ($1, $2, 'Maya', 0)`, w.member, w.hh)
	return w
}

func (w *backfillWorld) exec(what, sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, sql, args...); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

func (w *backfillWorld) day(n int) time.Time {
	return time.Date(2030, 3, 8+n, 10, 0, 0, 0, time.UTC)
}

// insert writes a completion the way the binary before 000027 does when
// runCount is nil (no streak_run_count column), else the way the new one does.
func (w *backfillWorld) insert(c completionSeed) {
	w.t.Helper()
	var approvedAt *time.Time
	if c.status == "approved" {
		a := c.doneAt
		approvedAt = &a
	}
	if c.runCount == nil {
		w.exec("insert completion", `INSERT INTO quest_completions (id, household_id, quest_id, member_id, done_at, status, approved_at, streak_count)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.id, w.hh, w.quest, w.member, c.doneAt, c.status, approvedAt, c.streakCount)
		return
	}
	w.exec("insert completion", `INSERT INTO quest_completions (id, household_id, quest_id, member_id, done_at, status, approved_at, streak_count, streak_run_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, c.id, w.hh, w.quest, w.member, c.doneAt, c.status, approvedAt, c.streakCount, *c.runCount)
}

func (w *backfillWorld) setStreak(count int, lastDone time.Time) {
	w.t.Helper()
	w.exec("streak row", `INSERT INTO member_quest_streaks (household_id, member_id, quest_id, count, last_done_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, quest_streak_expires_at($5, 'UTC', 1))
		ON CONFLICT (member_id, quest_id) DO UPDATE SET count = EXCLUDED.count, last_done_at = EXCLUDED.last_done_at, expires_at = EXCLUDED.expires_at`,
		w.hh, w.member, w.quest, count, lastDone)
}

// counts returns a completion's streak_count and streak_run_count (-1 for NULL).
func (w *backfillWorld) counts(id uuid.UUID) (streak, run int) {
	w.t.Helper()
	var s, r pgtype.Int4
	if err := w.pool.QueryRow(w.ctx, `SELECT streak_count, streak_run_count FROM quest_completions WHERE id = $1`, id).Scan(&s, &r); err != nil {
		w.t.Fatalf("read counts: %v", err)
	}
	streak, run = -1, -1
	if s.Valid {
		streak = int(s.Int32)
	}
	if r.Valid {
		run = int(r.Int32)
	}
	return streak, run
}

func (w *backfillWorld) streakCount() (int, bool) {
	w.t.Helper()
	var n int
	err := w.pool.QueryRow(w.ctx, `SELECT count FROM member_quest_streaks WHERE member_id = $1 AND quest_id = $2`, w.member, w.quest).Scan(&n)
	if err != nil {
		return 0, false
	}
	return n, true
}

// reject marks a pending completion rejected and recomputes the member's
// streak, as QuestApprovalService.Reject does.
func (w *backfillWorld) reject(id uuid.UUID) {
	w.t.Helper()
	w.exec("reject", `UPDATE quest_completions SET status = 'rejected' WHERE id = $1`, id)
	if err := db.New(w.pool).RecomputeMemberQuestStreak(w.ctx, db.RecomputeMemberQuestStreakParams{
		HouseholdID: w.hh, MemberID: w.member, QuestID: w.quest, CompletionID: id,
	}); err != nil {
		w.t.Fatalf("recompute streak: %v", err)
	}
}

func intp(n int) *int { return &n }

// TestIntegration_StreakRunCountBackfill proves 000027's live-count column
// against history written before it. A, B, C were marked done on three days
// running (streak 1, 2, 3); B was approved with its award snapshot 2; A was
// rejected, and main's reject rewrote the pending C to 2 and left the streak
// row at 2. After 000027:
//   - B's live count is 1 (it is the first survivor of the chain), not its
//     stale snapshot 2, and no streak_count changed;
//   - rejecting C leaves the streak at 1, and the next timely mark-done makes
//     it 2, below the streak bonus threshold of 3, so no bonus.
func TestIntegration_StreakRunCountBackfill(t *testing.T) {
	w := newBackfillWorld(t, 26, "v000027_backfill_test")
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	w.insert(completionSeed{id: a, doneAt: w.day(0), status: "rejected", streakCount: 1})
	w.insert(completionSeed{id: b, doneAt: w.day(1), status: "approved", streakCount: 2})
	w.insert(completionSeed{id: c, doneAt: w.day(2), status: "pending", streakCount: 2})
	// A completion marked done before streaks existed has no counts.
	old := uuid.New()
	w.exec("pre-streak completion", `INSERT INTO quest_completions (id, household_id, quest_id, member_id, done_at, status, approved_at)
		VALUES ($1, $2, $3, $4, $5, 'approved', $5)`, old, w.hh, w.quest, w.member, w.day(-30))
	w.setStreak(2, w.day(2))

	for _, p := range loadMigrationPairs(t) {
		if p.version == 27 {
			applyUps(t, w.pool, []migrationPair{p})
		}
	}

	for _, tc := range []struct {
		name              string
		id                uuid.UUID
		wantSnap, wantRun int
	}{
		{"rejected A", a, 1, -1},
		{"approved B", b, 2, 1},
		{"pending C", c, 2, 2},
		{"completion before streaks", old, -1, -1},
	} {
		if s, r := w.counts(tc.id); s != tc.wantSnap || r != tc.wantRun {
			t.Errorf("%s: streak_count %d, streak_run_count %d; want %d, %d", tc.name, s, r, tc.wantSnap, tc.wantRun)
		}
	}

	w.reject(c)
	if n, ok := w.streakCount(); !ok || n != 1 {
		t.Fatalf("after rejecting C: streak %d (found %v), want 1", n, ok)
	}
	if s, r := w.counts(b); s != 2 || r != 1 {
		t.Errorf("approved B after the reject: streak_count %d, streak_run_count %d; want 2, 1", s, r)
	}

	// The next timely mark-done (the streak row's expiry is in 2030) is 2.
	w.exec("hold quest", `UPDATE household_quests SET claimed_by = $2, claimed_at = NOW(), claim_expires_at = NOW() + interval '1 hour' WHERE id = $1`, w.quest, w.member)
	next := uuid.New()
	if _, err := db.New(w.pool).MarkQuestDone(w.ctx, db.MarkQuestDoneParams{HouseholdID: w.hh, ID: w.quest, MemberID: w.member, CompletionID: next}); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	if n, _ := w.streakCount(); n != 2 {
		t.Errorf("after the next mark-done: streak %d, want 2 (no streak bonus: below 3)", n)
	}
	if s, r := w.counts(next); s != 2 || r != 2 {
		t.Errorf("new completion: streak_count %d, streak_run_count %d; want 2, 2", s, r)
	}
}

// TestIntegration_StreakRunCountOldBinary proves the rows the binary before
// 000027 writes still carry a live count, so a reject never drops a surviving
// completion: an insert that omits streak_run_count takes streak_count, an
// update of a pending row's streak_count moves it, an approved row's snapshot
// does not, and the new reject keeps the streak at the earlier row's count.
func TestIntegration_StreakRunCountOldBinary(t *testing.T) {
	w := newBackfillWorld(t, 27, "v000027_oldbinary_test")
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	w.insert(completionSeed{id: first, doneAt: w.day(0), status: "pending", streakCount: 1})
	if s, r := w.counts(first); s != 1 || r != 1 {
		t.Errorf("old-binary insert: streak_count %d, streak_run_count %d; want 1, 1", s, r)
	}
	w.insert(completionSeed{id: second, doneAt: w.day(1), status: "pending", streakCount: 2, runCount: intp(2)})
	w.setStreak(2, w.day(1))

	w.reject(second)
	if n, ok := w.streakCount(); !ok || n != 1 {
		t.Fatalf("rejecting the later completion: streak %d (found %v), want 1: the earlier completion survives", n, ok)
	}

	// An old reject rewrites pending rows' streak_count alone.
	w.insert(completionSeed{id: third, doneAt: w.day(2), status: "pending", streakCount: 2, runCount: intp(2)})
	w.exec("old-binary renumber", `UPDATE quest_completions SET streak_count = 1 WHERE id = $1`, third)
	if s, r := w.counts(third); s != 1 || r != 1 {
		t.Errorf("old-binary renumber of a pending row: streak_count %d, streak_run_count %d; want 1, 1", s, r)
	}
	w.exec("approve", `UPDATE quest_completions SET status = 'approved', approved_at = NOW() WHERE id = $1`, third)
	w.exec("snapshot edit", `UPDATE quest_completions SET streak_count = 5 WHERE id = $1`, third)
	if s, r := w.counts(third); s != 5 || r != 1 {
		t.Errorf("approved row's snapshot edit: streak_count %d, streak_run_count %d; want 5, 1", s, r)
	}
}
