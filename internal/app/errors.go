package app

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

var (
	ErrInvalidCredentials   = errors.New("invalid email or password")
	ErrAccountLocked        = errors.New("account is temporarily locked")
	ErrTokenNotFound        = errors.New("token not found")
	ErrTokenRevoked         = errors.New("token has been revoked")
	ErrTokenExpired         = errors.New("token has expired")
	ErrTokenInvalid         = errors.New("token is invalid")
	ErrTokenUsed            = errors.New("token has already been used")
	ErrEmailAlreadyVerified = errors.New("email is already verified")
	ErrForbidden            = errors.New("access denied")

	// ErrNotFound covers both "doesn't exist" and "exists but you can't see it"
	// so that resource IDs from other households can't be probed.
	ErrNotFound = errors.New("not found")
	// ErrWrongPIN is returned when a member PIN or admin PIN does not match.
	ErrWrongPIN = errors.New("wrong PIN")
	// ErrWrongTargetPIN is a wrong PIN for the member a quest is being shared
	// with, not the acting member. It is also ErrWrongPIN, so callers that do
	// not care whose PIN failed see it as one.
	ErrWrongTargetPIN = fmt.Errorf("target member: %w", ErrWrongPIN)
	// ErrAdminPinRequired is returned when an admin PIN is set on the household
	// but was not provided in the request.
	ErrAdminPinRequired = errors.New("admin PIN is required")
	// ErrQuestTaken is returned when a quest is accepted but is no longer
	// available: another member holds it, or it is waiting out its repeat days.
	ErrQuestTaken = errors.New("quest is already taken")
	// ErrAlreadyParticipant is returned when a quest is shared with the
	// sharer themselves or with a member who is already on it.
	ErrAlreadyParticipant = errors.New("member is already on this quest")
	// ErrAgeRestricted is returned when a member is outside a quest's age
	// range: accepting it, or being shared with on it.
	ErrAgeRestricted = errors.New("member is outside this quest's age range")
	// ErrNotForMember is returned when a member accepts a quest that is just
	// for another family member.
	ErrNotForMember = errors.New("quest is just for another member")
	// ErrWordOfTheDayQuest is returned when a Word of the Day quest is edited
	// as an ordinary quest: it is managed through the Word of the Day settings.
	ErrWordOfTheDayQuest = errors.New("quest is a Word of the Day quest")
	// ErrWordChanged is returned when a Word of the Day quest is marked done
	// with a word that is no longer the kid's word (a grown-up changed their
	// word age or birthday since the kid's page read it): nothing is written.
	ErrWordChanged = errors.New("the word of the day has changed")
)

// RateLimitedError is returned when an operation is attempted too frequently.
// RetryAt is the earliest time the caller may try again.
type RateLimitedError struct {
	RetryAt time.Time
}

func (e RateLimitedError) Error() string {
	return fmt.Sprintf("rate limited: retry after %s", e.RetryAt.Format(time.RFC3339))
}

// InsufficientPointsError refuses a reward approval because the member now
// has fewer points than the request's cost. Error() is the message shown to
// the admin; nothing was taken and the request stays pending.
type InsufficientPointsError struct {
	Reward, Member string
	Points, Cost   int32
}

func (e *InsufficientPointsError) Error() string {
	return fmt.Sprintf("Can't approve %s for %s: %s has %d points and it costs %d. Nothing was taken.",
		e.Reward, e.Member, e.Member, e.Points, e.Cost)
}

// ValidationError reports one or more invalid input fields. Fields maps the
// JSON field name to a human-readable message.
type ValidationError struct {
	Fields map[string]string
}

func (e *ValidationError) Error() string {
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+e.Fields[k])
	}
	return "validation failed: " + strings.Join(parts, "; ")
}
