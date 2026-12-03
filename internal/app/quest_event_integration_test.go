//go:build integration

package app_test

import (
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
