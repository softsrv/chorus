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
func (g *GoogleCalendar) MarkBroken(ctx context.Context, conn db.GoogleCalendarConnection, cause string) (CalendarStatus, error) {
	return g.markBroken(ctx, conn, cause)
}

// RecordRefusal exposes the unexported refusal recording and its scope for
// package app_test. scope is "calendar_list" or "family_calendar"; cred is the
// refresh token the refused call was made with.
func (g *GoogleCalendar) RecordRefusal(ctx context.Context, userID uuid.UUID, cred []byte, scope string, status int) error {
	return g.recordRefusal(ctx, userID, cred, testScope(scope), selectionRef{}, &googleAPIError{status: status})
}

// RecordSelectionRefusal is RecordRefusal for a call aimed at the household's
// selected calendar (household, setter, calendar), so a 403 or 404 on scope
// "family_calendar" is stored on that selection.
func (g *GoogleCalendar) RecordSelectionRefusal(ctx context.Context, householdID, setBy uuid.UUID, calendarID string, cred []byte, scope string, status int) error {
	sel := selectionRef{householdID: householdID, setBy: setBy, calendarID: calendarID}
	return g.recordRefusal(ctx, setBy, cred, testScope(scope), sel, &googleAPIError{status: status})
}

// ClearSelectionRefusal exposes clearRefusal to package app_test.
func (g *GoogleCalendar) ClearSelectionRefusal(ctx context.Context, householdID, setBy uuid.UUID, calendarID string, cred []byte) error {
	return g.clearRefusal(ctx, cred, selectionRef{householdID: householdID, setBy: setBy, calendarID: calendarID})
}

// CredentialFingerprint exposes credentialFingerprint to package app_test.
var CredentialFingerprint = credentialFingerprint

func testScope(scope string) refusalScope {
	return map[string]refusalScope{"calendar_list": scopeCalendarList, "family_calendar": scopeFamilyCalendar, "family_entry": scopeFamilyEntry}[scope]
}
