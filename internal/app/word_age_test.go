package app

import (
	"errors"
	"testing"
)

func TestValidateWordOfTheDayAge(t *testing.T) {
	ptr := func(n int32) *int32 { return &n }
	cases := []struct {
		name string
		age  *int32
		ok   bool
	}{
		{"clear", nil, true},
		{"lowest", ptr(MinWordOfTheDayAge), true},
		{"highest", ptr(MaxWordOfTheDayAge), true},
		{"middle", ptr(10), true},
		{"below", ptr(MinWordOfTheDayAge - 1), false},
		{"above", ptr(MaxWordOfTheDayAge + 1), false},
		{"zero", ptr(0), false},
		{"negative", ptr(-7), false},
		{"huge", ptr(1 << 30), false},
	}
	for _, tc := range cases {
		err := ValidateWordOfTheDayAge(tc.age)
		if tc.ok {
			if err != nil {
				t.Errorf("%s: err = %v, want nil", tc.name, err)
			}
			continue
		}
		var ve *ValidationError
		if !errors.As(err, &ve) || ve.Fields["word_age"] == "" || len(ve.Fields) != 1 {
			t.Errorf("%s: err = %v, want a validation error on word_age only", tc.name, err)
		}
	}
}

// TestWordChanged covers every form of the mark-done word check: no word sent
// (an older client) is never refused, whatever the kid's word now; a word
// sent is refused unless it is exactly the kid's word now, including when the
// kid now has no word.
func TestWordChanged(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name    string
		shown   string
		current *string
		want    bool
	}{
		{"none sent, word now", "", ptr("brave"), false},
		{"none sent, no word now", "", nil, false},
		{"same word", "brave", ptr("brave"), false},
		{"other word", "brave", ptr("meticulous"), true},
		{"case differs", "brave", ptr("Brave"), true},
		{"word sent, no word now", "brave", nil, true},
		{"word sent, empty word now", "brave", ptr(""), true},
	}
	for _, tc := range cases {
		if got := wordChanged(tc.shown, tc.current); got != tc.want {
			t.Errorf("%s: wordChanged(%q, %v) = %v, want %v", tc.name, tc.shown, tc.current, got, tc.want)
		}
	}
}
