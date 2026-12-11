package app

import (
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Age scaling of earned stars. Every star value a grown-up sets (a quest's
// points and its teamwork and streak bonuses, a combo's bonus) is what a
// 5-year-old earns. Each year past 5 adds a tenth: a 6-year-old earns 110%,
// a 17-year-old 220%. A member of 18 or more is an adult and earns nothing,
// though they can still do quests. A member with no birthday, or one of 5 or
// under, earns 100%.
const (
	agePointsBaseAge  = 5
	agePointsAdultAge = 18
	// agePointsFullPercent is what a member at or under the base age earns.
	agePointsFullPercent = 100
	// agePointsPercentPerYear is what each year past the base age adds.
	agePointsPercentPerYear = 10
)

// memberAgeOn is a member's age in whole years on day (a household-local
// date; only its year, month and day are read). It matches PostgreSQL's
// age() as quest_member_age uses it: the age goes up on the birthday itself,
// and a 29 February birthday goes up on 1 March in a year without one.
func memberAgeOn(birthday, day time.Time) int {
	by, bm, bd := birthday.Date()
	y, m, d := day.Date()
	age := y - by
	if m < bm || (m == bm && d < bd) {
		age--
	}
	return age
}

// agePointsPercent is the percentage of the set star value a member with
// this birthday earns on day (household-local): 100 with no birthday or up
// to age 5, 10 more for each year past 5 through 17, and 0 from 18.
func agePointsPercent(birthday pgtype.Date, day time.Time) int32 {
	if !birthday.Valid {
		return agePointsFullPercent
	}
	return agePointsPercentAtAge(memberAgeOn(birthday.Time, day))
}

func agePointsPercentAtAge(age int) int32 {
	switch {
	case age >= agePointsAdultAge:
		return 0
	case age <= agePointsBaseAge:
		return agePointsFullPercent
	default:
		return int32(agePointsFullPercent + agePointsPercentPerYear*(age-agePointsBaseAge))
	}
}

// AgeStarsHint explains how the star values a grown-up sets are paid.
func AgeStarsHint() string {
	lastChildAge := agePointsAdultAge - 1
	multiplier := float64(agePointsPercentAtAge(lastChildAge)) / agePointsFullPercent
	return fmt.Sprintf("What a %d-year-old earns. Each year older earns %d%% more, up to %g× at %d. Grown-ups (%d and up) earn none.",
		agePointsBaseAge, agePointsPercentPerYear, multiplier, lastChildAge, agePointsAdultAge)
}

// AgeComboBonusHint explains that a combo's bonus is the base age's amount.
// Combo bonuses are paid through ScaleAgePoints like every other set value.
func AgeComboBonusHint() string {
	return fmt.Sprintf("Extra stars for doing every quest in the combo on the same day, for a %d-year-old. Older kids earn more.", agePointsBaseAge)
}

// ScaleAgePoints is points at percent, rounded to the nearest whole star
// with halves rounded up (15 at 110% is 17). points and percent are never
// negative. The result is int64 so the caller can refuse one past int32.
func ScaleAgePoints(points, percent int32) int64 {
	return (int64(points)*int64(percent) + 50) / 100
}

// householdDay is the household-local date of t in the zone named tz.
func householdDay(t time.Time, tz string) (time.Time, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, err
	}
	return t.In(loc), nil
}

// clampInt32 is v, or math.MaxInt32 when v is past it. It is for display
// values only; paying an amount past int32 is refused instead.
func clampInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(v)
}
