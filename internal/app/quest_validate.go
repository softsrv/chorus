package app

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

// validQuest is a QuestInput that passed validateQuest. A library copy
// leaves shareable false and teamworkBonus 0; its streakBonus is the
// library's default; its minAge and maxAge are unset (all ages) and its
// forMember nil (anyone).
type validQuest struct {
	name          string
	points        int32
	repeatDays    int32
	notes         string
	shareable     bool
	teamworkBonus int32
	streakBonus   int32
	minAge        pgtype.Int4
	maxAge        pgtype.Int4
	eventStart    pgtype.Date
	eventEnd      pgtype.Date
	forMember     *uuid.UUID
}

// Shared bounds for the quest form (notes include the combined event text).
const (
	MinQuestNameRunes   = 1
	MaxQuestNameRunes   = 200
	MinQuestNotesRunes  = 0
	MaxQuestNotesRunes  = 2000
	MinQuestPoints      = 0
	MinQuestRepeatDays  = 1
	MaxQuestRepeatDays  = 365
	MinTeamworkBonus    = 0
	MinQuestStreakBonus = 0
	MinQuestAge         = 0
)

// validateQuest checks every field and reports each bad one: name 1-200
// characters, points a whole number >= 0, repeat_days a whole number within
// MinQuestRepeatDays and MaxQuestRepeatDays (inclusive),
// notes at most 2000 characters, teamwork_bonus a whole number >= 0 and
// above 0 only on a shareable quest, streak_bonus a whole number >= 0
// (absent is 0, no streak bonus), min_age and max_age each absent (no limit)
// or a whole number >= 0, and min_age not above max_age when both are set.
// Event dates follow validator.eventDates (today is the household-local date
// as a UTC-midnight time; stored is the quest being updated, nil on Create),
// for_member_id absent or null (anyone) or a UUID, and never together with
// shareable (whether it names a member of the household is the caller's check),
// and a special event quest needs repeat_days 1 and streak_bonus 0; an
// omitted streak_bonus on Update is the stored one when that is checked.
func validateQuest(in QuestInput, today time.Time, stored *db.HouseholdQuest) (validQuest, error) {
	var v validator
	// Check the quest cap before intField's generic int32 bound so any
	// parsed integer above the cap gets the same actionable field error.
	if in.RepeatDays.Set && !in.RepeatDays.Invalid && in.RepeatDays.Value > MaxQuestRepeatDays {
		v.fail("repeat_days", fmt.Sprintf("must be at most %d days", MaxQuestRepeatDays))
	}
	out := validQuest{
		name:          v.text("name", in.Name, MinQuestNameRunes, MaxQuestNameRunes, false),
		points:        v.intField("points", in.Points, 0, MinQuestPoints),
		repeatDays:    v.intField("repeat_days", in.RepeatDays, 1, MinQuestRepeatDays),
		notes:         v.text("notes", in.Notes, MinQuestNotesRunes, MaxQuestNotesRunes, true),
		shareable:     in.Shareable,
		teamworkBonus: v.intField("teamwork_bonus", in.TeamworkBonus, 0, MinTeamworkBonus),
		streakBonus:   v.intField("streak_bonus", in.StreakBonus, 0, MinQuestStreakBonus),
		minAge:        optionalAge(&v, "min_age", in.MinAge),
		maxAge:        optionalAge(&v, "max_age", in.MaxAge),
	}
	out.eventStart, out.eventEnd = v.eventDates(in, today, stored)
	if stored != nil && !in.StreakBonus.Set {
		out.streakBonus = stored.StreakBonus
	}
	if out.eventStart.Valid {
		if out.repeatDays != 1 {
			v.fail("repeat_days", "must be 1 for a special event")
		}
		if out.streakBonus != 0 {
			v.fail("streak_bonus", "must be 0 for a special event")
		}
	}
	if out.minAge.Valid && out.maxAge.Valid && out.minAge.Int32 > out.maxAge.Int32 {
		v.fail("max_age", "Minimum age can't be above the maximum age.")
	}
	switch {
	case in.ForMember.Invalid:
		v.fail("for_member_id", "must be a family member id")
	case in.ForMember.Set && out.shareable:
		v.fail("for_member_id", "can't be set on a shareable quest")
	case in.ForMember.Set:
		id := in.ForMember.Value
		out.forMember = &id
	}
	if out.teamworkBonus > 0 && !out.shareable {
		v.fail("teamwork_bonus", "needs shareable")
	}
	// Each member of a shared completion is paid their split (never more
	// than points) plus the bonus, credited as one int32 amount, so the two
	// together must fit in it.
	if int64(out.points)+int64(out.teamworkBonus) > math.MaxInt32 {
		v.fail("teamwork_bonus", fmt.Sprintf("together with points must not exceed %d", math.MaxInt32))
	}
	return out, v.err()
}

// eventDates resolves a quest's event window from the request and checks it.
// With neither key sent on an update, the stored pair is kept and not
// checked, so an in-progress or ended event's other fields stay editable.
// Otherwise the pair is the request's: a start alone is that one day, an end
// without a start is an error on event_start_date, an end before the start is
// an error on event_end_date, and when the pair differs from the stored one
// (always on Create) the end must not be before today. A quest with no start
// is a normal one (both dates invalid).
func (v *validator) eventDates(in QuestInput, today time.Time, stored *db.HouseholdQuest) (start, end pgtype.Date) {
	if stored != nil && !in.EventStartDate.Present && !in.EventEndDate.Present {
		return stored.EventStartDate, stored.EventEndDate
	}
	s, sSet, sOK := v.eventDate("event_start_date", in.EventStartDate)
	e, eSet, eOK := v.eventDate("event_end_date", in.EventEndDate)
	if eSet && !sSet {
		v.fail("event_start_date", "is required with an end date")
	}
	if !sSet || !sOK || !eOK {
		return pgtype.Date{}, pgtype.Date{}
	}
	if !eSet {
		e = s
	}
	if e.Before(s) {
		v.fail("event_end_date", "can't be before the start date")
	}
	start, end = pgtype.Date{Time: s, Valid: true}, pgtype.Date{Time: e, Valid: true}
	changed := stored == nil || !stored.EventStartDate.Valid || !stored.EventStartDate.Time.Equal(s) || !stored.EventEndDate.Time.Equal(e)
	if changed && e.Before(today) {
		v.fail("event_end_date", "can't be in the past")
	}
	return start, end
}

// eventDate reads one event date field. set is false for an absent or null
// field; a value that is not a real YYYY-MM-DD date is set, not ok, and a
// field error.
func (v *validator) eventDate(field string, f DateField) (t time.Time, set, ok bool) {
	if !f.Present || f.Null {
		return time.Time{}, false, true
	}
	if f.Invalid {
		v.fail(field, "must be a valid date (YYYY-MM-DD)")
		return time.Time{}, true, false
	}
	t, err := time.Parse(time.DateOnly, strings.TrimSpace(f.Value))
	if err != nil {
		v.fail(field, "must be a valid date (YYYY-MM-DD)")
		return time.Time{}, true, false
	}
	return t, true, true
}

// optionalAge checks an age limit: absent is no limit (not Valid); present it
// must be a whole number >= 0, with the same messages as every other number
// field.
func optionalAge(v *validator, field string, f NumberField) pgtype.Int4 {
	if !f.Set {
		return pgtype.Int4{}
	}
	n := v.intField(field, f, 0, MinQuestAge)
	if _, bad := v.fields[field]; bad {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: n, Valid: true}
}
