//go:build integration

package app_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// vacWorld is one scenario's own household, admin and member (a streakWorld),
// so the only vacation present is the scenario's own. anchor is the household
// local date the world was made on, read once: every dayAt is relative to it.
type vacWorld struct {
	*streakWorld
	anchor time.Time
}

func newVacWorld(t *testing.T, prefix string) *vacWorld {
	t.Helper()
	w := newStreakWorld(t, prefix)
	now := time.Now().In(w.loc)
	return &vacWorld{streakWorld: w, anchor: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, w.loc)}
}

// dayAt is local day n of a scenario whose today is local day today, at 10:00
// in the household's zone (time is the wall clock, so day 0 lies in the past).
func (w *vacWorld) dayAt(today, n int) time.Time {
	return time.Date(w.anchor.Year(), w.anchor.Month(), w.anchor.Day()-today+n, 10, 0, 0, 0, w.loc)
}

// backdate moves a completion, and the streak it set, to doneAt: the streak
// then expires as the plain rule says it would have for a quest repeating
// every repeatDays days.
func (w *vacWorld) backdate(questID, completionID uuid.UUID, doneAt time.Time, repeatDays int) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, `UPDATE quest_completions SET done_at = $2 WHERE id = $1`, completionID, doneAt); err != nil {
		w.t.Fatalf("back-date completion: %v", err)
	}
	if _, err := w.pool.Exec(w.ctx, `UPDATE member_quest_streaks SET last_done_at = $3, expires_at = $4
		WHERE member_id = $1 AND quest_id = $2`, w.memberID, questID, doneAt, wantExpiry(doneAt, w.loc, repeatDays)); err != nil {
		w.t.Fatalf("back-date streak: %v", err)
	}
}

// vacation inserts a vacation naming members from local day startDay through
// endDay of a scenario whose today is day today, and returns its id.
func (w *vacWorld) vacation(today, startDay, endDay int, members ...uuid.UUID) uuid.UUID {
	w.t.Helper()
	id := uuid.New()
	if _, err := w.pool.Exec(w.ctx, `INSERT INTO household_vacations (id, household_id, start_date, end_date) VALUES ($1, $2, $3::date, $4::date)`,
		id, w.hID, w.dayAt(today, startDay).Format("2006-01-02"), w.dayAt(today, endDay).Format("2006-01-02")); err != nil {
		w.t.Fatalf("insert vacation: %v", err)
	}
	for _, m := range members {
		if _, err := w.pool.Exec(w.ctx, `INSERT INTO household_vacation_members (household_id, vacation_id, member_id) VALUES ($1, $2, $3)`,
			w.hID, id, m); err != nil {
			w.t.Fatalf("insert vacation member: %v", err)
		}
	}
	return id
}

// startedDay0 creates a daily quest and has the world's member mark it done on
// local day 0 of a scenario whose today is day today; it returns the quest and
// that completion.
func (w *vacWorld) startedDay0(name string, today int) (quest, completion uuid.UUID) {
	w.t.Helper()
	quest = w.quest(name, 2, 1, 5)
	completion = w.markDone(quest)
	w.backdate(quest, completion, w.dayAt(today, 0), 1)
	return quest, completion
}

func (w *vacWorld) completionStreak(id uuid.UUID) int32 {
	w.t.Helper()
	var n int32
	if err := w.pool.QueryRow(w.ctx, `SELECT streak_count FROM quest_completions WHERE id = $1`, id).Scan(&n); err != nil {
		w.t.Fatalf("read streak_count: %v", err)
	}
	return n
}

// TestIntegration_QuestStreakVacation proves the vacation rule in MarkQuestDone
// and RecomputeMemberQuestStreak against real Postgres. Every scenario has its
// own household and member, so the only vacation in play is its own. A daily
// quest is done on local day 0 and the member is on a vacation on days 2-5
// (day 0 is back-dated: time is the wall clock):
//   - a mark-done on day 6 or 7 continues the streak (count 2), day 8 with
//     nothing on 6 or 7 starts it again at 1 (the fresh window is finite), and
//     a mark-done during the vacation (days 2-5) is a plain count+1; the
//     stored expiry is always the plain rule's;
//   - a vacation naming another member does not save the member;
//   - deleting the vacation takes its protection away at once;
//   - a vacation that ended before the previous completion never extends the
//     next window, even once the quest's repeat_days grew;
//   - a reject recomputes by the same rule: the earlier counts stay as
//     mark-done stored them, later ones are stepped again, and the streak
//     ends at the last survivor's count.
func TestIntegration_QuestStreakVacation(t *testing.T) {
	for _, tc := range []struct {
		today     int
		wantCount int32
	}{{2, 2}, {3, 2}, {5, 2}, {6, 2}, {7, 2}, {8, 1}} {
		t.Run(fmt.Sprintf("mark-done on day %d", tc.today), func(t *testing.T) {
			w := newVacWorld(t, fmt.Sprintf("vacday%d", tc.today))
			quest, _ := w.startedDay0("Daily", tc.today)
			w.vacation(tc.today, 2, 5, w.memberID)
			w.markDone(quest)
			s, _ := w.streak(quest)
			if s.Count != tc.wantCount {
				t.Errorf("mark-done on day %d, vacation on days 2-5: count %d, want %d", tc.today, s.Count, tc.wantCount)
			}
			if want := wantExpiry(s.LastDoneAt.Time, w.loc, 1); !s.ExpiresAt.Time.Equal(want) {
				t.Errorf("day %d: stored expires_at %v, want the plain rule's %v", tc.today, s.ExpiresAt.Time.In(w.loc), want)
			}
		})
	}

	t.Run("another member on the household is not protected", func(t *testing.T) {
		w := newVacWorld(t, "vacother")
		other, err := app.NewFamilyService(w.q, w.pool, 4).Create(w.ctx, w.admin, w.hID, app.FamilyMemberInput{Name: "Noah", PIN: "1234"}, "")
		if err != nil {
			t.Fatalf("create second member: %v", err)
		}
		ow := &vacWorld{streakWorld: &streakWorld{}, anchor: w.anchor}
		*ow.streakWorld = *w.streakWorld
		ow.memberID = other.ID
		quest, _ := ow.startedDay0("Daily other member", 6)
		ow.vacation(6, 2, 5, w.memberID) // the first member's vacation only
		ow.markDone(quest)
		if n := ow.count(quest); n != 1 {
			t.Errorf("member not on the vacation: count %d, want 1", n)
		}
	})

	t.Run("deleting the vacation takes its protection away", func(t *testing.T) {
		w := newVacWorld(t, "vacdelete")
		quest, _ := w.startedDay0("Daily deleted vacation", 6)
		vacation := w.vacation(6, 2, 5, w.memberID)
		rows, err := w.q.DeleteVacation(w.ctx, db.DeleteVacationParams{HouseholdID: w.hID, ID: vacation})
		if err != nil || rows != 1 {
			t.Fatalf("delete vacation: %d rows, %v", rows, err)
		}
		w.markDone(quest)
		if n := w.count(quest); n != 1 {
			t.Errorf("mark-done on day 6 after the vacation was deleted: count %d, want 1", n)
		}
	})

	t.Run("a vacation before the previous completion never extends the window", func(t *testing.T) {
		// A daily quest done on day 0 (stored expiry: local midnight of day
		// 3). A vacation on days -3..-1 ended before that completion. The
		// quest then turns weekly, which would stretch the vacation's window
		// to day 14: the mark-done on day 10 must still start the streak
		// again, and so must a reject's replay.
		w := newVacWorld(t, "vacbefore")
		quest, _ := w.startedDay0("Daily then weekly", 10)
		w.vacation(10, -3, -1, w.memberID)
		if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET repeat_days = 7 WHERE id = $1`, quest); err != nil {
			t.Fatalf("make the quest weekly: %v", err)
		}
		c2 := w.markDone(quest)
		if n := w.completionStreak(c2); n != 1 {
			t.Errorf("mark-done on day 10 after a vacation that ended before day 0: count %d, want 1", n)
		}
		// The replay agrees: rejecting a later completion leaves c2's step alone.
		c3 := w.markDone(quest)
		if n := w.completionStreak(c3); n != 2 {
			t.Fatalf("second mark-done on day 10: count %d, want 2", n)
		}
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c3, ""); err != nil {
			t.Fatalf("reject: %v", err)
		}
		if n := w.count(quest); n != 1 {
			t.Errorf("streak after the reject: count %d, want 1", n)
		}
	})

	t.Run("a reject recomputes by the mark-done rule", func(t *testing.T) {
		// Day 0, then two mark-dones on day 6 (counts 2 and 3).
		w := newVacWorld(t, "vacrejectlast")
		quest, c1 := w.startedDay0("Daily reject last", 6)
		w.vacation(6, 2, 5, w.memberID)
		c2, c3 := w.markDone(quest), w.markDone(quest)
		if a, b := w.completionStreak(c2), w.completionStreak(c3); a != 2 || b != 3 {
			t.Fatalf("mark-done counts %d and %d, want 2 and 3", a, b)
		}
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c3, ""); err != nil {
			t.Fatalf("reject last: %v", err)
		}
		if n := w.completionStreak(c2); n != 2 {
			t.Errorf("earlier completion's streak_count after reject: %d, want 2", n)
		}
		if n := w.count(quest); n != 2 {
			t.Errorf("streak after rejecting the last completion: count %d, want 2", n)
		}
		if n := w.completionStreak(c1); n != 1 {
			t.Errorf("first completion's streak_count %d, want 1", n)
		}
	})

	t.Run("a reject of the middle completion renumbers the last", func(t *testing.T) {
		// Day 0, day 6 (2) and day 6 again (3); rejecting the middle one
		// makes the last a continuation of day 0 by the vacation: 2.
		w := newVacWorld(t, "vacrejectmid")
		quest, _ := w.startedDay0("Daily reject middle", 6)
		w.vacation(6, 2, 5, w.memberID)
		mid, last := w.markDone(quest), w.markDone(quest)
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, mid, ""); err != nil {
			t.Fatalf("reject middle: %v", err)
		}
		if n := w.completionStreak(last); n != 2 {
			t.Errorf("last completion's streak_count after rejecting the middle: %d, want 2", n)
		}
		if n := w.count(quest); n != 2 {
			t.Errorf("streak after rejecting the middle completion: count %d, want 2", n)
		}
	})

	t.Run("a reject after the vacation was deleted keeps the earlier counts", func(t *testing.T) {
		// Day 0 (1), back on day 6 with the vacation on days 2-5 (2). The
		// vacation is deleted, a later completion is marked (3, the plain
		// window of day 6 holds) and only that one is rejected: the day-6
		// count and the streak stay at 2, as mark-done stored them.
		w := newVacWorld(t, "vacrejectdeleted")
		quest, c1 := w.startedDay0("Daily delete then reject", 6)
		vacation := w.vacation(6, 2, 5, w.memberID)
		c2 := w.markDone(quest)
		if n := w.completionStreak(c2); n != 2 {
			t.Fatalf("day-6 mark-done: count %d, want 2", n)
		}
		if rows, err := w.q.DeleteVacation(w.ctx, db.DeleteVacationParams{HouseholdID: w.hID, ID: vacation}); err != nil || rows != 1 {
			t.Fatalf("delete vacation: %d rows, %v", rows, err)
		}
		c3 := w.markDone(quest)
		if n := w.completionStreak(c3); n != 3 {
			t.Fatalf("later mark-done: count %d, want 3", n)
		}
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c3, ""); err != nil {
			t.Fatalf("reject later: %v", err)
		}
		if a, b := w.completionStreak(c1), w.completionStreak(c2); a != 1 || b != 2 {
			t.Errorf("counts after the reject: day 0 %d, day 6 %d; want 1 and 2", a, b)
		}
		if n := w.count(quest); n != 2 {
			t.Errorf("streak row after the reject: count %d, want 2", n)
		}
	})
}

// vacApprovedBase builds, for a daily quest (streak bonus 5) and a member on a
// vacation on days 2-5 of a scenario whose today is day 8: A pending on day 0
// (count 1), B approved on day 6 (count 2, the snapshot its approval paid
// from) and C pending on day 7 (count 3). B and C are written as mark-done
// would have on those days (the wall clock is day 8): their done_at, their
// streak_count and streak_run_count (alike, as mark-done writes them) and the
// streak row.
func (w *vacWorld) vacApprovedBase(name string) (quest, a, b, c uuid.UUID) {
	w.t.Helper()
	quest, a = w.startedDay0(name, 8)
	w.vacation(8, 2, 5, w.memberID)
	b = w.markDone(quest)
	w.backdate(quest, b, w.dayAt(8, 6), 1)
	if _, err := w.pool.Exec(w.ctx, `UPDATE quest_completions SET streak_count = 2, streak_run_count = 2 WHERE id = $1`, b); err != nil {
		w.t.Fatalf("set B's count: %v", err)
	}
	w.approve("B on day 6", b, 2, app.StreakBonus{Count: 2})
	c = w.markDone(quest)
	w.backdate(quest, c, w.dayAt(8, 7), 1)
	// The real wall clock is day 8, so mark-done counted C from its own
	// moment: set the count the chain A, B, C holds.
	if _, err := w.pool.Exec(w.ctx, `UPDATE quest_completions SET streak_count = 3, streak_run_count = 3 WHERE id = $1`, c); err != nil {
		w.t.Fatalf("set C's count: %v", err)
	}
	if _, err := w.pool.Exec(w.ctx, `UPDATE member_quest_streaks SET count = 3 WHERE member_id = $1 AND quest_id = $2`, w.memberID, quest); err != nil {
		w.t.Fatalf("set the streak row: %v", err)
	}
	return quest, a, b, c
}

// TestIntegration_QuestStreakVacationRejectApprovedBase: an approved
// completion's streak_count is the snapshot its approval paid from, and a
// reject cannot rewrite it, so a later reject never seeds the streak from it.
// Daily quest, vacation on days 2-5: A pending day 0, B approved day 6 (2), C
// pending day 7 (3).
//   - Rejecting A, then C leaves B alone in the chain: the streak row is 1,
//     B's snapshot stays 2, and a completion on day 8 gets 2, no bonus.
//   - Rejecting only C leaves the chain A, B at 2 and a completion on day 8
//     gets 3 and pays the bonus, as before.
//   - Rejecting only C after the vacation was deleted still leaves A, B at 2:
//     B's live count is read, never replayed from the vacations that exist
//     now; a completion on day 8 gets 3 and pays the bonus.
func TestIntegration_QuestStreakVacationRejectApprovedBase(t *testing.T) {
	t.Run("reject A then C", func(t *testing.T) {
		w := newVacWorld(t, "vacbaseac")
		quest, a, b, c := w.vacApprovedBase("Daily approved base")
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, a, ""); err != nil {
			t.Fatalf("reject A: %v", err)
		}
		if x, y := w.completionStreak(b), w.completionStreak(c); x != 2 || y != 2 {
			t.Fatalf("after rejecting A: B's snapshot %d and C's count %d, want 2 and 2", x, y)
		}
		if n := w.count(quest); n != 2 {
			t.Fatalf("after rejecting A: streak row %d, want 2 (B, C)", n)
		}
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c, ""); err != nil {
			t.Fatalf("reject C: %v", err)
		}
		if n := w.count(quest); n != 1 {
			t.Errorf("after rejecting A then C: streak row %d, want 1 (B alone)", n)
		}
		if n := w.completionStreak(b); n != 2 {
			t.Errorf("B's approved snapshot after the rejects: %d, want 2 unchanged", n)
		}
		d := w.markDone(quest)
		if n := w.completionStreak(d); n != 2 {
			t.Errorf("day-8 completion's count: %d, want 2", n)
		}
		w.approve("day 8 after rejecting A and C", d, 2, app.StreakBonus{Count: 2})
		if got := len(w.awardsWithReason("streak", "streak: Daily approved base 3")); got != 0 {
			t.Errorf("streak bonus entries: %d, want 0", got)
		}
	})

	t.Run("reject C only", func(t *testing.T) {
		w := newVacWorld(t, "vacbasec")
		quest, _, b, c := w.vacApprovedBase("Daily single reject")
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c, ""); err != nil {
			t.Fatalf("reject C: %v", err)
		}
		if n := w.count(quest); n != 2 {
			t.Errorf("after rejecting C: streak row %d, want 2 (A, B)", n)
		}
		if n := w.completionStreak(b); n != 2 {
			t.Errorf("B's approved snapshot: %d, want 2", n)
		}
		d := w.markDone(quest)
		w.approve("day 8 after rejecting C", d, 7, app.StreakBonus{Points: 5, Count: 3})
	})

	t.Run("reject C only after the vacation was deleted", func(t *testing.T) {
		w := newVacWorld(t, "vacbasedel")
		quest, _, b, c := w.vacApprovedBase("Daily deleted vacation base")
		var vacation uuid.UUID
		if err := w.pool.QueryRow(w.ctx, `SELECT id FROM household_vacations WHERE household_id = $1`, w.hID).Scan(&vacation); err != nil {
			t.Fatalf("read the vacation: %v", err)
		}
		if rows, err := w.q.DeleteVacation(w.ctx, db.DeleteVacationParams{HouseholdID: w.hID, ID: vacation}); err != nil || rows != 1 {
			t.Fatalf("delete vacation: %d rows, %v", rows, err)
		}
		if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c, ""); err != nil {
			t.Fatalf("reject C: %v", err)
		}
		if n := w.count(quest); n != 2 {
			t.Errorf("after rejecting C: streak row %d, want 2 (A, B)", n)
		}
		if n := w.completionStreak(b); n != 2 {
			t.Errorf("B's approved snapshot: %d, want 2", n)
		}
		d := w.markDone(quest)
		if n := w.completionStreak(d); n != 3 {
			t.Errorf("day-8 completion's count: %d, want 3", n)
		}
		w.approve("day 8 after the vacation was deleted and C rejected", d, 7, app.StreakBonus{Points: 5, Count: 3})
	})
}

// TestIntegration_QuestStreakRejectHandedOverCompletion: a completion's saved
// streak_run_count is the place in the marker's own streak, so a hand-over to
// another member must not carry it into that member's recompute. A (streak of
// 2) marks a shared quest done (C1, count 3) with B on it; B marks it done
// alone (C2); A is removed, which hands C1 to B; the admin rejects C2. B's
// streak is what a replay of B's own completions gives, C1 alone: 1, never A's
// 3, and C1's pending streak_count is renumbered to 1.
func TestIntegration_QuestStreakRejectHandedOverCompletion(t *testing.T) {
	w := newVacWorld(t, "streakhandover")
	family := app.NewFamilyService(w.q, w.pool, 4)
	b, err := family.Create(w.ctx, w.admin, w.hID, app.FamilyMemberInput{Name: "Eli", PIN: "5678"}, "")
	if err != nil {
		t.Fatalf("create member B: %v", err)
	}
	v, err := w.quests.Create(w.ctx, w.admin, w.hID, app.QuestInput{
		Name: "Shared dishes", Points: num(2), RepeatDays: num(1), StreakBonus: num(5), Shareable: true,
	}, "")
	if err != nil {
		t.Fatalf("create shared quest: %v", err)
	}
	quest := v.ID
	actA := app.MemberAction{MemberID: w.memberID, PIN: "1234"}
	actB := app.MemberAction{MemberID: b.ID, PIN: "5678"}
	available := func() {
		t.Helper()
		if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = NOW() - interval '1 minute' WHERE id = $1`, quest); err != nil {
			t.Fatalf("make quest available: %v", err)
		}
	}
	latest := func(member uuid.UUID) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := w.pool.QueryRow(w.ctx, `SELECT id FROM quest_completions WHERE quest_id = $1 AND status = 'pending'
			AND (member_id = $2 OR id IN (SELECT completion_id FROM quest_completion_members WHERE member_id = $2))
			ORDER BY done_at DESC, id DESC LIMIT 1`, quest, member).Scan(&id); err != nil {
			t.Fatalf("read completion: %v", err)
		}
		return id
	}

	// A builds a streak of 2, then marks the quest done with B on it: C1 is 3.
	w.markDone(quest)
	w.markDone(quest)
	available()
	if _, err := w.quests.Accept(w.ctx, w.admin, w.hID, quest, actA); err != nil {
		t.Fatalf("A accepts: %v", err)
	}
	if _, err := w.quests.Share(w.ctx, w.admin, w.hID, quest, actA, actB); err != nil {
		t.Fatalf("A shares with B: %v", err)
	}
	if _, err := w.quests.MarkDone(w.ctx, w.admin, w.hID, quest, actA); err != nil {
		t.Fatalf("A marks done: %v", err)
	}
	c1 := latest(w.memberID)
	if n := w.completionStreak(c1); n != 3 {
		t.Fatalf("C1 count: %d, want 3", n)
	}
	// B marks it done alone: C2.
	available()
	if _, err := w.quests.Accept(w.ctx, w.admin, w.hID, quest, actB); err != nil {
		t.Fatalf("B accepts: %v", err)
	}
	if _, err := w.quests.MarkDone(w.ctx, w.admin, w.hID, quest, actB); err != nil {
		t.Fatalf("B marks done: %v", err)
	}
	var c2 uuid.UUID
	if err := w.pool.QueryRow(w.ctx, `SELECT id FROM quest_completions WHERE quest_id = $1 AND member_id = $2 AND status = 'pending'
		ORDER BY done_at DESC, id DESC LIMIT 1`, quest, b.ID).Scan(&c2); err != nil {
		t.Fatalf("read C2: %v", err)
	}
	if c2 == c1 {
		t.Fatalf("C2 is C1")
	}

	// A leaves: C1 is handed to B. Its saved count was A's, so it is cleared.
	if err := family.Remove(w.ctx, w.admin, w.hID, w.memberID, ""); err != nil {
		t.Fatalf("remove A: %v", err)
	}
	var owner uuid.UUID
	var run *int32
	if err := w.pool.QueryRow(w.ctx, `SELECT member_id, streak_run_count FROM quest_completions WHERE id = $1`, c1).Scan(&owner, &run); err != nil {
		t.Fatalf("read C1: %v", err)
	}
	if owner != b.ID || run != nil {
		t.Fatalf("C1 after the hand-over: owner %s (want B), streak_run_count %v (want NULL)", owner, run)
	}

	if _, err := w.quests.Reject(w.ctx, w.admin, w.hID, c2, ""); err != nil {
		t.Fatalf("reject C2: %v", err)
	}
	var streakRow int32
	if err := w.pool.QueryRow(w.ctx, `SELECT count FROM member_quest_streaks WHERE member_id = $1 AND quest_id = $2`, b.ID, quest).Scan(&streakRow); err != nil {
		t.Fatalf("read B's streak: %v", err)
	}
	if streakRow != 1 {
		t.Errorf("B's streak row after rejecting C2: %d, want 1 (a replay of B's own completions)", streakRow)
	}
	if n := w.completionStreak(c1); n != 1 {
		t.Errorf("C1's pending streak_count after rejecting C2: %d, want 1", n)
	}
}

// handoverMixed builds B's mixed history on a shared daily quest (streak bonus
// 5) in a scenario whose today is day 6: B marks it done on day 0 and, with a
// vacation on days 2-5, on day 6 (count 2, saved). Then A marks it done with B
// on it on each of handed local-day-7 times (A's completions), and B marks it
// done alone on day 8. A is removed, so A's completions are handed to B with
// their saved count cleared. It returns B's world (member B), the quest, B's
// day-6 completion, the handed-over completions and B's day-8 completion.
// Completions are back-dated the way the other scenarios do: mark-done ran at
// the real wall clock, so done_at and the counts a real day-7 and day-8
// mark-done would have written are set by hand (day 7's and 8's lie ahead).
func handoverMixed(t *testing.T, prefix string, handed int) (bw *vacWorld, quest, day6 uuid.UUID, handedOver []uuid.UUID, day8 uuid.UUID) {
	t.Helper()
	w := newVacWorld(t, prefix)
	family := app.NewFamilyService(w.q, w.pool, 4)
	b, err := family.Create(w.ctx, w.admin, w.hID, app.FamilyMemberInput{Name: "Eli", PIN: "1234"}, "")
	if err != nil {
		t.Fatalf("create member B: %v", err)
	}
	bw = &vacWorld{streakWorld: &streakWorld{}, anchor: w.anchor}
	*bw.streakWorld = *w.streakWorld
	bw.memberID = b.ID
	v, err := w.quests.Create(w.ctx, w.admin, w.hID, app.QuestInput{
		Name: "Shared " + prefix, Points: num(2), RepeatDays: num(1), StreakBonus: num(5), Shareable: true,
	}, "")
	if err != nil {
		t.Fatalf("create shared quest: %v", err)
	}
	quest = v.ID
	actA := app.MemberAction{MemberID: w.memberID, PIN: "1234"}
	actB := app.MemberAction{MemberID: b.ID, PIN: "1234"}
	setDoneAt := func(id uuid.UUID, at time.Time) {
		t.Helper()
		if _, err := w.pool.Exec(w.ctx, `UPDATE quest_completions SET done_at = $2 WHERE id = $1`, id, at); err != nil {
			t.Fatalf("set done_at: %v", err)
		}
	}
	// pending is every pending completion of the member's on the quest.
	pending := func(member uuid.UUID) map[uuid.UUID]bool {
		t.Helper()
		rows, err := w.pool.Query(w.ctx, `SELECT id FROM quest_completions WHERE quest_id = $1 AND member_id = $2 AND status = 'pending'`, quest, member)
		if err != nil {
			t.Fatalf("read completions: %v", err)
		}
		defer rows.Close()
		out := map[uuid.UUID]bool{}
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan completion: %v", err)
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read completions: %v", err)
		}
		return out
	}

	day0 := bw.markDone(quest)
	bw.backdate(quest, day0, w.dayAt(6, 0), 1)
	w.vacation(6, 2, 5, b.ID)
	day6 = bw.markDone(quest)
	if n := w.completionStreak(day6); n != 2 {
		t.Fatalf("B's day-6 completion: count %d, want 2", n)
	}
	bw.backdate(quest, day6, w.dayAt(6, 6), 1)

	for i := 0; i < handed; i++ {
		before := pending(w.memberID)
		if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = NOW() - interval '1 minute' WHERE id = $1`, quest); err != nil {
			t.Fatalf("make quest available: %v", err)
		}
		if _, err := w.quests.Accept(w.ctx, w.admin, w.hID, quest, actA); err != nil {
			t.Fatalf("A accepts: %v", err)
		}
		if _, err := w.quests.Share(w.ctx, w.admin, w.hID, quest, actA, actB); err != nil {
			t.Fatalf("A shares with B: %v", err)
		}
		if _, err := w.quests.MarkDone(w.ctx, w.admin, w.hID, quest, actA); err != nil {
			t.Fatalf("A marks done: %v", err)
		}
		var id uuid.UUID
		for got := range pending(w.memberID) {
			if !before[got] {
				id = got
			}
		}
		if id == uuid.Nil {
			t.Fatalf("A's new completion not found")
		}
		setDoneAt(id, w.dayAt(6, 7).Add(time.Duration(i)*time.Hour))
		handedOver = append(handedOver, id)
	}
	// B marks it done alone. A's completions are dated ahead of the wall clock,
	// so B's new one is found by what it is not, not by being the latest.
	before := pending(b.ID)
	bw.markDone(quest)
	for got := range pending(b.ID) {
		if !before[got] {
			day8 = got
		}
	}
	if day8 == uuid.Nil {
		t.Fatalf("B's day-8 completion not found")
	}
	setDoneAt(day8, w.dayAt(6, 8))

	if err := family.Remove(w.ctx, w.admin, w.hID, w.memberID, ""); err != nil {
		t.Fatalf("remove A: %v", err)
	}
	for _, id := range handedOver {
		var owner uuid.UUID
		var run *int32
		if err := w.pool.QueryRow(w.ctx, `SELECT member_id, streak_run_count FROM quest_completions WHERE id = $1`, id).Scan(&owner, &run); err != nil {
			t.Fatalf("read the handed-over completion: %v", err)
		}
		if owner != b.ID || run != nil {
			t.Fatalf("after the hand-over: owner %s (want B), streak_run_count %v (want NULL)", owner, run)
		}
	}
	return bw, quest, day6, handedOver, day8
}

// TestIntegration_QuestStreakRejectHandedOverAfterAnchor: a handover clears a
// completion's saved count, and the cleared row must not hide the recipient's
// own earlier saved anchor from a reject's replay. Daily quest, B on a
// vacation on days 2-5: B marks done on day 0 and on day 6 (count 2, saved);
// A marks it done with B on it on day 7 (one completion, or two); B marks it
// done alone on day 8; A is removed (the day-7 completions go to B, saved
// count cleared); the admin rejects B's day-8 completion. B's streak is B's
// saved day-6 count 2 stepped through the handed-over rows (3, or 3 and 4),
// never a reset to 1, never A's count.
func TestIntegration_QuestStreakRejectHandedOverAfterAnchor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		handed int
		want   []int32
	}{
		{"one handed-over row", 1, []int32{3}},
		{"two handed-over rows", 2, []int32{3, 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bw, quest, day6, handedOver, day8 := handoverMixed(t, fmt.Sprintf("streakanchor%d", tc.handed), tc.handed)
			if _, err := bw.quests.Reject(bw.ctx, bw.admin, bw.hID, day8, ""); err != nil {
				t.Fatalf("reject B's day-8 completion: %v", err)
			}
			want := tc.want[len(tc.want)-1]
			if n := bw.count(quest); n != want {
				t.Errorf("B's streak row after the reject: %d, want %d (the day-6 count 2 stepped through the handed-over rows)", n, want)
			}
			for i, id := range handedOver {
				if n := bw.completionStreak(id); n != tc.want[i] {
					t.Errorf("handed-over completion %d's pending streak_count: %d, want %d", i+1, n, tc.want[i])
				}
				var run *int32
				if err := bw.pool.QueryRow(bw.ctx, `SELECT streak_run_count FROM quest_completions WHERE id = $1`, id).Scan(&run); err != nil || run != nil {
					t.Errorf("handed-over completion %d's saved count after the reject: %v, %v; want NULL (no count of the recipient's was recorded)", i+1, run, err)
				}
			}
			var run int32
			if err := bw.pool.QueryRow(bw.ctx, `SELECT streak_run_count FROM quest_completions WHERE id = $1`, day6).Scan(&run); err != nil || run != 2 {
				t.Errorf("B's own day-6 saved count after the reject: %d, %v; want 2 unchanged", run, err)
			}
			if n := bw.completionStreak(day6); n != 2 {
				t.Errorf("B's day-6 streak_count after the reject: %d, want 2 unchanged", n)
			}
		})
	}
}
