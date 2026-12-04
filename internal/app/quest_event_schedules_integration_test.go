//go:build integration

package app_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_EventQuestSchedules proves claims 1.14 and 1.16 against
// real Postgres: no schedule, one-off or repeated, is created for a special
// event quest (a 422 on quest_id, no row written, even for today and even at
// the query itself), and a schedule row that already exists for a quest later
// made an event quest never shows in a member's Coming up. Event quests are
// given their window with a direct household-scoped UPDATE (setEvent).
func TestIntegration_EventQuestSchedules(t *testing.T) {
	t.Run("schedule_refused_for_event_quest", func(t *testing.T) {
		w := newScheduleWorld(t, "schedeventno")
		sam := w.member("Sam")
		w.setAdminPin("4321")
		event := w.eventQuest("Birthday clean-up", 5, span{start: 0, end: 2})
		normal := w.quest(app.QuestInput{Name: "Feed the cat", Points: num(5)})

		for _, c := range []struct {
			name   string
			date   string
			repeat bool
		}{
			{"one-off tomorrow", w.date(1), false},
			{"repeated tomorrow", w.date(1), true},
			{"one-off today", w.date(0), false},
			{"repeated today", w.date(0), true},
		} {
			_, err := w.schedules.Schedule(w.ctx, w.admin, w.h, app.ScheduleInput{QuestID: event, MemberID: sam, Date: c.date, Repeat: c.repeat}, w.pin)
			var ve *app.ValidationError
			if !errors.As(err, &ve) || ve.Fields["quest_id"] == "" {
				t.Errorf("%s: err = %v, want a ValidationError on quest_id", c.name, err)
			}
		}
		if ids := w.scheduleIDs(); len(ids) != 0 {
			t.Fatalf("schedules after refused event schedules: %v, want none", ids)
		}

		// The statement refuses an event quest as well, for a caller that
		// skips the service.
		_, err := w.q.CreateQuestSchedule(w.ctx, db.CreateQuestScheduleParams{
			ID: uuid.Must(uuid.NewV7()), StartDate: w.eventDay(1), HouseholdID: w.h, QuestID: event, MemberID: sam,
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("CreateQuestSchedule of an event quest: err = %v, want pgx.ErrNoRows", err)
		}
		if ids := w.scheduleIDs(); len(ids) != 0 {
			t.Fatalf("schedules after the refused insert: %v, want none", ids)
		}

		// A normal quest is still scheduled, and a missing quest is still
		// ErrNotFound, not a validation error.
		w.schedule(normal, sam, 1)
		_, err = w.schedules.Schedule(w.ctx, w.admin, w.h, app.ScheduleInput{QuestID: uuid.New(), MemberID: sam, Date: w.date(1)}, w.pin)
		if !errors.Is(err, app.ErrNotFound) {
			t.Errorf("schedule of a missing quest: err = %v, want ErrNotFound", err)
		}

		// Turning the quest back into a normal one lets it be scheduled.
		w.setEvent(event, nil)
		w.schedule(event, sam, 2)
	})

	t.Run("upcoming_omits_stale_event_schedules", func(t *testing.T) {
		w := newScheduleWorld(t, "schedeventup")
		sam := w.member("Sam")
		w.setAdminPin("4321")
		oneOff := w.quest(app.QuestInput{Name: "Holiday tidy", Points: num(5)})
		repeating := w.quest(app.QuestInput{Name: "Trip packing", Points: num(5)})
		normal := w.quest(app.QuestInput{Name: "Brush the dog", Points: num(5)})
		oneOffS := w.scheduleOn(oneOff, sam, w.date(2), false)
		repeatingS := w.scheduleOn(repeating, sam, w.date(1), true)
		normalS := w.scheduleOn(normal, sam, w.date(3), false)

		up, err := w.schedules.Upcoming(w.ctx, w.admin, w.h, sam)
		if err != nil || len(up) != 3 {
			t.Fatalf("Upcoming before the quests become events = %+v, %v; want 3 items", up, err)
		}

		w.setEvent(oneOff, &span{start: 2, end: 2})
		w.setEvent(repeating, &span{start: 1, end: 4})
		up, err = w.schedules.Upcoming(w.ctx, w.admin, w.h, sam)
		if err != nil {
			t.Fatalf("Upcoming: %v", err)
		}
		if len(up) != 1 || up[0].ID != normalS.ID {
			t.Fatalf("Upcoming with stale event schedules = %+v, want only the normal quest's schedule", up)
		}

		// The stale rows stay for the admin to see and remove, and the
		// rollover never assigns them.
		for _, id := range []uuid.UUID{oneOffS.ID, repeatingS.ID} {
			if !w.hasSchedule(id) {
				t.Errorf("stale schedule %s was deleted, want it kept", id)
			}
		}
		w.rollover(w.localMidnight(2).Add(time.Minute))
		for _, quest := range []uuid.UUID{oneOff, repeating} {
			if h := w.holder(quest); h != nil {
				t.Errorf("rollover assigned event quest %s to %v, want nobody", quest, h)
			}
		}
		for _, id := range []uuid.UUID{oneOffS.ID, repeatingS.ID} {
			if !w.hasSchedule(id) {
				t.Errorf("stale schedule %s was consumed by the rollover, want it kept", id)
			}
		}
		for _, id := range []uuid.UUID{oneOffS.ID, repeatingS.ID, normalS.ID} {
			if err := w.schedules.Cancel(w.ctx, w.admin, w.h, id, w.pin); err != nil {
				t.Fatalf("cancel leftover schedule: %v", err)
			}
		}
	})
}
