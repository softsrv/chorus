package app

import (
	"testing"
	"time"
)

// TestStarsHistoryWindow checks the window's dates where local midnight does
// not exist: America/Santiago skips 2026-09-06 00:00 (clocks jump to 01:00).
// Every date appears once, in order, ending today, and since is no later than
// the first day's real start.
func TestStarsHistoryWindow(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skipf("no tz data: %v", err)
	}
	for _, today := range []string{"2026-09-07", "2026-10-05", "2026-12-18"} {
		d, err := time.Parse(time.DateOnly, today)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(d.Year(), d.Month(), d.Day(), 15, 0, 0, 0, loc)
		days, since := starsHistoryWindow(now, loc)
		if len(days) != StarsHistoryDays {
			t.Fatalf("%s: %d days, want %d", today, len(days), StarsHistoryDays)
		}
		if days[len(days)-1].Date != today {
			t.Errorf("%s: last day %s", today, days[len(days)-1].Date)
		}
		for i, x := range days {
			want := d.AddDate(0, 0, i+1-StarsHistoryDays).Format(time.DateOnly)
			if x.Date != want || x.Stars != 0 {
				t.Errorf("%s: days[%d] = %+v, want %s", today, i, x, want)
			}
		}
		firstStart := time.Date(d.Year(), d.Month(), d.Day()+1-StarsHistoryDays, 1, 0, 0, 0, loc)
		if since.After(firstStart) || since.In(loc).Format(time.DateOnly) > days[0].Date {
			t.Errorf("%s: since %s is after the first day %s starts", today, since.In(loc), days[0].Date)
		}
	}
}
