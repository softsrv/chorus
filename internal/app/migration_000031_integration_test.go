//go:build integration

package app_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestIntegration_QuestEventsMigration proves migration 000031 on a scratch
// schema migrated to 000030: a quest that exists before it is unchanged by it
// and has no dates; the database then refuses a quest with only one of the two
// dates and one whose end is before its start, and accepts a single day, a
// range and no dates; quest_event_end_at and quest_event_state give the
// household-local window (open from 00:00 of the start date to 00:00 of the
// day after the end date) at explicit instants in two timezones, whatever the
// session timezone is; and the down restores the schema it had before.
func TestIntegration_QuestEventsMigration(t *testing.T) {
	admin := testDB(t)
	pairs := loadMigrationPairs(t)
	idx := slices.IndexFunc(pairs, func(p migrationPair) bool { return p.version == 31 })
	if idx < 0 || pairs[idx].name != "000031_quest_events" {
		t.Fatal("expected the quest events migration at version 31")
	}
	p := pairs[idx]
	schema := scratchSchemaPrefix + "quest_events"
	pool := scratchSchema(t, admin, schema)
	applyUps(t, pool, pairs[:idx])
	beforeSchema := snapshotSchema(t, pool, schema)

	const (
		hhID = "00000000-0000-0000-0000-0000000000a1"
		q1   = "00000000-0000-0000-0000-0000000000b1"
		q2   = "00000000-0000-0000-0000-0000000000b2"
	)
	execMigration(t, pool, "seed a quest", `
		INSERT INTO households (id, name, timezone) VALUES ('`+hhID+`', 'Events', 'Pacific/Auckland');
		INSERT INTO household_quests (id, household_id, name, points, repeat_days, notes)
			VALUES ('`+q1+`', '`+hhID+`', 'Feed the cat', 3, 2, 'daily');`)

	ctx := t.Context()
	row := func() string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `SELECT to_jsonb(q)::text FROM household_quests q WHERE id = $1`, q1).Scan(&out); err != nil {
			t.Fatalf("snapshot quest: %v", err)
		}
		return out
	}
	pre := row()
	execMigration(t, pool, "up "+p.name, p.up)
	var same bool
	if err := pool.QueryRow(ctx, `SELECT to_jsonb(q) - 'event_start_date' - 'event_end_date' = $1::jsonb
		AND q.event_start_date IS NULL AND q.event_end_date IS NULL FROM household_quests q WHERE id = $2`, pre, q1).Scan(&same); err != nil || !same {
		t.Fatalf("existing quest after up changed or has event dates: same=%v err=%v", same, err)
	}

	insert := func(id string, start, end any) error {
		_, err := pool.Exec(ctx, `INSERT INTO household_quests (id, household_id, name, event_start_date, event_end_date)
			VALUES ($1, $2, 'Event', $3, $4)`, id, hhID, start, end)
		return err
	}
	for _, tc := range []struct {
		name       string
		start, end any
		constraint string
	}{
		{"start only", "2031-12-20", nil, "household_quests_event_dates_together_check"},
		{"end only", nil, "2031-12-20", "household_quests_event_dates_together_check"},
		{"end before start", "2031-12-20", "2031-12-19", "household_quests_event_dates_order_check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := insert(q2, dateOf(t, tc.start), dateOf(t, tc.end))
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != tc.constraint {
				t.Fatalf("want rejection by %s, got %v", tc.constraint, err)
			}
		})
	}
	for _, tc := range []struct {
		name       string
		start, end any
	}{
		{"single day", "2031-12-20", "2031-12-20"},
		{"range", "2031-12-20", "2031-12-27"},
		{"no dates", nil, nil},
	} {
		if err := insert(q2, dateOf(t, tc.start), dateOf(t, tc.end)); err != nil {
			t.Errorf("%s was refused: %v", tc.name, err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM household_quests WHERE id = $1`, q2); err != nil {
			t.Fatalf("delete %s: %v", tc.name, err)
		}
	}

	// The window, at explicit instants, in two timezones and two session
	// timezones: the result never depends on the session's.
	at := func(tz string, y int, m time.Month, d, h, min, s int) time.Time {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			t.Fatalf("load %s: %v", tz, err)
		}
		return time.Date(y, m, d, h, min, s, 0, loc)
	}
	// SET TIME ZONE is per connection: a pool may run the next query on another
	// one, so every statement that depends on the session timezone runs on this
	// single acquired connection, which is reset and released afterwards.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	defer conn.Release()
	for _, session := range []string{"UTC", "America/Los_Angeles"} {
		if _, err := conn.Exec(ctx, `SET TIME ZONE '`+session+`'`); err != nil {
			t.Fatalf("set session timezone: %v", err)
		}
		for _, tz := range []string{"Pacific/Auckland", "America/Chicago"} {
			// Dec 20 to Dec 22 in tz: open from 00:00 Dec 20 to 00:00 Dec 23.
			for _, c := range []struct {
				name string
				when time.Time
				want string
			}{
				{"last second before the start", at(tz, 2031, 12, 19, 23, 59, 59), "before"},
				{"first second of the start", at(tz, 2031, 12, 20, 0, 0, 0), "open"},
				{"last second of the end day", at(tz, 2031, 12, 22, 23, 59, 59), "open"},
				{"first second after the end day", at(tz, 2031, 12, 23, 0, 0, 0), "ended"},
			} {
				var got string
				if err := conn.QueryRow(ctx, `SELECT quest_event_state('2031-12-20'::date, '2031-12-22'::date, $1, $2::timestamptz)`, tz, c.when).Scan(&got); err != nil || got != c.want {
					t.Errorf("session %s, %s, %s: state = %q (%v), want %q", session, tz, c.name, got, err, c.want)
				}
			}
			var end time.Time
			if err := conn.QueryRow(ctx, `SELECT quest_event_end_at('2031-12-22'::date, $1)`, tz).Scan(&end); err != nil || !end.Equal(at(tz, 2031, 12, 23, 0, 0, 0)) {
				t.Errorf("session %s, %s: end_at = %v (%v), want local midnight of Dec 23", session, tz, end, err)
			}
			var none string
			if err := conn.QueryRow(ctx, `SELECT quest_event_state(NULL, NULL, $1, now())`, tz).Scan(&none); err != nil || none != "none" {
				t.Errorf("a quest with no dates reads %q (%v), want none", none, err)
			}
		}
	}
	// A DST day: the end instant is the real local midnight, 25 hours after
	// the previous one on the fall-back day.
	var end time.Time
	if err := conn.QueryRow(ctx, `SELECT quest_event_end_at('2031-11-02'::date, 'America/Chicago')`).Scan(&end); err != nil || !end.Equal(at("America/Chicago", 2031, 11, 3, 0, 0, 0)) {
		t.Errorf("end_at on a fall-back day = %v (%v), want local midnight of Nov 3", end, err)
	}

	// The first instant of a day where local midnight repeats: America/Havana
	// falls back at 01:00 on 2025-11-02, so 00:00 happens at 04:00 UTC and again
	// at 05:00 UTC. The day starts at the first (04:00 UTC); a plain AT TIME ZONE
	// picks the second. An event starting that day opens at 04:00 UTC and one
	// ending the day before closes then, for either session timezone. A day
	// whose midnight does not repeat is unchanged.
	utc := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, time.UTC) }
	for _, session := range []string{"UTC", "America/Los_Angeles", "Asia/Tokyo"} {
		if _, err := conn.Exec(ctx, `SET TIME ZONE '`+session+`'`); err != nil {
			t.Fatalf("set session timezone: %v", err)
		}
		for _, c := range []struct {
			name         string
			start, end   string
			when         time.Time
			wantState    string
			wantEndAtUTC time.Time
		}{
			{"before the repeated midnight", "2025-11-02", "2025-11-02", utc(2025, 11, 2, 4).Add(-time.Second), "before", utc(2025, 11, 3, 5)},
			{"first instant of the repeated day", "2025-11-02", "2025-11-02", utc(2025, 11, 2, 4), "open", utc(2025, 11, 3, 5)},
			{"the second 00:00 is inside the day", "2025-11-02", "2025-11-02", utc(2025, 11, 2, 5), "open", utc(2025, 11, 3, 5)},
			{"the day before closes at the first midnight", "2025-11-01", "2025-11-01", utc(2025, 11, 2, 4), "ended", utc(2025, 11, 2, 4)},
			{"the day before is open until then", "2025-11-01", "2025-11-01", utc(2025, 11, 2, 4).Add(-time.Second), "open", utc(2025, 11, 2, 4)},
			{"a range ending on the repeated day", "2025-10-31", "2025-11-02", utc(2025, 11, 3, 5).Add(-time.Second), "open", utc(2025, 11, 3, 5)},
		} {
			var state string
			if err := conn.QueryRow(ctx, `SELECT quest_event_state($1::date, $2::date, 'America/Havana', $3::timestamptz)`, dateOf(t, c.start), dateOf(t, c.end), c.when).Scan(&state); err != nil || state != c.wantState {
				t.Errorf("session %s, Havana, %s: state = %q (%v), want %q", session, c.name, state, err, c.wantState)
			}
			var endAt time.Time
			if err := conn.QueryRow(ctx, `SELECT quest_event_end_at($1::date, 'America/Havana')`, dateOf(t, c.end)).Scan(&endAt); err != nil || !endAt.Equal(c.wantEndAtUTC) {
				t.Errorf("session %s, Havana, %s: end_at = %v (%v), want %v", session, c.name, endAt, err, c.wantEndAtUTC)
			}
		}
	}

	// The first instant of a day whose local midnight repeats, in two zones:
	// Havana's rollback stays on the same date (01:00 back to 00:00), St John's
	// 2009-11-01 crosses it (00:31 back to 23:01 of Oct 31), so the instant
	// before the second midnight is on the PREVIOUS date. The day D starts at
	// the first midnight, and D-1 ends there, whatever the session timezone is.
	for _, session := range []string{"UTC", "America/Los_Angeles", "Asia/Tokyo"} {
		if _, err := conn.Exec(ctx, `SET TIME ZONE '`+session+`'`); err != nil {
			t.Fatalf("set session timezone: %v", err)
		}
		for _, c := range []struct {
			tz, day, prev string
			first         time.Time
		}{
			{"America/Havana", "2025-11-02", "2025-11-01", utc(2025, 11, 2, 4)},
			{"America/St_Johns", "2009-11-01", "2009-10-31", time.Date(2009, 11, 1, 2, 30, 0, 0, time.UTC)},
		} {
			one := time.Second
			for _, w := range []struct {
				name        string
				start, end  string
				when        time.Time
				want        string
				endAtWanted bool
			}{
				{"start: 1s before", c.day, c.day, c.first.Add(-one), "before", false},
				{"start: at the first instant", c.day, c.day, c.first, "open", false},
				{"end: 1s before", c.prev, c.prev, c.first.Add(-one), "open", true},
				{"end: at the first instant", c.prev, c.prev, c.first, "ended", true},
			} {
				var state string
				if err := conn.QueryRow(ctx, `SELECT quest_event_state($1::date, $2::date, $3, $4::timestamptz)`, dateOf(t, w.start), dateOf(t, w.end), c.tz, w.when).Scan(&state); err != nil || state != w.want {
					t.Errorf("session %s, %s, %s: state = %q (%v), want %q", session, c.tz, w.name, state, err, w.want)
				}
				if w.endAtWanted {
					var endAt time.Time
					if err := conn.QueryRow(ctx, `SELECT quest_event_end_at($1::date, $2)`, dateOf(t, w.end), c.tz).Scan(&endAt); err != nil || !endAt.Equal(c.first) {
						t.Errorf("session %s, %s, %s: end_at = %v (%v), want %v", session, c.tz, w.name, endAt, err, c.first)
					}
				}
			}
			var dayStart time.Time
			if err := conn.QueryRow(ctx, `SELECT quest_event_day_start($1::date, $2)`, dateOf(t, c.day), c.tz).Scan(&dayStart); err != nil || !dayStart.Equal(c.first) {
				t.Errorf("session %s, %s: day_start = %v (%v), want %v", session, c.tz, dayStart, err, c.first)
			}
		}
	}
	if _, err := conn.Exec(ctx, `RESET TIME ZONE`); err != nil {
		t.Fatalf("reset session timezone: %v", err)
	}
	conn.Release()

	execMigration(t, pool, "down "+p.name, p.down)
	if got := snapshotSchema(t, pool, schema); !slices.Equal(beforeSchema, got) {
		t.Errorf("down did not restore the schema it had before up:%s", diffSnapshots(beforeSchema, got))
	}
}

// dateOf is v as a value pgx writes to a DATE: nil stays NULL, a YYYY-MM-DD
// string is parsed.
func dateOf(t *testing.T, v any) any {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		return nil
	}
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return d
}
