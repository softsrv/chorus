package app

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/softsrv/chorus/internal/db"
)

// AvatarBuddies are the buddies a member can pick, in picker order. The browser
// contract is generated from this list; docs/API.md documents the choices.
var AvatarBuddies = []string{"🦊", "🐼", "🐸", "🦄", "🐯", "🐨", "🐙", "🦁", "🐰", "🐻", "🐧", "🦖", "🐳", "🦉", "🐝", "🐢", "🦋", "🐶", "🐱", "🐲"}

// AvatarColors are the colors a member can pick, in picker order. The browser
// contract is generated from this list; docs/API.md documents the choices.
var AvatarColors = []string{"grape", "coral", "sky", "mint", "sun", "bubble", "tangerine", "teal"}

// Avatar is a member's chosen buddy and color.
type Avatar struct {
	Buddy string
	Color string
}

// SetAvatar sets a family member's avatar, or clears it (back to the client's
// default) when avatar is nil. It is allowed with the member's own PIN, or for
// the household admin with the admin PIN when one is set, the same rule as the
// member's own records (authorizeMemberRead). A buddy or color outside the
// allowed sets is a ValidationError; a member of another household is
// ErrNotFound.
func (s *FamilyService) SetAvatar(ctx context.Context, userID, householdID, memberID uuid.UUID, avatar *Avatar, memberPin, adminPin string) (Member, error) {
	if err := authorizeMemberRead(ctx, s.q, userID, householdID, memberID, memberPin, adminPin); err != nil {
		return Member{}, err
	}
	h, err := getHousehold(ctx, s.q, userID, householdID)
	if err != nil {
		return Member{}, err
	}

	var buddy, color pgtype.Text
	if avatar != nil {
		var v validator
		if !slices.Contains(AvatarBuddies, avatar.Buddy) {
			v.fail("buddy", "is not one of the buddies")
		}
		if !slices.Contains(AvatarColors, avatar.Color) {
			v.fail("color", "is not one of the colors")
		}
		if err := v.err(); err != nil {
			return Member{}, err
		}
		buddy = pgtype.Text{String: avatar.Buddy, Valid: true}
		color = pgtype.Text{String: avatar.Color, Valid: true}
	}

	m, err := s.q.SetFamilyMemberAvatar(ctx, db.SetFamilyMemberAvatarParams{
		AvatarBuddy: buddy,
		AvatarColor: color,
		HouseholdID: householdID,
		ID:          memberID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Member{}, ErrNotFound
		}
		return Member{}, fmt.Errorf("set member avatar: %w", err)
	}
	return toMember(m, h.Timezone)
}
