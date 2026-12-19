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
	now := time.Now().In(loc)
	since := time.Date(now.Year(), now.Month(), now.Day()+1-StarsHistoryDays, 0, 0, 0, 0, loc)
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
	days := make([]DailyStars, StarsHistoryDays)
	for i := range days {
		d := since.AddDate(0, 0, i).Format(time.DateOnly)
		days[i] = DailyStars{Date: d, Stars: earned[d]}
	}
	return MemberStarsHistory{
		Days:        days,
		MemberSince: localDate(m.CreatedAt.Time, loc).Format(time.DateOnly),
	}, nil
}
