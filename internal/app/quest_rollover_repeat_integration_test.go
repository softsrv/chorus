//go:build integration

package app_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_QuestRolloverRepeat proves the repeated schedule against
// real Postgres, through RolloverDueHouseholds as the midnight pass runs it:
// a repeated schedule assigns its quest at every household-local midnight
// at which the quest is free, is never consumed, and its cadence is the
// quest's own cooldown; a one-off fires on its day only. MarkDone stamps
// the cooldown from the real clock (today), so each timeline starts today
// and the passes run at later local midnights.
func TestIntegration_QuestRolloverRepeat(t *testing.T) {
	// CLM-2, CLM-7: a 1-day quest is assigned at each of three midnights,
	// the member marking it done between; the row stays, and a second run
	// of the same local day writes nothing.
	t.Run("daily_assigned_every_midnight", func(t *testing.T) {
		w := newScheduleWorld(t, "repdaily")
		sam := w.member("Sam")
		cat := w.quest(app.QuestInput{Name: "Feed the cat", Points: num(5), RepeatDays: num(1)})
		s := w.scheduleOn(cat, sam, w.date(1), true)
		for day := 1; day <= 3; day++ {
			at := w.localMidnight(day).Add(time.Minute)
			w.rollover(at)
			holder, claimedAt := w.claim(cat)
			if !isHeldBy(holder, sam) || !claimedAt.Time.Equal(at) {
				t.Fatalf("day %d: claimed_by=%v claimed_at=%v, want Sam at %v", day, holder, claimedAt.Time, at)
			}
			if !w.hasSchedule(s.ID) {
				t.Fatalf("day %d: repeated schedule consumed", day)
			}
			// Same local day again (as after a restart): nothing new.
			w.rollover(at.Add(time.Minute))
			if holder, again := w.claim(cat); !isHeldBy(holder, sam) || !again.Time.Equal(at) {
				t.Fatalf("day %d second run: claimed_by=%v claimed_at=%v, want unchanged %v", day, holder, again.Time, at)
			}
			// Done today: the cooldown ends at tomorrow's real local
			// midnight, before the next pass.
			w.markDone(cat, sam)
		}
	})

	// CLM-1: a 7-day quest done today rests until the local midnight 7
	// days on; the six passes before it assign nothing, that one does.
	t.Run("weekly_waits_for_cooldown", func(t *testing.T) {
		w := newScheduleWorld(t, "repweekly")
		sam := w.member("Sam")
		room := w.quest(app.QuestInput{Name: "Clean your room", Points: num(5), RepeatDays: num(7)})
		if _, err := w.quests.Accept(w.ctx, w.admin, w.h, room, app.MemberAction{MemberID: sam}); err != nil {
			t.Fatalf("accept: %v", err)
		}
		w.markDone(room, sam)
		s := w.scheduleOn(room, sam, w.date(1), true)
		for day := 1; day <= 6; day++ {
			w.rollover(w.localMidnight(day).Add(time.Minute))
			if holder, _ := w.claim(room); holder != nil {
				t.Fatalf("day %d: resting quest assigned to %v", day, holder)
			}
			if !w.hasSchedule(s.ID) {
				t.Fatalf("day %d: repeated schedule consumed while the quest rested", day)
			}
		}
		w.rollover(w.localMidnight(7).Add(time.Minute))
		if holder, _ := w.claim(room); !isHeldBy(holder, sam) {
			t.Fatalf("day 7: claimed_by = %v, want Sam once the cooldown ended", holder)
		}
	})

	// CLM-1, CLM-7: two households in different timezones each assign a
	// repeated schedule at their own local midnight of the same date D.
	t.Run("each_timezone_at_its_own_midnight", func(t *testing.T) {
		akl := newScheduleWorld(t, "repakl")
		lax := newScheduleWorldIn(t, "replax", "America/Los_Angeles")
		aklKid, laxKid := akl.member("Kia"), lax.member("Lou")
		aklQuest := akl.quest(app.QuestInput{Name: "Auckland chore", Points: num(1)})
		laxQuest := lax.quest(app.QuestInput{Name: "LA chore", Points: num(1)})
		dayD := akl.date(2)
		akl.scheduleOn(aklQuest, aklKid, dayD, true)
		lax.scheduleOn(laxQuest, laxKid, dayD, true)
		aklAt := akl.localMidnight(2).Add(time.Hour)
		if got := aklAt.In(lax.loc).Format(time.DateOnly); got >= dayD {
			t.Fatalf("test setup: Los Angeles date at %v is %s, want before %s", aklAt, got, dayD)
		}
		akl.rollover(aklAt)
		if holder, _ := akl.claim(aklQuest); !isHeldBy(holder, aklKid) {
			t.Fatalf("Auckland after its midnight: %v, want %v", holder, aklKid)
		}
		if holder, _ := lax.claim(laxQuest); holder != nil {
			t.Fatalf("Los Angeles assigned before its own midnight: %v", holder)
		}
		d, err := time.Parse(time.DateOnly, dayD)
		if err != nil {
			t.Fatalf("parse D: %v", err)
		}
		laxAt := time.Date(d.Year(), d.Month(), d.Day(), 1, 0, 0, 0, lax.loc)
		lax.rollover(laxAt)
		if holder, _ := lax.claim(laxQuest); !isHeldBy(holder, laxKid) {
			t.Fatalf("Los Angeles after its midnight: %v, want %v", holder, laxKid)
		}
		// laxAt is already D+1 in Auckland, so that run is also Auckland's
		// next midnight pass: its quest is still Kia's, re-assigned there
		// after the end-of-day expiry, and never Lou's.
		if holder, _ := akl.claim(aklQuest); !isHeldBy(holder, aklKid) {
			t.Fatalf("Auckland after Los Angeles's pass: %v, want %v", holder, aklKid)
		}
	})

	// CLM-3 (a): abandoned, the quest is assigned again at the next pass.
	t.Run("abandoned_reassigned_next_midnight", func(t *testing.T) {
		w := newScheduleWorld(t, "repabandon")
		sam := w.member("Sam")
		q := w.quest(app.QuestInput{Name: "Dishes", Points: num(5)})
		w.scheduleOn(q, sam, w.date(1), true)
		day1 := w.localMidnight(1).Add(time.Minute)
		w.rollover(day1)
		if holder, _ := w.claim(q); !isHeldBy(holder, sam) {
			t.Fatalf("day 1: %v, want Sam", holder)
		}
		if _, err := w.quests.Abandon(w.ctx, w.admin, w.h, q, app.MemberAction{MemberID: sam}); err != nil {
			t.Fatalf("abandon: %v", err)
		}
		w.rollover(day1.Add(time.Minute))
		if holder, _ := w.claim(q); holder != nil {
			t.Fatalf("second run of day 1 re-assigned the abandoned quest to %v", holder)
		}
		day2 := w.localMidnight(2).Add(time.Minute)
		w.rollover(day2)
		if holder, claimedAt := w.claim(q); !isHeldBy(holder, sam) || !claimedAt.Time.Equal(day2) {
			t.Fatalf("day 2: %v at %v, want Sam at %v", holder, claimedAt.Time, day2)
		}
	})

	// CLM-3 (b): left unfinished, the quest is returned by the end-of-day
	// expiry and assigned again in the same pass, with a fresh claimed_at.
	t.Run("expired_reassigned_same_pass", func(t *testing.T) {
		w := newScheduleWorld(t, "repexpire")
		sam := w.member("Sam")
		q := w.quest(app.QuestInput{Name: "Recycling", Points: num(5)})
		w.scheduleOn(q, sam, w.date(1), true)
		w.rollover(w.localMidnight(1).Add(time.Minute))
		day2 := w.localMidnight(2).Add(time.Minute)
		w.rollover(day2)
		got, err := w.q.GetHouseholdQuest(w.ctx, db.GetHouseholdQuestParams{HouseholdID: w.h, ID: q})
		if err != nil {
			t.Fatalf("get quest: %v", err)
		}
		if !isHeldBy(got.ClaimedBy, sam) || !got.ClaimedAt.Time.Equal(day2) {
			t.Fatalf("day 2: %v at %v, want Sam at %v (expired first, then assigned)", got.ClaimedBy, got.ClaimedAt.Time, day2)
		}
		if want := w.localMidnight(3); !got.ClaimExpiresAt.Time.Equal(want) {
			t.Errorf("claim_expires_at = %v, want %v", got.ClaimExpiresAt.Time, want)
		}
	})

	// CLM-4: once cancelled, a repeated schedule never assigns again and
	// leaves the list and Upcoming; the quest already assigned is kept.
	t.Run("cancel_stops_future_assignments", func(t *testing.T) {
		w := newScheduleWorld(t, "repcancel")
		sam := w.member("Sam")
		w.setAdminPin("4321")
		q := w.quest(app.QuestInput{Name: "Walk the dog", Points: num(5)})
		s := w.scheduleOn(q, sam, w.date(1), true)
		w.rollover(w.localMidnight(1).Add(time.Minute))
		if holder, _ := w.claim(q); !isHeldBy(holder, sam) {
			t.Fatalf("day 1: %v, want Sam", holder)
		}
		w.markDone(q, sam)
		if err := w.schedules.Cancel(w.ctx, w.admin, w.h, s.ID, w.pin); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		for day := 2; day <= 4; day++ {
			w.rollover(w.localMidnight(day).Add(time.Minute))
			if holder, _ := w.claim(q); holder != nil {
				t.Fatalf("day %d: cancelled schedule assigned to %v", day, holder)
			}
		}
		if ids := w.scheduleIDs(); len(ids) != 0 {
			t.Errorf("schedules after cancel: %v, want none", ids)
		}
		up, err := w.schedules.Upcoming(w.ctx, w.admin, w.h, sam)
		if err != nil || len(up) != 0 {
			t.Errorf("Upcoming after cancel = %+v, %v; want empty", up, err)
		}
		pending, err := w.quests.ListPending(w.ctx, w.admin, w.h, w.pin)
		if err != nil || len(pending) != 1 || pending[0].QuestID != q {
			t.Errorf("completion of the assigned quest after cancel = %+v, %v; want Sam's one kept", pending, err)
		}
	})

	// CLM-5: a one-off fires on its day only and ends there, assigned or
	// skipped for a held quest; one skipped for age is kept.
	t.Run("one_off_ends_with_its_day", func(t *testing.T) {
		w := newScheduleWorld(t, "reponeoff")
		sam, ann, kid := w.member("Sam"), w.member("Ann"), w.member("Kid")
		n := time.Now().In(w.loc)
		bday := time.Date(n.Year()-5, n.Month(), n.Day(), 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		if _, err := w.family.SetBirthday(w.ctx, w.admin, w.h, kid, &bday, ""); err != nil {
			t.Fatalf("set birthday: %v", err)
		}
		free := w.quest(app.QuestInput{Name: "Free", Points: num(5)})
		held := w.quest(app.QuestInput{Name: "Held", Points: num(5)})
		adult := w.quest(app.QuestInput{Name: "Adult", Points: num(5), MinAge: num(16)})
		if _, err := w.quests.Accept(w.ctx, w.admin, w.h, held, app.MemberAction{MemberID: ann}); err != nil {
			t.Fatalf("Ann accept: %v", err)
		}
		// A repeated schedule of an unrelated quest keeps the household
		// due at the next midnight, so that pass runs for it: its
		// end-of-day expiry first, then the assign sweep.
		other := w.quest(app.QuestInput{Name: "Other", Points: num(5)})
		// Today's pass has not run for this household yet.
		freeS := w.scheduleOn(free, sam, w.date(0), false)
		heldS := w.scheduleOn(held, sam, w.date(0), false)
		ageS := w.scheduleOn(adult, kid, w.date(0), false)
		otherS := w.scheduleOn(other, ann, w.date(0), true)
		w.rollover(time.Now())
		if holder, _ := w.claim(free); !isHeldBy(holder, sam) {
			t.Fatalf("free one-off: %v, want Sam", holder)
		}
		if holder, _ := w.claim(held); !isHeldBy(holder, ann) {
			t.Fatalf("held quest moved to %v, want Ann kept", holder)
		}
		if holder, _ := w.claim(adult); holder != nil {
			t.Fatalf("out-of-age one-off assigned to %v", holder)
		}
		if w.hasSchedule(freeS.ID) || w.hasSchedule(heldS.ID) {
			t.Fatalf("one-offs after their day: %v, want the assigned and the held-skip ones gone", w.scheduleIDs())
		}
		if !w.hasSchedule(ageS.ID) {
			t.Fatalf("age-skipped one-off removed, want it kept")
		}
		// Next midnight: the end-of-day rule runs first, so Sam's unfinished
		// scheduled hold and Ann's own hold both go back to the pool; then
		// no one-off retries, so none of the three is assigned afresh.
		w.rollover(w.localMidnight(1).Add(time.Minute))
		for name, q := range map[string]uuid.UUID{"free": free, "held": held, "adult": adult} {
			if holder, at := w.claim(q); holder != nil || at.Valid {
				t.Errorf("%s quest the day after its one-off: held by %v at %v, want back in the pool", name, holder, at.Time)
			}
		}
		if ids := w.scheduleIDs(); len(ids) != 2 || !w.hasSchedule(ageS.ID) || !w.hasSchedule(otherS.ID) {
			t.Errorf("schedules the day after: %v, want only the age-skipped %v and the repeated %v", ids, ageS.ID, otherS.ID)
		}
	})

	// CLM-8: a repeated schedule that finds its quest held by another
	// member, or its member outside the age range, assigns nothing, keeps
	// the schedule, raises no error and tries again at the next pass.
	t.Run("held_or_age_blocked_kept_and_retried", func(t *testing.T) {
		w := newScheduleWorld(t, "repheld")
		sam, ann, kid := w.member("Sam"), w.member("Ann"), w.member("Kid")
		n := time.Now().In(w.loc)
		bday := time.Date(n.Year()-5, n.Month(), n.Day(), 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		if _, err := w.family.SetBirthday(w.ctx, w.admin, w.h, kid, &bday, ""); err != nil {
			t.Fatalf("set birthday: %v", err)
		}
		held := w.quest(app.QuestInput{Name: "Held", Points: num(5)})
		adult := w.quest(app.QuestInput{Name: "Adult", Points: num(5), MinAge: num(16)})
		if _, err := w.quests.Accept(w.ctx, w.admin, w.h, held, app.MemberAction{MemberID: ann}); err != nil {
			t.Fatalf("Ann accept: %v", err)
		}
		_, annAt := w.claim(held)
		heldS := w.scheduleOn(held, sam, w.date(0), true)
		ageS := w.scheduleOn(adult, kid, w.date(0), true)
		w.rollover(time.Now())
		if holder, at := w.claim(held); !isHeldBy(holder, ann) || !at.Time.Equal(annAt.Time) {
			t.Fatalf("held quest after the pass: %v at %v, want Ann's claim unchanged", holder, at.Time)
		}
		if !w.hasSchedule(heldS.ID) || !w.hasSchedule(ageS.ID) {
			t.Fatalf("skipped repeated schedules removed: %v", w.scheduleIDs())
		}
		// Ann's hold ends at midnight; the next pass gives it to Sam.
		w.rollover(w.localMidnight(1).Add(time.Minute))
		if holder, _ := w.claim(held); !isHeldBy(holder, sam) {
			t.Fatalf("day 1: held quest %v, want Sam once free", holder)
		}
		for day := 1; day <= 2; day++ {
			if day == 2 {
				w.rollover(w.localMidnight(2).Add(time.Minute))
			}
			if holder, _ := w.claim(adult); holder != nil {
				t.Fatalf("day %d: out-of-age member assigned: %v", day, holder)
			}
			if !w.hasSchedule(ageS.ID) || !w.hasSchedule(heldS.ID) {
				t.Fatalf("day %d: repeated schedules: %v, want both kept", day, w.scheduleIDs())
			}
		}
	})
}
