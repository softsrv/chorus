package app

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/db"
)

// MemberStar is what one household member earns for a quest today: the
// quest's set points and streak bonus scaled by the member's age percent
// (ScaleAgePoints), exactly: a set value near int32's limit scales past it
// (int64), never clamped, so the display always shows what Go computes.
// It is 0 for an adult. Approval refuses an amount past int32 instead.
type MemberStar struct {
	MemberID    uuid.UUID
	Points      int64
	StreakBonus int64
}

// memberPercent is one member's age percent today.
type memberPercent struct {
	id      uuid.UUID
	percent int32
}

// memberPercents is each row's member with their points percent on the
// household-local day of now. A timezone that cannot be loaded is an error,
// never a default: a child would otherwise be shown the wrong reward. The
// zone is checked on every row, including the member-less row a household
// with no members yields (nil ID), which adds no member.
func memberPercents(rows []db.ListMemberStarBirthdaysRow, now time.Time) ([]memberPercent, error) {
	out := make([]memberPercent, 0, len(rows))
	for _, r := range rows {
		today, err := householdDay(now, r.Timezone)
		if err != nil {
			return nil, fmt.Errorf("load household timezone %q: %w", r.Timezone, err)
		}
		if r.ID == nil {
			continue
		}
		out = append(out, memberPercent{id: *r.ID, percent: agePointsPercent(r.Birthday, today)})
	}
	return out, nil
}

// starsFor is the entry of every member for a quest worth points with
// streakBonus, in the members' order. It is never nil.
func starsFor(members []memberPercent, points, streakBonus int32) []MemberStar {
	out := make([]MemberStar, 0, len(members))
	for _, m := range members {
		out = append(out, MemberStar{
			MemberID:    m.id,
			Points:      ScaleAgePoints(points, m.percent),
			StreakBonus: ScaleAgePoints(streakBonus, m.percent),
		})
	}
	return out
}

// addMemberStars fills each view's MemberStars from one household-scoped
// query for the household's members, however many views there are.
func addMemberStars(ctx context.Context, q *db.Queries, householdID uuid.UUID, views []QuestView, now time.Time) error {
	if len(views) == 0 {
		return nil
	}
	rows, err := q.ListMemberStarBirthdays(ctx, householdID)
	if err != nil {
		return fmt.Errorf("list member birthdays: %w", err)
	}
	members, err := memberPercents(rows, now)
	if err != nil {
		return err
	}
	for i := range views {
		views[i].MemberStars = starsFor(members, views[i].Points, views[i].StreakBonus)
	}
	return nil
}
