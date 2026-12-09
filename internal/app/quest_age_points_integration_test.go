//go:build integration

package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_AgeScaledPoints proves that what a member earns is scaled
// by their age: a quest's set values are what a 5-year-old earns, each year
// past 5 adds 10%, and an adult (18 or more) earns nothing while still
// counting toward a shared quest's split. The member's points_percent, the
// pending list and the approval payout (split, teamwork and streak bonuses)
// all agree.
func TestIntegration_AgeScaledPoints(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	households := app.NewHouseholdService(q, pool)
	familySvc := app.NewFamilyService(q, pool, 4)
	quests := app.NewQuestService(q, pool)
	ctx := context.Background()

	admin := registerVerified(t, pool, authSvc, mailer, "agepoints").User.ID
	h, err := households.Create(ctx, admin, app.HouseholdInput{Name: "Ages"})
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	// newMember adds a member aged age (a month past their birthday), or
	// with no birthday when age is negative.
	newMember := func(name string, age int) app.MemberAction {
		t.Helper()
		m, err := familySvc.Create(ctx, admin, h.ID, app.FamilyMemberInput{Name: name}, "")
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if age >= 0 {
			bd := time.Now().UTC().AddDate(-age, 0, -30).Format(time.DateOnly)
			if _, err := familySvc.SetBirthday(ctx, admin, h.ID, m.ID, &bd, ""); err != nil {
				t.Fatalf("set %s's birthday: %v", name, err)
			}
		}
		return app.MemberAction{MemberID: m.ID}
	}
	nine, teen, adult, unknown := newMember("Nina", 9), newMember("Theo", 17), newMember("Mom", 40), newMember("Pat", -1)

	members, err := familySvc.List(ctx, admin, h.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	wantPercent := map[uuid.UUID]int32{nine.MemberID: 140, teen.MemberID: 220, adult.MemberID: 0, unknown.MemberID: 100}
	for _, m := range members {
		if m.PointsPercent != wantPercent[m.ID] {
			t.Errorf("%s points_percent = %d, want %d", m.Name, m.PointsPercent, wantPercent[m.ID])
		}
	}

	// A shared quest: 100 points split 3 ways is 34 each, plus 20 teamwork.
	// Nina (140%): 48 + 28. Theo (220%): 75 + 44. Mom (adult): 0, though she
	// still counts toward the split.
	shared, err := quests.Create(ctx, admin, h.ID, app.QuestInput{Name: "Clean the garage", Points: num(100), Shareable: true, TeamworkBonus: num(20)}, "")
	if err != nil {
		t.Fatalf("create shared quest: %v", err)
	}
	if _, err := quests.Accept(ctx, admin, h.ID, shared.ID, nine); err != nil {
		t.Fatalf("accept: %v", err)
	}
	for _, m := range []app.MemberAction{teen, adult} {
		if _, err := quests.Share(ctx, admin, h.ID, shared.ID, nine, m); err != nil {
			t.Fatalf("share: %v", err)
		}
	}
	if _, err := quests.MarkDone(ctx, admin, h.ID, shared.ID, nine); err != nil {
		t.Fatalf("mark done: %v", err)
	}
	pending := pendingFor(t, quests, admin, h.ID, shared.ID)
	if pending.Points != 100 || pending.TeamworkBonus != 20 {
		t.Errorf("pending set values: %d + %d, want 100 + 20", pending.Points, pending.TeamworkBonus)
	}
	wantPending := map[uuid.UUID][2]int32{nine.MemberID: {48, 28}, teen.MemberID: {75, 44}, adult.MemberID: {0, 0}}
	for _, m := range pending.Members {
		if got := [2]int32{m.Award, m.TeamworkBonus}; got != wantPending[m.MemberID] {
			t.Errorf("pending %s: %v, want %v", m.Name, got, wantPending[m.MemberID])
		}
	}
	_, _, _, approved, err := quests.Approve(ctx, admin, h.ID, pending.ID, "")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	for _, m := range approved {
		want := wantPending[m.Member.ID]
		if got := [2]int32{m.PointsAwarded, m.TeamworkBonus}; got != want {
			t.Errorf("approved %s: %v, want %v", m.Member.Name, got, want)
		}
		if m.Member.Points != want[0]+want[1] {
			t.Errorf("%s balance %d, want %d", m.Member.Name, m.Member.Points, want[0]+want[1])
		}
	}

	// A streak bonus scales too: 15 points and a 10-star streak bonus pay a
	// 9-year-old 21 + 14 and a member with no birthday 15 + 10.
	solo, err := quests.Create(ctx, admin, h.ID, app.QuestInput{Name: "Feed the cat", Points: num(15), StreakBonus: num(10)}, "")
	if err != nil {
		t.Fatalf("create solo quest: %v", err)
	}
	for _, tc := range []struct {
		who  app.MemberAction
		want int32
	}{{nine, 21 + 14}, {unknown, 15 + 10}, {adult, 0}} {
		if _, err := pool.Exec(ctx, `UPDATE household_quests SET available_at = NULL WHERE id = $1`, solo.ID); err != nil {
			t.Fatalf("end cooldown: %v", err)
		}
		if _, err := quests.Accept(ctx, admin, h.ID, solo.ID, tc.who); err != nil {
			t.Fatalf("accept solo: %v", err)
		}
		if _, err := quests.MarkDone(ctx, admin, h.ID, solo.ID, tc.who); err != nil {
			t.Fatalf("mark done solo: %v", err)
		}
		p := pendingFor(t, quests, admin, h.ID, solo.ID)
		// The streak count is fixed at mark-done; make this the 3rd in a row.
		if _, err := pool.Exec(ctx, `UPDATE quest_completions SET streak_count = 3 WHERE id = $1`, p.ID); err != nil {
			t.Fatalf("set streak count: %v", err)
		}
		before := memberPoints(t, q, h.ID, tc.who.MemberID)
		if _, _, _, _, err := quests.Approve(ctx, admin, h.ID, p.ID, ""); err != nil {
			t.Fatalf("approve solo: %v", err)
		}
		if got := memberPoints(t, q, h.ID, tc.who.MemberID) - before; got != tc.want {
			t.Errorf("solo payout for %s: %d, want %d", tc.who.MemberID, got, tc.want)
		}
	}
}
