//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// householdIsolationSchedules runs on the parent test so fatal failures stop
// the scenario and the repeated-schedule cleanup stays registered on it.
func householdIsolationSchedules(t *testing.T, f *isolationFixture, checks map[string]error) app.QuestView {
	ctx, q, pool := f.ctx, f.q, f.pool
	households, quests, familySvc := f.households, f.quests, f.familySvc
	alice, mallory, h, mh := f.alice, f.mallory, f.h, f.mh
	aliceQuest, aliceMember, malloryMember := f.aliceQuest, f.aliceMember, f.malloryMember

	// Quest schedule isolation (CLM-9): every schedule call by an outsider is
	// ErrNotFound, even with the outsider's own correct admin PIN; another
	// household's quest, member or schedule id is not found through the
	// caller's own household, and nothing is written or removed.
	schedules := app.NewQuestScheduleService(q, pool)
	later := time.Now().AddDate(0, 0, 30).Format(time.DateOnly)
	aliceSchedule, err := schedules.Schedule(ctx, alice, h.ID, app.ScheduleInput{QuestID: aliceQuest.ID, MemberID: aliceMember.ID, Date: later}, "")
	if err != nil {
		t.Fatalf("alice Schedule: %v", err)
	}
	const malloryPin = "9999"
	if err := familySvc.SetAdminPin(ctx, mallory, mh.ID, malloryPin, ""); err != nil {
		t.Fatalf("mallory SetAdminPin: %v", err)
	}
	malloryQuest, err := quests.Create(ctx, mallory, mh.ID, app.QuestInput{Name: "Mallory chore", Points: num(1)}, malloryPin)
	if err != nil {
		t.Fatalf("Create mallory quest: %v", err)
	}
	mallorySchedule, err := schedules.Schedule(ctx, mallory, mh.ID, app.ScheduleInput{QuestID: malloryQuest.ID, MemberID: malloryMember.ID, Date: later}, malloryPin)
	if err != nil {
		t.Fatalf("mallory Schedule in own household: %v", err)
	}
	scheduleRows := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM quest_schedules").Scan(&n); err != nil {
			t.Fatalf("count quest_schedules: %v", err)
		}
		return n
	}
	rowsBefore := scheduleRows()
	_, checks["schedule quest"] = schedules.Schedule(ctx, mallory, h.ID, app.ScheduleInput{QuestID: aliceQuest.ID, MemberID: aliceMember.ID, Date: later}, malloryPin)
	_, checks["schedule quest as own member"] = schedules.Schedule(ctx, mallory, h.ID, app.ScheduleInput{QuestID: aliceQuest.ID, MemberID: malloryMember.ID, Date: later}, malloryPin)
	_, checks["list schedules"] = schedules.List(ctx, mallory, h.ID, malloryPin)
	checks["cancel schedule"] = schedules.Cancel(ctx, mallory, h.ID, aliceSchedule.ID, malloryPin)
	checks["cancel schedule via own household"] = schedules.Cancel(ctx, mallory, mh.ID, aliceSchedule.ID, malloryPin)
	_, checks["schedule alice's quest via own household"] = schedules.Schedule(ctx, mallory, mh.ID, app.ScheduleInput{QuestID: aliceQuest.ID, MemberID: malloryMember.ID, Date: later}, malloryPin)
	_, checks["schedule alice's member via own household"] = schedules.Schedule(ctx, mallory, mh.ID, app.ScheduleInput{QuestID: malloryQuest.ID, MemberID: aliceMember.ID, Date: later}, malloryPin)
	// Alice, a real admin of her own household, cannot reach the other
	// household's quest, member or schedule through it.
	_, checks["alice schedules other household's quest"] = schedules.Schedule(ctx, alice, h.ID, app.ScheduleInput{QuestID: malloryQuest.ID, MemberID: aliceMember.ID, Date: later}, "")
	_, checks["alice schedules other household's member"] = schedules.Schedule(ctx, alice, h.ID, app.ScheduleInput{QuestID: aliceQuest.ID, MemberID: malloryMember.ID, Date: later}, "")
	checks["alice cancels other household's schedule"] = schedules.Cancel(ctx, alice, h.ID, mallorySchedule.ID, "")
	if got := scheduleRows(); got != rowsBefore {
		t.Errorf("quest_schedules rows after cross-household attempts = %d, want %d", got, rowsBefore)
	}
	if got, err := schedules.List(ctx, alice, h.ID, ""); err != nil || len(got) != 1 || got[0].ID != aliceSchedule.ID || got[0].HouseholdID != h.ID {
		t.Errorf("alice's schedules after outsider attempts = %+v, %v; want only %v", got, err, aliceSchedule.ID)
	}
	if got, err := schedules.List(ctx, mallory, mh.ID, malloryPin); err != nil || len(got) != 1 || got[0].ID != mallorySchedule.ID {
		t.Errorf("mallory's own schedules = %+v, %v; want only %v", got, err, mallorySchedule.ID)
	}
	// Upcoming isolation (CLM-2): an outsider, or a member id smuggled from
	// another household, gets ErrNotFound and no rows.
	upcomingRefused := map[string]func() ([]app.UpcomingQuest, error){
		"upcoming outsider user": func() ([]app.UpcomingQuest, error) {
			return schedules.Upcoming(ctx, mallory, h.ID, aliceMember.ID)
		},
		"upcoming outsider user as own member": func() ([]app.UpcomingQuest, error) {
			return schedules.Upcoming(ctx, mallory, h.ID, malloryMember.ID)
		},
		"upcoming alice's member via own household": func() ([]app.UpcomingQuest, error) {
			return schedules.Upcoming(ctx, mallory, mh.ID, aliceMember.ID)
		},
		"upcoming own household foreign member": func() ([]app.UpcomingQuest, error) {
			return schedules.Upcoming(ctx, alice, h.ID, malloryMember.ID)
		},
		"upcoming nonexistent member": func() ([]app.UpcomingQuest, error) {
			return schedules.Upcoming(ctx, alice, h.ID, uuid.New())
		},
	}
	for name, call := range upcomingRefused {
		got, err := call()
		checks[name] = err
		if len(got) != 0 {
			t.Errorf("%s returned data: %+v; want none", name, got)
		}
	}
	// Positive controls: each admin's own member sees only their own
	// household's schedule.
	if got, err := schedules.Upcoming(ctx, alice, h.ID, aliceMember.ID); err != nil || len(got) != 1 || got[0].ID != aliceSchedule.ID {
		t.Errorf("alice's member upcoming = %+v, %v; want only %v", got, err, aliceSchedule.ID)
	}
	if got, err := schedules.Upcoming(ctx, mallory, mh.ID, malloryMember.ID); err != nil || len(got) != 1 || got[0].ID != mallorySchedule.ID {
		t.Errorf("mallory's member upcoming = %+v, %v; want only %v", got, err, mallorySchedule.ID)
	}
	if err := familySvc.ClearAdminPin(ctx, mallory, mh.ID, malloryPin); err != nil {
		t.Fatalf("mallory ClearAdminPin: %v", err)
	}

	// Each household rolls over at its own local midnight (CLM-9): Auckland
	// and Los Angeles each have a schedule for the same calendar date D. At an
	// instant past Auckland's midnight of D but still D-1 in Los Angeles, only
	// Auckland's quest is assigned; Los Angeles's quest and schedule are left
	// alone until its own midnight, which in turn leaves Auckland's untouched.
	akl, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatalf("load Pacific/Auckland: %v", err)
	}
	lax, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load America/Los_Angeles: %v", err)
	}
	aklToday := time.Now().In(akl)
	dDate := time.Date(aklToday.Year(), aklToday.Month(), aklToday.Day()+2, 0, 0, 0, 0, time.UTC)
	dayD := dDate.Format(time.DateOnly)
	aklMidnight := time.Date(dDate.Year(), dDate.Month(), dDate.Day(), 0, 0, 0, 0, akl)
	laxMidnight := time.Date(dDate.Year(), dDate.Month(), dDate.Day(), 0, 0, 0, 0, lax)
	aklInstant := aklMidnight.Add(time.Hour)
	if got := aklInstant.In(lax).Format(time.DateOnly); got >= dayD {
		t.Fatalf("test setup: Los Angeles date at %v is %s, want before %s", aklInstant, got, dayD)
	}
	type tzHousehold struct {
		id, member, quest, schedule uuid.UUID
	}
	newTZHousehold := func(name, tz string) tzHousehold {
		t.Helper()
		hh, err := households.Create(ctx, alice, app.HouseholdInput{Name: name, Timezone: tz})
		if err != nil {
			t.Fatalf("create %s household: %v", name, err)
		}
		m, err := familySvc.Create(ctx, alice, hh.ID, app.FamilyMemberInput{Name: name + " Kid"}, "")
		if err != nil {
			t.Fatalf("create %s member: %v", name, err)
		}
		qq, err := quests.Create(ctx, alice, hh.ID, app.QuestInput{Name: name + " chore", Points: num(1)}, "")
		if err != nil {
			t.Fatalf("create %s quest: %v", name, err)
		}
		s, err := schedules.Schedule(ctx, alice, hh.ID, app.ScheduleInput{QuestID: qq.ID, MemberID: m.ID, Date: dayD}, "")
		if err != nil {
			t.Fatalf("schedule %s quest: %v", name, err)
		}
		return tzHousehold{id: hh.ID, member: m.ID, quest: qq.ID, schedule: s.ID}
	}
	aklH := newTZHousehold("Auckland", "Pacific/Auckland")
	laxH := newTZHousehold("Los Angeles", "America/Los_Angeles")
	holderOf := func(hh tzHousehold) *uuid.UUID {
		t.Helper()
		var holder *uuid.UUID
		if err := pool.QueryRow(ctx, "SELECT claimed_by FROM household_quests WHERE household_id = $1 AND id = $2", hh.id, hh.quest).Scan(&holder); err != nil {
			t.Fatalf("read quest holder: %v", err)
		}
		return holder
	}
	scheduleExists := func(hh tzHousehold) bool {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM quest_schedules WHERE household_id = $1 AND id = $2", hh.id, hh.schedule).Scan(&n); err != nil {
			t.Fatalf("read schedule: %v", err)
		}
		return n == 1
	}
	if n, err := app.RolloverDueHouseholds(ctx, q, pool, aklInstant); err != nil || n != 1 {
		t.Errorf("rollover at Auckland's midnight assigned %d, %v; want 1", n, err)
	}
	if got := holderOf(aklH); got == nil || *got != aklH.member {
		t.Errorf("Auckland quest holder after its midnight = %v, want %v", got, aklH.member)
	}
	if scheduleExists(aklH) {
		t.Errorf("Auckland one-off schedule still present after its day was assigned")
	}
	if got := holderOf(laxH); got != nil {
		t.Errorf("Los Angeles quest assigned before its own midnight: holder %v", got)
	}
	if !scheduleExists(laxH) {
		t.Errorf("Los Angeles schedule removed by Auckland's rollover")
	}
	if n, err := app.RolloverDueHouseholds(ctx, q, pool, laxMidnight.Add(time.Hour)); err != nil || n != 1 {
		t.Errorf("rollover at Los Angeles's midnight assigned %d, %v; want 1", n, err)
	}
	if got := holderOf(laxH); got == nil || *got != laxH.member {
		t.Errorf("Los Angeles quest holder after its midnight = %v, want %v", got, laxH.member)
	}
	if got := holderOf(aklH); got == nil || *got != aklH.member {
		t.Errorf("Auckland quest touched by Los Angeles's rollover: holder %v, want %v", got, aklH.member)
	}
	if got, err := schedules.List(ctx, alice, h.ID, ""); err != nil || len(got) != 1 || got[0].ID != aliceSchedule.ID {
		t.Errorf("alice's household schedules touched by other households' rollovers: %+v, %v", got, err)
	}

	// Repeated schedule isolation (INT-0177 CLM-7): with a repeated schedule
	// due today in alice's household, every outsider call on it is
	// ErrNotFound, and the pass that assigns it leaves mallory's quests and
	// schedules exactly as they were.
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}
	aliceToday := time.Now().In(chicago).Format(time.DateOnly)
	repeatQuest, err := quests.Create(ctx, alice, h.ID, app.QuestInput{Name: "Feed the fish", Points: num(1)}, "")
	if err != nil {
		t.Fatalf("Create repeat quest: %v", err)
	}
	repeatSchedule, err := schedules.Schedule(ctx, alice, h.ID, app.ScheduleInput{QuestID: repeatQuest.ID, MemberID: aliceMember.ID, Date: aliceToday, Repeat: true}, "")
	if err != nil || !repeatSchedule.Repeat {
		t.Fatalf("alice repeated Schedule = %+v, %v", repeatSchedule, err)
	}
	t.Cleanup(func() {
		// Never leave a repeated schedule due in the shared database.
		if _, err := pool.Exec(context.Background(), "DELETE FROM quest_schedules WHERE household_id = $1 AND id = $2", h.ID, repeatSchedule.ID); err != nil {
			t.Errorf("delete repeated schedule: %v", err)
		}
	})
	malloryRepeat, err := schedules.Schedule(ctx, mallory, mh.ID, app.ScheduleInput{QuestID: malloryQuest.ID, MemberID: malloryMember.ID, Date: later, Repeat: true}, "")
	if err != nil {
		t.Fatalf("mallory repeated Schedule in own household: %v", err)
	}
	_, checks["schedule repeated quest"] = schedules.Schedule(ctx, mallory, h.ID, app.ScheduleInput{QuestID: repeatQuest.ID, MemberID: aliceMember.ID, Date: aliceToday, Repeat: true}, "")
	_, checks["list schedules with a repeated one"] = schedules.List(ctx, mallory, h.ID, "")
	checks["cancel repeated schedule"] = schedules.Cancel(ctx, mallory, h.ID, repeatSchedule.ID, "")
	checks["cancel repeated schedule via own household"] = schedules.Cancel(ctx, mallory, mh.ID, repeatSchedule.ID, "")
	upRepeat, upRepeatErr := schedules.Upcoming(ctx, mallory, h.ID, aliceMember.ID)
	checks["upcoming with a repeated schedule"] = upRepeatErr
	if len(upRepeat) != 0 {
		t.Errorf("outsider upcoming with a repeated schedule returned data: %+v", upRepeat)
	}
	householdRows := func(hid uuid.UUID) string {
		t.Helper()
		var qs, ss string
		if err := pool.QueryRow(ctx, "SELECT COALESCE(json_agg(q ORDER BY q.id)::text, '') FROM household_quests q WHERE q.household_id = $1", hid).Scan(&qs); err != nil {
			t.Fatalf("snapshot quests: %v", err)
		}
		if err := pool.QueryRow(ctx, "SELECT COALESCE(json_agg(s ORDER BY s.id)::text, '') FROM quest_schedules s WHERE s.household_id = $1", hid).Scan(&ss); err != nil {
			t.Fatalf("snapshot schedules: %v", err)
		}
		return qs + "\n" + ss
	}
	malloryBefore := householdRows(mh.ID)
	if _, err := app.RolloverDueHouseholds(ctx, q, pool, time.Now()); err != nil {
		t.Fatalf("rollover with a repeated schedule: %v", err)
	}
	var repeatHolder *uuid.UUID
	if err := pool.QueryRow(ctx, "SELECT claimed_by FROM household_quests WHERE household_id = $1 AND id = $2", h.ID, repeatQuest.ID).Scan(&repeatHolder); err != nil {
		t.Fatalf("read repeat quest holder: %v", err)
	}
	if repeatHolder == nil || *repeatHolder != aliceMember.ID {
		t.Errorf("alice's repeated schedule not assigned by the pass: holder %v, want %v", repeatHolder, aliceMember.ID)
	}
	if got := householdRows(mh.ID); got != malloryBefore {
		t.Errorf("mallory's household changed by alice's rollover:\nbefore %s\nafter  %s", malloryBefore, got)
	}
	if err := schedules.Cancel(ctx, mallory, mh.ID, malloryRepeat.ID, ""); err != nil {
		t.Errorf("mallory cancels own repeated schedule: %v", err)
	}
	if err := schedules.Cancel(ctx, alice, h.ID, repeatSchedule.ID, ""); err != nil {
		t.Errorf("alice cancels own repeated schedule: %v", err)
	}
	return malloryQuest
}
