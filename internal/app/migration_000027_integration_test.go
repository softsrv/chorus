//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// vacationFixture is a scratch schema migrated through 000027 with helpers
// to seed households, members, quests and vacations by SQL.
type vacationFixture struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
}

func newVacationFixture(t *testing.T) *vacationFixture {
	t.Helper()
	admin := testDB(t)
	pairs := loadMigrationPairs(t)
	idx := -1
	for i, p := range pairs {
		if p.version == 27 {
			idx = i
		}
	}
	if idx == -1 {
		t.Fatal("migration 000027 not found in migration pairs")
	}
	pool := scratchSchema(t, admin, scratchSchemaPrefix+"v000027_test")
	applyUps(t, pool, pairs[:idx+1])
	return &vacationFixture{t: t, ctx: context.Background(), pool: pool}
}

func (f *vacationFixture) exec(what, sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", what, err)
	}
}

// household seeds a household in tz with one quest repeating every
// repeatDays days and the given number of members.
func (f *vacationFixture) household(tz string, repeatDays int, members int) (hh, quest uuid.UUID, memberIDs []uuid.UUID) {
	f.t.Helper()
	hh, quest = uuid.New(), uuid.New()
	f.exec("seed household", `INSERT INTO households (id, name, timezone) VALUES ($1, 'Vacation Family', $2)`, hh, tz)
	f.exec("seed quest", `INSERT INTO household_quests (id, household_id, name, points, repeat_days) VALUES ($1, $2, 'Dishes', 1, $3)`, quest, hh, repeatDays)
	for range members {
		id := uuid.New()
		f.exec("seed member", `INSERT INTO family_members (id, household_id, name, points) VALUES ($1, $2, 'Member', 0)`, id, hh)
		memberIDs = append(memberIDs, id)
	}
	return hh, quest, memberIDs
}

// vacation seeds a vacation of the household from start through end (local
// dates) naming members.
func (f *vacationFixture) vacation(hh uuid.UUID, start, end time.Time, members ...uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	f.exec("seed vacation", `INSERT INTO household_vacations (id, household_id, start_date, end_date) VALUES ($1, $2, $3::date, $4::date)`,
		id, hh, start.Format("2006-01-02"), end.Format("2006-01-02"))
	for _, m := range members {
		f.exec("seed vacation member", `INSERT INTO household_vacation_members (household_id, vacation_id, member_id) VALUES ($1, $2, $3)`, hh, id, m)
	}
	return id
}

// effective calls quest_streak_effective_expiry for a streak last done at
// lastDone whose stored expiry is expires.
func (f *vacationFixture) effective(hh, member, quest uuid.UUID, lastDone, expires time.Time) time.Time {
	f.t.Helper()
	var got time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT quest_streak_effective_expiry($1, $2, $3, $4, $5)`, hh, member, quest, lastDone, expires).Scan(&got); err != nil {
		f.t.Fatalf("effective expiry: %v", err)
	}
	return got
}

// TestIntegration_HouseholdVacationsMigration proves, against a schema
// migrated through 000027, the vacation tables and the one extension rule
// quest_streak_effective_expiry: the worked example (daily quest done on day
// 0, stored expiry local midnight of day 3, vacation days 2-5: effective
// expiry local midnight of day 8), a vacation naming another member or
// belonging to another household changing nothing, the day-X boundary (a
// vacation starting on the local date of the stored expiry extends it, one
// starting a day later does not), overlapping and chained vacations in any
// insert order, repeat_days other than 1, a timezone with a DST change, and no
// vacation returning the input unchanged.
func TestIntegration_HouseholdVacationsMigration(t *testing.T) {
	f := newVacationFixture(t)
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load America/Chicago: %v", err)
	}
	// Day 0 is 2030-03-08: the US DST change is on day 2, inside the range.
	day := func(n int) time.Time { return time.Date(2030, 3, 8+n, 0, 0, 0, 0, loc) }
	storedExpiry := day(3) // daily quest done on day 0

	t.Run("no vacation returns the input unchanged", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 1, 1)
		in := day(3).Add(7 * time.Minute)
		if got := f.effective(hh, m[0], quest, day(0), in); !got.Equal(in) {
			t.Errorf("effective %v, want input %v", got, in)
		}
		// An unknown quest also returns the input.
		if got := f.effective(hh, m[0], uuid.New(), day(0), in); !got.Equal(in) {
			t.Errorf("unknown quest: effective %v, want input %v", got, in)
		}
	})

	t.Run("worked example", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(2), day(5), m[0])
		if got := f.effective(hh, m[0], quest, day(0), storedExpiry); !got.Equal(day(8)) {
			t.Errorf("effective %v, want local midnight of day 8 %v", got.In(loc), day(8))
		}
	})

	t.Run("a weekly quest's window is 2R+1 days", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 7, 1)
		f.vacation(hh, day(2), day(5), m[0])
		stored := day(15) // done day 0: day 0 + 2*7 + 1
		if got, want := f.effective(hh, m[0], quest, day(0), stored), day(5+15); !got.Equal(want) {
			t.Errorf("effective %v, want %v", got.In(loc), want)
		}
	})

	t.Run("another member and another household are not extended", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 1, 2)
		other, otherQuest, om := f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(2), day(5), m[0])
		f.vacation(other, day(2), day(5), om[0])
		if got := f.effective(hh, m[1], quest, day(0), storedExpiry); !got.Equal(storedExpiry) {
			t.Errorf("member not on the vacation: effective %v, want %v", got, storedExpiry)
		}
		// Same dates, but the vacation is only in the other household.
		lone, loneQuest, lm := f.household("America/Chicago", 1, 1)
		if got := f.effective(lone, lm[0], loneQuest, day(0), storedExpiry); !got.Equal(storedExpiry) {
			t.Errorf("household without vacation: effective %v, want %v", got, storedExpiry)
		}
		// Asking with a household id that does not own the member or the vacation.
		if got := f.effective(other, m[0], otherQuest, day(0), storedExpiry); !got.Equal(storedExpiry) {
			t.Errorf("foreign member id: effective %v, want %v", got, storedExpiry)
		}
		if got := f.effective(other, om[0], otherQuest, day(0), storedExpiry); !got.Equal(day(8)) {
			t.Errorf("other household's own member: effective %v, want %v", got, day(8))
		}
	})

	t.Run("day-X boundary", func(t *testing.T) {
		// Day 3 is the local date of the stored expiry: the first day a
		// mark-done would reset the streak.
		hh, quest, m := f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(3), day(3), m[0])
		if got, want := f.effective(hh, m[0], quest, day(0), storedExpiry), day(6); !got.Equal(want) {
			t.Errorf("vacation starting on day X: effective %v, want %v", got.In(loc), want)
		}
		late, lateQuest, lm := f.household("America/Chicago", 1, 1)
		f.vacation(late, day(4), day(9), lm[0])
		if got := f.effective(late, lm[0], lateQuest, day(0), storedExpiry); !got.Equal(storedExpiry) {
			t.Errorf("vacation starting on day X+1: effective %v, want unchanged %v", got.In(loc), storedExpiry)
		}
	})

	t.Run("overlapping vacations count once", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(2), day(5), m[0])
		f.vacation(hh, day(3), day(4), m[0])
		f.vacation(hh, day(2), day(5), m[0])
		if got := f.effective(hh, m[0], quest, day(0), storedExpiry); !got.Equal(day(8)) {
			t.Errorf("effective %v, want %v", got.In(loc), day(8))
		}
	})

	t.Run("chained vacations extend as far as they reach, in any insert order", func(t *testing.T) {
		// Day 2-5 extends to day 8; the second starts on day 8 (inside the
		// extended window) and ends day 10, extending to day 13; the third
		// starts on day 14, past that window, and changes nothing.
		for _, reversed := range []bool{false, true} {
			hh, quest, m := f.household("America/Chicago", 1, 1)
			type span struct{ s, e int }
			spans := []span{{2, 5}, {8, 10}, {14, 20}}
			if reversed {
				spans = []span{{14, 20}, {8, 10}, {2, 5}}
			}
			for _, s := range spans {
				f.vacation(hh, day(s.s), day(s.e), m[0])
			}
			if got := f.effective(hh, m[0], quest, day(0), storedExpiry); !got.Equal(day(13)) {
				t.Errorf("reversed=%v: effective %v, want %v", reversed, got.In(loc), day(13))
			}
		}
	})

	t.Run("a vacation that ended before the previous completion never applies", func(t *testing.T) {
		// The streak was last done on day 0 (stored expiry day 3). A vacation
		// on days -3..-1 ended before that completion, so it is not part of
		// the window the expiry belongs to, even when the stored expiry is
		// later than the vacation's own window (the quest turned weekly).
		hh, quest, m := f.household("America/Chicago", 7, 1)
		f.vacation(hh, day(-3), day(-1), m[0])
		weeklyStored := day(3) // a daily window kept from before the quest turned weekly
		if got := f.effective(hh, m[0], quest, day(0), weeklyStored); !got.Equal(weeklyStored) {
			t.Errorf("effective %v, want unchanged %v", got.In(loc), weeklyStored)
		}
		// A vacation that covers the local date of the previous completion
		// (day 0, here 10:00) still applies.
		hh, quest, m = f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(-1), day(1), m[0])
		if got, want := f.effective(hh, m[0], quest, day(0).Add(10*time.Hour), storedExpiry), day(4); !got.Equal(want) {
			t.Errorf("vacation covering the completion's date: effective %v, want %v", got.In(loc), want)
		}
	})

	t.Run("a vacation whose window ends no later than the expiry changes nothing", func(t *testing.T) {
		hh, quest, m := f.household("America/Chicago", 1, 1)
		f.vacation(hh, day(-10), day(-9), m[0]) // window ends day -6
		f.vacation(hh, day(0), day(0), m[0])    // window ends day 3, the stored expiry itself
		if got := f.effective(hh, m[0], quest, day(0), storedExpiry); !got.Equal(storedExpiry) {
			t.Errorf("effective %v, want unchanged %v", got.In(loc), storedExpiry)
		}
	})
}

// TestIntegration_HouseholdVacationTables proves the tables' own guards: end
// before start is refused, a membership can only name a vacation and a member
// of its own household, and deleting a vacation or a member removes the
// membership.
func TestIntegration_HouseholdVacationTables(t *testing.T) {
	f := newVacationFixture(t)
	hh, _, m := f.household("UTC", 1, 2)
	other, _, om := f.household("UTC", 1, 1)
	d := time.Date(2030, 3, 8, 0, 0, 0, 0, time.UTC)

	if _, err := f.pool.Exec(f.ctx, `INSERT INTO household_vacations (id, household_id, start_date, end_date) VALUES ($1, $2, '2030-03-09', '2030-03-08')`,
		uuid.New(), hh); err == nil {
		t.Error("a vacation ending before it starts was accepted")
	}
	// One day long is fine.
	v := f.vacation(hh, d, d, m[0], m[1])

	if _, err := f.pool.Exec(f.ctx, `INSERT INTO household_vacation_members (household_id, vacation_id, member_id) VALUES ($1, $2, $3)`,
		hh, v, om[0]); err == nil {
		t.Error("a member of another household was put on the vacation")
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO household_vacation_members (household_id, vacation_id, member_id) VALUES ($1, $2, $3)`,
		other, v, om[0]); err == nil {
		t.Error("a vacation of another household was given a member")
	}

	count := func() int {
		var n int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM household_vacation_members WHERE vacation_id = $1`, v).Scan(&n); err != nil {
			t.Fatalf("count memberships: %v", err)
		}
		return n
	}
	if n := count(); n != 2 {
		t.Fatalf("memberships %d, want 2", n)
	}
	f.exec("remove member", `DELETE FROM family_members WHERE household_id = $1 AND id = $2`, hh, m[1])
	if n := count(); n != 1 {
		t.Errorf("memberships after removing a member: %d, want 1", n)
	}
	f.exec("delete vacation", `DELETE FROM household_vacations WHERE household_id = $1 AND id = $2`, hh, v)
	if n := count(); n != 0 {
		t.Errorf("memberships after deleting the vacation: %d, want 0", n)
	}
}
