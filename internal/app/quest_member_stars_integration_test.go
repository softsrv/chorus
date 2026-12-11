//go:build integration

package app_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_QuestMemberStars proves the member_stars of every quest
// response: each lists exactly the viewing household's own members (never the
// other household's) with the quest's points and streak bonus scaled by each
// member's age today. Two households each have members and a quest.
func TestIntegration_QuestMemberStars(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	ctx := context.Background()
	households := app.NewHouseholdService(q, pool)
	quests := app.NewQuestService(q, pool)
	family := app.NewFamilyService(q, pool, 4)

	type household struct {
		admin, id uuid.UUID
		tz        string
		members   map[uuid.UUID]int // member id -> percent
	}
	build := func(prefix, tz string, years ...int) *household {
		t.Helper()
		admin := registerVerified(t, pool, authSvc, mailer, prefix).User.ID
		h, err := households.Create(ctx, admin, app.HouseholdInput{Name: prefix, Timezone: tz})
		if err != nil {
			t.Fatalf("create household %s: %v", prefix, err)
		}
		out := &household{admin: admin, id: h.ID, tz: tz, members: map[uuid.UUID]int{}}
		for i, y := range years {
			m, err := family.Create(ctx, admin, h.ID, app.FamilyMemberInput{Name: prefix + string(rune('a'+i))}, "")
			if err != nil {
				t.Fatalf("create member: %v", err)
			}
			percent := 100
			switch {
			case y < 0: // no birthday
			case y >= 18:
				percent = 0
			case y > 5:
				percent = 100 + 10*(y-5)
			}
			if y >= 0 {
				d := localDate(t, tz).AddDate(-y, 0, -30)
				if _, err := pool.Exec(ctx, `UPDATE family_members SET birthday = $1 WHERE id = $2`, pgDate(d), m.ID); err != nil {
					t.Fatalf("set birthday: %v", err)
				}
			}
			out.members[m.ID] = percent
		}
		return out
	}
	a := build("starsa", "America/Chicago", -1, 6, 17, 40)
	b := build("starsb", "Pacific/Auckland", 9, 12)

	// membership asserts v lists exactly h's members: each own member once,
	// no foreign member and no duplicate.
	membership := func(label string, h *household, v app.QuestView) {
		t.Helper()
		if len(v.MemberStars) != len(h.members) {
			t.Errorf("%s: %d member_stars, want %d: %+v", label, len(v.MemberStars), len(h.members), v.MemberStars)
		}
		seen := map[uuid.UUID]bool{}
		for _, s := range v.MemberStars {
			if _, own := h.members[s.MemberID]; !own {
				t.Errorf("%s: member_stars lists %s, not a member of this household", label, s.MemberID)
				continue
			}
			if seen[s.MemberID] {
				t.Errorf("%s: member_stars lists own member %s more than once", label, s.MemberID)
			}
			seen[s.MemberID] = true
		}
		for id := range h.members {
			if !seen[id] {
				t.Errorf("%s: no member_stars entry for own member %s", label, id)
			}
		}
	}
	// check asserts membership and each member at their percent of
	// points 15 and streak bonus 5 (halves up: 15 at 110% is 17).
	check := func(label string, h *household, v app.QuestView) {
		t.Helper()
		membership(label, h, v)
		for _, s := range v.MemberStars {
			percent, own := h.members[s.MemberID]
			if !own {
				continue
			}
			if want := app.ScaleAgePoints(15, int32(percent)); int64(s.Points) != want {
				t.Errorf("%s: member at %d%% points %d, want %d", label, percent, s.Points, want)
			}
			if want := app.ScaleAgePoints(5, int32(percent)); int64(s.StreakBonus) != want {
				t.Errorf("%s: member at %d%% streak bonus %d, want %d", label, percent, s.StreakBonus, want)
			}
		}
	}
	input := app.QuestInput{Name: "Dishes", Points: num(15), StreakBonus: num(5), Shareable: true}

	quest := func(h *household) app.QuestView {
		t.Helper()
		v, err := quests.Create(ctx, h.admin, h.id, input, "")
		if err != nil {
			t.Fatalf("create quest: %v", err)
		}
		check("create", h, v)
		return v
	}
	qa, qb := quest(a), quest(b)

	for _, tc := range []struct {
		h *household
		v app.QuestView
	}{{a, qa}, {b, qb}} {
		h, v := tc.h, tc.v
		list, _, err := quests.List(ctx, h.admin, h.id, app.QuestPage{Limit: 100})
		if err != nil || len(list) != 1 {
			t.Fatalf("list: %d quests, %v", len(list), err)
		}
		check("list", h, list[0])
		got, err := quests.Get(ctx, h.admin, h.id, v.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		check("get", h, got)
		up := input
		up.Name = "Dishes renamed"
		updated, err := quests.Update(ctx, h.admin, h.id, v.ID, up, "")
		if err != nil {
			t.Fatalf("update: %v", err)
		}
		check("update", h, updated)
		library, err := quests.ListLibrary(ctx)
		if err != nil || len(library) == 0 {
			t.Fatalf("library: %v", err)
		}
		copied, err := quests.CopyFromLibrary(ctx, h.admin, h.id, library[0].ID, "")
		if err != nil {
			t.Fatalf("copy from library: %v", err)
		}
		// The library item has its own set values; only membership is
		// checked, the scaling is proved on the quests above.
		membership("copy from library", h, copied)

		var ids []uuid.UUID
		for id := range h.members {
			ids = append(ids, id)
		}
		holder, other := ids[0], ids[1]
		act := func(id uuid.UUID) app.MemberAction { return app.MemberAction{MemberID: id} }
		accepted, err := quests.Accept(ctx, h.admin, h.id, v.ID, act(holder))
		if err != nil {
			t.Fatalf("accept: %v", err)
		}
		check("accept", h, accepted)
		shared, err := quests.Share(ctx, h.admin, h.id, v.ID, act(holder), act(other))
		if err != nil {
			t.Fatalf("share: %v", err)
		}
		check("share", h, shared)
		done, err := quests.MarkDone(ctx, h.admin, h.id, v.ID, act(holder))
		if err != nil {
			t.Fatalf("mark done: %v", err)
		}
		check("done", h, done)
		again, err := quests.Accept(ctx, h.admin, h.id, copied.ID, act(holder))
		if err != nil {
			t.Fatalf("accept copy: %v", err)
		}
		abandoned, err := quests.Abandon(ctx, h.admin, h.id, again.ID, act(holder))
		if err != nil {
			t.Fatalf("abandon: %v", err)
		}
		membership("abandon", h, abandoned)
	}
}
