//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// vacationSvcFixture is one admin's household with the services a vacation test
// drives.
type vacationSvcFixture struct {
	t          *testing.T
	ctx        context.Context
	pool       *pgxpool.Pool
	vacations  *app.VacationService
	familySvc  *app.FamilyService
	households *app.HouseholdService
	admin      uuid.UUID
	h          app.Household
}

func newVacationSvcFixture(t *testing.T, prefix string) *vacationSvcFixture {
	t.Helper()
	pool := testDB(t)
	mailer := &captureMailer{}
	q := db.New(pool)
	f := &vacationSvcFixture{
		t:          t,
		ctx:        context.Background(),
		pool:       pool,
		vacations:  app.NewVacationService(q, pool),
		familySvc:  app.NewFamilyService(q, pool, 4),
		households: app.NewHouseholdService(q, pool),
	}
	f.admin = registerVerified(t, pool, testAuthService(t, pool, mailer), mailer, prefix).User.ID
	h, err := f.households.Create(f.ctx, f.admin, app.HouseholdInput{Name: prefix, Timezone: "America/Chicago"})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	f.h = h
	return f
}

func (f *vacationSvcFixture) member(name string) app.Member {
	f.t.Helper()
	m, err := f.familySvc.Create(f.ctx, f.admin, f.h.ID, app.FamilyMemberInput{Name: name}, "")
	if err != nil {
		f.t.Fatalf("create member %s: %v", name, err)
	}
	return m
}

// counts is the number of vacation rows and membership rows of household id.
func (f *vacationSvcFixture) counts(id uuid.UUID) (vacations, memberships int) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM household_vacations WHERE household_id = $1`, id).Scan(&vacations); err != nil {
		f.t.Fatalf("count vacations: %v", err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM household_vacation_members WHERE household_id = $1`, id).Scan(&memberships); err != nil {
		f.t.Fatalf("count memberships: %v", err)
	}
	return vacations, memberships
}

// localDay is the household's local date n days from today, YYYY-MM-DD.
func localDay(t *testing.T, tz string, n int) string {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	now := time.Now().In(loc)
	return time.Date(now.Year(), now.Month(), now.Day()+n, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
}

func (f *vacationSvcFixture) input(startDay, endDay int, members ...uuid.UUID) app.VacationInput {
	return app.VacationInput{
		StartDate: localDay(f.t, "America/Chicago", startDay),
		EndDate:   localDay(f.t, "America/Chicago", endDay),
		MemberIDs: members,
	}
}

func TestIntegration_VacationCreateListDelete(t *testing.T) {
	f := newVacationSvcFixture(t, "vaclife")
	ann, ben := f.member("Ann"), f.member("Ben")

	// Created with repeats and in any order; stored once each, ascending.
	got, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(1, 3, ben.ID, ann.ID, ben.ID), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got.StartDate != localDay(t, "America/Chicago", 1) || got.EndDate != localDay(t, "America/Chicago", 3) || len(got.MemberIDs) != 2 {
		t.Errorf("created %+v", got)
	}
	// A later one is listed after it, an earlier-starting one before.
	early, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(0, 0, ann.ID), "")
	if err != nil {
		t.Fatalf("create early: %v", err)
	}
	list, err := f.vacations.List(f.ctx, f.admin, f.h.ID, "")
	if err != nil || len(list) != 2 || list[0].ID != early.ID || list[1].ID != got.ID || len(list[1].MemberIDs) != 2 {
		t.Fatalf("list %+v, %v", list, err)
	}

	// A refused create writes nothing.
	if _, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(-1, 2, ann.ID), ""); err == nil {
		t.Fatalf("create in the past: want a validation error")
	} else {
		var ve *app.ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("create in the past: %v, want ValidationError", err)
		}
	}
	if v, m := f.counts(f.h.ID); v != 2 || m != 3 {
		t.Errorf("rows after a refused create: %d vacations, %d memberships, want 2 and 3", v, m)
	}

	if err := f.vacations.Delete(f.ctx, f.admin, f.h.ID, got.ID, ""); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := f.vacations.Delete(f.ctx, f.admin, f.h.ID, got.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("second delete: %v, want ErrNotFound", err)
	}
	if v, m := f.counts(f.h.ID); v != 1 || m != 1 {
		t.Errorf("rows after delete: %d vacations, %d memberships, want 1 and 1", v, m)
	}
	list, err = f.vacations.List(f.ctx, f.admin, f.h.ID, "")
	if err != nil || len(list) != 1 || list[0].ID != early.ID {
		t.Errorf("list after delete %+v, %v", list, err)
	}
}

// A create that fails on one member id writes no vacation at all, even when a
// valid member comes first.
func TestIntegration_VacationCreateAllOrNothing(t *testing.T) {
	f := newVacationSvcFixture(t, "vacatomic")
	other := newVacationSvcFixture(t, "vacatomicother")
	mine := f.member("Mine")
	foreign := other.member("Foreign")

	// Whichever sorts first, one valid and one foreign id cannot both be added.
	for _, ids := range [][]uuid.UUID{{mine.ID, foreign.ID}, {foreign.ID, mine.ID}, {foreign.ID}, {mine.ID, uuid.New()}} {
		if _, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(1, 2, ids...), ""); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("create with %v: %v, want ErrNotFound", ids, err)
		}
	}
	if v, m := f.counts(f.h.ID); v != 0 || m != 0 {
		t.Errorf("rows after refused creates: %d vacations, %d memberships, want none", v, m)
	}
	list, err := f.vacations.List(f.ctx, f.admin, f.h.ID, "")
	if err != nil || len(list) != 0 {
		t.Errorf("list after refused creates %+v, %v", list, err)
	}
	if v, m := other.counts(other.h.ID); v != 0 || m != 0 {
		t.Errorf("the other household gained rows: %d vacations, %d memberships", v, m)
	}

	// A member removed before the create is the same clear error.
	gone := f.member("Gone")
	if err := f.familySvc.Remove(f.ctx, f.admin, f.h.ID, gone.ID, ""); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(1, 2, mine.ID, gone.ID), ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("create naming a removed member: %v, want ErrNotFound", err)
	}
	if v, m := f.counts(f.h.ID); v != 0 || m != 0 {
		t.Errorf("rows after removed-member create: %d vacations, %d memberships, want none", v, m)
	}
}

// A create that names a member whose removal is in flight must wait for the
// removal and then fail whole. The interleaving is forced with a real row
// lock: a transaction holds the member row (the lock and the delete
// FamilyService.Remove does) while the create runs; the create's membership
// insert blocks on that row, which the test observes in pg_stat_activity;
// then the removal commits. The create must be ErrNotFound and neither the
// vacation nor the membership rows may remain.
func TestIntegration_VacationCreateRacesMemberRemoval(t *testing.T) {
	f := newVacationSvcFixture(t, "vacrace")
	keep, doomed := f.member("Keep"), f.member("Doomed")

	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	poller, err := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect lock poller: %v", err)
	}
	defer func() { _ = poller.Close(context.Background()) }()

	removal, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin removal: %v", err)
	}
	defer func() { _ = removal.Rollback(context.Background()) }()
	var removalPID int32
	if err := removal.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&removalPID); err != nil {
		t.Fatalf("read removal PID: %v", err)
	}
	q := db.New(f.pool).WithTx(removal)
	if _, err := q.LockFamilyMember(ctx, db.LockFamilyMemberParams{HouseholdID: f.h.ID, ID: doomed.ID}); err != nil {
		t.Fatalf("lock member in the removal: %v", err)
	}
	if _, err := removal.Exec(ctx, `DELETE FROM family_members WHERE household_id = $1 AND id = $2`, f.h.ID, doomed.ID); err != nil {
		t.Fatalf("delete member in the removal: %v", err)
	}

	vacationsBefore, membershipsBefore := f.counts(f.h.ID)
	createErr := make(chan error, 1)
	go func() {
		_, err := f.vacations.Create(ctx, f.admin, f.h.ID, f.input(1, 2, keep.ID, doomed.ID), "")
		createErr <- err
	}()

	// Wait until the create's membership insert is blocked on the removal.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := poller.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity a
			WHERE a.wait_event_type = 'Lock' AND $1::int = ANY(pg_blocking_pids(a.pid))
			  AND a.query LIKE '%household_vacation_members%'`, removalPID).Scan(&waiting); err != nil {
			t.Fatalf("observe the create waiting on the removal: %v", err)
		}
		if waiting == 1 {
			break
		}
		select {
		case err := <-createErr:
			t.Fatalf("create returned before the removal committed: %v", err)
		case <-ctx.Done():
			t.Fatalf("create never blocked on the removal: %v", ctx.Err())
		case <-ticker.C:
		}
	}
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	if err := <-createErr; !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("create naming the removed member: %v, want ErrNotFound", err)
	}
	if v, m := f.counts(f.h.ID); v != vacationsBefore || m != membershipsBefore {
		t.Errorf("rows after the refused create: %d vacations, %d memberships; before %d and %d", v, m, vacationsBefore, membershipsBefore)
	}
}

// Removal cleans up: a removed member leaves every vacation, a vacation with
// no members left stays listed and can be deleted, and deleting the household
// deletes its vacations.
func TestIntegration_VacationRemovalCleanup(t *testing.T) {
	f := newVacationSvcFixture(t, "vacclean")
	ann, ben := f.member("Ann"), f.member("Ben")
	v1, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(1, 2, ann.ID, ben.ID), "")
	if err != nil {
		t.Fatalf("create v1: %v", err)
	}
	v2, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(5, 6, ann.ID), "")
	if err != nil {
		t.Fatalf("create v2: %v", err)
	}

	if err := f.familySvc.Remove(f.ctx, f.admin, f.h.ID, ann.ID, ""); err != nil {
		t.Fatalf("remove Ann: %v", err)
	}
	list, err := f.vacations.List(f.ctx, f.admin, f.h.ID, "")
	if err != nil || len(list) != 2 {
		t.Fatalf("list %+v, %v", list, err)
	}
	for _, v := range list {
		switch v.ID {
		case v1.ID:
			if len(v.MemberIDs) != 1 || v.MemberIDs[0] != ben.ID {
				t.Errorf("v1 members %v, want only Ben", v.MemberIDs)
			}
		case v2.ID:
			if v.MemberIDs == nil || len(v.MemberIDs) != 0 {
				t.Errorf("v2 members %#v, want empty non-nil", v.MemberIDs)
			}
		default:
			t.Errorf("unexpected vacation %v", v.ID)
		}
	}
	if err := f.vacations.Delete(f.ctx, f.admin, f.h.ID, v2.ID, ""); err != nil {
		t.Errorf("delete the empty vacation: %v", err)
	}

	if err := f.households.Delete(f.ctx, f.admin, f.h.ID); err != nil {
		t.Fatalf("delete household: %v", err)
	}
	if v, m := f.counts(f.h.ID); v != 0 || m != 0 {
		t.Errorf("after deleting the household: %d vacations, %d memberships, want none", v, m)
	}
}

// Outsiders and foreign ids: the admin of another household reaches nothing.
func TestIntegration_VacationOutsider(t *testing.T) {
	f := newVacationSvcFixture(t, "vacin")
	other := newVacationSvcFixture(t, "vacout")
	ann := f.member("Ann")
	v, err := f.vacations.Create(f.ctx, f.admin, f.h.ID, f.input(1, 2, ann.ID), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := other.vacations.Create(f.ctx, other.admin, f.h.ID, f.input(1, 2, ann.ID), ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("outsider create: %v, want ErrNotFound", err)
	}
	if _, err := other.vacations.List(f.ctx, other.admin, f.h.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("outsider list: %v, want ErrNotFound", err)
	}
	if err := other.vacations.Delete(f.ctx, other.admin, f.h.ID, v.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("outsider delete: %v, want ErrNotFound", err)
	}
	// Own household, the other household's vacation id.
	if err := other.vacations.Delete(f.ctx, other.admin, other.h.ID, v.ID, ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("delete by a foreign vacation id: %v, want ErrNotFound", err)
	}
	if n, m := f.counts(f.h.ID); n != 1 || m != 1 {
		t.Errorf("household changed by outsider: %d vacations, %d memberships, want 1 and 1", n, m)
	}
}
