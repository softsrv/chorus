package app

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
)

// validator accumulates field errors so a single response can report every
// problem with a request rather than just the first.
type validator struct {
	fields map[string]string
}

func (v *validator) fail(field, msg string) {
	if v.fields == nil {
		v.fields = map[string]string{}
	}
	if _, exists := v.fields[field]; !exists {
		v.fields[field] = msg
	}
}

// err returns a *ValidationError if any field failed, otherwise nil.
func (v *validator) err() error {
	if len(v.fields) == 0 {
		return nil
	}
	return &ValidationError{Fields: v.fields}
}

// text trims s and checks its length (in characters) and content. Control
// characters are rejected; newlines and tabs are permitted only when
// multiline is true. Returns the trimmed value.
func (v *validator) text(field, s string, minLen, maxLen int, multiline bool) string {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		v.fail(field, "must be valid UTF-8")
		return s
	}
	n := utf8.RuneCountInString(s)
	switch {
	case n < minLen && minLen == 1:
		v.fail(field, "is required")
	case n < minLen:
		v.fail(field, "is too short")
	case n > maxLen:
		v.fail(field, "is too long")
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			v.fail(field, "contains invalid characters")
			break
		}
	}
	return s
}

// timezoneMessage is the field error for a time zone name the server does
// not know.
const timezoneMessage = "must be an IANA time zone name such as \"America/Chicago\""

// validTimezone reports whether tz names an IANA time zone. "Local" (the
// server's own zone) is refused; "UTC" is accepted.
func validTimezone(tz string) bool {
	if tz == "" || tz == "Local" || len(tz) > 64 {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// signupTimezone is the optional time zone a client sends at sign-up, as
// stored: NULL when it is empty or not a zone the server knows, and the
// household is then provisioned on UTC. It is only a hint (a browser can
// report a zone such as "Etc/Unknown"), so it never refuses the sign-up.
func signupTimezone(tz string) pgtype.Text {
	tz = strings.TrimSpace(tz)
	if !validTimezone(tz) {
		return pgtype.Text{}
	}
	return pgtype.Text{String: tz, Valid: true}
}

// Display name bounds after trimming.
const (
	MinDisplayNameRunes = 1
	MaxDisplayNameRunes = 50
)

// displayName validates and normalizes a user's display name.
func (v *validator) displayName(s string) string {
	return v.text("display_name", s, MinDisplayNameRunes, MaxDisplayNameRunes, false)
}

// intField checks a numeric request field: absent gives def; present it must
// be a whole number between minVal and the int32 maximum the column holds.
func (v *validator) intField(field string, f NumberField, def, minVal int32) int32 {
	switch {
	case !f.Set:
		return def
	case f.Invalid:
		v.fail(field, "must be a whole number")
	case f.Value < int64(minVal):
		v.fail(field, fmt.Sprintf("must be at least %d", minVal))
	case f.Value > math.MaxInt32:
		v.fail(field, "is too large")
	default:
		return int32(f.Value)
	}
	return def
}

// birthday checks s is a real calendar date written YYYY-MM-DD that is not
// after today (a UTC-midnight date the caller worked out in the household's
// timezone; today itself is allowed). It returns the date at UTC midnight.
func (v *validator) birthday(s string, today time.Time) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		v.fail("birthday", "must be a valid date (YYYY-MM-DD)")
		return time.Time{}
	}
	if d.After(today) {
		v.fail("birthday", "can't be in the future")
	}
	return d
}

// PINDigits is the number of ASCII digits required for a family PIN.
const PINDigits = 4

// pin validates that s is exactly PINDigits ASCII digits.
func (v *validator) pin(s string) string {
	fail := func() { v.fail("pin", fmt.Sprintf("must be exactly %d digits", PINDigits)) }
	if len(s) != PINDigits {
		fail()
		return s
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			fail()
			return s
		}
	}
	return s
}
