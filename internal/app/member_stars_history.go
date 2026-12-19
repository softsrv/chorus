package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

// StarsHistoryDays is how many household-local days, today included, a
// member's stars-per-day history covers.
const StarsHistoryDays = 30

// DailyStars is what a member earned on one household-local day.
type DailyStars struct {
	Date  string // YYYY-MM-DD in the household's timezone
	Stars int64
}

// MemberStarsHistory is a member's stars per day: Days has exactly
// StarsHistoryDays entries, oldest first, ending today in the household's
// timezone, with 0 on days nothing was earned. MemberSince is the
// household-local date the member was added, so a client can leave out the
// days before they joined when it averages.
type MemberStarsHistory struct {
	Days        []DailyStars
	MemberSince string
}

// StarsPerDay returns the stars the member earned on each of the last
// StarsHistoryDays household-local days. Earning is every credit (quests,
// bonuses, a grown-up's gift); reward spending and a grown-up's take-back are
// not counted. Requires the admin role and the admin PIN when one is set;
// non-members and a member of another household get ErrNotFound.
func (s *FamilyService) StarsPerDay(ctx context.Context, userID, householdID, memberID uuid.UUID, adminPin string) (MemberStarsHistory, error) {
	h, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin)
	if err != nil {
		return MemberStarsHistory{}, err
	}
	m, err := s.q.GetFamilyMember(ctx, db.GetFamilyMemberParams{HouseholdID: householdID, ID: memberID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MemberStarsHistory{}, ErrNotFound
		}
		return MemberStarsHistory{}, fmt.Errorf("get family member: %w", err)
	}
	loc, err := time.LoadLocation(h.Timezone)
	if err != nil {
		return MemberStarsHistory{}, fmt.Errorf("load household timezone %q: %w", h.Timezone, err)
	}
	days, since := starsHistoryWindow(time.Now(), loc)
	rows, err := s.q.ListMemberDailyStars(ctx, db.ListMemberDailyStarsParams{
		Timezone:    h.Timezone,
		HouseholdID: householdID,
		MemberID:    memberID,
		Since:       pgtype.Timestamptz{Time: since, Valid: true},
	})
	if err != nil {
		return MemberStarsHistory{}, fmt.Errorf("list member daily stars: %w", err)
	}
	earned := make(map[string]int64, len(rows))
	for _, r := range rows {
		earned[r.Day.Time.Format(time.DateOnly)] = r.Stars
	}
	for i := range days {
		days[i].Stars = earned[days[i].Date]
	}
	return MemberStarsHistory{
		Days:        days,
		MemberSince: localDate(m.CreatedAt.Time, loc).Format(time.DateOnly),
	}, nil
}

// starsHistoryWindow is the window ending on now's date in loc: its
// StarsHistoryDays dates, oldest first with 0 stars, and since, the earliest
// instant to read awards from. The dates are civil dates (stepped as UTC
// midnights), so a timezone that skips or repeats local midnight cannot repeat
// or drop a day. Where the first day's midnight does not exist, Go resolves
// since to an instant next to the gap; awards before the first day's real
// start land on a date outside the window and are not counted.
func starsHistoryWindow(now time.Time, loc *time.Location) ([]DailyStars, time.Time) {
	first := localDate(now, loc).AddDate(0, 0, 1-StarsHistoryDays)
	since := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, loc)
	days := make([]DailyStars, StarsHistoryDays)
	for i := range days {
		days[i].Date = first.AddDate(0, 0, i).Format(time.DateOnly)
	}
	return days, since
}
