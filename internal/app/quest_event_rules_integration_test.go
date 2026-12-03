//go:build integration

package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// Special event quest rules at the service: create and update validation,
// schedules, admin-only access, timezone change and conversion (claims 1.4,
// 1.5, 1.6, 1.8, 1.13, 1.15). Helpers live in quest_event_integration_test.go.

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
// stays closed while any completion of it is pending and, when the last
// pending one is rejected or cancelled, reopens unless a sibling was approved
// in its current done state (approved_at at or after completed_at): then it
// stays done. Every approval here follows the last mark-done, so each case
// with an 'a' ends done and each without one reopens. The orders pa, ap and
// apa used to reopen the quest; the approval of a sibling now keeps it done,
// so an approved quest is never reopened to be paid a second time.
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
			if strings.Contains(tc.statuses, "a") {
				w.wantState("last pending completion ended, a sibling approved", id, "open", true, false)
				w.wantTaken("last pending completion ended, a sibling approved", id, ben)
				return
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
