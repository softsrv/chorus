package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func date(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func TestAgePointsPercent(t *testing.T) {
	day := date(2026, time.June, 15)
	born := func(age int) pgtype.Date {
		return pgtype.Date{Time: date(2026-age, time.June, 15), Valid: true}
	}
	cases := []struct {
		name     string
		birthday pgtype.Date
		want     int32
	}{
		{"no birthday", pgtype.Date{}, 100},
		{"age 2", born(2), 100},
		{"age 5", born(5), 100},
		{"age 6", born(6), 110},
		{"age 7", born(7), 120},
		{"age 9", born(9), 140},
		{"age 17", born(17), 220},
		{"age 18", born(18), 0},
		{"age 40", born(40), 0},
		{"day before 6th birthday", pgtype.Date{Time: date(2020, time.June, 16), Valid: true}, 100},
	}
	for _, tc := range cases {
		if got := agePointsPercent(tc.birthday, day); got != tc.want {
			t.Errorf("%s: agePointsPercent = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAgeStarsHint(t *testing.T) {
	day := date(2026, time.June, 15)
	percent := func(age int) int32 {
		return agePointsPercent(pgtype.Date{Time: day.AddDate(-age, 0, 0), Valid: true}, day)
	}
	base := percent(agePointsBaseAge)
	annualIncrease := percent(agePointsBaseAge+1) - base
	lastChildAge := agePointsAdultAge - 1
	multiplier := float64(percent(lastChildAge)) / float64(base)
	want := fmt.Sprintf("What a %d-year-old earns. Each year older earns %d%% more, up to %g× at %d. Grown-ups (%d and up) earn none.",
		agePointsBaseAge, annualIncrease, multiplier, lastChildAge, agePointsAdultAge)
	if got := AgeStarsHint(); got != want {
		t.Errorf("AgeStarsHint() = %q, want %q", got, want)
	}
}

func TestAgeComboBonusHint(t *testing.T) {
	day := date(2026, time.June, 15)
	// The hint's age is the oldest one still paid the set value as is.
	paidAsSet := 0
	for age := 0; age < agePointsAdultAge; age++ {
		if agePointsPercent(pgtype.Date{Time: day.AddDate(-age, 0, 0), Valid: true}, day) == agePointsFullPercent {
			paidAsSet = age
		}
	}
	want := fmt.Sprintf("Extra stars for doing every quest in the combo on the same day, for a %d-year-old. Older kids earn more.", paidAsSet)
	if got := AgeComboBonusHint(); got != want {
		t.Errorf("AgeComboBonusHint() = %q, want %q", got, want)
	}
}

func TestMemberAgeOnLeapDay(t *testing.T) {
	// As PostgreSQL's age(): a 29 February birthday goes up on 1 March.
	bday := date(2016, time.February, 29)
	if got := memberAgeOn(bday, date(2023, time.February, 28)); got != 6 {
		t.Errorf("on 28 Feb: age %d, want 6", got)
	}
	if got := memberAgeOn(bday, date(2023, time.March, 1)); got != 7 {
		t.Errorf("on 1 Mar: age %d, want 7", got)
	}
	if got := memberAgeOn(bday, date(2024, time.February, 29)); got != 8 {
		t.Errorf("on 29 Feb: age %d, want 8", got)
	}
}

func TestScaleAgePoints(t *testing.T) {
	cases := []struct {
		points, percent int32
		want            int64
	}{
		{100, 100, 100},
		{100, 110, 110},
		{100, 220, 220},
		{100, 0, 0},
		{15, 110, 17}, // 16.5 rounds half up
		{14, 110, 15}, // 15.4 rounds down
		{11, 110, 12}, // 12.1
		{0, 220, 0},
	}
	for _, tc := range cases {
		if got := ScaleAgePoints(tc.points, tc.percent); got != tc.want {
			t.Errorf("ScaleAgePoints(%d, %d) = %d, want %d", tc.points, tc.percent, got, tc.want)
		}
	}
}

func TestHouseholdDayUsesTheHouseholdZone(t *testing.T) {
	// 03:00 UTC on 16 June is still 15 June in Chicago.
	day, err := householdDay(time.Date(2026, time.June, 16, 3, 0, 0, 0, time.UTC), "America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	if y, m, d := day.Date(); y != 2026 || m != time.June || d != 15 {
		t.Errorf("householdDay = %v, want 2026-06-15", day)
	}
}
