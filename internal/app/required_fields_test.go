package app

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func fieldsOf(t *testing.T, err error) map[string]string {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %v, want a *ValidationError", err)
	}
	return ve.Fields
}

// A required integer (reward cost, combo bonus_points) is refused when unset.
// The handler's numberField turns an absent key and a null alike into the
// zero NumberField, so null is refused as well as absent.
func TestRequiredIntegerFieldsRefuseUnset(t *testing.T) {
	t.Parallel()
	unset := NumberField{} // absent and null both decode to this
	ids := []uuid.UUID{uuid.New(), uuid.New()}

	_, err := validateReward(RewardInput{Description: "Movie night", Cost: unset})
	if got := fieldsOf(t, err)["cost"]; got != "is required" {
		t.Errorf("reward cost unset: %q, want %q", got, "is required")
	}
	if _, err := validateReward(RewardInput{Description: "Movie night", Cost: NumberField{Set: true, Value: 0}}); err != nil {
		t.Errorf("reward cost 0 is a value, not unset: %v", err)
	}

	_, err = validateCombo(ComboInput{Name: "Morning", BonusPoints: unset, QuestIDs: ids})
	if got := fieldsOf(t, err)["bonus_points"]; got != "is required" {
		t.Errorf("combo bonus_points unset: %q, want %q", got, "is required")
	}
	if _, err := validateCombo(ComboInput{Name: "Morning", BonusPoints: NumberField{Set: true, Value: 0}, QuestIDs: ids}); err != nil {
		t.Errorf("combo bonus_points 0 is a value, not unset: %v", err)
	}
}

// A quest with only a name is valid: every integer|null, date|null and
// uuid|null field may be unset, and an unset integer takes its default.
func TestNullableRawFieldsAcceptUnset(t *testing.T) {
	t.Parallel()
	today := time.Date(2030, 6, 15, 0, 0, 0, 0, time.UTC)
	got, err := validateQuest(QuestInput{Name: "Make the bed"}, today, nil)
	if err != nil {
		t.Fatalf("a name-only quest is refused: %v", err)
	}
	if got.points != 0 || got.repeatDays != 1 || got.teamworkBonus != 0 || got.streakBonus != 0 {
		t.Errorf("defaults = points %d, repeat_days %d, teamwork_bonus %d, streak_bonus %d; want 0, 1, 0, 0",
			got.points, got.repeatDays, got.teamworkBonus, got.streakBonus)
	}
	if got.minAge.Valid || got.maxAge.Valid {
		t.Errorf("unset age limits = %+v, %+v; want no limit", got.minAge, got.maxAge)
	}
	if got.eventStart.Valid || got.eventEnd.Valid {
		t.Errorf("unset event dates = %+v, %+v; want no event", got.eventStart, got.eventEnd)
	}
	if got.forMember != nil {
		t.Errorf("unset for_member_id = %v; want anyone", got.forMember)
	}
}

// intField, which word_of_the_day points and streak_bonus use, gives an
// unset field its default without a failure and still checks a set one.
func TestIntFieldUnsetTakesDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		label    string
		in       NumberField
		def      int32
		want     int32
		wantFail bool
	}{
		{"unset takes the default", NumberField{}, 7, 7, false},
		{"unset takes a zero default", NumberField{}, 0, 0, false},
		{"set zero is its value", NumberField{Set: true}, 7, 0, false},
		{"set value", NumberField{Set: true, Value: 3}, 7, 3, false},
		{"invalid fails", NumberField{Set: true, Invalid: true}, 7, 7, true},
		{"below minimum fails", NumberField{Set: true, Value: -1}, 7, 7, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var v validator
			if got := v.intField("points", tc.in, tc.def, 0); got != tc.want {
				t.Errorf("intField = %d, want %d", got, tc.want)
			}
			if failed := v.err() != nil; failed != tc.wantFail {
				t.Errorf("failed = %v, want %v", failed, tc.wantFail)
			}
		})
	}
}
