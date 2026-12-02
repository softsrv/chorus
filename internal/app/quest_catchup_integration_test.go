//go:build integration

package app_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// The tests here never run RunQuestExpiry, RunQuestRollover or
// RolloverDueHouseholds: each shows a request bringing its own household up
// to date (catchUpHousehold), so the household is right with no sweep at all.

// backdateClaim moves the quest's claim deadline into the past, as if the
// household's midnight had passed with nothing running since.
func (w *scheduleWorld) backdateClaim(quest uuid.UUID) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx,
		`UPDATE household_quests SET claim_expires_at = NOW() - INTERVAL '1 minute' WHERE household_id = $1 AND id = $2`,
		w.h, quest); err != nil {
		w.t.Fatalf("back-date deadline: %v", err)
	}
}

func (w *scheduleWorld) accept(quest, member uuid.UUID) (app.QuestView, error) {
	w.t.Helper()
	return w.quests.Accept(w.ctx, w.admin, w.h, quest, app.MemberAction{MemberID: member})
}

// TestIntegration_CatchUp_ListReleasesLapsedHold: listing the household's
// quests returns a hold past its deadline to the pool before reading, so the
// list never shows yesterday's holder.
func TestIntegration_CatchUp_ListReleasesLapsedHold(t *testing.T) {
	w := newScheduleWorld(t, "catchuplist")
	ann := w.member("Ann")
	quest := w.quest(app.QuestInput{Name: "Feed the cat", Points: num(5)})
	if _, err := w.accept(quest, ann); err != nil {
		t.Fatalf("accept: %v", err)
	}
	w.backdateClaim(quest)

	if got := w.holder(quest); got != nil {
		t.Fatalf("listed holder = %v, want the lapsed hold released", *got)
	}
	stored, _ := w.claim(quest)
	if stored != nil {
		t.Fatalf("stored holder = %v, want the release written", *stored)
	}
}

// TestIntegration_CatchUp_GetReleasesLapsedHold: reading one quest catches
// the household up the same way.
func TestIntegration_CatchUp_GetReleasesLapsedHold(t *testing.T) {
	w := newScheduleWorld(t, "catchupget")
	ann := w.member("Ann")
	quest := w.quest(app.QuestInput{Name: "Water the fern", Points: num(5)})
	if _, err := w.accept(quest, ann); err != nil {
		t.Fatalf("accept: %v", err)
	}
	w.backdateClaim(quest)

	got, err := w.quests.Get(w.ctx, w.admin, w.h, quest)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ClaimedBy != nil || got.ClaimExpiresAt.Valid {
		t.Fatalf("got holder %v deadline %v, want the lapsed hold released", got.ClaimedBy, got.ClaimExpiresAt)
	}
}

// TestIntegration_CatchUp_AcceptTakesLapsedHold: another member can accept a
// quest whose holder's day has ended, without waiting for a sweep; before
// catch-up this answered quest_taken until the sweep ran.
func TestIntegration_CatchUp_AcceptTakesLapsedHold(t *testing.T) {
	w := newScheduleWorld(t, "catchupaccept")
	ann := w.member("Ann")
	bea := w.member("Bea")
	quest := w.quest(app.QuestInput{Name: "Take out recycling", Points: num(5)})
	if _, err := w.accept(quest, ann); err != nil {
		t.Fatalf("accept by Ann: %v", err)
	}
	if _, err := w.accept(quest, bea); !errors.Is(err, app.ErrQuestTaken) {
		t.Fatalf("accept by Bea while Ann holds it: err %v, want ErrQuestTaken", err)
	}
	w.backdateClaim(quest)

	got, err := w.accept(quest, bea)
	if err != nil {
		t.Fatalf("accept by Bea after Ann's day ended: %v", err)
	}
	if !isHeldBy(got.ClaimedBy, bea) {
		t.Fatalf("holder = %v, want Bea", got.ClaimedBy)
	}
}

// TestIntegration_CatchUp_ListAssignsDueSchedule: a schedule due today in a
// household that has not rolled over is assigned when the household's
// quests are listed, and the household is marked rolled over, so listing
// again assigns nothing twice.
func TestIntegration_CatchUp_ListAssignsDueSchedule(t *testing.T) {
	w := newScheduleWorld(t, "catchuproll")
	ann := w.member("Ann")
	quest := w.quest(app.QuestInput{Name: "Make the bed", Points: num(5)})
	sched := w.schedule(quest, ann, 0)
	if stored, _ := w.claim(quest); stored != nil {
		t.Fatalf("schedule assigned at creation (holder %v); the test needs a household not yet rolled over", *stored)
	}

	if got := w.holder(quest); !isHeldBy(got, ann) {
		t.Fatalf("holder after list = %v, want Ann", got)
	}
	if w.hasSchedule(sched.ID) {
		t.Fatal("the one-off schedule was kept after its day's pass assigned it")
	}
	if got := w.holder(quest); !isHeldBy(got, ann) {
		t.Fatalf("holder after a second list = %v, want Ann still", got)
	}
}

// TestIntegration_CatchUp_UpcomingRollsOver: reading a member's upcoming
// quests runs the household's due pass first, so a one-off for today is
// already assigned (and so no longer upcoming) when the member looks.
func TestIntegration_CatchUp_UpcomingRollsOver(t *testing.T) {
	w := newScheduleWorld(t, "catchupupcoming")
	ann := w.member("Ann")
	quest := w.quest(app.QuestInput{Name: "Pack lunch", Points: num(5)})
	w.schedule(quest, ann, 0)

	up, err := w.schedules.Upcoming(w.ctx, w.admin, w.h, ann)
	if err != nil {
		t.Fatalf("upcoming: %v", err)
	}
	if len(up) != 0 {
		t.Fatalf("upcoming = %+v, want today's one-off already assigned", up)
	}
	if stored, _ := w.claim(quest); !isHeldBy(stored, ann) {
		t.Fatalf("stored holder = %v, want Ann", stored)
	}
}

// TestIntegration_CatchUp_NonMemberChangesNothing: a user outside the
// household gets ErrNotFound and catches nothing up: the lapsed hold and the
// due schedule are left exactly as they were.
func TestIntegration_CatchUp_NonMemberChangesNothing(t *testing.T) {
	w := newScheduleWorld(t, "catchupowner")
	ann := w.member("Ann")
	held := w.quest(app.QuestInput{Name: "Sweep the step", Points: num(5)})
	scheduled := w.quest(app.QuestInput{Name: "Fold towels", Points: num(5)})
	if _, err := w.accept(held, ann); err != nil {
		t.Fatalf("accept: %v", err)
	}
	w.backdateClaim(held)
	w.schedule(scheduled, ann, 0)

	mailer := &captureMailer{}
	outsider := registerVerified(t, w.pool, testAuthService(t, w.pool, mailer), mailer, "catchupoutsider").User.ID
	if _, _, err := w.quests.List(w.ctx, outsider, w.h, app.QuestPage{Limit: 10}); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("list by outsider: err %v, want ErrNotFound", err)
	}
	if _, err := w.quests.Get(w.ctx, outsider, w.h, held); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("get by outsider: err %v, want ErrNotFound", err)
	}
	if _, err := w.schedules.Upcoming(w.ctx, outsider, w.h, ann); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("upcoming by outsider: err %v, want ErrNotFound", err)
	}

	if stored, _ := w.claim(held); !isHeldBy(stored, ann) {
		t.Fatalf("lapsed hold = %v after outsider reads, want Ann's hold left for the household to catch up", stored)
	}
	if stored, _ := w.claim(scheduled); stored != nil {
		t.Fatalf("scheduled quest holder = %v after outsider reads, want unassigned", *stored)
	}
	var rolled int
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM household_quest_rollovers WHERE household_id = $1`, w.h).Scan(&rolled); err != nil {
		t.Fatalf("count rollovers: %v", err)
	}
	if rolled != 0 {
		t.Fatal("an outsider's read rolled the household over")
	}
}
