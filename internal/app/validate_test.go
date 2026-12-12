package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/users"
)

func TestPasswordProblem_ByteLimits(t *testing.T) {
	const minBytes = 15
	for _, tc := range []struct {
		name, password, want string
	}{
		{"minimum", strings.Repeat("é", 7), fmt.Sprintf("must be at least %d bytes", minBytes)},
		{"maximum", strings.Repeat("a", PasswordMaxBytes-1) + "é", fmt.Sprintf("must be at most %d bytes", PasswordMaxBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := users.ValidatePassword(tc.password, minBytes)
			if err == nil {
				t.Fatal("expected password validation to fail")
			}
			if got := passwordProblem(err, minBytes); got != tc.want {
				t.Errorf("password problem = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidator_PIN(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		pin   string
		valid bool
	}{
		{"valid all zeros", strings.Repeat("0", PINDigits), true},
		{"valid all nines", strings.Repeat("9", PINDigits), true},
		{"too short", strings.Repeat("1", PINDigits-1), false},
		{"too long", strings.Repeat("1", PINDigits+1), false},
		{"empty", "", false},
		{"alphabetic", "abcd", false},
		{"letter at valid length", "a" + strings.Repeat("1", PINDigits-1), false},
		{"leading space", " 123", false},
		{"trailing space", "123 ", false},
		{"embedded space", "12 4", false},
		{"negative number", "-123", false},
		{"fullwidth digit at valid byte length", "１" + strings.Repeat("0", PINDigits-len("１")), false},
		{"eastern arabic unicode digits", "\u0661\u0662\u0663\u0664", false},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var v validator
			got := v.pin(tc.pin)
			if got != tc.pin {
				t.Errorf("pin returned %q, want %q", got, tc.pin)
			}
			err := v.err()
			if tc.valid {
				if err != nil {
					t.Errorf("pin %q: expected valid, got err %v", tc.pin, err)
				}
			} else {
				if err == nil {
					t.Errorf("pin %q: expected validation error, got nil", tc.pin)
				}
				var vErr *ValidationError
				if !errors.As(err, &vErr) {
					t.Fatalf("pin %q: expected *ValidationError, got %T", tc.pin, err)
				}
				if want := fmt.Sprintf("must be exactly %d digits", PINDigits); vErr.Fields["pin"] != want {
					t.Errorf("pin %q: field error = %q, want %q", tc.pin, vErr.Fields["pin"], want)
				}
			}
		})
	}
}
