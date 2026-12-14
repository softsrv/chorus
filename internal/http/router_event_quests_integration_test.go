//go:build integration

package http_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAPI_QuestRepeatDaysLimit(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("repeatparent")
	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
		map[string]string{"name": "Repeat days", "timezone": "UTC"}, &h)
	hp := "/api/v1/households/" + h.ID.String()
	qp := hp + "/quests"

	type quest struct {
		ID         uuid.UUID `json:"id"`
		Name       string    `json:"name"`
		RepeatDays int       `json:"repeat_days"`
	}
	create := func(name string, days int) quest {
		t.Helper()
		var q quest
		s.expect(http.StatusCreated, "POST", qp, parent.AccessToken,
			map[string]any{"name": name, "repeat_days": days}, &q)
		return q
	}
	read := func(id uuid.UUID) quest {
		t.Helper()
		var q quest
		s.expect(http.StatusOK, "GET", qp+"/"+id.String(), parent.AccessToken, nil, &q)
		return q
	}
	reject := func(method, path string, days any) {
		t.Helper()
		var res apiError
		s.expect(http.StatusUnprocessableEntity, method, path, parent.AccessToken,
			map[string]any{"name": "Must not save", "repeat_days": days}, &res)
		if got := res.Error.Fields["repeat_days"]; got != "must be at most 365 days" {
			t.Errorf("%s repeat_days %v: field error = %q, want must be at most 365 days", method, days, got)
		}
	}

	created := create("Yearly", 365)
	if got := read(created.ID); got.RepeatDays != 365 {
		t.Fatalf("created quest persisted %d days, want 365", got.RepeatDays)
	}
	updated := create("Every five days", 5)
	path := qp + "/" + updated.ID.String()
	s.expect(http.StatusOK, "PUT", path, parent.AccessToken,
		map[string]any{"name": "Updated yearly", "repeat_days": 365}, nil)
	want := quest{ID: updated.ID, Name: "Updated yearly", RepeatDays: 365}
	if got := read(updated.ID); got != want {
		t.Fatalf("updated quest = %+v, want %+v", got, want)
	}

	before := len(listAll(t, s, hp, parent.AccessToken))
	for _, days := range []json.Number{"366", "2147483648", "9223372036854775808"} {
		reject("POST", qp, days)
		reject("PUT", path, days)
		if got := read(updated.ID); got != want {
			t.Errorf("rejected PUT with %s days changed the quest: got %+v, want %+v", days, got, want)
		}
	}
	if after := len(listAll(t, s, hp, parent.AccessToken)); after != before {
		t.Errorf("rejected POSTs changed the quest count from %d to %d", before, after)
	}

	// Simulate an ordinary quest persisted before the cap, without using the
	// now-capped write path to create the oversized value.
	legacy := create("Legacy quest", 5)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `UPDATE household_quests SET repeat_days = $3 WHERE household_id = $1 AND id = $2`, h.ID, legacy.ID, 400); err != nil {
		t.Fatalf("seed legacy repeat: %v", err)
	}
	legacy.RepeatDays = 400
	snapshot := func() string {
		t.Helper()
		var row string
		if err := s.pool.QueryRow(ctx, `SELECT to_jsonb(q)::text FROM household_quests q WHERE household_id = $1 AND id = $2`, h.ID, legacy.ID).Scan(&row); err != nil {
			t.Fatalf("read legacy row: %v", err)
		}
		return row
	}
	original := snapshot()
	if got := read(legacy.ID); got != legacy {
		t.Fatalf("legacy quest read = %+v, want %+v", got, legacy)
	}
	reject("PUT", qp+"/"+legacy.ID.String(), legacy.RepeatDays)
	if got := read(legacy.ID); got != legacy {
		t.Errorf("legacy quest after rejected PUT = %+v, want %+v", got, legacy)
	}
	if snapshot() != original {
		t.Error("rejected PUT changed the stored legacy row")
	}
}

// TestAPI_EventQuests drives special event quests through the HTTP stack:
// create with a window or a start alone, the state, done flag and
// availability a list shows before, inside and after the window and once done
// (claims 1.5, 1.12), 422 per field for bad dates and event rules (1.6), a PUT
// with no date keys checked against the stored dates (1.7), and a quest with a
// schedule refused as an event (1.15).
func TestAPI_EventQuests(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("eventparent")
	stranger := s.signUp("eventstranger")
	ctx := context.Background()

	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
		map[string]string{"name": "Events over HTTP", "timezone": "Pacific/Auckland"}, &h)
	hp := "/api/v1/households/" + h.ID.String()
	loc, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	day := func(n int) string { return time.Now().In(loc).AddDate(0, 0, n).Format(time.DateOnly) }
	var kid struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", hp+"/family-members", parent.AccessToken, map[string]string{"name": "Kid"}, &kid)

	type eventQuest struct {
		ID         uuid.UUID  `json:"id"`
		RepeatDays int        `json:"repeat_days"`
		Available  bool       `json:"available"`
		Start      *string    `json:"event_start_date"`
		End        *string    `json:"event_end_date"`
		State      string     `json:"event_state"`
		Done       bool       `json:"event_done"`
		ClaimedBy  *uuid.UUID `json:"claimed_by"`
		Awaiting   bool       `json:"awaiting_approval"`
	}
	str := func(p *string) string {
		if p == nil {
			return "<null>"
		}
		return *p
	}
	create := func(body map[string]any) eventQuest {
		t.Helper()
		var q eventQuest
		s.expect(http.StatusCreated, "POST", hp+"/quests", parent.AccessToken, body, &q)
		return q
	}
	want := func(label string, q eventQuest, start, end, state string, available, done bool) {
		t.Helper()
		if str(q.Start) != start || str(q.End) != end || q.State != state || q.Available != available || q.Done != done {
			t.Errorf("%s: %s..%s state %q available %v done %v, want %s..%s %q %v %v",
				label, str(q.Start), str(q.End), q.State, q.Available, q.Done, start, end, state, available, done)
		}
	}
	listed := func(id uuid.UUID) eventQuest {
		t.Helper()
		var list struct {
			Items []eventQuest `json:"items"`
		}
		s.expect(http.StatusOK, "GET", hp+"/quests", parent.AccessToken, nil, &list)
		for _, q := range list.Items {
			if q.ID == id {
				return q
			}
		}
		t.Fatalf("quest %s missing from the list", id)
		return eventQuest{}
	}

	// 1.5: a window, a start alone, a null end, a future window and no dates.
	window := create(map[string]any{"name": "Trip", "points": 5, "event_start_date": day(0), "event_end_date": day(2)})
	want("window", window, day(0), day(2), "open", true, false)
	oneDay := create(map[string]any{"name": "Birthday", "event_start_date": day(0)})
	want("start alone", oneDay, day(0), day(0), "open", true, false)
	nullEnd := create(map[string]any{"name": "Picnic", "event_start_date": day(1), "event_end_date": nil})
	want("null end", nullEnd, day(1), day(1), "before", false, false)
	plain := create(map[string]any{"name": "Dishes"})
	want("normal quest", plain, "<null>", "<null>", "none", true, false)
	var raw map[string]json.RawMessage
	s.expect(http.StatusOK, "GET", hp+"/quests/"+plain.ID.String(), parent.AccessToken, nil, &raw)
	if string(raw["event_start_date"]) != "null" || string(raw["event_end_date"]) != "null" || string(raw["event_state"]) != `"none"` || string(raw["event_done"]) != "false" {
		t.Errorf("normal quest event keys: %s %s %s %s", raw["event_start_date"], raw["event_end_date"], raw["event_state"], raw["event_done"])
	}
	for label, q := range map[string]eventQuest{"window": window, "one day": oneDay, "null end": nullEnd} {
		if q.RepeatDays != 1 {
			t.Errorf("%s: repeat_days %d, want 1", label, q.RepeatDays)
		}
	}

	// 1.12: before, inside, after the window and done, all listed.
	want("list before", listed(nullEnd.ID), day(1), day(1), "before", false, false)
	want("list inside", listed(window.ID), day(0), day(2), "open", true, false)
	ended := create(map[string]any{"name": "Last week", "event_start_date": day(0)})
	if _, err := s.pool.Exec(ctx, `UPDATE household_quests SET event_start_date = $2::date, event_end_date = $3::date WHERE id = $1`, ended.ID, day(-5), day(-3)); err != nil {
		t.Fatalf("end the window: %v", err)
	}
	want("list after", listed(ended.ID), day(-5), day(-3), "ended", false, false)
	s.expect(http.StatusConflict, "POST", hp+"/quests/"+ended.ID.String()+"/accept", parent.AccessToken, map[string]any{"member_id": kid.ID}, nil)
	s.expect(http.StatusConflict, "POST", hp+"/quests/"+nullEnd.ID.String()+"/accept", parent.AccessToken, map[string]any{"member_id": kid.ID}, nil)
	var held eventQuest
	s.expect(http.StatusOK, "POST", hp+"/quests/"+window.ID.String()+"/accept", parent.AccessToken, map[string]any{"member_id": kid.ID}, &held)
	if held.Available || held.ClaimedBy == nil || held.State != "open" || held.Done {
		t.Errorf("held: %+v", held)
	}
	var done eventQuest
	s.expect(http.StatusOK, "POST", hp+"/quests/"+window.ID.String()+"/done", parent.AccessToken, map[string]any{"member_id": kid.ID}, &done)
	want("done", done, day(0), day(2), "open", false, true)
	if !done.Awaiting {
		t.Errorf("done event quest: awaiting_approval false, want true")
	}
	want("list done", listed(window.ID), day(0), day(2), "open", false, true)

	// 1.6: each bad shape is 422 naming its field, on create and update.
	var qerr apiError
	bad := []struct {
		label string
		body  map[string]any
		field string
	}{
		{"malformed start", map[string]any{"name": "x", "event_start_date": "31/12/2030"}, "event_start_date"},
		{"non-string start", map[string]any{"name": "x", "event_start_date": 20300101}, "event_start_date"},
		{"malformed end", map[string]any{"name": "x", "event_start_date": day(1), "event_end_date": "soon"}, "event_end_date"},
		{"end without start", map[string]any{"name": "x", "event_end_date": day(2)}, "event_start_date"},
		{"end before start", map[string]any{"name": "x", "event_start_date": day(3), "event_end_date": day(2)}, "event_end_date"},
		{"end before today", map[string]any{"name": "x", "event_start_date": day(-4), "event_end_date": day(-1)}, "event_end_date"},
		{"repeat 3", map[string]any{"name": "x", "repeat_days": 3, "event_start_date": day(1)}, "repeat_days"},
		{"streak 5", map[string]any{"name": "x", "streak_bonus": 5, "event_start_date": day(1)}, "streak_bonus"},
	}
	before := len(listAll(t, s, hp, parent.AccessToken))
	for _, c := range bad {
		qerr = apiError{}
		if got := s.do("POST", hp+"/quests", parent.AccessToken, c.body, &qerr); got != http.StatusUnprocessableEntity || qerr.Error.Fields[c.field] == "" {
			t.Errorf("POST %s: status %d, %+v, want 422 on %s", c.label, got, qerr, c.field)
		}
		qerr = apiError{}
		if got := s.do("PUT", hp+"/quests/"+oneDay.ID.String(), parent.AccessToken, c.body, &qerr); got != http.StatusUnprocessableEntity || qerr.Error.Fields[c.field] == "" {
			t.Errorf("PUT %s: status %d, %+v, want 422 on %s", c.label, got, qerr, c.field)
		}
	}
	if after := len(listAll(t, s, hp, parent.AccessToken)); after != before {
		t.Errorf("rejected creates saved %d quests", after-before)
	}
	want("rejected PUTs leave the row", listed(oneDay.ID), day(0), day(0), "open", true, false)

	// 1.7: a PUT with no date keys is checked against the stored dates.
	qp := hp + "/quests/" + oneDay.ID.String()
	for _, c := range []struct {
		label string
		body  map[string]any
		field string
	}{
		{"repeat 3", map[string]any{"name": "Birthday", "repeat_days": 3}, "repeat_days"},
		{"streak 5", map[string]any{"name": "Birthday", "streak_bonus": 5}, "streak_bonus"},
	} {
		qerr = apiError{}
		if got := s.do("PUT", qp, parent.AccessToken, c.body, &qerr); got != http.StatusUnprocessableEntity || qerr.Error.Fields[c.field] == "" {
			t.Errorf("PUT without date keys, %s: status %d, %+v, want 422 on %s", c.label, got, qerr, c.field)
		}
	}
	var stored struct {
		Name       string `json:"name"`
		RepeatDays int    `json:"repeat_days"`
		StreakBon  int    `json:"streak_bonus"`
	}
	s.expect(http.StatusOK, "GET", qp, parent.AccessToken, nil, &stored)
	if stored.Name != "Birthday" || stored.RepeatDays != 1 || stored.StreakBon != 0 {
		t.Errorf("refused PUT changed the row: %+v", stored)
	}
	var edited eventQuest
	s.expect(http.StatusOK, "PUT", qp, parent.AccessToken, map[string]any{"name": "Birthday", "notes": "Cake"}, &edited)
	want("description-only PUT", edited, day(0), day(0), "open", true, false)
	// 1.8: the same start with a later end extends it; explicit nulls make it normal.
	s.expect(http.StatusOK, "PUT", qp, parent.AccessToken, map[string]any{"name": "Birthday", "event_start_date": day(0), "event_end_date": day(4)}, &edited)
	want("extended", edited, day(0), day(4), "open", true, false)
	s.expect(http.StatusOK, "PUT", qp, parent.AccessToken, map[string]any{"name": "Birthday", "repeat_days": 3, "event_start_date": nil, "event_end_date": nil}, &edited)
	want("nulled", edited, "<null>", "<null>", "none", true, false)

	// 1.15: a quest with a schedule cannot become an event quest.
	scheduled := create(map[string]any{"name": "Scheduled"})
	s.expect(http.StatusCreated, "POST", hp+"/quest-schedules", parent.AccessToken, map[string]any{"quest_id": scheduled.ID, "member_id": kid.ID, "date": day(1)}, nil)
	qerr = apiError{}
	if got := s.do("PUT", hp+"/quests/"+scheduled.ID.String(), parent.AccessToken, map[string]any{"name": "Scheduled", "event_start_date": day(0)}, &qerr); got != http.StatusUnprocessableEntity || qerr.Error.Fields["event_start_date"] == "" {
		t.Errorf("PUT event dates on a scheduled quest: status %d, %+v", got, qerr)
	}
	want("scheduled stays normal", listed(scheduled.ID), "<null>", "<null>", "none", true, false)

	// 1.13: another household's user can neither create, edit nor read.
	s.expect(http.StatusNotFound, "POST", hp+"/quests", stranger.AccessToken, map[string]any{"name": "x", "event_start_date": day(1)}, nil)
	s.expect(http.StatusNotFound, "PUT", hp+"/quests/"+window.ID.String(), stranger.AccessToken, map[string]any{"name": "x", "event_start_date": day(1)}, nil)
	s.expect(http.StatusNotFound, "GET", hp+"/quests/"+window.ID.String(), stranger.AccessToken, nil, nil)
}

// listAll is every quest of the household as raw ids.
func listAll(t *testing.T, s *testServer, hp, token string) []uuid.UUID {
	t.Helper()
	var list struct {
		Items []struct {
			ID uuid.UUID `json:"id"`
		} `json:"items"`
	}
	s.expect(http.StatusOK, "GET", hp+"/quests?limit=100", token, nil, &list)
	ids := make([]uuid.UUID, len(list.Items))
	for i, q := range list.Items {
		ids[i] = q.ID
	}
	return ids
}
