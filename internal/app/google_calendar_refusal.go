package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/db"
)

// googleAPIError is a non-2xx answer from the Calendar API. rateLimited is
// set when Google's error reason says the request was rate limited (Google
// reports some rate limits as 403). Nothing else of Google's body is kept.
type googleAPIError struct {
	status      int
	rateLimited bool
}

func (e *googleAPIError) Error() string {
	return fmt.Sprintf("google calendar api: status %d", e.status)
}

// transientByGoogle reports whether Google's answer is a temporary failure
// (429, any 5xx, or a 403 whose reason is a rate limit): nothing is wrong
// with the token or the calendar, and a retry may succeed.
func transientByGoogle(err error) bool {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.rateLimited || apiErr.status == http.StatusTooManyRequests || apiErr.status >= 500
}

// refusedByGoogle reports whether Google refused the token or the calendar
// (401, 403 or 404, but not a rate-limit 403): something only the connecting
// member can fix.
func refusedByGoogle(err error) bool {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) || apiErr.rateLimited {
		return false
	}
	switch apiErr.status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// refusalScope is what a Calendar API call was aimed at, which decides what
// a refusal means: a 403 or 404 on the token owner's own calendar list is a
// refusal of the token, on the family calendar itself it is a refusal of that
// calendar, and on one of its entries it says nothing about either.
type refusalScope int

const (
	// scopeCalendarList is a call on the token owner's own calendar list
	// (listing it): a 401, 403 or 404 is a refusal of the token.
	scopeCalendarList refusalScope = iota
	// scopeFamilyCalendar is a call on the family calendar itself (the events
	// listing, or the access-role lookup on the setter's calendar list entry
	// for it): a 401 is a refusal of the token; a 403 or 404 is a refusal of
	// the calendar, recorded on the household's selection.
	scopeFamilyCalendar
	// scopeFamilyEntry is a call on one entry of the family calendar (event
	// GET or PATCH): only a 401 says anything, and about the token.
	scopeFamilyEntry
)

// refusalFor maps a refused Calendar API call to the fixed cause to store and
// who has to act, from where the call was aimed and the answer's status
// alone, never Google's text. ok is false for anything that is not a lasting
// refusal: a rate limit, 429, 5xx, a network error, or a status the scope says
// nothing about.
func refusalFor(scope refusalScope, err error) (cause, owner string, ok bool) {
	var apiErr *googleAPIError
	if !errors.As(err, &apiErr) || transientByGoogle(err) {
		return "", "", false
	}
	if apiErr.status == http.StatusUnauthorized {
		return CauseTokenUnauthorized, OwnerConnectionOwner, true
	}
	switch {
	case scope == scopeCalendarList && (apiErr.status == http.StatusForbidden || apiErr.status == http.StatusNotFound):
		return CauseCalendarListRefused, OwnerConnectionOwner, true
	case scope == scopeFamilyCalendar && apiErr.status == http.StatusForbidden:
		return CauseCalendarForbidden, OwnerFamilyCalendarSetter, true
	case scope == scopeFamilyCalendar && apiErr.status == http.StatusNotFound:
		return CauseCalendarNotFound, OwnerFamilyCalendarSetter, true
	}
	return "", "", false
}

// selectionRef identifies one calendar selection: household_calendars.id,
// which changes when the row is re-created or its calendar replaced, and
// stays when the same calendar is picked again. A calendar-scoped refusal is
// about exactly that selection, checked by the database when the write lands.
// The zero value is for calls that are not about a selection.
type selectionRef struct {
	id uuid.UUID
}

// credentialFingerprint is the sha256 of a stored refresh token (the
// ciphertext withToken returns): it identifies the credential a call was made
// with without storing the token, and is what selection refusals are bound to.
func credentialFingerprint(cred []byte) []byte {
	sum := sha256.Sum256(cred)
	return sum[:]
}

// recordRefusal stores why Google refused a call, when err is a lasting
// refusal. cred is the refresh token withToken returned (callOutcome.cred):
// the credential the refused call was made with. A refusal of the token marks userID's
// connection broken. A refusal of the family calendar (owner: the
// family-calendar setter) is stored on sel, the household's selection, and
// leaves the connection usable. Both writes are conditioned on that
// credential still being the stored one, so a reconnect that replaced it
// while the call was in flight is left untouched, and the selection write on
// sel still being the same selection (its id), so a refusal about a calendar
// that stopped being it, or was re-selected since, is dropped; neither is an
// error. The selection write is one guarded UPDATE (see the query): it is
// sequentially correct, and a connection that breaks or is replaced at the
// very moment it lands is a known, accepted limit that a reconnect clears.
// The first recorded cause stays until a reconnect (the connection) or a
// newer credential (the selection).
// Anything else is no write. A failed write is returned.
func (g *GoogleCalendar) recordRefusal(ctx context.Context, userID uuid.UUID, cred []byte, scope refusalScope, sel selectionRef, err error) error {
	cause, owner, ok := refusalFor(scope, err)
	if !ok {
		return nil
	}
	if owner == OwnerFamilyCalendarSetter {
		if _, rerr := g.q.RecordHouseholdCalendarRefusal(ctx, db.RecordHouseholdCalendarRefusalParams{
			SelectionID:  sel.id,
			RefusalCause: cause,
			Credential:   credentialFingerprint(cred),
		}); rerr != nil {
			return fmt.Errorf("record calendar refusal: %w", rerr)
		}
		return nil
	}
	// markBroken reads only the user and the credential of conn.
	_, merr := g.markBroken(ctx, db.GoogleCalendarConnection{UserID: userID, RefreshTokenEnc: cred}, cause)
	return merr
}

// clearRefusal clears the household's selection refusal after a good call on
// its calendar made with cred. Only that selection, and only while cred is
// the setter's current credential. A failed write is returned.
func (g *GoogleCalendar) clearRefusal(ctx context.Context, cred []byte, sel selectionRef) error {
	if _, err := g.q.ClearHouseholdCalendarRefusal(ctx, db.ClearHouseholdCalendarRefusalParams{
		SelectionID: sel.id,
		Credential:  credentialFingerprint(cred),
	}); err != nil {
		return fmt.Errorf("clear calendar refusal: %w", err)
	}
	return nil
}

// calendarLookupError is an error from the family calendar's own entry on
// the setter's calendar list. It keeps the *googleAPIError reachable, so the
// mapping of the answer is the same, and lets a caller tell this lookup
// (about the calendar) from an event GET or PATCH (about the entry).
type calendarLookupError struct{ err error }

func (e *calendarLookupError) Error() string { return e.err.Error() }
func (e *calendarLookupError) Unwrap() error { return e.err }
