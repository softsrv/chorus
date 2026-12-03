package app

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

func eventDay(s string) pgtype.Date {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return pgtype.Date{Time: d, Valid: true}
}

func dateIs(s string) DateField { return DateField{Present: true, Value: s} }

// TestValidateQuestEvent drives validateQuest's event rules: every shape of
// the two date fields, on create (stored nil) and on update against a stored
// event, with today fixed at 2030-06-15.
func TestValidateQuestEvent(t *testing.T) {
	t.Parallel()
	today := time.Date(2030, 6, 15, 0, 0, 0, 0, time.UTC)
	null := DateField{Present: true, Null: true}
	invalid := DateField{Present: true, Invalid: true}
	stored := &db.HouseholdQuest{EventStartDate: eventDay("2030-06-10"), EventEndDate: eventDay("2030-06-12"), RepeatDays: 1}
	normal := &db.HouseholdQuest{RepeatDays: 3, StreakBonus: 4}

	cases := []struct {
		name       string
		in         QuestInput
		stored     *db.HouseholdQuest
		wantStart  string // "" is no event
		wantEnd    string
		badField   string // "" is valid
		wantStreak int32
	}{
		{"create window", QuestInput{EventStartDate: dateIs("2030-06-15"), EventEndDate: dateIs("2030-06-17")}, nil, "2030-06-15", "2030-06-17", "", 0},
		{"create one day", QuestInput{EventStartDate: dateIs("2030-06-20")}, nil, "2030-06-20", "2030-06-20", "", 0},
		{"create end null", QuestInput{EventStartDate: dateIs("2030-06-20"), EventEndDate: null}, nil, "2030-06-20", "2030-06-20", "", 0},
		{"create ends today", QuestInput{EventStartDate: dateIs("2030-06-14"), EventEndDate: dateIs("2030-06-15")}, nil, "2030-06-14", "2030-06-15", "", 0},
		{"create no dates", QuestInput{}, nil, "", "", "", 0},
		{"create both null", QuestInput{EventStartDate: null, EventEndDate: null}, nil, "", "", "", 0},
		{"create end only", QuestInput{EventEndDate: dateIs("2030-06-20")}, nil, "", "", "event_start_date", 0},
		{"create end only, start null", QuestInput{EventStartDate: null, EventEndDate: dateIs("2030-06-20")}, nil, "", "", "event_start_date", 0},
		{"create bad start", QuestInput{EventStartDate: dateIs("2030-02-30")}, nil, "", "", "event_start_date", 0},
		{"create blank start", QuestInput{EventStartDate: dateIs("  ")}, nil, "", "", "event_start_date", 0},
		{"create non-string start", QuestInput{EventStartDate: invalid}, nil, "", "", "event_start_date", 0},
		{"create bad end", QuestInput{EventStartDate: dateIs("2030-06-20"), EventEndDate: dateIs("20-06-2030")}, nil, "", "", "event_end_date", 0},
		{"create non-string end", QuestInput{EventStartDate: dateIs("2030-06-20"), EventEndDate: invalid}, nil, "", "", "event_end_date", 0},
		{"create end before start", QuestInput{EventStartDate: dateIs("2030-06-20"), EventEndDate: dateIs("2030-06-19")}, nil, "", "", "event_end_date", 0},
		{"create past one day", QuestInput{EventStartDate: dateIs("2030-06-14")}, nil, "", "", "event_end_date", 0},
		{"create repeat 3", QuestInput{RepeatDays: NumberField{Set: true, Value: 3}, EventStartDate: dateIs("2030-06-20")}, nil, "", "", "repeat_days", 0},
		{"create streak 5", QuestInput{StreakBonus: NumberField{Set: true, Value: 5}, EventStartDate: dateIs("2030-06-20")}, nil, "", "", "streak_bonus", 5},
		{"create normal repeat 3 streak 5", QuestInput{RepeatDays: NumberField{Set: true, Value: 3}, StreakBonus: NumberField{Set: true, Value: 5}}, nil, "", "", "", 5},

		{"update keeps stored dates", QuestInput{}, stored, "2030-06-10", "2030-06-12", "", 0},
		{"update keeps stored, repeat 3", QuestInput{RepeatDays: NumberField{Set: true, Value: 3}}, stored, "", "", "repeat_days", 0},
		{"update keeps stored, streak 5", QuestInput{StreakBonus: NumberField{Set: true, Value: 5}}, stored, "", "", "streak_bonus", 5},
		{"update unchanged pair, ended", QuestInput{EventStartDate: dateIs("2030-06-10"), EventEndDate: dateIs("2030-06-12")}, stored, "2030-06-10", "2030-06-12", "", 0},
		{"update extend end", QuestInput{EventStartDate: dateIs("2030-06-10"), EventEndDate: dateIs("2030-06-18")}, stored, "2030-06-10", "2030-06-18", "", 0},
		{"update new past end", QuestInput{EventStartDate: dateIs("2030-06-09"), EventEndDate: dateIs("2030-06-12")}, stored, "", "", "event_end_date", 0},
		{"update start alone differs", QuestInput{EventStartDate: dateIs("2030-06-10")}, stored, "", "", "event_end_date", 0},
		{"update null dates", QuestInput{RepeatDays: NumberField{Set: true, Value: 3}, EventStartDate: null, EventEndDate: null}, stored, "", "", "", 0},
		{"update start null only", QuestInput{EventStartDate: null}, stored, "", "", "", 0},
		{"update end only is an end without a start", QuestInput{EventEndDate: dateIs("2030-06-20")}, stored, "", "", "event_start_date", 0},
		{"update normal to event keeps its streak 4", QuestInput{RepeatDays: NumberField{Set: true, Value: 1}, EventStartDate: dateIs("2030-06-20")}, normal, "", "", "streak_bonus", 4},
		{"update normal to event, streak 0", QuestInput{RepeatDays: NumberField{Set: true, Value: 1}, StreakBonus: NumberField{Set: true, Value: 0}, EventStartDate: dateIs("2030-06-20")}, normal, "2030-06-20", "2030-06-20", "", 0},
		{"update normal untouched", QuestInput{RepeatDays: NumberField{Set: true, Value: 3}}, normal, "", "", "", 4},
	}
	for _, c := range cases {
		in := c.in
		in.Name = "Quest"
		got, err := validateQuest(in, today, c.stored)
		if c.badField != "" {
			ve, ok := err.(*ValidationError)
			if !ok || ve.Fields[c.badField] == "" {
				t.Errorf("%s: err %v, want a validation error on %s", c.name, err, c.badField)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.name, err)
			continue
		}
		start, end := "", ""
		if got.eventStart.Valid {
			start = got.eventStart.Time.Format(time.DateOnly)
		}
		if got.eventEnd.Valid {
			end = got.eventEnd.Time.Format(time.DateOnly)
		}
		if start != c.wantStart || end != c.wantEnd || got.streakBonus != c.wantStreak {
			t.Errorf("%s: dates %q..%q streak %d, want %q..%q streak %d", c.name, start, end, got.streakBonus, c.wantStart, c.wantEnd, c.wantStreak)
		}
	}
}
