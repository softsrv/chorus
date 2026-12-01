package app

import (
	"context"

	"github.com/google/uuid"
	"github.com/softsrv/chorus/internal/db"
)

// DefaultHouseholdName exposes defaultHouseholdName to package app_test. The
// users CHECK caps display names at 50 runes, so its 100-rune cut cannot be
// reached through a real sign-in and is proven on the helper directly.
var DefaultHouseholdName = defaultHouseholdName

// MarkBroken exposes GoogleCalendar.markBroken to package app_test, which
// cannot reach it otherwise, so the first-cause-wins guard is proven through
// the real method.
func (g *GoogleCalendar) MarkBroken(ctx context.Context, conn db.GoogleCalendarConnection, cause FailureCause, actor FailureActor) (bool, error) {
	return g.markBroken(ctx, conn, cause, actor)
}

// RecordRefusal exposes the unexported refusal recording and its scope for
// package app_test. scope is "calendar_list", "calendar" or "entry"; cred is
// the refresh token the refused call was made with, calendarID the calendar a
// "calendar" refusal is about.
func (g *GoogleCalendar) RecordRefusal(ctx context.Context, userID uuid.UUID, cred []byte, scope, calendarID string, status int) error {
	sc := map[string]refusalScope{"calendar_list": scopeCalendarList, "calendar": scopeCalendar, "entry": scopeEntry}[scope]
	return g.recordRefusal(ctx, userID, cred, sc, calendarID, &googleAPIError{status: status})
}
