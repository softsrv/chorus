//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// scheduleWorld is one household (Pacific/Auckland, so local dates differ
// from UTC) with an admin, its services and helpers for the schedule tests.
type scheduleWorld struct {
	t         *testing.T
	ctx       context.Context
	q         *db.Queries
	pool      *pgxpool.Pool
	admin     uuid.UUID
	h         uuid.UUID
	loc       *time.Location
	quests    *app.QuestService
	family    *app.FamilyService
	schedules *app.QuestScheduleService
	// pin is the household's admin PIN once setAdminPin set one; the
	// helpers pass it on every admin-gated call.
	pin string
}

func newScheduleWorld(t *testing.T, prefix string) *scheduleWorld {
	t.Helper()
	return newScheduleWorldIn(t, prefix, "Pacific/Auckland")
}

// newScheduleWorldIn is newScheduleWorld for a household in timezone tz.
// The household's schedules are deleted when the test ends: the test
// database is shared, and a repeated schedule left behind would make its
// household due at every later test's rollover.
func newScheduleWorldIn(t *testing.T, prefix, tz string) *scheduleWorld {
	t.Helper()
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	ctx := context.Background()
	admin := registerVerified(t, pool, authSvc, mailer, prefix).User.ID
	h, err := app.NewHouseholdService(q, pool).Create(ctx, admin, app.HouseholdInput{Name: "Schedulers", Timezone: tz})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM quest_schedules WHERE household_id = $1`, h.ID); err != nil {
			t.Errorf("delete schedules of %s: %v", h.ID, err)
		}
	})
	return &scheduleWorld{
		t: t, ctx: ctx, q: q, pool: pool, admin: admin, h: h.ID, loc: loc,
		quests:    app.NewQuestService(q, pool),
		family:    app.NewFamilyService(q, pool, 4),
		schedules: app.NewQuestScheduleService(q, pool),
	}
}

// setAdminPin sets the household's admin PIN; later helper calls pass it.
func (w *scheduleWorld) setAdminPin(pin string) {
	w.t.Helper()
	if err := w.family.SetAdminPin(w.ctx, w.admin, w.h, pin, w.pin); err != nil {
		w.t.Fatalf("set admin pin: %v", err)
	}
	w.pin = pin
}

func (w *scheduleWorld) member(name string) uuid.UUID {
	w.t.Helper()
	m, err := w.family.Create(w.ctx, w.admin, w.h, app.FamilyMemberInput{Name: name}, w.pin)
	if err != nil {
		w.t.Fatalf("create member %s: %v", name, err)
	}
	return m.ID
}

func (w *scheduleWorld) quest(in app.QuestInput) uuid.UUID {
	w.t.Helper()
	qv, err := w.quests.Create(w.ctx, w.admin, w.h, in, w.pin)
	if err != nil {
		w.t.Fatalf("create quest %s: %v", in.Name, err)
	}
	return qv.ID
}

// localMidnight is the start of the household-local day days after today.
func (w *scheduleWorld) localMidnight(days int) time.Time {
	n := time.Now().In(w.loc)
	return time.Date(n.Year(), n.Month(), n.Day()+days, 0, 0, 0, 0, w.loc)
}

func (w *scheduleWorld) date(days int) string {
	return w.localMidnight(days).Format(time.DateOnly)
}

func (w *scheduleWorld) schedule(quest, member uuid.UUID, days int) app.QuestSchedule {
	w.t.Helper()
	s, err := w.schedules.Schedule(w.ctx, w.admin, w.h, app.ScheduleInput{QuestID: quest, MemberID: member, Date: w.date(days)}, w.pin)
	if err != nil {
		w.t.Fatalf("schedule: %v", err)
	}
	return s
}

// scheduleOn schedules the quest for the member on a household-local date,
// repeated when repeat is set.
func (w *scheduleWorld) scheduleOn(quest, member uuid.UUID, date string, repeat bool) app.QuestSchedule {
	w.t.Helper()
	s, err := w.schedules.Schedule(w.ctx, w.admin, w.h, app.ScheduleInput{QuestID: quest, MemberID: member, Date: date, Repeat: repeat}, w.pin)
	if err != nil {
		w.t.Fatalf("schedule on %s (repeat %v): %v", date, repeat, err)
	}
	if s.Repeat != repeat {
		w.t.Fatalf("stored schedule repeat = %v, want %v", s.Repeat, repeat)
	}
	return s
}

// claim reads the quest's holder and claimed_at straight from the table.
func (w *scheduleWorld) claim(quest uuid.UUID) (*uuid.UUID, pgtype.Timestamptz) {
	w.t.Helper()
	got, err := w.q.GetHouseholdQuest(w.ctx, db.GetHouseholdQuestParams{HouseholdID: w.h, ID: quest})
	if err != nil {
		w.t.Fatalf("get quest: %v", err)
	}
	return got.ClaimedBy, got.ClaimedAt
}

func (w *scheduleWorld) hasSchedule(id uuid.UUID) bool {
	w.t.Helper()
	for _, got := range w.scheduleIDs() {
		if got == id {
			return true
		}
	}
	return false
}

func (w *scheduleWorld) markDone(quest, member uuid.UUID) {
	w.t.Helper()
	if _, err := w.quests.MarkDone(w.ctx, w.admin, w.h, quest, app.MemberAction{MemberID: member}); err != nil {
		w.t.Fatalf("mark done: %v", err)
	}
}

func (w *scheduleWorld) rollover(now time.Time) int {
	w.t.Helper()
	n, err := app.RolloverDueHouseholds(w.ctx, w.q, w.pool, now)
	if err != nil {
		w.t.Fatalf("RolloverDueHouseholds: %v", err)
	}
	return n
}

// holder reads the quest back through QuestService.List, as the member's
// Mine list does.
func (w *scheduleWorld) holder(quest uuid.UUID) *uuid.UUID {
	w.t.Helper()
	list, _, err := w.quests.List(w.ctx, w.admin, w.h, app.QuestPage{Limit: 100})
	if err != nil {
		w.t.Fatalf("list quests: %v", err)
	}
	for _, v := range list {
		if v.ID == quest {
			return v.ClaimedBy
		}
	}
	w.t.Fatalf("quest %s not in the list", quest)
	return nil
}

func (w *scheduleWorld) scheduleIDs() []uuid.UUID {
	w.t.Helper()
	list, err := w.schedules.List(w.ctx, w.admin, w.h, w.pin)
	if err != nil {
		w.t.Fatalf("list schedules: %v", err)
	}
	ids := make([]uuid.UUID, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	return ids
}

func isHeldBy(got *uuid.UUID, want uuid.UUID) bool { return got != nil && *got == want }

