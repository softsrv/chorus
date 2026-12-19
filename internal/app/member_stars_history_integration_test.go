//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// TestIntegration_StarsPerDay checks the grown-ups' stars-per-day history:
// one entry per household-local day for the last StarsHistoryDays days,
// oldest first and ending today, summing only credits, bucketed by the
// household's timezone (not UTC).
func TestIntegration_StarsPerDay(t *testing.T) {
	w := newAdjustWorld(t, "starsday")
	const tz = "Pacific/Honolulu" // UTC-10 all year, so the local day is never the UTC day at 23:30
	if _, err := w.pool.Exec(w.ctx, `UPDATE households SET timezone = $1 WHERE id = $2`, tz, w.h.ID); err != nil {
		t.Fatalf("set timezone: %v", err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	kid := w.member("Kid")
	other := w.member("Other")
	// The test database is shared and kept between runs; the migration tests
	// roll back constraints that a leftover reward row would violate.
	t.Cleanup(func() {
		if _, err := w.pool.Exec(context.Background(), `DELETE FROM points_awards WHERE household_id = $1`, w.h.ID); err != nil {
			t.Errorf("clean up awards: %v", err)
		}
	})

	now := time.Now().In(loc)
	day := func(back int) time.Time { // local midnight `back` days ago
		return time.Date(now.Year(), now.Month(), now.Day()-back, 0, 0, 0, 0, loc)
	}
	award := func(m app.Member, kind string, points int, at time.Time) {
		t.Helper()
		if _, err := w.pool.Exec(w.ctx,
			`INSERT INTO points_awards (id, household_id, member_id, kind, reason, points, earned_at) VALUES ($1, $2, $3, $4, 'test', $5, $6)`,
			uuid.New(), w.h.ID, m.ID, kind, points, at); err != nil {
			t.Fatalf("insert award: %v", err)
		}
	}
	award(kid, "quest", 5, day(0))                                  // today, first instant
	award(kid, "streak", 2, day(0).Add(time.Minute))                // today
	award(kid, "quest", 4, day(1).Add(23*time.Hour+30*time.Minute)) // yesterday late: already tomorrow in UTC
	award(kid, "admin", 7, day(3).Add(12*time.Hour))                // a grown-up's gift counts
	award(kid, "admin", -3, day(3).Add(13*time.Hour))               // a take-back does not
	award(kid, "reward", -6, day(3).Add(14*time.Hour))              // spending does not
	award(kid, "combo", 9, day(app.StarsHistoryDays-1))             // first day of the window
	award(kid, "quest", 100, day(app.StarsHistoryDays-1).Add(-time.Second))
	award(other, "quest", 50, day(0).Add(time.Hour)) // another member's stars stay theirs

	hist, err := w.family.StarsPerDay(w.ctx, w.admin, w.h.ID, kid.ID, "")
	if err != nil {
		t.Fatalf("StarsPerDay: %v", err)
	}
	if time.Now().In(loc).Format(time.DateOnly) != now.Format(time.DateOnly) {
		t.Skip("Honolulu midnight passed during the test; the expected window moved")
	}
	if len(hist.Days) != app.StarsHistoryDays {
		t.Fatalf("len(Days) = %d, want %d", len(hist.Days), app.StarsHistoryDays)
	}
	want := map[int]int64{0: 7, 1: 4, 3: 7, app.StarsHistoryDays - 1: 9}
	for i, d := range hist.Days {
		back := app.StarsHistoryDays - 1 - i
		if wantDate := day(back).Format(time.DateOnly); d.Date != wantDate {
			t.Errorf("Days[%d].Date = %s, want %s", i, d.Date, wantDate)
		}
		if d.Stars != want[back] {
			t.Errorf("Days[%d] (%s) = %d stars, want %d", i, d.Date, d.Stars, want[back])
		}
	}
	if want := kid.CreatedAt.In(loc).Format(time.DateOnly); hist.MemberSince != want {
		t.Errorf("MemberSince = %s, want %s", hist.MemberSince, want)
	}
}

// TestIntegration_HouseholdIsolation_StarsPerDay extends the isolation guard:
// a user outside the household, or a member id of another household, is
// ErrNotFound; with an admin PIN set it is required.
func TestIntegration_HouseholdIsolation_StarsPerDay(t *testing.T) {
	w := newAdjustWorld(t, "starsiso")
	kid := w.member("Kid")
	m := newAdjustWorld(t, "starsisomal")
	malloryKid := m.member("Mallory Kid")

	if _, err := w.family.StarsPerDay(w.ctx, m.admin, w.h.ID, kid.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("outsider StarsPerDay: %v, want ErrNotFound", err)
	}
	if _, err := w.family.StarsPerDay(w.ctx, w.admin, w.h.ID, malloryKid.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("other household's member: %v, want ErrNotFound", err)
	}
	if err := w.family.SetAdminPin(w.ctx, w.admin, w.h.ID, "1234", ""); err != nil {
		t.Fatalf("SetAdminPin: %v", err)
	}
	if _, err := w.family.StarsPerDay(w.ctx, w.admin, w.h.ID, kid.ID, ""); !errors.Is(err, app.ErrAdminPinRequired) {
		t.Errorf("no admin PIN: %v, want ErrAdminPinRequired", err)
	}
	if _, err := w.family.StarsPerDay(w.ctx, w.admin, w.h.ID, kid.ID, "9999"); !errors.Is(err, app.ErrWrongPIN) {
		t.Errorf("wrong admin PIN: %v, want ErrWrongPIN", err)
	}
	if _, err := w.family.StarsPerDay(w.ctx, w.admin, w.h.ID, kid.ID, "1234"); err != nil {
		t.Errorf("right admin PIN: %v", err)
	}
}
