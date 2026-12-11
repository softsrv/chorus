package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/users"
)

func TestPasswordProblem(t *testing.T) {
	t.Parallel()

	const minimum = 13
	for _, tc := range []struct {
		name     string
		password string
		wantErr  error
		want     string
	}{
		{"below minimum", strings.Repeat("é", 6), users.ErrPasswordTooShort, "must be at least 13 bytes"},
		{"at minimum", strings.Repeat("é", 6) + "a", nil, ""},
		{"at maximum", strings.Repeat("é", 36), nil, ""},
		{"above maximum", strings.Repeat("é", 36) + "a", users.ErrPasswordTooLong, "must be at most 72 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := users.ValidatePassword(tc.password, minimum)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidatePassword on %d bytes: got %v, want %v", len(tc.password), err, tc.wantErr)
			}
			if err != nil {
				if got := passwordProblem(err, minimum); got != tc.want {
					t.Errorf("passwordProblem = %q, want %q", got, tc.want)
				}
			}
		})
	}
}
