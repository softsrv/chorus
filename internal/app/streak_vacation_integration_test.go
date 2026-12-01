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

// dayAt is local day n of a scenario whose today is local day today, at 10:00
// in the household's zone (time is the wall clock, so day 0 lies in the past).
func (w *streakWorld) dayAt(today, n int) time.Time {
	now := time.Now().In(w.loc)
	return time.Date(now.Year(), now.Month(), now.Day()-today+n, 10, 0, 0, 0, w.loc)
}

// backdate moves a completion, and the streak it set, to doneAt: the streak
// then expires as the plain rule says it would have.
func (w *streakWorld) backdate(questID, completionID uuid.UUID, doneAt time.Time) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, `UPDATE quest_completions SET done_at = $2 WHERE id = $1`, completionID, doneAt); err != nil {
		w.t.Fatalf("back-date completion: %v", err)
	}
	if _, err := w.pool.Exec(w.ctx, `UPDATE member_quest_streaks SET last_done_at = $3, expires_at = $4
		WHERE member_id = $1 AND quest_id = $2`, w.memberID, questID, doneAt, wantExpiry(doneAt, w.loc, 1)); err != nil {
		w.t.Fatalf("back-date streak: %v", err)
	}
}

// vacation inserts a vacation naming members from local day startDay through
// endDay of a scenario whose today is day today, and returns its id.
func (w *streakWorld) vacation(today, startDay, endDay int, members ...uuid.UUID) uuid.UUID {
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
func (w *streakWorld) startedDay0(name string, today int) (quest, completion uuid.UUID) {
	w.t.Helper()
	quest = w.quest(name, 2, 1, 5)
	completion = w.markDone(quest)
	w.backdate(quest, completion, w.dayAt(today, 0))
	return quest, completion
}

func (w *streakWorld) completionStreak(id uuid.UUID) int32 {
	w.t.Helper()
	var n int32
	if err := w.pool.QueryRow(w.ctx, `SELECT streak_count FROM quest_completions WHERE id = $1`, id).Scan(&n); err != nil {
		w.t.Fatalf("read streak_count: %v", err)
	}
	return n
}

// TestIntegration_QuestStreakVacation proves the vacation rule in MarkQuestDone
// and RecomputeMemberQuestStreak against real Postgres. A daily quest is done
// on local day 0 and the member is on a vacation on days 2-5 (day 0 is
// back-dated: time is the wall clock):
//   - a mark-done on day 6 or 7 continues the streak (count 2), day 8 with
//     nothing on 6 or 7 starts it again at 1 (the fresh window is finite), and
//     a mark-done during the vacation (days 2-5) is a plain count+1; the
//     stored expiry is always the plain rule's;
//   - a vacation naming another member does not save the member;
//   - deleting the vacation takes its protection away at once;
//   - a reject recomputes by the same rule: the earlier counts stay and the
//     streak ends at the last survivor's count, never a reset mark-done avoided.
func TestIntegration_QuestStreakVacation(t *testing.T) {
	w := newStreakWorld(t, "streakvacation")

	for _, tc := range []struct {
		today     int
		wantCount int32
	}{{2, 2}, {3, 2}, {5, 2}, {6, 2}, {7, 2}, {8, 1}} {
		quest, _ := w.startedDay0(fmt.Sprintf("Daily day %d", tc.today), tc.today)
		w.vacation(tc.today, 2, 5, w.memberID)
		w.markDone(quest)
		s, _ := w.streak(quest)
		if s.Count != tc.wantCount {
			t.Errorf("mark-done on day %d, vacation on days 2-5: count %d, want %d", tc.today, s.Count, tc.wantCount)
		}
		if want := wantExpiry(s.LastDoneAt.Time, w.loc, 1); !s.ExpiresAt.Time.Equal(want) {
			t.Errorf("day %d: stored expires_at %v, want the plain rule's %v", tc.today, s.ExpiresAt.Time.In(w.loc), want)
		}
	}

	t.Run("another member on the household is not protected", func(t *testing.T) {
		other, err := app.NewFamilyService(w.q, w.pool, 4).Create(w.ctx, w.admin, w.hID, app.FamilyMemberInput{Name: "Noah", PIN: "1234"}, "")
		if err != nil {
			t.Fatalf("create second member: %v", err)
		}
		ow := *w
		ow.memberID = other.ID
		quest, _ := ow.startedDay0("Daily other member", 6)
		ow.vacation(6, 2, 5, w.memberID) // the first member's vacation only
		ow.markDone(quest)
		if n := ow.count(quest); n != 1 {
			t.Errorf("member not on the vacation: count %d, want 1", n)
		}
	})

	t.Run("deleting the vacation takes its protection away", func(t *testing.T) {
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

	t.Run("a reject recomputes by the mark-done rule", func(t *testing.T) {
		// Day 0, then two mark-dones on day 6 (counts 2 and 3).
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

		// Rejecting the middle one renumbers the last: day 0, day 6 is 2.
		quest, _ = w.startedDay0("Daily reject middle", 6)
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
}
