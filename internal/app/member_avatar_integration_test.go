//go:build integration

package app_test

import (
	"context"
	"errors"
	"testing"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
)

// TestIntegration_MemberAvatar covers SetAvatar: a member saves their own
// avatar with their PIN, the admin can with the admin PIN, List and Get
// return it, a value outside the allowed sets is a 422 that saves nothing,
// nil clears it, and a wrong PIN changes nothing.
func TestIntegration_MemberAvatar(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	households := app.NewHouseholdService(q, pool)
	familySvc := app.NewFamilyService(q, pool, 4)
	ctx := context.Background()

	admin := registerVerified(t, pool, authSvc, mailer, "avataradmin").User.ID
	h, err := households.Create(ctx, admin, app.HouseholdInput{Name: "Avatar Home"})
	if err != nil {
		t.Fatalf("Create household: %v", err)
	}
	kid, err := familySvc.Create(ctx, admin, h.ID, app.FamilyMemberInput{Name: "Kid", PIN: "1234"}, "")
	if err != nil {
		t.Fatalf("create kid: %v", err)
	}
	if kid.Avatar != nil {
		t.Fatalf("new member avatar = %+v, want nil", kid.Avatar)
	}
	if err := familySvc.SetAdminPin(ctx, admin, h.ID, "9999", ""); err != nil {
		t.Fatalf("SetAdminPin: %v", err)
	}

	// The member, with their own PIN.
	fox := app.Avatar{Buddy: "🦊", Color: "mint"}
	got, err := familySvc.SetAvatar(ctx, admin, h.ID, kid.ID, &fox, "1234", "")
	if err != nil {
		t.Fatalf("member SetAvatar: %v", err)
	}
	if got.Avatar == nil || *got.Avatar != fox {
		t.Fatalf("SetAvatar avatar = %+v, want %+v", got.Avatar, fox)
	}
	list, err := familySvc.List(ctx, admin, h.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Avatar == nil || *list[0].Avatar != fox {
		t.Fatalf("List = %+v, want Kid with %+v", list, fox)
	}

	current := func() *app.Avatar {
		t.Helper()
		m, err := familySvc.Get(ctx, admin, h.ID, kid.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return m.Avatar
	}
	dragon := app.Avatar{Buddy: "🐲", Color: "sun"}

	// A wrong or missing PIN, member or admin, changes nothing.
	for _, tc := range []struct{ name, memberPin, adminPin string }{
		{"wrong member pin", "0000", ""},
		{"no pins", "", ""},
		{"wrong admin pin", "", "0000"},
	} {
		if _, err := familySvc.SetAvatar(ctx, admin, h.ID, kid.ID, &dragon, tc.memberPin, tc.adminPin); !errors.Is(err, app.ErrWrongPIN) {
			t.Errorf("%s: SetAvatar err = %v, want ErrWrongPIN", tc.name, err)
		}
	}
	if a := current(); a == nil || *a != fox {
		t.Errorf("avatar after refused writes = %+v, want %+v", a, fox)
	}

	// Values outside the sets are field errors and save nothing.
	for _, tc := range []struct {
		name  string
		in    app.Avatar
		field string
	}{
		{"unknown buddy", app.Avatar{Buddy: "💩", Color: "mint"}, "buddy"},
		{"empty buddy", app.Avatar{Buddy: "", Color: "mint"}, "buddy"},
		{"unknown color", app.Avatar{Buddy: "🦊", Color: "black"}, "color"},
		{"empty color", app.Avatar{Buddy: "🦊", Color: ""}, "color"},
	} {
		in := tc.in
		_, err := familySvc.SetAvatar(ctx, admin, h.ID, kid.ID, &in, "1234", "")
		var ve *app.ValidationError
		if !errors.As(err, &ve) || ve.Fields[tc.field] == "" {
			t.Errorf("%s: SetAvatar err = %v, want ValidationError on %s", tc.name, err, tc.field)
		}
	}
	if a := current(); a == nil || *a != fox {
		t.Errorf("avatar after invalid writes = %+v, want %+v", a, fox)
	}

	// The admin, with the admin PIN, whatever the member's PIN.
	if _, err := familySvc.SetAvatar(ctx, admin, h.ID, kid.ID, &dragon, "", "9999"); err != nil {
		t.Fatalf("admin SetAvatar: %v", err)
	}
	if a := current(); a == nil || *a != dragon {
		t.Errorf("avatar after admin write = %+v, want %+v", a, dragon)
	}

	// nil clears it.
	cleared, err := familySvc.SetAvatar(ctx, admin, h.ID, kid.ID, nil, "1234", "")
	if err != nil {
		t.Fatalf("clear avatar: %v", err)
	}
	if cleared.Avatar != nil || current() != nil {
		t.Errorf("avatar after clear = %+v, want nil", cleared.Avatar)
	}
}

// TestIntegration_HouseholdIsolation_Avatars extends the isolation guard to
// member avatars: a user outside the household cannot set one (ErrNotFound,
// never ErrForbidden), nor reach another household's member through their
// own household, and neither changes the stored avatar.
func TestIntegration_HouseholdIsolation_Avatars(t *testing.T) {
	pool := testDB(t)
	mailer := &captureMailer{}
	authSvc := testAuthService(t, pool, mailer)
	q := db.New(pool)
	households := app.NewHouseholdService(q, pool)
	familySvc := app.NewFamilyService(q, pool, 4)
	ctx := context.Background()

	alice := registerVerified(t, pool, authSvc, mailer, "avataralice").User.ID
	mallory := registerVerified(t, pool, authSvc, mailer, "avatarmallory").User.ID
	h, err := households.Create(ctx, alice, app.HouseholdInput{Name: "Alice Avatars"})
	if err != nil {
		t.Fatalf("create alice household: %v", err)
	}
	mh, err := households.Create(ctx, mallory, app.HouseholdInput{Name: "Mallory Avatars"})
	if err != nil {
		t.Fatalf("create mallory household: %v", err)
	}
	kid, err := familySvc.Create(ctx, alice, h.ID, app.FamilyMemberInput{Name: "Kid"}, "")
	if err != nil {
		t.Fatalf("create kid: %v", err)
	}
	malloryKid, err := familySvc.Create(ctx, mallory, mh.ID, app.FamilyMemberInput{Name: "Mallory Kid"}, "")
	if err != nil {
		t.Fatalf("create mallory kid: %v", err)
	}
	fox := app.Avatar{Buddy: "🦊", Color: "mint"}
	if _, err := familySvc.SetAvatar(ctx, alice, h.ID, kid.ID, &fox, "", ""); err != nil {
		t.Fatalf("alice SetAvatar: %v", err)
	}

	dragon := app.Avatar{Buddy: "🐲", Color: "sun"}
	if _, err := familySvc.SetAvatar(ctx, mallory, h.ID, kid.ID, &dragon, "", ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("mallory SetAvatar: %v, want ErrNotFound", err)
	}
	if _, err := familySvc.SetAvatar(ctx, mallory, mh.ID, kid.ID, &dragon, "", ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("mallory SetAvatar on alice's member via own household: %v, want ErrNotFound", err)
	}
	if _, err := familySvc.SetAvatar(ctx, alice, h.ID, malloryKid.ID, &dragon, "", ""); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("alice SetAvatar on mallory's member: %v, want ErrNotFound", err)
	}
	m, err := familySvc.Get(ctx, alice, h.ID, kid.ID)
	if err != nil {
		t.Fatalf("Get kid: %v", err)
	}
	if m.Avatar == nil || *m.Avatar != fox {
		t.Errorf("alice kid avatar = %+v, want %+v", m.Avatar, fox)
	}
	mm, err := familySvc.Get(ctx, mallory, mh.ID, malloryKid.ID)
	if err != nil {
		t.Fatalf("Get mallory kid: %v", err)
	}
	if mm.Avatar != nil {
		t.Errorf("mallory kid avatar = %+v, want nil", mm.Avatar)
	}
}
