//go:build integration

package app_test

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// unloadableZonePrefixes are the zone families a host's tz database can list
// in pg_timezone_names without Go being able to load them by that name (the
// posix/ and right/ trees of a PostgreSQL's own zone files). A zone under one
// of them that Go cannot load is skipped and counted per prefix; one Go can
// load is tested like any other.
var unloadableZonePrefixes = []string{"posix/", "right/"}

// unloadableZoneNames are top-level pg_timezone_names rows that are not zones
// Go loads by name: PostgreSQL's own aliases for the host clock and the
// rule file. Each is skipped only by its exact name, counted, and only when Go
// really cannot load it; any other top-level zone Go cannot load fails the test.
var unloadableZoneNames = map[string]string{
	"localtime":  "alias of the server's own zone file, not a named zone",
	"posixrules": "the rule file POSIX-style TZ strings fall back on, not a named zone",
}

// sweepFloor is the fewest transitions near local midnight, on which
// PostgreSQL's and Go's offsets agree, the sweep must keep: a run that kept
// fewer proves too little (an empty tz database, or one so far apart from
// PostgreSQL's that nearly everything was filtered).
const sweepFloor = 200

// TestIntegration_EventDayBoundarySweep proves claim 1.2's bound over the
// host's whole tz database: for every zone in pg_timezone_names, every
// transition from 1990 to 2040 whose local wall time, before or after, lies
// within 3 hours of local midnight (a fall-back and a spring-forward), and
// each local date from one before to one after it, quest_event_day_start is
// the earliest instant whose local date is that date or later, and
// quest_event_end_at of the day before is the same instant. The expected
// instant is an oracle that reads no transition shape: of the zone periods
// around the transition, the earliest instant in any of them with local date
// on or after D (the period's start when the whole period is already there,
// else the instant its own offset puts local 00:00 of D at, when that lies in
// the period). Cases where PostgreSQL's offset differs from Go's on either
// side of the transition (two tz databases of different versions) are dropped
// before comparing, and the kept count has a floor, with America/St_Johns
// 2009-11-01 and America/Havana 2025-11-02 required among them. The query runs
// on one pinned connection whose session timezone is not UTC.
func TestIntegration_EventDayBoundarySweep(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET TIME ZONE 'Asia/Tokyo'`); err != nil {
		t.Fatalf("set session timezone: %v", err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, `RESET TIME ZONE`); err != nil {
			t.Errorf("reset session timezone: %v", err)
		}
	}()

	rows, err := conn.Query(ctx, `SELECT name FROM pg_timezone_names ORDER BY name`)
	if err != nil {
		t.Fatalf("list zones: %v", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan zone: %v", err)
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("list zones: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("pg_timezone_names is empty")
	}

	prefixed := map[string]int{} // rows per listed prefix
	skipped := map[string]int{}  // unloadable rows per listed prefix
	loaded := map[string]int{}   // loadable rows per listed prefix
	skippedExact := map[string]int{}
	tested := 0
	zones := map[string]*time.Location{}
	for _, n := range names {
		prefix := ""
		for _, p := range unloadableZonePrefixes {
			if strings.HasPrefix(n, p) {
				prefix = p
				prefixed[p]++
			}
		}
		loc, err := time.LoadLocation(n)
		switch {
		case err == nil:
			zones[n] = loc
			tested++
			if prefix != "" {
				loaded[prefix]++
			}
		case prefix != "":
			skipped[prefix]++
		case unloadableZoneNames[n] != "":
			skippedExact[n]++
		default:
			t.Errorf("zone %q is listed by PostgreSQL and Go cannot load it (%v): not under a skipped prefix or an exact entry", n, err)
		}
	}
	// Every row is accounted for: per listed prefix, skipped plus tested is the
	// number of rows with it; overall, tested plus every skip is every row.
	for _, p := range unloadableZonePrefixes {
		if skipped[p]+loaded[p] != prefixed[p] {
			t.Errorf("prefix %s: skipped %d + tested %d != %d rows", p, skipped[p], loaded[p], prefixed[p])
		}
	}
	skipTotal := 0
	for _, n := range skipped {
		skipTotal += n
	}
	for _, n := range skippedExact {
		skipTotal += n
	}
	if skipTotal+tested != len(names) {
		t.Errorf("skipped %d + tested %d != %d zone rows", skipTotal, tested, len(names))
	}
	t.Logf("zones: %d rows, %d tested, skipped per prefix %v, skipped by exact name %v", len(names), tested, skipped, skippedExact)

	// Transitions near local midnight.
	type transition struct {
		zone    string
		at      time.Time // first instant of the new period
		localD  []time.Time
		before  int // Go's offset in seconds just before at
		after   int // and from at
		periods []period
	}
	var found []transition
	from := time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2041, 1, 1, 0, 0, 0, 0, time.UTC)
	zoneNames := make([]string, 0, len(zones))
	for n := range zones {
		zoneNames = append(zoneNames, n)
	}
	sort.Strings(zoneNames)
	for _, n := range zoneNames {
		loc := zones[n]
		cursor := from
		// Every transition is an increase of the cursor by at least a second, so
		// the 51 years bound the walk; the cap guards a zone that never advances.
		for i := 0; i < 2000 && cursor.Before(until); i++ {
			_, end := cursor.In(loc).ZoneBounds()
			// Go reports the last period of its rule table as ending at a point
			// that does not move on (Zurich, 2040-12-31): stop when the walk
			// does not advance.
			if end.IsZero() || !end.Before(until) || !end.After(cursor) {
				break
			}
			cursor = end
			prev, next := end.Add(-time.Second).In(loc), end.In(loc)
			// Go also reports period edges where the offset does not change (a
			// year boundary of its rule table); those are not transitions.
			_, offPrev := prev.Zone()
			_, offNext := next.Zone()
			if offPrev == offNext || (!nearMidnight(prev) && !nearMidnight(next)) {
				continue
			}
			tr := transition{zone: n, at: end}
			_, tr.before = prev.Zone()
			_, tr.after = next.Zone()
			// The dates one before the earlier local date to one after the later.
			lo, hi := dateOnly(prev), dateOnly(next)
			if hi.Before(lo) {
				lo, hi = hi, lo
			}
			for d := lo.AddDate(0, 0, -1); !d.After(hi.AddDate(0, 0, 1)); d = d.AddDate(0, 0, 1) {
				tr.localD = append(tr.localD, d)
			}
			tr.periods = periodsAround(loc, end)
			found = append(found, tr)
		}
	}

	// PostgreSQL's offset on both sides of each transition against Go's: keep
	// only the transitions the two agree on.
	var offZones []string
	var offAt []time.Time
	for _, tr := range found {
		offZones = append(offZones, tr.zone, tr.zone)
		offAt = append(offAt, tr.at.Add(-time.Second), tr.at)
	}
	pgOff := make([]int, len(offZones))
	// The offset is an interval of hours and minutes, never of days.
	orows, err := conn.Query(ctx, `
		SELECT (t.at AT TIME ZONE t.tz) - (t.at AT TIME ZONE 'UTC')
		FROM unnest($1::text[], $2::timestamptz[]) WITH ORDINALITY AS t(tz, at, n)
		ORDER BY t.n`, offZones, offAt)
	if err != nil {
		t.Fatalf("read PostgreSQL offsets: %v", err)
	}
	for i := 0; orows.Next(); i++ {
		if i >= len(pgOff) {
			t.Fatal("more offsets than asked")
		}
		var iv pgtype.Interval
		if err := orows.Scan(&iv); err != nil {
			t.Fatalf("scan offset: %v", err)
		}
		pgOff[i] = int(iv.Microseconds / 1_000_000)
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		t.Fatalf("read PostgreSQL offsets: %v", err)
	}

	var cZone []string
	var cDay, cWant []time.Time
	kept := map[string]bool{}
	keptCount := 0
	for i, tr := range found {
		if pgOff[2*i] != tr.before || pgOff[2*i+1] != tr.after {
			continue
		}
		keptCount++
		// A transition is known by the local date on either side of it: St
		// John's 2009-11-01 rolls back from 00:01 of Nov 1 to 23:01 of Oct 31.
		kept[fmt.Sprintf("%s %s", tr.zone, tr.at.Add(-time.Second).In(zones[tr.zone]).Format(time.DateOnly))] = true
		kept[fmt.Sprintf("%s %s", tr.zone, tr.at.In(zones[tr.zone]).Format(time.DateOnly))] = true
		for _, d := range tr.localD {
			want, ok := earliestOnOrAfter(tr.periods, d)
			if !ok {
				t.Errorf("%s at %s: no instant with local date >= %s in the surrounding periods", tr.zone, tr.at.UTC().Format(time.RFC3339), d.Format(time.DateOnly))
				continue
			}
			cZone = append(cZone, tr.zone)
			cDay = append(cDay, d)
			cWant = append(cWant, want)
		}
	}
	t.Logf("transitions near local midnight: %d found, %d kept (PostgreSQL and Go agree), %d cases", len(found), keptCount, len(cZone))
	if keptCount < sweepFloor {
		t.Errorf("kept %d transitions, want at least %d", keptCount, sweepFloor)
	}
	// The two cases the claim names must be among the kept transitions: St
	// John's 2009-11-01 (the rollback crosses the date line) and Havana
	// 2025-11-02 (it repeats midnight on the same date).
	for _, req := range []string{"America/St_Johns 2009-11-01", "America/Havana 2025-11-02"} {
		if !kept[req] {
			t.Errorf("required case %s is not among the kept transitions", req)
		}
	}
	if len(cZone) == 0 {
		t.Fatal("no cases to compare")
	}

	type result struct {
		zone         string
		day          time.Time
		want, gotDay time.Time
		gotEnd       time.Time
	}
	crows, err := conn.Query(ctx, `
		SELECT t.tz, t.d, t.want, quest_event_day_start(t.d, t.tz), quest_event_end_at(t.d - 1, t.tz)
		FROM unnest($1::text[], $2::date[], $3::timestamptz[]) AS t(tz, d, want)`, cZone, cDay, cWant)
	if err != nil {
		t.Fatalf("compare with quest_event_day_start: %v", err)
	}
	defer crows.Close()
	var mismatches []string
	compared := 0
	for crows.Next() {
		var r result
		if err := crows.Scan(&r.zone, &r.day, &r.want, &r.gotDay, &r.gotEnd); err != nil {
			t.Fatalf("scan comparison: %v", err)
		}
		compared++
		if !r.gotDay.Equal(r.want) {
			mismatches = append(mismatches, fmt.Sprintf("%s %s: quest_event_day_start = %s, want %s", r.zone, r.day.Format(time.DateOnly), r.gotDay.UTC().Format(time.RFC3339), r.want.UTC().Format(time.RFC3339)))
		}
		if !r.gotEnd.Equal(r.want) {
			mismatches = append(mismatches, fmt.Sprintf("%s %s: quest_event_end_at(day before) = %s, want %s", r.zone, r.day.Format(time.DateOnly), r.gotEnd.UTC().Format(time.RFC3339), r.want.UTC().Format(time.RFC3339)))
		}
	}
	if err := crows.Err(); err != nil {
		t.Fatalf("compare with quest_event_day_start: %v", err)
	}
	if compared != len(cZone) {
		t.Errorf("compared %d cases, sent %d", compared, len(cZone))
	}
	slices.Sort(mismatches)
	for _, m := range mismatches {
		t.Error(m)
	}
}

// period is one stretch of a zone with one offset: [start, end) with offset
// seconds east of UTC. A zero end is the open end of the last period.
type period struct {
	start, end time.Time
	offset     int
}

// periodsAround is the two periods before and the two after the transition at
// at (the period starting at it is the first "after").
func periodsAround(loc *time.Location, at time.Time) []period {
	var out []period
	probe := func(t time.Time) period {
		s, e := t.In(loc).ZoneBounds()
		_, off := t.In(loc).Zone()
		return period{start: s, end: e, offset: off}
	}
	p := probe(at.Add(-time.Second))
	out = append(out, p)
	if !p.start.IsZero() {
		out = append(out, probe(p.start.Add(-time.Second)))
	}
	n := probe(at)
	out = append(out, n)
	if !n.end.IsZero() {
		out = append(out, probe(n.end))
	}
	return out
}

// earliestOnOrAfter is the earliest instant, in any of the periods, whose
// local date is d or later: a period's start when its local date there is
// already on or after d, else the instant its offset puts local 00:00 of d at,
// when that falls inside the period.
func earliestOnOrAfter(periods []period, d time.Time) (time.Time, bool) {
	var best time.Time
	found := false
	consider := func(c time.Time) {
		if !found || c.Before(best) {
			best, found = c, true
		}
	}
	for _, p := range periods {
		if p.start.IsZero() {
			// A period that began before the walk: its own midnight of d, when in it.
			c := d.Add(-time.Duration(p.offset) * time.Second)
			if p.end.IsZero() || c.Before(p.end) {
				consider(c)
			}
			continue
		}
		startLocal := p.start.Add(time.Duration(p.offset) * time.Second)
		if !dateOnly(startLocal.UTC()).Before(d) {
			consider(p.start)
			continue
		}
		c := d.Add(-time.Duration(p.offset) * time.Second)
		if !c.Before(p.start) && (p.end.IsZero() || c.Before(p.end)) {
			consider(c)
		}
	}
	return best, found
}

// nearMidnight reports whether t's local wall time is within 3 hours of a
// local midnight.
func nearMidnight(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	return m <= 180 || m >= 24*60-180
}

// dateOnly is t's wall-clock date as a UTC-midnight time.
func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
