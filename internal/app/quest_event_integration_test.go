//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// Special event quests at the database: the window rule (quest_event_state,
// the one owner), the claim, mark-done, re-date, reject and view paths that
// apply it. P1 stores the dates directly: the service takes no event input
// until the API play lands, so these tests write the two columns with a
// household-scoped UPDATE (setEvent) and re-date through UpdateHouseholdQuest.

// eventDay is the household-local calendar date days after today as a DATE.
func (w *scheduleWorld) eventDay(days int) pgtype.Date {
	m := w.localMidnight(days)
	return pgtype.Date{Time: time.Date(m.Year(), m.Month(), m.Day(), 0, 0, 0, 0, time.UTC), Valid: true}
}

// span is an event window in household-local days from today: start and end
// are inclusive offsets (-1 is yesterday).
type span struct{ start, end int }

// setEvent gives a stored quest the window s, or none (a normal quest) when s
// is nil, straight in the table.
func (w *scheduleWorld) setEvent(quest uuid.UUID, s *span) {
	w.t.Helper()
	var start, end pgtype.Date
	if s != nil {
		start, end = w.eventDay(s.start), w.eventDay(s.end)
	}
	if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET event_start_date = $3, event_end_date = $4
		WHERE household_id = $1 AND id = $2`, w.h, quest, start, end); err != nil {
		w.t.Fatalf("set event window: %v", err)
	}
}

// eventQuest creates a quest and gives it the window s.
func (w *scheduleWorld) eventQuest(name string, points int64, s span) uuid.UUID {
	w.t.Helper()
	id := w.quest(app.QuestInput{Name: name, Points: num(points)})
	w.setEvent(id, &s)
	return id
}

// redate is UpdateHouseholdQuest with the quest's own fields, the new
// repeat_days and the window s (none when nil).
func (w *scheduleWorld) redate(quest uuid.UUID, s *span, repeatDays int32) db.HouseholdQuest {
	w.t.Helper()
	cur, err := w.q.GetHouseholdQuest(w.ctx, db.GetHouseholdQuestParams{HouseholdID: w.h, ID: quest})
	if err != nil {
		w.t.Fatalf("get quest: %v", err)
	}
	p := db.UpdateHouseholdQuestParams{
		HouseholdID: w.h, ID: quest, Name: cur.Name, Points: cur.Points, RepeatDays: repeatDays, Notes: cur.Notes,
		Shareable: cur.Shareable, TeamworkBonus: cur.TeamworkBonus, StreakBonus: cur.StreakBonus, MinAge: cur.MinAge, MaxAge: cur.MaxAge,
	}
	if s != nil {
		p.EventStartDate, p.EventEndDate = w.eventDay(s.start), w.eventDay(s.end)
	}
	got, err := w.q.UpdateHouseholdQuest(w.ctx, p)
	if err != nil {
		w.t.Fatalf("update quest: %v", err)
	}
	return got
}

// listed is the quest as the list route shows it now.
func (w *scheduleWorld) listed(quest uuid.UUID) app.QuestView {
	w.t.Helper()
	list, _, err := w.quests.List(w.ctx, w.admin, w.h, app.QuestPage{Limit: 100})
	if err != nil {
		w.t.Fatalf("list quests: %v", err)
	}
	for _, v := range list {
		if v.ID == quest {
			return v
		}
	}
	w.t.Fatalf("quest %s not in the list", quest)
	return app.QuestView{}
}

func (w *scheduleWorld) mustAccept(quest, member uuid.UUID) app.QuestView {
	w.t.Helper()
	v, err := w.accept(quest, member)
	if err != nil {
		w.t.Fatalf("accept: %v", err)
	}
	return v
}

func (w *scheduleWorld) pendingCompletion(quest uuid.UUID) uuid.UUID {
	w.t.Helper()
	var id uuid.UUID
	if err := w.pool.QueryRow(w.ctx, `SELECT id FROM quest_completions WHERE household_id = $1 AND quest_id = $2 AND status = 'pending'`, w.h, quest).Scan(&id); err != nil {
		w.t.Fatalf("pending completion of %s: %v", quest, err)
	}
	return id
}

// wantState checks the quest as listed: its event_state, event_done and
// whether a completion waits for approval.
func (w *scheduleWorld) wantState(label string, quest uuid.UUID, state string, done, awaiting bool) app.QuestView {
	w.t.Helper()
	v := w.listed(quest)
	if v.EventState != state || v.EventDone != done || v.AwaitingApproval != awaiting {
		w.t.Fatalf("%s: event_state=%q event_done=%v awaiting=%v, want %q %v %v", label, v.EventState, v.EventDone, v.AwaitingApproval, state, done, awaiting)
	}
	return v
}

func (w *scheduleWorld) wantTaken(label string, quest, member uuid.UUID) {
	w.t.Helper()
	if _, err := w.accept(quest, member); !errors.Is(err, app.ErrQuestTaken) {
		w.t.Fatalf("%s: accept = %v, want ErrQuestTaken", label, err)
	}
}

func (w *scheduleWorld) wantTime(label string, got pgtype.Timestamptz, want time.Time) {
	w.t.Helper()
	if !got.Valid || !got.Time.Equal(want) {
		w.t.Fatalf("%s: %v (valid %v), want %v", label, got.Time, got.Valid, want)
	}
}

// eachZone runs f in a household in Auckland (ahead of UTC) and one in Los
// Angeles (behind it): the window is the household's local one in both.
func eachZone(t *testing.T, prefix string, f func(t *testing.T, w *scheduleWorld)) {
	t.Helper()
	for _, tz := range []string{"Pacific/Auckland", "America/Los_Angeles"} {
		t.Run(tz, func(t *testing.T) { f(t, newScheduleWorldIn(t, prefix, tz)) })
	}
}

// TestIntegration_EventQuestClaim proves claim 1.3: an event quest cannot be
// accepted (ClaimQuest) or assigned from a schedule (AssignScheduledQuest)
// before or after its window, in either of two time zones; inside the window
// it can; a normal quest is accepted as before.
func TestIntegration_EventQuestClaim(t *testing.T) {
	eachZone(t, "evclaim", func(t *testing.T, w *scheduleWorld) {
		ann := w.member("Ann")
		for _, tc := range []struct {
			name string
			win  *span
			ok   bool
		}{
			{"yesterday only", &span{-1, -1}, false},
			{"starts tomorrow", &span{1, 1}, false},
			{"ended last week", &span{-9, -2}, false},
			{"today only", &span{0, 0}, true},
			{"range around today", &span{-2, 3}, true},
			{"ends today", &span{-3, 0}, true},
			{"starts today", &span{0, 4}, true},
			{"no dates", nil, true},
		} {
			t.Run("accept/"+tc.name, func(t *testing.T) {
				id := w.quest(app.QuestInput{Name: tc.name, Points: num(1)})
				w.setEvent(id, tc.win)
				v, err := w.accept(id, ann)
				switch {
				case tc.ok && (err != nil || !isHeldBy(v.ClaimedBy, ann)):
					t.Fatalf("accept inside the window: %v (held by %v)", err, v.ClaimedBy)
				case !tc.ok && !errors.Is(err, app.ErrQuestTaken):
					t.Fatalf("accept outside the window = %v, want ErrQuestTaken", err)
				}
				if !tc.ok {
					if holder, _ := w.claim(id); holder != nil {
						t.Fatalf("a refused accept still left the quest held by %v", holder)
					}
				}
			})
			t.Run("assign/"+tc.name, func(t *testing.T) {
				id := w.quest(app.QuestInput{Name: tc.name, Points: num(1)})
				w.setEvent(id, tc.win)
				_, err := w.q.AssignScheduledQuest(w.ctx, db.AssignScheduledQuestParams{
					HouseholdID: w.h, ID: id, MemberID: &ann, Now: pgtype.Timestamptz{Time: time.Now(), Valid: true},
				})
				switch {
				case tc.ok && err != nil:
					t.Fatalf("assign inside the window: %v", err)
				case !tc.ok && !errors.Is(err, pgx.ErrNoRows):
					t.Fatalf("assign outside the window = %v, want no row", err)
				}
				holder, _ := w.claim(id)
				if tc.ok != isHeldBy(holder, ann) {
					t.Fatalf("holder after assign = %v, want held = %v", holder, tc.ok)
				}
			})
		}
	})
}

// TestIntegration_EventQuestMarkDone proves claim 1.4: completing an event
// quest inside its window leaves it done and closed until the window's end
// (available_at is the local midnight after the end date), still listed, not
// claimable by anyone, and untouched by the rollover or a list's catch-up; a
// hold left from before a re-date that now lies outside the window cannot be
// completed.
func TestIntegration_EventQuestMarkDone(t *testing.T) {
	eachZone(t, "evdone", func(t *testing.T, w *scheduleWorld) {
		ann, ben := w.member("Ann"), w.member("Ben")

		t.Run("done and closed, nothing refreshes it", func(t *testing.T) {
			id := w.eventQuest("Trip chores", 5, span{0, 1})
			w.wantState("before accept", id, "open", false, false)
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			v := w.wantState("after mark-done", id, "open", true, true)
			w.wantTime("closes with the window", v.AvailableAt, w.localMidnight(2))
			w.wantTaken("done event, another member", id, ben)
			w.wantTaken("done event, same member", id, ann)

			// A rollover pass tomorrow, still inside the window, and a list
			// (which catches the household up) change nothing.
			w.rollover(w.localMidnight(1).Add(time.Minute))
			v = w.wantState("after rollover", id, "open", true, true)
			w.wantTime("available_at after rollover", v.AvailableAt, w.localMidnight(2))
			if holder, _ := w.claim(id); holder != nil {
				t.Fatalf("rollover left the event held by %v", holder)
			}
		})

		t.Run("a hold outside the window cannot be completed", func(t *testing.T) {
			for name, win := range map[string]span{"ended": {-3, -2}, "not started": {3, 4}} {
				id := w.eventQuest("Held "+name, 1, span{0, 0})
				w.mustAccept(id, ann)
				w.setEvent(id, &win)
				if _, err := w.quests.MarkDone(w.ctx, w.admin, w.h, id, app.MemberAction{MemberID: ann}); !errors.Is(err, app.ErrNotFound) {
					t.Fatalf("%s: mark-done outside the window = %v, want ErrNotFound", name, err)
				}
				var n int
				if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM quest_completions WHERE household_id = $1 AND quest_id = $2`, w.h, id).Scan(&n); err != nil || n != 0 {
					t.Fatalf("%s: %d completions recorded (%v), want none", name, n, err)
				}
			}
		})

		t.Run("a normal quest still rests on its cooldown", func(t *testing.T) {
			id := w.quest(app.QuestInput{Name: "Feed the cat", Points: num(1), RepeatDays: num(2)})
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			v := w.wantState("normal done", id, "none", false, true)
			w.wantTime("cooldown", v.AvailableAt, w.localMidnight(2))
		})
	})
}

// TestIntegration_EventQuestRedate proves claims 1.9 and 1.10: a completed
// event quest with no completion pending, edited to a new window, is open
// again and not done; with the completion pending, the edit (even extending
// the end past the old closing instant) keeps it closed and awaiting
// approval, and a later reject reopens it. Turning a pending one into a
// normal quest rests it on the new repeat_days; dates left as they are touch
// neither completed_at nor available_at.
func TestIntegration_EventQuestRedate(t *testing.T) {
	eachZone(t, "evredate", func(t *testing.T, w *scheduleWorld) {
		ann, ben := w.member("Ann"), w.member("Ben")
		complete := func(name string, s span) uuid.UUID {
			id := w.eventQuest(name, 3, s)
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			return id
		}

		t.Run("approved then re-dated reopens", func(t *testing.T) {
			id := complete("Approved", span{0, 0})
			if _, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h, w.pendingCompletion(id), w.pin); err != nil {
				t.Fatalf("approve: %v", err)
			}
			w.wantState("approved", id, "open", true, false)
			// Same dates: untouched, still done.
			w.redate(id, &span{0, 0}, 1)
			v := w.wantState("saved with the same dates", id, "open", true, false)
			w.wantTime("available_at untouched", v.AvailableAt, w.localMidnight(1))
			// New window with its end today or later: open again.
			w.redate(id, &span{0, 2}, 1)
			v = w.wantState("re-dated", id, "open", false, false)
			if v.CompletedAt.Valid || v.AvailableAt.Valid {
				t.Fatalf("re-date left completed_at=%v available_at=%v, want both cleared", v.CompletedAt, v.AvailableAt)
			}
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("a re-dated event was not claimable: held by %v", got.ClaimedBy)
			}
		})

		t.Run("pending completion stays closed through a re-date, a reject reopens", func(t *testing.T) {
			id := complete("Pending", span{0, 0})
			before := w.listed(id)
			w.wantTime("closes with the old window", before.AvailableAt, w.localMidnight(1))
			// Extend the end past the old closing instant.
			w.redate(id, &span{0, 3}, 1)
			v := w.wantState("extended while pending", id, "open", true, true)
			w.wantTime("completed_at kept", v.CompletedAt, before.CompletedAt.Time)
			w.wantTime("closes with the new window", v.AvailableAt, w.localMidnight(4))
			w.wantTaken("pending, extended", id, ben)
			// A shorter window moves the closing instant back, still closed.
			w.redate(id, &span{0, 1}, 1)
			w.wantTaken("pending, shortened", id, ben)

			if _, err := w.quests.Reject(w.ctx, w.admin, w.h, w.pendingCompletion(id), w.pin); err != nil {
				t.Fatalf("reject: %v", err)
			}
			w.wantState("rejected", id, "open", false, false)
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("a rejected event was not claimable: held by %v", got.ClaimedBy)
			}
		})

		t.Run("pending completion turned into a normal quest rests on the new repeat days", func(t *testing.T) {
			id := complete("Became normal", span{0, 0})
			done := w.listed(id).CompletedAt
			w.redate(id, nil, 3)
			v := w.wantState("turned normal", id, "none", false, true)
			w.wantTime("completed_at kept", v.CompletedAt, done.Time)
			w.wantTime("rests for the new repeat_days", v.AvailableAt, w.localMidnight(3))
		})

		t.Run("a normal quest saved with no dates keeps its cooldown", func(t *testing.T) {
			id := w.quest(app.QuestInput{Name: "Normal", Points: num(1), RepeatDays: num(2)})
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			before := w.listed(id)
			w.redate(id, nil, 2)
			after := w.listed(id)
			w.wantTime("completed_at", after.CompletedAt, before.CompletedAt.Time)
			w.wantTime("available_at", after.AvailableAt, before.AvailableAt.Time)
		})
	})
}

// TestIntegration_EventQuestReject proves claim 1.11: rejecting an event
// quest's completion reopens it, not done, inside the window and after it has
// ended (not claimable then); removing the member who completed it cancels the
// completion the same way; approving pays the stars once (and 0 by default),
// leaves it done with no refresh, writes no streak row and records the
// completion with NULL streak counts.
func TestIntegration_EventQuestReject(t *testing.T) {
	eachZone(t, "evreject", func(t *testing.T, w *scheduleWorld) {
		ann, ben := w.member("Ann"), w.member("Ben")
		complete := func(name string, points int64, s span) uuid.UUID {
			id := w.eventQuest(name, points, s)
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			return id
		}
		reject := func(id uuid.UUID) {
			t.Helper()
			if _, err := w.quests.Reject(w.ctx, w.admin, w.h, w.pendingCompletion(id), w.pin); err != nil {
				t.Fatalf("reject: %v", err)
			}
		}

		t.Run("inside the window", func(t *testing.T) {
			id := complete("Reject inside", 2, span{0, 1})
			reject(id)
			v := w.wantState("rejected inside", id, "open", false, false)
			if v.CompletedAt.Valid {
				t.Fatalf("completed_at = %v after reject, want cleared", v.CompletedAt)
			}
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("reopened event not claimable: %v", got.ClaimedBy)
			}
		})

		t.Run("after the window ended", func(t *testing.T) {
			id := complete("Reject after", 2, span{0, 0})
			// The window ended: age the dates and the stored close instant
			// (available_at) together, and show the close is in the past
			// before rejecting, so the reject cannot lean on a live cooldown.
			w.setEvent(id, &span{-3, -2})
			if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = $3 WHERE household_id = $1 AND id = $2`, w.h, id, w.localMidnight(-1)); err != nil {
				t.Fatalf("age the close instant: %v", err)
			}
			var closed bool
			if err := w.pool.QueryRow(w.ctx, `SELECT available_at <= now() FROM household_quests WHERE household_id = $1 AND id = $2`, w.h, id).Scan(&closed); err != nil || !closed {
				t.Fatalf("stored close instant past before reject = %v (%v), want true", closed, err)
			}
			w.wantState("ended, completion pending", id, "ended", true, true)
			reject(id)
			w.wantState("rejected after the window", id, "ended", false, false)
			w.wantTaken("ended window", id, ben)
		})

		t.Run("removing the member cancels the completion", func(t *testing.T) {
			id := complete("Removed member", 2, span{0, 1})
			if err := w.family.Remove(w.ctx, w.admin, w.h, ann, w.pin); err != nil {
				t.Fatalf("remove member: %v", err)
			}
			w.wantState("after removal", id, "open", false, false)
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("event not claimable after the member's removal: %v", got.ClaimedBy)
			}
		})
	})

	t.Run("approve pays once, no refresh, no streak", func(t *testing.T) {
		for _, points := range []int64{5, 0} {
			w := newScheduleWorld(t, "evapprove")
			cal := w.member("Cal")
			id := w.eventQuest("Approve", points, span{0, 1})
			w.mustAccept(id, cal)
			w.markDone(id, cal)
			compID := w.pendingCompletion(id)
			if _, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h, compID, w.pin); err != nil {
				t.Fatalf("approve: %v", err)
			}
			if _, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h, compID, w.pin); err == nil {
				t.Fatal("a second approve of the same completion succeeded")
			}
			m, err := w.q.GetFamilyMember(w.ctx, db.GetFamilyMemberParams{HouseholdID: w.h, ID: cal})
			if err != nil || int64(m.Points) != points {
				t.Fatalf("points = %d (%v), want %d once", m.Points, err, points)
			}
			v := w.wantState("approved", id, "open", true, false)
			w.wantTime("no refresh", v.AvailableAt, w.localMidnight(2))
			w.rollover(w.localMidnight(1).Add(time.Minute))
			w.wantState("after rollover", id, "open", true, false)
			var streaks int
			if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM member_quest_streaks WHERE household_id = $1 AND quest_id = $2`, w.h, id).Scan(&streaks); err != nil || streaks != 0 {
				t.Fatalf("%d streak rows for an event quest (%v), want none", streaks, err)
			}
			var count, run *int32
			if err := w.pool.QueryRow(w.ctx, `SELECT streak_count, streak_run_count FROM quest_completions WHERE id = $1`, compID).Scan(&count, &run); err != nil {
				t.Fatalf("read completion: %v", err)
			}
			if count != nil || run != nil {
				t.Fatalf("completion streak counts = %v, %v, want NULL for an event quest", count, run)
			}
		}
	})
}

// TestIntegration_QuestViewsCarryEventState proves claim 1.21: every quest
// the service returns carries the event_state, event_done and awaiting
// approval that the list shows for it at that moment.
func TestIntegration_QuestViewsCarryEventState(t *testing.T) {
	w := newScheduleWorld(t, "evviews")
	ann, ben := w.member("Ann"), w.member("Ben")
	library, err := w.quests.ListLibrary(w.ctx)
	if err != nil || len(library) == 0 {
		t.Fatalf("quest library: %d items, %v", len(library), err)
	}
	team := func(name string, s *span) uuid.UUID {
		id := w.quest(app.QuestInput{Name: name, Points: num(1), Shareable: true, TeamworkBonus: num(1)})
		w.setEvent(id, s)
		return id
	}
	future := w.eventQuest("Future", 1, span{2, 3})
	openID := w.eventQuest("Open", 1, span{0, 1})
	heldID := w.eventQuest("Held", 1, span{0, 1})
	w.mustAccept(heldID, ann)
	teamID := team("Team", &span{0, 1})
	w.mustAccept(teamID, ann)
	doneID := w.eventQuest("Done", 1, span{0, 1})
	w.mustAccept(doneID, ben)

	for _, tc := range []struct {
		name  string
		call  func() (app.QuestView, error)
		state string
		done  bool
		wait  bool
	}{
		{"Create", func() (app.QuestView, error) {
			return w.quests.Create(w.ctx, w.admin, w.h, app.QuestInput{Name: "Brand new", Points: num(1)}, w.pin)
		}, "none", false, false},
		{"CopyFromLibrary", func() (app.QuestView, error) {
			return w.quests.CopyFromLibrary(w.ctx, w.admin, w.h, library[0].ID, w.pin)
		}, "none", false, false},
		{"Update future window", func() (app.QuestView, error) {
			return w.quests.Update(w.ctx, w.admin, w.h, future, app.QuestInput{Name: "Future", Points: num(2)}, w.pin)
		}, "before", false, false},
		{"Get future window", func() (app.QuestView, error) { return w.quests.Get(w.ctx, w.admin, w.h, future) }, "before", false, false},
		{"Accept", func() (app.QuestView, error) { return w.accept(openID, ann) }, "open", false, false},
		{"Abandon", func() (app.QuestView, error) {
			return w.quests.Abandon(w.ctx, w.admin, w.h, openID, app.MemberAction{MemberID: ann})
		}, "open", false, false},
		{"Share", func() (app.QuestView, error) {
			return w.quests.Share(w.ctx, w.admin, w.h, teamID, app.MemberAction{MemberID: ann}, app.MemberAction{MemberID: ben})
		}, "open", false, false},
		{"MarkDone", func() (app.QuestView, error) {
			return w.quests.MarkDone(w.ctx, w.admin, w.h, doneID, app.MemberAction{MemberID: ben})
		}, "open", true, true},
		{"Update done event", func() (app.QuestView, error) {
			return w.quests.Update(w.ctx, w.admin, w.h, doneID, app.QuestInput{Name: "Done", Points: num(2)}, w.pin)
		}, "open", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.call()
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got.EventState != tc.state || got.EventDone != tc.done || got.AwaitingApproval != tc.wait {
				t.Fatalf("%s returned event_state=%q event_done=%v awaiting=%v, want %q %v %v", tc.name, got.EventState, got.EventDone, got.AwaitingApproval, tc.state, tc.done, tc.wait)
			}
			listed := w.listed(got.ID)
			if listed.EventState != got.EventState || listed.EventDone != got.EventDone || listed.AwaitingApproval != got.AwaitingApproval {
				t.Fatalf("%s returned %q %v %v but the list shows %q %v %v", tc.name,
					got.EventState, got.EventDone, got.AwaitingApproval, listed.EventState, listed.EventDone, listed.AwaitingApproval)
			}
		})
	}
	_ = heldID
}

// dateField is a date request field carrying s.
func dateField(s string) app.DateField { return app.DateField{Present: true, Value: s} }

var nullDate = app.DateField{Present: true, Null: true}

// fieldsOf is an error's validation fields, nil when it is no ValidationError.
func fieldsOf(err error) map[string]string {
	var ve *app.ValidationError
	if errors.As(err, &ve) {
		return ve.Fields
	}
	return nil
}

// storedEvent reads a quest's stored event dates as YYYY-MM-DD ("" is NULL).
func (w *scheduleWorld) storedEvent(quest uuid.UUID) (start, end string) {
	w.t.Helper()
	q, err := w.q.GetHouseholdQuest(w.ctx, db.GetHouseholdQuestParams{HouseholdID: w.h, ID: quest})
	if err != nil {
		w.t.Fatalf("get quest: %v", err)
	}
	if q.EventStartDate.Valid {
		start = q.EventStartDate.Time.Format(time.DateOnly)
	}
	if q.EventEndDate.Valid {
		end = q.EventEndDate.Time.Format(time.DateOnly)
	}
	return start, end
}

// TestIntegration_EventQuestCreate proves claims 1.5 and 1.6 at the service:
// a window, or a start alone (one day), is stored and returned with its state;
// every bad shape is a 422-style ValidationError on its field and writes
// nothing.
func TestIntegration_EventQuestCreate(t *testing.T) {
	w := newScheduleWorld(t, "evcreate")
	// ok: each creates a quest and the view shows these dates and state.
	for _, tc := range []struct {
		name       string
		start, end app.DateField
		wantStart  string
		wantEnd    string
		state      string
		available  bool
	}{
		{"window inside", dateField(w.date(0)), dateField(w.date(2)), w.date(0), w.date(2), "open", true},
		{"start alone is one day", dateField(w.date(3)), app.DateField{}, w.date(3), w.date(3), "before", false},
		{"end null is one day", dateField(w.date(0)), nullDate, w.date(0), w.date(0), "open", true},
		{"future window", dateField(w.date(2)), dateField(w.date(5)), w.date(2), w.date(5), "before", false},
		{"no dates", app.DateField{}, app.DateField{}, "", "", "none", true},
		{"both null", nullDate, nullDate, "", "", "none", true},
	} {
		v, err := w.quests.Create(w.ctx, w.admin, w.h, app.QuestInput{Name: tc.name, Points: num(1), EventStartDate: tc.start, EventEndDate: tc.end}, w.pin)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		start, end := w.storedEvent(v.ID)
		if start != tc.wantStart || end != tc.wantEnd || v.EventState != tc.state || v.EventDone || v.Available(time.Now()) != tc.available {
			t.Errorf("%s: stored %q..%q state %q done %v available %v, want %q..%q %q false %v",
				tc.name, start, end, v.EventState, v.EventDone, v.Available(time.Now()), tc.wantStart, tc.wantEnd, tc.state, tc.available)
		}
	}
	before := countQuests(t, w)
	for _, tc := range []struct {
		name  string
		in    app.QuestInput
		field string
	}{
		{"malformed start", app.QuestInput{Name: "x", EventStartDate: dateField("2026-13-45")}, "event_start_date"},
		{"slash start", app.QuestInput{Name: "x", EventStartDate: dateField("2026/01/02")}, "event_start_date"},
		{"empty start", app.QuestInput{Name: "x", EventStartDate: dateField("")}, "event_start_date"},
		{"non-string start", app.QuestInput{Name: "x", EventStartDate: app.DateField{Present: true, Invalid: true}}, "event_start_date"},
		{"malformed end", app.QuestInput{Name: "x", EventStartDate: dateField(w.date(1)), EventEndDate: dateField("tomorrow")}, "event_end_date"},
		{"end without start", app.QuestInput{Name: "x", EventEndDate: dateField(w.date(1))}, "event_start_date"},
		{"end before start", app.QuestInput{Name: "x", EventStartDate: dateField(w.date(3)), EventEndDate: dateField(w.date(2))}, "event_end_date"},
		{"end in the past", app.QuestInput{Name: "x", EventStartDate: dateField(w.date(-3)), EventEndDate: dateField(w.date(-1))}, "event_end_date"},
		{"one past day", app.QuestInput{Name: "x", EventStartDate: dateField(w.date(-1))}, "event_end_date"},
		{"repeat 3", app.QuestInput{Name: "x", RepeatDays: num(3), EventStartDate: dateField(w.date(1))}, "repeat_days"},
		{"streak 5", app.QuestInput{Name: "x", StreakBonus: num(5), EventStartDate: dateField(w.date(1))}, "streak_bonus"},
	} {
		_, err := w.quests.Create(w.ctx, w.admin, w.h, tc.in, w.pin)
		if fieldsOf(err)[tc.field] == "" {
			t.Errorf("%s: err %v, want a validation error on %s", tc.name, err, tc.field)
		}
	}
	if after := countQuests(t, w); after != before {
		t.Errorf("rejected creates saved %d quests", after-before)
	}
	// Repeat days and streak bonus stay free on a normal quest.
	if _, err := w.quests.Create(w.ctx, w.admin, w.h, app.QuestInput{Name: "normal", RepeatDays: num(3), StreakBonus: num(5)}, w.pin); err != nil {
		t.Errorf("normal quest with repeat 3 and streak 5: %v", err)
	}
}

func countQuests(t *testing.T, w *scheduleWorld) int {
	t.Helper()
	var n int
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM household_quests WHERE household_id = $1`, w.h).Scan(&n); err != nil {
		t.Fatalf("count quests: %v", err)
	}
	return n
}

// TestIntegration_EventQuestUpdateRules proves claims 1.6, 1.7 and 1.8 at the
// service: an update without date keys is checked against the stored dates
// and keeps them; only a changed pair needs an end of today or later; explicit
// null dates make a normal quest.
func TestIntegration_EventQuestUpdateRules(t *testing.T) {
	w := newScheduleWorld(t, "evupdate")
	run := w.eventQuest("Running", 3, span{-1, 1})
	ended := w.eventQuest("Ended", 3, span{-4, -2})
	update := func(id uuid.UUID, in app.QuestInput) (app.QuestView, error) {
		return w.quests.Update(w.ctx, w.admin, w.h, id, in, w.pin)
	}

	// 1.7: no date keys, so the stored dates rule.
	for _, id := range []uuid.UUID{run, ended} {
		start, end := w.storedEvent(id)
		for _, tc := range []struct {
			name  string
			in    app.QuestInput
			field string
		}{
			{"repeat 3", app.QuestInput{Name: "Renamed", RepeatDays: num(3)}, "repeat_days"},
			{"streak 5", app.QuestInput{Name: "Renamed", StreakBonus: num(5)}, "streak_bonus"},
		} {
			if _, err := update(id, tc.in); fieldsOf(err)[tc.field] == "" {
				t.Errorf("%s on stored event: err %v, want a validation error on %s", tc.name, err, tc.field)
			}
		}
		if gs, ge := w.storedEvent(id); gs != start || ge != end {
			t.Errorf("rejected update moved the dates to %q..%q", gs, ge)
		}
		var name string
		var repeat, streak int32
		if err := w.pool.QueryRow(w.ctx, `SELECT name, repeat_days, streak_bonus FROM household_quests WHERE id = $1`, id).Scan(&name, &repeat, &streak); err != nil {
			t.Fatal(err)
		}
		if name == "Renamed" || repeat != 1 || streak != 0 {
			t.Errorf("rejected update changed the row: %q repeat %d streak %d", name, repeat, streak)
		}
		// A description-only edit works on a running and an ended event and
		// keeps the window.
		v, err := update(id, app.QuestInput{Name: "Edited", Notes: "new notes", Points: num(4)})
		if err != nil {
			t.Fatalf("description-only update: %v", err)
		}
		if gs, ge := w.storedEvent(id); gs != start || ge != end || v.Notes != "new notes" {
			t.Errorf("description-only update: dates %q..%q notes %q, want %q..%q", gs, ge, v.Notes, start, end)
		}
	}

	// 1.8: the same start with a later end extends the running event.
	start, _ := w.storedEvent(run)
	v, err := update(run, app.QuestInput{Name: "Running", EventStartDate: dateField(start), EventEndDate: dateField(w.date(6))})
	if err != nil {
		t.Fatalf("extend end: %v", err)
	}
	if gs, ge := w.storedEvent(run); gs != start || ge != w.date(6) || v.EventState != "open" {
		t.Errorf("extend: dates %q..%q state %q", gs, ge, v.EventState)
	}
	// A changed pair whose end is in the past is refused and changes nothing.
	if _, err := update(run, app.QuestInput{Name: "Running", EventStartDate: dateField(w.date(-5)), EventEndDate: dateField(w.date(-1))}); fieldsOf(err)["event_end_date"] == "" {
		t.Errorf("past end: err %v, want a validation error on event_end_date", err)
	}
	if gs, ge := w.storedEvent(run); gs != start || ge != w.date(6) {
		t.Errorf("refused re-date moved the dates to %q..%q", gs, ge)
	}
	// Re-sending the stored pair of an ended event is not a date change, so it
	// is saved with no date check.
	es, ee := w.storedEvent(ended)
	if _, err := update(ended, app.QuestInput{Name: "Ended", EventStartDate: dateField(es), EventEndDate: dateField(ee)}); err != nil {
		t.Errorf("unchanged ended pair: %v", err)
	}
	// Start sent alone on an ended event is a new one-day pair: its end is
	// start, in the past, so it is refused.
	if _, err := update(ended, app.QuestInput{Name: "Ended", EventStartDate: dateField(es)}); fieldsOf(err)["event_end_date"] == "" {
		t.Errorf("a past one-day pair on an ended event: err %v, want a validation error on event_end_date", err)
	}
	// Explicit null dates make it a normal quest, and its repeat rules free.
	n, err := update(run, app.QuestInput{Name: "Normal now", RepeatDays: num(3), StreakBonus: num(2), EventStartDate: nullDate, EventEndDate: nullDate})
	if err != nil {
		t.Fatalf("null dates: %v", err)
	}
	if gs, ge := w.storedEvent(run); gs != "" || ge != "" || n.EventState != "none" || n.RepeatDays != 3 {
		t.Errorf("null dates: stored %q..%q state %q repeat %d", gs, ge, n.EventState, n.RepeatDays)
	}
	// A bad date, an end without a start and an end before the start are
	// refused on update too.
	for _, tc := range []struct {
		name  string
		in    app.QuestInput
		field string
	}{
		{"malformed", app.QuestInput{Name: "x", EventStartDate: dateField("nope")}, "event_start_date"},
		{"end without start", app.QuestInput{Name: "x", EventEndDate: dateField(w.date(2))}, "event_start_date"},
		{"end before start", app.QuestInput{Name: "x", EventStartDate: dateField(w.date(4)), EventEndDate: dateField(w.date(3))}, "event_end_date"},
	} {
		if _, err := update(ended, tc.in); fieldsOf(err)[tc.field] == "" {
			t.Errorf("%s: err %v, want a validation error on %s", tc.name, err, tc.field)
		}
	}
	if gs, ge := w.storedEvent(ended); gs != es || ge != ee {
		t.Errorf("refused updates moved the ended event to %q..%q", gs, ge)
	}
	// A quest that is not in the household is not found.
	if _, err := update(uuid.New(), app.QuestInput{Name: "x"}); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("unknown quest: %v, want ErrNotFound", err)
	}
}

// TestIntegration_EventQuestRefusedWithSchedules proves claim 1.15: a quest
// with a schedule cannot become an event quest, and nothing changes.
func TestIntegration_EventQuestRefusedWithSchedules(t *testing.T) {
	w := newScheduleWorld(t, "evsched")
	m := w.member("Ann")
	scheduled := w.quest(app.QuestInput{Name: "Scheduled", Points: num(1)})
	sch := w.schedule(scheduled, m, 1)
	_, err := w.quests.Update(w.ctx, w.admin, w.h, scheduled, app.QuestInput{Name: "Scheduled", Points: num(1), EventStartDate: dateField(w.date(0)), EventEndDate: dateField(w.date(2))}, w.pin)
	if fieldsOf(err)["event_start_date"] == "" {
		t.Fatalf("event dates on a scheduled quest: err %v, want a validation error on event_start_date", err)
	}
	if start, end := w.storedEvent(scheduled); start != "" || end != "" {
		t.Errorf("refused update stored dates %q..%q", start, end)
	}
	if !w.hasSchedule(sch.ID) {
		t.Errorf("refused update removed the schedule")
	}
	// A quest without schedules can; an event quest that already is one keeps
	// being editable.
	free := w.quest(app.QuestInput{Name: "Free", Points: num(1)})
	if _, err := w.quests.Update(w.ctx, w.admin, w.h, free, app.QuestInput{Name: "Free", EventStartDate: dateField(w.date(0))}, w.pin); err != nil {
		t.Errorf("event dates on a quest with no schedules: %v", err)
	}
}

// TestIntegration_EventQuestAdminOnly proves claim 1.13 for event quests: a
// member (not admin), a PIN-less admin and another household's admin cannot
// create or edit one, nothing is written, and a PIN-holding admin can.
func TestIntegration_EventQuestAdminOnly(t *testing.T) {
	w := newScheduleWorld(t, "evadmin")
	w.setAdminPin("2468")
	other := newScheduleWorld(t, "evother")
	event := w.eventQuest("Birthday", 5, span{0, 1})
	in := app.QuestInput{Name: "Party", EventStartDate: dateField(w.date(0)), EventEndDate: dateField(w.date(1))}
	before := countQuests(t, w)
	start, end := w.storedEvent(event)

	for _, tc := range []struct {
		name string
		do   func() error
		want error
	}{
		{"create without pin", func() error { _, err := w.quests.Create(w.ctx, w.admin, w.h, in, ""); return err }, app.ErrAdminPinRequired},
		{"update without pin", func() error { _, err := w.quests.Update(w.ctx, w.admin, w.h, event, in, ""); return err }, app.ErrAdminPinRequired},
		{"create with wrong pin", func() error { _, err := w.quests.Create(w.ctx, w.admin, w.h, in, "0000"); return err }, app.ErrWrongPIN},
		{"update with wrong pin", func() error { _, err := w.quests.Update(w.ctx, w.admin, w.h, event, in, "0000"); return err }, app.ErrWrongPIN},
		{"outsider create", func() error { _, err := w.quests.Create(w.ctx, other.admin, w.h, in, w.pin); return err }, app.ErrNotFound},
		{"outsider update", func() error { _, err := w.quests.Update(w.ctx, other.admin, w.h, event, in, w.pin); return err }, app.ErrNotFound},
		{"outsider get", func() error { _, err := w.quests.Get(w.ctx, other.admin, w.h, event); return err }, app.ErrNotFound},
		{"update via own household", func() error {
			_, err := other.quests.Update(other.ctx, other.admin, other.h, event, in, "")
			return err
		}, app.ErrNotFound},
	} {
		if err := tc.do(); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	// A household member who is not the admin is forbidden. The service never
	// makes a non-admin login, so the role is flipped and restored.
	if _, err := w.pool.Exec(w.ctx, "UPDATE household_members SET role = 'member' WHERE household_id = $1 AND user_id = $2", w.h, w.admin); err != nil {
		t.Fatalf("demote: %v", err)
	}
	_, createErr := w.quests.Create(w.ctx, w.admin, w.h, in, w.pin)
	_, updateErr := w.quests.Update(w.ctx, w.admin, w.h, event, in, w.pin)
	if _, err := w.pool.Exec(w.ctx, "UPDATE household_members SET role = 'admin' WHERE household_id = $1 AND user_id = $2", w.h, w.admin); err != nil {
		t.Fatalf("restore admin: %v", err)
	}
	if !errors.Is(createErr, app.ErrForbidden) || !errors.Is(updateErr, app.ErrForbidden) {
		t.Errorf("member create/update: %v / %v, want ErrForbidden", createErr, updateErr)
	}
	if after := countQuests(t, w); after != before {
		t.Errorf("refused creates saved %d quests", after-before)
	}
	if gs, ge := w.storedEvent(event); gs != start || ge != end {
		t.Errorf("refused updates moved the dates to %q..%q", gs, ge)
	}
	if other.listedCount() != 0 {
		t.Errorf("another household sees quests it does not own")
	}
	// The admin with the PIN can.
	if _, err := w.quests.Create(w.ctx, w.admin, w.h, in, w.pin); err != nil {
		t.Errorf("admin create with pin: %v", err)
	}
}

func (w *scheduleWorld) listedCount() int {
	w.t.Helper()
	list, _, err := w.quests.List(w.ctx, w.admin, w.h, app.QuestPage{Limit: 100})
	if err != nil {
		w.t.Fatalf("list quests: %v", err)
	}
	return len(list)
}

// setTimezone changes the household's timezone straight in the table.
func (w *scheduleWorld) setTimezone(tz string) {
	w.t.Helper()
	if _, err := w.pool.Exec(w.ctx, `UPDATE households SET timezone = $2 WHERE id = $1`, w.h, tz); err != nil {
		w.t.Fatalf("set timezone: %v", err)
	}
}

// completions are the quest's completions, oldest first, with their status.
func (w *scheduleWorld) completions(quest uuid.UUID) (ids []uuid.UUID, statuses []string) {
	w.t.Helper()
	rows, err := w.pool.Query(w.ctx, `SELECT id, status FROM quest_completions WHERE household_id = $1 AND quest_id = $2 ORDER BY done_at, id`, w.h, quest)
	if err != nil {
		w.t.Fatalf("list completions: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			w.t.Fatalf("scan completion: %v", err)
		}
		ids, statuses = append(ids, id), append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatalf("read completions: %v", err)
	}
	return ids, statuses
}

// TestIntegration_CompletedEventStaysClosedAfterTimezoneChange proves claim
// 1.4 against a timezone edit: an event completed in New York, whose cooldown
// (available_at) was stamped in New York, is not claimable or assignable
// again, pending or approved, once the household moves to Los Angeles and the
// old cooldown is due while the new zone's window is open. The stored
// completion marker decides, not the cooldown instant. Re-dating reopens it.
func TestIntegration_CompletedEventStaysClosedAfterTimezoneChange(t *testing.T) {
	for _, approved := range []bool{false, true} {
		name := "pending"
		if approved {
			name = "approved"
		}
		t.Run(name, func(t *testing.T) {
			w := newScheduleWorldIn(t, "evtzchange", "America/New_York")
			ann, ben := w.member("Ann"), w.member("Ben")
			id := w.eventQuest("Done in New York", 2, span{-1, 1})
			w.mustAccept(id, ann)
			w.markDone(id, ann)
			if approved {
				if _, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h, w.pendingCompletion(id), w.pin); err != nil {
					t.Fatalf("approve: %v", err)
				}
			}
			// The household moves west and the New York cooldown has come
			// due: what happens after New York midnight and before Los
			// Angeles midnight, with the dates unchanged.
			w.setTimezone("America/Los_Angeles")
			if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = now() - interval '1 hour' WHERE household_id = $1 AND id = $2`, w.h, id); err != nil {
				t.Fatalf("age the cooldown: %v", err)
			}
			w.wantState("after the timezone change", id, "open", true, !approved)
			w.wantTaken("accept after the timezone change", id, ben)
			_, err := w.q.AssignScheduledQuest(w.ctx, db.AssignScheduledQuestParams{
				HouseholdID: w.h, ID: id, MemberID: &ben, Now: pgtype.Timestamptz{Time: time.Now(), Valid: true},
			})
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("assign after the timezone change = %v, want no row", err)
			}
			if holder, _ := w.claim(id); holder != nil {
				t.Fatalf("a completed event was claimed by %v", holder)
			}
			// The window starts a day back so it is open in the new zone
			// whichever side of its midnight now falls (New York's date is
			// never behind Los Angeles's).
			w.redate(id, &span{-1, 2}, 1)
			// A completion still pending when the dates are edited keeps it
			// closed; an approved one is reopened by the edit.
			w.wantState("re-dated", id, "open", !approved, !approved)
			if !approved {
				w.wantTaken("re-dated while pending", id, ben)
				return
			}
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("a re-dated event was not claimable: held by %v", got.ClaimedBy)
			}
		})
	}
}

// TestIntegration_EventConversionWithSeveralCompletions proves claims 1.10 and
// 1.11 for a recurring quest converted to an event while it has several prior
// completions, some pending and some approved: conversion, reject and
// cancellation agree on which completion owns the closed state. The event
// stays closed while any completion of it is pending and reopens when the
// last pending one is rejected or cancelled, whichever completion
// completed_at names (here the newest, an approved one).
func TestIntegration_EventConversionWithSeveralCompletions(t *testing.T) {
	// statuses is the completions oldest first: p pending, a approved.
	for _, tc := range []struct {
		name     string
		statuses string
		// ends is how the pending completions are ended, in order; after each
		// but the last the event is still closed.
		ends []string
	}{
		{"approved newer, reject the older", "pa", []string{"reject"}},
		{"approved newer, cancel the older", "pa", []string{"cancel"}},
		{"approved older, reject the newer", "ap", []string{"reject"}},
		{"two pending, reject both", "pp", []string{"reject", "reject"}},
		{"two pending, cancel both", "pp", []string{"cancel"}},
		{"approved, pending, approved, reject", "apa", []string{"reject"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newScheduleWorld(t, "evconvert")
			ann, ben := w.member("Ann"), w.member("Ben")
			id := w.quest(app.QuestInput{Name: "Recurring", Points: num(2), RepeatDays: num(1)})
			for range tc.statuses {
				// Each pass is a fresh completion: the cooldown is cleared so it can be accepted again.
				if _, err := w.pool.Exec(w.ctx, `UPDATE household_quests SET available_at = NULL WHERE household_id = $1 AND id = $2`, w.h, id); err != nil {
					t.Fatalf("clear cooldown: %v", err)
				}
				w.mustAccept(id, ann)
				w.markDone(id, ann)
			}
			ids, _ := w.completions(id)
			for i, c := range tc.statuses {
				if c == 'a' {
					if _, _, _, _, err := w.quests.Approve(w.ctx, w.admin, w.h, ids[i], w.pin); err != nil {
						t.Fatalf("approve completion %d: %v", i, err)
					}
				}
			}
			if _, err := w.quests.Update(w.ctx, w.admin, w.h, id, app.QuestInput{Name: "Recurring", Points: num(2), EventStartDate: dateField(w.date(0)), EventEndDate: dateField(w.date(2))}, w.pin); err != nil {
				t.Fatalf("convert: %v", err)
			}
			w.wantState("converted", id, "open", true, true)
			w.wantTaken("converted, completions pending", id, ben)

			pending := func() (out []uuid.UUID) {
				all, statuses := w.completions(id)
				for i, st := range statuses {
					if st == "pending" {
						out = append(out, all[i])
					}
				}
				return out
			}
			for i, how := range tc.ends {
				switch how {
				case "reject":
					if _, err := w.quests.Reject(w.ctx, w.admin, w.h, pending()[0], w.pin); err != nil {
						t.Fatalf("reject: %v", err)
					}
				case "cancel":
					if err := w.family.Remove(w.ctx, w.admin, w.h, ann, w.pin); err != nil {
						t.Fatalf("remove member: %v", err)
					}
				}
				if last := i == len(tc.ends)-1; !last {
					w.wantState("one pending completion left", id, "open", true, true)
					w.wantTaken("one pending completion left", id, ben)
				}
			}
			if left := pending(); len(left) != 0 {
				t.Fatalf("%d completions still pending", len(left))
			}
			w.wantState("last pending completion ended", id, "open", false, false)
			if got := w.mustAccept(id, ben); !isHeldBy(got.ClaimedBy, ben) {
				t.Fatalf("the reopened event was not claimable: held by %v", got.ClaimedBy)
			}
		})
	}
}

// TestIntegration_EventConversionAndScheduleSerialize proves claims 1.14 and
// 1.15 with two real transactions: Schedule and turning a quest into an event
// quest are held at the same lock (the household row) before either reads the
// other's state, so exactly one commits and the loser gets the validation
// error; never both an event quest and a schedule for it.
func TestIntegration_EventConversionAndScheduleSerialize(t *testing.T) {
	w := newScheduleWorld(t, "evrace")
	ann := w.member("Ann")
	id := w.quest(app.QuestInput{Name: "Contested", Points: num(1)})

	ctx, cancel := context.WithTimeout(w.ctx, 30*time.Second)
	defer cancel()
	poller, err := pgx.ConnectConfig(ctx, w.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect lock poller: %v", err)
	}
	defer func() { _ = poller.Close(context.Background()) }()
	blocker, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin blocker: %v", err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	var blockerPID int32
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatalf("read blocker PID: %v", err)
	}
	if _, err := w.q.WithTx(blocker).LockHouseholdForRollover(ctx, w.h); err != nil {
		t.Fatalf("lock household in blocker: %v", err)
	}

	type outcome struct {
		who string
		err error
	}
	results := make(chan outcome, 2)
	go func() {
		_, err := w.quests.Update(ctx, w.admin, w.h, id, app.QuestInput{Name: "Contested", Points: num(1), EventStartDate: dateField(w.date(1)), EventEndDate: dateField(w.date(2))}, w.pin)
		results <- outcome{"update", err}
	}()
	go func() {
		_, err := w.schedules.Schedule(ctx, w.admin, w.h, app.ScheduleInput{QuestID: id, MemberID: ann, Date: w.date(1)}, w.pin)
		results <- outcome{"schedule", err}
	}()

	// Both must be waiting on the household lock the blocker holds: neither
	// has read the quest or its schedules yet.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		// One waiter can queue behind the other on the row's tuple lock, so
		// follow the chain back to the blocker.
		if err := poller.QueryRow(ctx, `WITH RECURSIVE waiting(pid) AS (
			SELECT $1::int
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN waiting w
			  ON w.pid = ANY(pg_blocking_pids(a.pid))
			WHERE a.wait_event_type = 'Lock' AND a.query LIKE '%FROM households%FOR NO KEY UPDATE%'
		) SELECT count(*) - 1 FROM waiting`, blockerPID).Scan(&waiting); err != nil {
			t.Fatalf("observe both writers waiting for the household lock: %v", err)
		}
		if waiting == 2 {
			break
		}
		select {
		case early := <-results:
			t.Fatalf("%s returned before the household lock was released: %v", early.who, early.err)
		case <-ctx.Done():
			t.Fatalf("only %d writers waiting on the household lock: %v", waiting, ctx.Err())
		case <-ticker.C:
		}
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatalf("release household lock: %v", err)
	}

	got := map[string]error{}
	for range 2 {
		select {
		case r := <-results:
			got[r.who] = r.err
		case <-ctx.Done():
			t.Fatalf("writers did not finish: %v", ctx.Err())
		}
	}
	start, _ := w.storedEvent(id)
	var schedules int
	if err := w.pool.QueryRow(w.ctx, `SELECT count(*) FROM quest_schedules WHERE household_id = $1 AND quest_id = $2`, w.h, id).Scan(&schedules); err != nil {
		t.Fatalf("count schedules: %v", err)
	}
	if start != "" && schedules != 0 {
		t.Fatalf("both committed: event dates %q and %d schedules (update %v, schedule %v)", start, schedules, got["update"], got["schedule"])
	}
	switch {
	case got["update"] == nil && got["schedule"] == nil:
		t.Fatal("both succeeded")
	case got["update"] == nil:
		if start == "" || fieldsOf(got["schedule"])["quest_id"] == "" {
			t.Fatalf("update won: dates %q, schedule error %v, want a validation error on quest_id", start, got["schedule"])
		}
	case got["schedule"] == nil:
		if schedules != 1 || fieldsOf(got["update"])["event_start_date"] == "" {
			t.Fatalf("schedule won: %d schedules, update error %v, want a validation error on event_start_date", schedules, got["update"])
		}
	default:
		t.Fatalf("both failed: update %v, schedule %v", got["update"], got["schedule"])
	}
}
