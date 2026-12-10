package app

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

const (
	// MaxVacationDays is the longest vacation, both end dates included.
	MaxVacationDays = 90
	// MaxVacationLeadDays is how far after today a vacation may start.
	MaxVacationLeadDays = 365
)

// VacationService manages the administrator's vacations: household-local date
// ranges and the family members on each. A vacation keeps its members'
// streaks alive; the streak rule itself reads the tables in SQL.
type VacationService struct {
	q    *db.Queries
	pool pgxBeginner
}

// NewVacationService constructs a VacationService. pool runs the transaction
// that stores a vacation together with its members.
func NewVacationService(q *db.Queries, pool pgxBeginner) *VacationService {
	return &VacationService{q: q, pool: pool}
}

// VacationInput is a create request: the first and last local date
// (YYYY-MM-DD, both included) and the family members on the vacation.
type VacationInput struct {
	StartDate string
	EndDate   string
	MemberIDs []uuid.UUID
}

// Vacation is one stored vacation. StartDate and EndDate are household-local
// dates, YYYY-MM-DD. MemberIDs is never nil and is empty once every member on
// the vacation was removed.
type Vacation struct {
	ID          uuid.UUID
	HouseholdID uuid.UUID
	StartDate   string
	EndDate     string
	MemberIDs   []uuid.UUID
	CreatedAt   time.Time
}

// Authorize runs the gate every vacation route starts with, and nothing else:
// the admin role and, once one is set, the admin PIN (ErrAdminPinRequired,
// ErrWrongPIN); a non-member gets ErrNotFound. The create handler uses it to
// answer an unreadable request body only to a caller who passes it.
func (s *VacationService) Authorize(ctx context.Context, userID, householdID uuid.UUID, adminPin string) error {
	_, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin)
	return err
}

// Create stores a vacation and its members in one transaction. It needs the
// admin role and, once one is set, the admin PIN (ErrAdminPinRequired,
// ErrWrongPIN); a non-member gets ErrNotFound. The dates and member list are
// checked by validator.vacation: a failure is a ValidationError and nothing
// is written. A member id that is not a member of this household (or that was
// removed meanwhile) is ErrNotFound and the whole vacation is rolled back.
//
// Members are inserted in ascending id order, with no lookup beforehand: the
// composite foreign key is the check, and the fixed order keeps concurrent
// creates from locking member rows in opposite orders.
func (s *VacationService) Create(ctx context.Context, userID, householdID uuid.UUID, in VacationInput, adminPin string) (Vacation, error) {
	h, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin)
	if err != nil {
		return Vacation{}, err
	}
	loc, err := time.LoadLocation(h.Timezone)
	if err != nil {
		return Vacation{}, fmt.Errorf("load household timezone %q: %w", h.Timezone, err)
	}
	var v validator
	start, end, members := v.vacation(in, localDate(time.Now(), loc))
	if err := v.err(); err != nil {
		return Vacation{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Vacation{}, fmt.Errorf("begin tx: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	qtx := s.q.WithTx(tx)

	id, err := uuid.NewV7()
	if err != nil {
		return Vacation{}, fmt.Errorf("generate vacation id: %w", err)
	}
	row, err := qtx.CreateVacation(ctx, db.CreateVacationParams{
		ID:          id,
		HouseholdID: householdID,
		StartDate:   pgtype.Date{Time: start, Valid: true},
		EndDate:     pgtype.Date{Time: end, Valid: true},
	})
	if err != nil {
		if isForeignKeyViolation(err) {
			return Vacation{}, ErrNotFound
		}
		return Vacation{}, fmt.Errorf("create vacation: %w", err)
	}
	for _, m := range members {
		if err := qtx.AddVacationMember(ctx, db.AddVacationMemberParams{
			HouseholdID: householdID, VacationID: row.ID, MemberID: m,
		}); err != nil {
			if isForeignKeyViolation(err) {
				return Vacation{}, ErrNotFound
			}
			return Vacation{}, fmt.Errorf("add vacation member: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Vacation{}, fmt.Errorf("commit: %w", err)
	}
	return Vacation{
		ID:          row.ID,
		HouseholdID: row.HouseholdID,
		StartDate:   row.StartDate.Time.Format(time.DateOnly),
		EndDate:     row.EndDate.Time.Format(time.DateOnly),
		MemberIDs:   members,
		CreatedAt:   row.CreatedAt.Time.UTC(),
	}, nil
}

// List returns the household's vacations, earliest start first; an empty,
// non-nil slice when there are none. Admin only, with the admin PIN once one
// is set.
func (s *VacationService) List(ctx context.Context, userID, householdID uuid.UUID, adminPin string) ([]Vacation, error) {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return nil, err
	}
	rows, err := s.q.ListVacations(ctx, householdID)
	if err != nil {
		return nil, fmt.Errorf("list vacations: %w", err)
	}
	out := make([]Vacation, 0, len(rows))
	for _, r := range rows {
		ids := r.MemberIds
		if ids == nil {
			ids = []uuid.UUID{}
		}
		out = append(out, Vacation{
			ID:          r.ID,
			HouseholdID: r.HouseholdID,
			StartDate:   r.StartDate.Time.Format(time.DateOnly),
			EndDate:     r.EndDate.Time.Format(time.DateOnly),
			MemberIDs:   ids,
			CreatedAt:   r.CreatedAt.Time.UTC(),
		})
	}
	return out, nil
}

// Delete removes one of the household's vacations and its memberships, so its
// protection ends at once. Admin only, with the admin PIN once one is set; a
// vacation not in this household is ErrNotFound and nothing is deleted.
func (s *VacationService) Delete(ctx context.Context, userID, householdID, vacationID uuid.UUID, adminPin string) error {
	if _, err := requireAdminPin(ctx, s.q, userID, householdID, adminPin); err != nil {
		return err
	}
	n, err := s.q.DeleteVacation(ctx, db.DeleteVacationParams{HouseholdID: householdID, ID: vacationID})
	if err != nil {
		return fmt.Errorf("delete vacation: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// vacation checks a create request against today, the household-local date at
// UTC midnight. start_date must be a valid YYYY-MM-DD date from today to
// today+365 days; end_date a valid date on or after start_date, at most 90
// days after it (the span is 90 days counting both ends); member_ids must not
// be empty. It returns the dates at UTC midnight and the distinct member ids
// in ascending order (a repeated id counts once); on a failure the values
// are meaningless and v.err() is set.
func (v *validator) vacation(in VacationInput, today time.Time) (start, end time.Time, members []uuid.UUID) {
	start, startOK := vacationDate(v, "start_date", in.StartDate)
	end, endOK := vacationDate(v, "end_date", in.EndDate)
	if startOK {
		switch {
		case start.Before(today):
			v.fail("start_date", "can't be in the past")
		case start.After(today.AddDate(0, 0, MaxVacationLeadDays)):
			v.fail("start_date", fmt.Sprintf("can't be more than %d days from today", MaxVacationLeadDays))
		}
	}
	if startOK && endOK {
		switch {
		case end.Before(start):
			v.fail("end_date", "can't be before the start date")
		case end.After(start.AddDate(0, 0, MaxVacationDays-1)):
			v.fail("end_date", fmt.Sprintf("a vacation can last at most %d days", MaxVacationDays))
		}
	}

	seen := make(map[uuid.UUID]struct{}, len(in.MemberIDs))
	for _, id := range in.MemberIDs {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		members = append(members, id)
	}
	if len(members) == 0 {
		v.fail("member_ids", "must name at least one member")
	}
	sort.Slice(members, func(i, j int) bool { return bytes.Compare(members[i][:], members[j][:]) < 0 })
	if members == nil {
		members = []uuid.UUID{}
	}
	return start, end, members
}

// vacationDate parses a required field that is exactly YYYY-MM-DD, with no
// padding, recording a failure on field when it is missing or not a real date.
func vacationDate(v *validator, field, s string) (time.Time, bool) {
	if s == "" {
		v.fail(field, "is required")
		return time.Time{}, false
	}
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		v.fail(field, "must be a valid date (YYYY-MM-DD)")
		return time.Time{}, false
	}
	return d, true
}
