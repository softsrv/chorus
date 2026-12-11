package app

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

func starRow(birthday pgtype.Date, tz string) db.ListMemberStarBirthdaysRow {
	return db.ListMemberStarBirthdaysRow{ID: uuid.New(), Birthday: birthday, Timezone: tz}
}

func bornOn(y int, m time.Month, d int) pgtype.Date {
	return pgtype.Date{Time: date(y, m, d), Valid: true}
}

// TestStarsForEveryAgeBand pins each member's entry to ScaleAgePoints of the
// set value at their age percent: no birthday and age 5 earn 100%, ages 6-17
// 110-220%, an adult 0, halves round up (15 at 110% is 17).
func TestStarsForEveryAgeBand(t *testing.T) {
	now := time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		birthday    pgtype.Date
		points      int32
		streak      int32
		wantPoints  int32
		wantStreak  int32
		wantPercent int32
	}{
		{"no birthday", pgtype.Date{}, 15, 5, 15, 5, 100},
		{"age 5", bornOn(2021, time.June, 15), 15, 5, 15, 5, 100},
		{"day before 6th birthday", bornOn(2020, time.June, 16), 15, 5, 15, 5, 100},
		{"age 6 rounds half up", bornOn(2020, time.June, 15), 15, 5, 17, 6, 110},
		{"age 9", bornOn(2017, time.June, 15), 100, 10, 140, 14, 140},
		{"age 17", bornOn(2009, time.June, 15), 100, 7, 220, 15, 220},
		{"age 18 adult", bornOn(2008, time.June, 15), 100, 10, 0, 0, 0},
		{"zero set values", bornOn(2009, time.June, 15), 0, 0, 0, 0, 220},
	}
	var rows []db.ListMemberStarBirthdaysRow
	for _, tc := range cases {
		rows = append(rows, starRow(tc.birthday, "UTC"))
	}
	members, err := memberPercents(rows, now)
	if err != nil {
		t.Fatalf("memberPercents: %v", err)
	}
	for i, tc := range cases {
		if members[i].id != rows[i].ID || members[i].percent != tc.wantPercent {
			t.Errorf("%s: member %v percent %d, want %v at %d", tc.name, members[i].id, members[i].percent, rows[i].ID, tc.wantPercent)
		}
		got := starsFor(members[i:i+1], tc.points, tc.streak)
		want := MemberStar{MemberID: rows[i].ID, Points: tc.wantPoints, StreakBonus: tc.wantStreak}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s: stars = %+v, want %+v", tc.name, got, want)
		}
	}
}

func TestStarsForKeepsMemberOrderAndIsNeverNil(t *testing.T) {
	if got := starsFor(nil, 10, 1); got == nil || len(got) != 0 {
		t.Errorf("no members: stars = %#v, want empty non-nil", got)
	}
	a, b := uuid.New(), uuid.New()
	got := starsFor([]memberPercent{{a, 100}, {b, 0}}, 10, 2)
	if len(got) != 2 || got[0].MemberID != a || got[1].MemberID != b || got[0].Points != 10 || got[1].Points != 0 {
		t.Errorf("stars = %+v, want a then b with 10 and 0", got)
	}
}

func TestStarsForClampsDisplayToInt32(t *testing.T) {
	got := starsFor([]memberPercent{{uuid.New(), 220}}, 1<<31-1, 1<<31-1)
	if got[0].Points != 1<<31-1 || got[0].StreakBonus != 1<<31-1 {
		t.Errorf("stars = %+v, want both clamped to MaxInt32", got[0])
	}
}

// TestMemberPercentsUseHouseholdDay: the same instant is a different local
// day in another timezone, and that moves the birthday across the age band.
func TestMemberPercentsUseHouseholdDay(t *testing.T) {
	// 6th birthday on 16 June; 23:00 UTC on 15 June is already 16 June in Auckland.
	row := func(tz string) []db.ListMemberStarBirthdaysRow {
		return []db.ListMemberStarBirthdaysRow{starRow(bornOn(2020, time.June, 16), tz)}
	}
	now := time.Date(2026, time.June, 15, 23, 0, 0, 0, time.UTC)
	utc, err := memberPercents(row("UTC"), now)
	if err != nil {
		t.Fatal(err)
	}
	akl, err := memberPercents(row("Pacific/Auckland"), now)
	if err != nil {
		t.Fatal(err)
	}
	if utc[0].percent != 100 || akl[0].percent != 110 {
		t.Errorf("percent in UTC %d and Auckland %d, want 100 and 110", utc[0].percent, akl[0].percent)
	}
}

// TestMemberPercentsRefuseUnloadableTimezone: a stored timezone that cannot
// be loaded is an error, never members with default or missing stars.
func TestMemberPercentsRefuseUnloadableTimezone(t *testing.T) {
	got, err := memberPercents([]db.ListMemberStarBirthdaysRow{starRow(pgtype.Date{}, "Not/AZone")}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "Not/AZone") {
		t.Fatalf("memberPercents = %+v, %v; want a timezone error", got, err)
	}
	if got != nil {
		t.Errorf("memberPercents returned members %+v with its error", got)
	}
}
