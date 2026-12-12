package users

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
)

var (
	ErrEmailInvalid     = errors.New("email address is invalid")
	ErrPasswordTooShort = errors.New("password is too short")
	ErrPasswordTooLong  = errors.New("password is too long")
)

// MaxPasswordBytes is the maximum input bcrypt can use in full.
const MaxPasswordBytes = 72

// NormalizeEmail lowercases and trims an email address.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// ValidateEmail returns nil if the email is RFC 5322 compliant after normalization.
func ValidateEmail(email string) error {
	if _, err := mail.ParseAddress(email); err != nil {
		return fmt.Errorf("%w: %s", ErrEmailInvalid, email)
	}
	return nil
}

// ValidatePassword checks the configured minimum and bcrypt maximum in bytes.
func ValidatePassword(password string, minLength int) error {
	if len(password) < minLength {
		return fmt.Errorf("%w: minimum %d bytes", ErrPasswordTooShort, minLength)
	}
	if len(password) > MaxPasswordBytes {
		return fmt.Errorf("%w: maximum %d bytes", ErrPasswordTooLong, MaxPasswordBytes)
	}
	// Passphrases are encouraged up to the bcrypt limit.
	// No complexity requirements — length > complexity for user-chosen passwords.
	return nil
}
