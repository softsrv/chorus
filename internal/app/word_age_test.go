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
