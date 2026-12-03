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
// streak_run_count out of the INSERT, as the binary before 000027 does
// (a legacy completion: no saved count).
type completionSeed struct {
	id          uuid.UUID
	doneAt      time.Time
	status      string
	streakCount int
	runCount    *int
}

type legacyWorld struct {
	t                 *testing.T
	ctx               context.Context
	pool              *pgxpool.Pool
	hh, quest, member uuid.UUID
	// current is set once the migrations after 000027 are applied.
	current bool
}

// newLegacyWorld is a scratch schema migrated through version through, with
// a UTC household, a daily quest worth a streak bonus and one member.
func newLegacyWorld(t *testing.T, through int, name string) *legacyWorld {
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
	w := &legacyWorld{t: t, ctx: context.Background(), pool: pool,
		hh: uuid.New(), quest: uuid.New(), member: uuid.New()}
	w.exec("household", `INSERT INTO households (id, name, timezone) VALUES ($1, 'Legacy', 'UTC')`, w.hh)
	w.exec("quest", `INSERT INTO household_quests (id, household_id, name, points, repeat_days, streak_bonus) VALUES ($1, $2, 'Dishes', 1, 1, 5)`, w.quest, w.hh)
	w.exec("member", `INSERT INTO family_members (id, household_id, name, points) VALUES ($1, $2, 'Maya', 0)`, w.member, w.hh)
	return w
}

func (w *legacyWorld) migrate27() {
	w.t.Helper()
	for _, p := range loadMigrationPairs(w.t) {
		if p.version == 27 {
			applyUps(w.t, w.pool, []migrationPair{p})
		}
	}
}

func (w *legacyWorld) exec(what, sql string, args ...any) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, sql, args...); err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

func (w *legacyWorld) day(n int) time.Time {
	return time.Date(2030, 3, 8+n, 10, 0, 0, 0, time.UTC)
}

// insert writes a completion the way the binary before 000027 does when
// runCount is nil (no streak_run_count column), else the way the new one does.
func (w *legacyWorld) insert(c completionSeed) {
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

func (w *legacyWorld) setStreak(count int, lastDone time.Time) {
	w.t.Helper()
	w.exec("streak row", `INSERT INTO member_quest_streaks (household_id, member_id, quest_id, count, last_done_at, expires_at)
		VALUES ($1, $2, $3, $4, $5, quest_streak_expires_at($5, 'UTC', 1))
		ON CONFLICT (member_id, quest_id) DO UPDATE SET count = EXCLUDED.count, last_done_at = EXCLUDED.last_done_at, expires_at = EXCLUDED.expires_at`,
		w.hh, w.member, w.quest, count, lastDone)
}

// counts returns a completion's streak_count and streak_run_count (-1 for NULL).
func (w *legacyWorld) counts(id uuid.UUID) (streak, run int) {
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

func (w *legacyWorld) streakCount() (int, bool) {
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
func (w *legacyWorld) reject(id uuid.UUID) {
	w.t.Helper()
	w.exec("reject", `UPDATE quest_completions SET status = 'rejected' WHERE id = $1`, id)
	if err := db.New(w.pool).RecomputeMemberQuestStreak(w.ctx, db.RecomputeMemberQuestStreakParams{
		HouseholdID: w.hh, MemberID: w.member, QuestID: w.quest, CompletionID: id,
	}); err != nil {
		w.t.Fatalf("recompute streak: %v", err)
	}
}

func intp(n int) *int { return &n }

// migrateCurrent applies every migration after 000027, once: MarkQuestDone is
// today's query, and reads columns later migrations added (000031's event
// dates). The streak rules under test are 000027's and unchanged by them.
func (w *legacyWorld) migrateCurrent() {
	w.t.Helper()
	if w.current {
		return
	}
	for _, p := range loadMigrationPairs(w.t) {
		if p.version > 27 {
			applyUps(w.t, w.pool, []migrationPair{p})
		}
	}
	w.current = true
}

func (w *legacyWorld) markDone() uuid.UUID {
	w.t.Helper()
	w.migrateCurrent()
	w.exec("hold quest", `UPDATE household_quests SET claimed_by = $2, claimed_at = NOW(), claim_expires_at = NOW() + interval '1 hour' WHERE id = $1`, w.quest, w.member)
	id := uuid.New()
	if _, err := db.New(w.pool).MarkQuestDone(w.ctx, db.MarkQuestDoneParams{HouseholdID: w.hh, ID: w.quest, MemberID: w.member, CompletionID: id}); err != nil {
		w.t.Fatalf("mark done: %v", err)
	}
	return id
}

func (w *legacyWorld) wantStreak(when string, want int) {
	w.t.Helper()
	if n, ok := w.streakCount(); !ok || n != want {
		w.t.Fatalf("%s: streak %d (found %v), want %d", when, n, ok, want)
	}
}

func (w *legacyWorld) wantCounts(name string, id uuid.UUID, wantSnap, wantRun int) {
	w.t.Helper()
	if s, r := w.counts(id); s != wantSnap || r != wantRun {
		w.t.Errorf("%s: streak_count %d, streak_run_count %d; want %d, %d (-1 is NULL)", name, s, r, wantSnap, wantRun)
	}
}

// TestIntegration_StreakRunCountLegacyStaysNull proves 000027 saves counts
// for new data only: every completion recorded before it keeps
// streak_run_count NULL (no backfill, whatever its status or snapshot), the
// compatibility trigger and its function do not exist, and an insert that
// omits the column stays NULL.
func TestIntegration_StreakRunCountLegacyStaysNull(t *testing.T) {
	w := newLegacyWorld(t, 26, "v000027_legacy_null_test")
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	w.insert(completionSeed{id: a, doneAt: w.day(0), status: "rejected", streakCount: 1})
	w.insert(completionSeed{id: b, doneAt: w.day(1), status: "approved", streakCount: 2})
	w.insert(completionSeed{id: c, doneAt: w.day(2), status: "pending", streakCount: 3})
	old := uuid.New()
	w.exec("pre-streak completion", `INSERT INTO quest_completions (id, household_id, quest_id, member_id, done_at, status, approved_at)
		VALUES ($1, $2, $3, $4, $5, 'approved', $5)`, old, w.hh, w.quest, w.member, w.day(-30))

	w.migrate27()

	w.wantCounts("rejected A", a, 1, -1)
	w.wantCounts("approved B", b, 2, -1)
	w.wantCounts("pending C", c, 3, -1)
	w.wantCounts("completion before streaks", old, -1, -1)

	var triggers int
	var fn bool
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'quest_completions'::regclass AND NOT tgisinternal`).Scan(&triggers); err != nil {
		t.Fatalf("read triggers: %v", err)
	}
	if err := w.pool.QueryRow(w.ctx, `SELECT to_regprocedure('quest_completions_keep_run_count()') IS NOT NULL`).Scan(&fn); err != nil {
		t.Fatalf("read function: %v", err)
	}
	if triggers != 0 || fn {
		t.Errorf("compatibility trigger or function remains: %d trigger(s) on quest_completions, function exists %v; want none", triggers, fn)
	}

	// An old-binary insert (no streak_run_count) is not filled in.
	d := uuid.New()
	w.insert(completionSeed{id: d, doneAt: w.day(3), status: "pending", streakCount: 4})
	w.wantCounts("insert omitting streak_run_count", d, 4, -1)
}

// TestIntegration_StreakRunCountCadenceChange is the reviewer's scenario: a
// UTC daily quest, A approved on day 0 and B on day 4 (B starts a run at 1,
// the window after A ended at day 3), C marked done on day 6 (2) and
// rejected. repeat_days was 2 while 000027 ran and 1 again afterwards. The
// legacy history is replayed as main does with today's settings: the streak is
// 1 after the reject, not the 2 a backfill made under repeat_days 2 would
// have saved, and no completion gains a saved count.
func TestIntegration_StreakRunCountCadenceChange(t *testing.T) {
	w := newLegacyWorld(t, 26, "v000027_cadence_test")
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	w.insert(completionSeed{id: a, doneAt: w.day(0), status: "approved", streakCount: 1})
	w.insert(completionSeed{id: b, doneAt: w.day(4), status: "approved", streakCount: 1})
	w.insert(completionSeed{id: c, doneAt: w.day(6), status: "pending", streakCount: 2})
	w.setStreak(2, w.day(6))

	w.exec("cadence 2", `UPDATE household_quests SET repeat_days = 2 WHERE id = $1`, w.quest)
	w.migrate27()
	w.exec("cadence 1", `UPDATE household_quests SET repeat_days = 1 WHERE id = $1`, w.quest)

	w.reject(c)
	w.wantStreak("after rejecting C", 1)
	w.wantCounts("approved A", a, 1, -1)
	w.wantCounts("approved B", b, 1, -1)
}

// TestIntegration_StreakRunCountStaleSnapshot: A, B, C were marked done on
// three days running; B was approved with its snapshot 2 and A was rejected,
// which main's reject answered by rewriting the pending C to 2. Rejecting C
// replays the legacy history as main does: B is the only survivor, so the
// streak is 1 and B's stale snapshot is not read as a live count and is not
// rewritten. The next timely mark-done is 2 and saves its count.
func TestIntegration_StreakRunCountStaleSnapshot(t *testing.T) {
	w := newLegacyWorld(t, 26, "v000027_stale_test")
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	w.insert(completionSeed{id: a, doneAt: w.day(0), status: "rejected", streakCount: 1})
	w.insert(completionSeed{id: b, doneAt: w.day(1), status: "approved", streakCount: 2})
	w.insert(completionSeed{id: c, doneAt: w.day(2), status: "pending", streakCount: 2})
	w.setStreak(2, w.day(2))
	w.migrate27()

	w.reject(c)
	w.wantStreak("after rejecting C", 1)
	w.wantCounts("approved B", b, 2, -1)

	next := w.markDone()
	w.wantStreak("after the next mark-done", 2)
	w.wantCounts("new completion", next, 2, 2)
}

// TestIntegration_StreakRunCountMixedChain: legacy A (day 0, 1) and B (day 1,
// 2, both approved) are followed, after 000027, by new C (day 2) and D (day 3)
// with saved counts 3 and 4. Rejecting D keeps C's saved 3 as the base;
// rejecting C steps the legacy part by main's replay (A 1, B 2) and D from it
// (3); rejecting the legacy B leaves A's replayed 1 and steps C and D from it
// (2, 3), and legacy A and the approved snapshots are untouched.
func TestIntegration_StreakRunCountMixedChain(t *testing.T) {
	seed := func(t *testing.T, name string) (w *legacyWorld, a, b, c, d uuid.UUID) {
		w = newLegacyWorld(t, 26, "v000027_mixed_"+name)
		a, b, c, d = uuid.New(), uuid.New(), uuid.New(), uuid.New()
		w.insert(completionSeed{id: a, doneAt: w.day(0), status: "approved", streakCount: 1})
		w.insert(completionSeed{id: b, doneAt: w.day(1), status: "pending", streakCount: 2})
		w.migrate27()
		w.insert(completionSeed{id: c, doneAt: w.day(2), status: "pending", streakCount: 3, runCount: intp(3)})
		w.insert(completionSeed{id: d, doneAt: w.day(3), status: "pending", streakCount: 4, runCount: intp(4)})
		w.setStreak(4, w.day(3))
		return w, a, b, c, d
	}

	t.Run("reject the last new one", func(t *testing.T) {
		w, a, b, c, d := seed(t, "last")
		w.reject(d)
		w.wantStreak("after rejecting D", 3)
		w.wantCounts("A", a, 1, -1)
		w.wantCounts("B", b, 2, -1)
		w.wantCounts("C", c, 3, 3)
	})
	t.Run("reject the first new one", func(t *testing.T) {
		w, a, b, c, d := seed(t, "first")
		w.reject(c)
		w.wantStreak("after rejecting C", 3)
		w.wantCounts("A", a, 1, -1)
		w.wantCounts("B", b, 2, -1)
		w.wantCounts("D", d, 3, 3)
	})
	t.Run("reject a legacy one", func(t *testing.T) {
		w, a, b, c, d := seed(t, "legacy")
		w.reject(b)
		w.wantStreak("after rejecting B", 3)
		w.wantCounts("A", a, 1, -1)
		w.wantCounts("C", c, 2, 2)
		w.wantCounts("D", d, 3, 3)
	})
}
