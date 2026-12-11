package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestComboQuestInsertError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		cause        error
		wantNotFound bool
	}{
		{"direct FK violation", &pgconn.PgError{Code: "23503"}, true},
		{"wrapped FK violation", fmt.Errorf("exec: %w", &pgconn.PgError{Code: "23503"}), true},
		{"unique violation", &pgconn.PgError{Code: "23505"}, false},
		{"plain execution error", errors.New("connection lost"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := comboQuestInsertError(tc.cause)
			if errors.Is(got, ErrNotFound) != tc.wantNotFound {
				t.Fatalf("comboQuestInsertError(%v) = %v, want ErrNotFound match %t", tc.cause, got, tc.wantNotFound)
			}
			if !tc.wantNotFound {
				if !errors.Is(got, tc.cause) {
					t.Fatalf("comboQuestInsertError(%v) = %v, want original cause in error chain", tc.cause, got)
				}
				if !strings.Contains(got.Error(), "insert combo quest") {
					t.Errorf("comboQuestInsertError(%v) = %v, want insert combo quest context", tc.cause, got)
				}
			}
		})
	}
}

func TestIsForeignKeyViolation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "exact 23503 PgError",
			err:  &pgconn.PgError{Code: "23503"},
			want: true,
		},
		{
			name: "wrapped 23503 PgError",
			err:  fmt.Errorf("execute claim: %w", &pgconn.PgError{Code: "23503"}),
			want: true,
		},
		{
			name: "unique violation 23505",
			err:  &pgconn.PgError{Code: "23505"},
			want: false,
		},
		{
			name: "generic error",
			err:  errors.New("some error"),
			want: false,
		},
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := isForeignKeyViolation(tc.err)
			if got != tc.want {
				t.Errorf("isForeignKeyViolation(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
