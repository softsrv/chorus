//go:build integration

package app_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// TestIntegration_RolloverIgnoresEventQuestSchedules proves claim 1.17: a
// schedule row of an event quest (written while the quest was normal, so the
// row is stale) is never acted on by the rollover. Its quest is not assigned,
// even inside the window, and a one-off row is not deleted; a repeating row
// stays. Ordinary scheduled quests beside them are assigned and their
// finished one-offs ended, as before.
func TestIntegration_RolloverIgnoresEventQuestSchedules(t *testing.T) {
	eachZone(t, "evrollover", func(t *testing.T, w *scheduleWorld) {
		ann := w.member("Ann")
		oneOff := w.quest(app.QuestInput{Name: "Event one-off", Points: num(1)})
		repeating := w.quest(app.QuestInput{Name: "Event repeating", Points: num(1)})
		ctlOne := w.quest(app.QuestInput{Name: "Control one-off", Points: num(1)})
		ctlRep := w.quest(app.QuestInput{Name: "Control repeating", Points: num(1)})

		day := w.date(1)
		oneOffRow := w.scheduleOn(oneOff, ann, day, false)
		repeatRow := w.scheduleOn(repeating, ann, day, true)
		ctlOneRow := w.scheduleOn(ctlOne, ann, day, false)
		ctlRepRow := w.scheduleOn(ctlRep, ann, day, true)

		// Both become event quests, open through tomorrow's pass.
		w.setEvent(oneOff, &span{0, 2})
		w.setEvent(repeating, &span{0, 2})

		w.rollover(w.localMidnight(1).Add(time.Minute))

		for name, id := range map[string]uuid.UUID{"one-off event": oneOff, "repeating event": repeating} {
			if holder, _ := w.claim(id); holder != nil {
				t.Errorf("%s quest was assigned to %v through a stale schedule", name, holder)
			}
		}
		if !w.hasSchedule(oneOffRow.ID) {
			t.Error("the one-off row of an event quest was deleted by the rollover")
		}
		if !w.hasSchedule(repeatRow.ID) {
			t.Error("the repeating row of an event quest was deleted by the rollover")
		}

		if holder, _ := w.claim(ctlOne); !isHeldBy(holder, ann) {
			t.Errorf("ordinary one-off quest held by %v, want Ann", holder)
		}
		if holder, _ := w.claim(ctlRep); !isHeldBy(holder, ann) {
			t.Errorf("ordinary repeating quest held by %v, want Ann", holder)
		}
		if w.hasSchedule(ctlOneRow.ID) {
			t.Error("the ordinary one-off row was not ended after it was assigned")
		}
		if !w.hasSchedule(ctlRepRow.ID) {
			t.Error("the ordinary repeating row was removed")
		}
	})
}
