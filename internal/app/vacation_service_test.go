package app

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestValidator_Vacation(t *testing.T) {
	t.Parallel()

	today := time.Date(2030, 3, 10, 0, 0, 0, 0, time.UTC)
	day := func(n int) string { return today.AddDate(0, 0, n).Format(time.DateOnly) }
	a := uuid.MustParse("00000000-0000-7000-8000-000000000002")
	b := uuid.MustParse("00000000-0000-7000-8000-000000000001")
	one := []uuid.UUID{a}

	cases := []struct {
		name      string
		in        VacationInput
		wantField string // "" means accepted
	}{
		{"today is accepted", VacationInput{day(0), day(0), one}, ""},
		{"yesterday is refused", VacationInput{day(-1), day(2), one}, "start_date"},
		{"start 365 days out is accepted", VacationInput{day(365), day(366), one}, ""},
		{"start 366 days out is refused", VacationInput{day(366), day(367), one}, "start_date"},
		{"90 days inclusive is accepted", VacationInput{day(0), day(89), one}, ""},
		{"91 days inclusive is refused", VacationInput{day(0), day(90), one}, "end_date"},
		{"end before start is refused", VacationInput{day(5), day(4), one}, "end_date"},
		{"one-day vacation is accepted", VacationInput{day(5), day(5), one}, ""},
		{"missing start", VacationInput{"", day(5), one}, "start_date"},
		{"missing end", VacationInput{day(1), "", one}, "end_date"},
		{"not a date", VacationInput{"next friday", day(5), one}, "start_date"},
		{"impossible date", VacationInput{day(1), "2030-02-30", one}, "end_date"},
		{"wrong layout", VacationInput{day(1), "03/20/2030", one}, "end_date"},
		{"padded start is refused", VacationInput{" " + day(1), day(2), one}, "start_date"},
		{"padded end is refused", VacationInput{day(1), day(2) + "\n", one}, "end_date"},
		{"blank start is refused", VacationInput{"   ", day(2), one}, "start_date"},
		{"timestamp is refused", VacationInput{day(1) + "T00:00:00Z", day(2), one}, "start_date"},
		{"unpadded month and day are refused", VacationInput{day(1), "2030-3-20", one}, "end_date"},
		{"two-digit year is refused", VacationInput{"30-03-20", day(2), one}, "start_date"},
		{"empty member list", VacationInput{day(1), day(2), nil}, "member_ids"},
		{"empty non-nil member list", VacationInput{day(1), day(2), []uuid.UUID{}}, "member_ids"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var v validator
			v.vacation(tc.in, today)
			err := v.err()
			if tc.wantField == "" {
				if err != nil {
					t.Fatalf("got %v, want accepted", err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("got %v, want a ValidationError on %q", err, tc.wantField)
			}
			if _, ok := ve.Fields[tc.wantField]; !ok || len(ve.Fields) != 1 {
				t.Errorf("fields %v, want only %q", ve.Fields, tc.wantField)
			}
		})
	}

	t.Run("repeated ids count once, in ascending order", func(t *testing.T) {
		t.Parallel()
		var v validator
		start, end, members := v.vacation(VacationInput{day(1), day(3), []uuid.UUID{a, b, a, b, a}}, today)
		if err := v.err(); err != nil {
			t.Fatalf("got %v", err)
		}
		if len(members) != 2 || members[0] != b || members[1] != a {
			t.Errorf("members %v, want [%v %v]", members, b, a)
		}
		if !start.Equal(today.AddDate(0, 0, 1)) || !end.Equal(today.AddDate(0, 0, 3)) {
			t.Errorf("dates %v %v", start, end)
		}
	})

	t.Run("every failing field is reported", func(t *testing.T) {
		t.Parallel()
		var v validator
		v.vacation(VacationInput{day(-1), "x", nil}, today)
		var ve *ValidationError
		if !errors.As(v.err(), &ve) || len(ve.Fields) != 3 {
			t.Errorf("fields %v, want start_date, end_date and member_ids", v.err())
		}
	})
}

// The same instant is a different "today" in another timezone, and the
// validator judges a start date against the household's own.
func TestValidator_VacationTodayIsHouseholdLocal(t *testing.T) {
	t.Parallel()

	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	instant := time.Date(2030, 6, 15, 20, 0, 0, 0, time.UTC) // 16 June 08:00 in Auckland, 15 June 15:00 in Chicago
	members := []uuid.UUID{uuid.New()}
	in := VacationInput{StartDate: "2030-06-15", EndDate: "2030-06-16", MemberIDs: members}

	var vAuckland validator
	vAuckland.vacation(in, localDate(instant, auckland))
	if vAuckland.err() == nil {
		t.Errorf("15 June is already past in Auckland, want refused")
	}
	var vChicago validator
	vChicago.vacation(in, localDate(instant, chicago))
	if err := vChicago.err(); err != nil {
		t.Errorf("15 June is today in Chicago, got %v", err)
	}
}
