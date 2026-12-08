//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

func forMember(id uuid.UUID) app.IDField { return app.IDField{Set: true, Value: id} }

// validationField returns the message on field of a
// validation error, failing the test when err is not one.
func validationField(t *testing.T, err error, field string) string {
	t.Helper()
	var ve *app.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want a validation error on %s", err, field)
	}
	msg, ok := ve.Fields[field]
	if !ok {
		t.Fatalf("fields = %v, want %s", ve.Fields, field)
	}
	return msg
}

func (f *ageRangeFixture) justFor(name string, memberID uuid.UUID) app.QuestView {
	f.t.Helper()
	v, err := f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: name, Points: num(5), ForMember: forMember(memberID)}, "")
	if err != nil {
		f.t.Fatalf("create quest %s: %v", name, err)
	}
	return v
}

func TestIntegration_QuestForMember_OnlyThatMemberAccepts(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-accept")
	sam := f.member(f.h, "Sam", -1)
	alex := f.member(f.h, "Alex", -1)

	samMath := f.justFor("Math practice", sam)
	alexMath := f.justFor("Math practice", alex)
	if samMath.ForMemberID == nil || *samMath.ForMemberID != sam {
		t.Fatalf("for member = %v, want Sam", samMath.ForMemberID)
	}
	// Restricted is not claimed: it waits in the pool.
	if samMath.ClaimedBy != nil || !samMath.Available(time.Now()) {
		t.Fatalf("new just-for quest claimed_by=%v available=%v, want unclaimed and available", samMath.ClaimedBy, samMath.Available(time.Now()))
	}

	if err := f.accept(samMath.ID, alex); !errors.Is(err, app.ErrNotForMember) {
		t.Fatalf("Alex accepts Sam's quest: err = %v, want ErrNotForMember", err)
	}
	if got := f.stored(samMath.ID); got.ClaimedBy != nil {
		t.Fatalf("refused accept wrote claimed_by = %v", got.ClaimedBy)
	}
	if err := f.accept(samMath.ID, sam); err != nil {
		t.Fatalf("Sam accepts own quest: %v", err)
	}
	if err := f.accept(alexMath.ID, alex); err != nil {
		t.Fatalf("Alex accepts own quest: %v", err)
	}
	// Held by its member, the other member is still told it is not theirs.
	if err := f.accept(samMath.ID, alex); !errors.Is(err, app.ErrNotForMember) {
		t.Fatalf("Alex accepts Sam's held quest: err = %v, want ErrNotForMember", err)
	}
}

func TestIntegration_QuestForMember_Validation(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-validate")
	sam := f.member(f.h, "Sam", -1)

	_, err := f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Shared", Shareable: true, ForMember: forMember(sam)}, "")
	validationField(t, err, "for_member_id")

	_, err = f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Bad", ForMember: app.IDField{Set: true, Invalid: true}}, "")
	validationField(t, err, "for_member_id")

	_, err = f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Nobody", ForMember: forMember(uuid.New())}, "")
	validationField(t, err, "for_member_id")

	// The library copy is for anyone.
	lib, err := f.quests.ListLibrary(f.ctx)
	if err != nil || len(lib) == 0 {
		t.Fatalf("list library: %v (%d)", err, len(lib))
	}
	cp, err := f.quests.CopyFromLibrary(f.ctx, f.admin, f.h, lib[0].ID, "")
	if err != nil {
		t.Fatalf("copy from library: %v", err)
	}
	if cp.ForMemberID != nil {
		t.Fatalf("library copy for member = %v, want nil", cp.ForMemberID)
	}
}

func TestIntegration_HouseholdIsolation_QuestForMember(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-iso")
	other, err := app.NewHouseholdService(f.q, f.pool).Create(f.ctx, f.admin, app.HouseholdInput{Name: "Other", Timezone: f.tz})
	if err != nil {
		t.Fatalf("create other household: %v", err)
	}
	outsider := f.member(other.ID, "Outsider", -1)
	sam := f.member(f.h, "Sam", -1)

	_, err = f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Theirs", ForMember: forMember(outsider)}, "")
	validationField(t, err, "for_member_id")

	q := f.justFor("Mine", sam)
	_, err = f.quests.Update(f.ctx, f.admin, f.h, q.ID, app.QuestInput{Name: "Mine", ForMember: forMember(outsider)}, "")
	validationField(t, err, "for_member_id")
	if got := f.stored(q.ID); got.ForMemberID == nil || *got.ForMemberID != sam {
		t.Fatalf("refused update changed for member to %v", got.ForMemberID)
	}
	// The other household's member can't take it either.
	if _, err := f.quests.Accept(f.ctx, f.admin, f.h, q.ID, app.MemberAction{MemberID: outsider}); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("outsider accepts: err = %v, want ErrNotFound", err)
	}
}

func TestIntegration_QuestForMember_UpdateReleasesOtherHold(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-update")
	sam := f.member(f.h, "Sam", -1)
	alex := f.member(f.h, "Alex", -1)

	q, err := f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Laundry", Points: num(5), Shareable: true}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := f.accept(q.ID, alex); err != nil {
		t.Fatalf("Alex accepts: %v", err)
	}
	if _, err := f.quests.Share(f.ctx, f.admin, f.h, q.ID, app.MemberAction{MemberID: alex}, app.MemberAction{MemberID: sam}); err != nil {
		t.Fatalf("share: %v", err)
	}

	// Making it just for Sam (and not shareable) returns the shared hold to the pool.
	v, err := f.quests.Update(f.ctx, f.admin, f.h, q.ID, app.QuestInput{Name: "Laundry", Points: num(5), ForMember: forMember(sam)}, "")
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if v.ClaimedBy != nil || len(v.Participants) != 0 || v.ForMemberID == nil || *v.ForMemberID != sam {
		t.Fatalf("after update claimed_by=%v participants=%v for=%v, want released and for Sam", v.ClaimedBy, v.Participants, v.ForMemberID)
	}

	// Sam's own hold survives an edit that keeps it for Sam.
	if err := f.accept(q.ID, sam); err != nil {
		t.Fatalf("Sam accepts: %v", err)
	}
	v, err = f.quests.Update(f.ctx, f.admin, f.h, q.ID, app.QuestInput{Name: "Fold laundry", Points: num(5), ForMember: forMember(sam)}, "")
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if v.ClaimedBy == nil || *v.ClaimedBy != sam {
		t.Fatalf("Sam's hold after rename: claimed_by = %v", v.ClaimedBy)
	}

	// PUT is full replacement: no for_member_id opens it to anyone; the hold stays.
	v, err = f.quests.Update(f.ctx, f.admin, f.h, q.ID, app.QuestInput{Name: "Fold laundry", Points: num(5)}, "")
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if v.ForMemberID != nil || v.ClaimedBy == nil {
		t.Fatalf("after clear for=%v claimed_by=%v, want anyone and still held", v.ForMemberID, v.ClaimedBy)
	}
}

func TestIntegration_QuestForMember_Schedules(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-sched")
	sam := f.member(f.h, "Sam", -1)
	alex := f.member(f.h, "Alex", -1)
	schedules := app.NewQuestScheduleService(f.q, f.pool)
	// The rollover reads every household in the test database, so a schedule
	// left behind would be assigned by other tests' rollovers.
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DELETE FROM quest_schedules WHERE household_id = $1`, f.h); err != nil {
			t.Errorf("delete schedules of %s: %v", f.h, err)
		}
	})
	tomorrow := localDate(t, f.tz).AddDate(0, 0, 1).Format(time.DateOnly)

	q := f.justFor("Math practice", sam)
	_, err := schedules.Schedule(f.ctx, f.admin, f.h, app.ScheduleInput{QuestID: q.ID, MemberID: alex, Date: tomorrow, Repeat: true}, "")
	validationField(t, err, "member_id")
	if _, err := schedules.Schedule(f.ctx, f.admin, f.h, app.ScheduleInput{QuestID: q.ID, MemberID: sam, Date: tomorrow, Repeat: true}, ""); err != nil {
		t.Fatalf("schedule for Sam: %v", err)
	}

	// An open quest scheduled for Alex can't be made just for Sam.
	open, err := f.quests.Create(f.ctx, f.admin, f.h, app.QuestInput{Name: "Dishes"}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := schedules.Schedule(f.ctx, f.admin, f.h, app.ScheduleInput{QuestID: open.ID, MemberID: alex, Date: tomorrow}, ""); err != nil {
		t.Fatalf("schedule for Alex: %v", err)
	}
	_, err = f.quests.Update(f.ctx, f.admin, f.h, open.ID, app.QuestInput{Name: "Dishes", ForMember: forMember(sam)}, "")
	validationField(t, err, "for_member_id")
	if _, err := f.quests.Update(f.ctx, f.admin, f.h, open.ID, app.QuestInput{Name: "Dishes", ForMember: forMember(alex)}, ""); err != nil {
		t.Fatalf("restrict to the scheduled member: %v", err)
	}
}

func TestIntegration_QuestForMember_RemovingMemberDeletesTheirQuests(t *testing.T) {
	f := newAgeRangeFixture(t, "formember-remove")
	sam := f.member(f.h, "Sam", -1)
	alex := f.member(f.h, "Alex", -1)
	samQ := f.justFor("Math practice", sam)
	alexQ := f.justFor("Math practice", alex)
	if err := f.accept(samQ.ID, sam); err != nil {
		t.Fatalf("Sam accepts: %v", err)
	}

	if err := f.family.Remove(f.ctx, f.admin, f.h, sam, ""); err != nil {
		t.Fatalf("remove Sam: %v", err)
	}
	if _, err := f.q.GetHouseholdQuest(f.ctx, db.GetHouseholdQuestParams{HouseholdID: f.h, ID: samQ.ID}); err == nil {
		t.Fatal("Sam's quest survived Sam's removal")
	}
	if got := f.stored(alexQ.ID); got.ForMemberID == nil || *got.ForMemberID != alex {
		t.Fatalf("Alex's quest for member = %v", got.ForMemberID)
	}
}
