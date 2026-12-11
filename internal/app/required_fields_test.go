package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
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

// contractPath is the generated browser contract, which publishes the
// nullability rawFieldTypes (internal/http/handlers) declares.
const contractPath = "../../web/app/js/contract.gen.js"

// nullabilityKinds are the published kinds whose nullability a validator
// decides: integer is required (unset refused), the others accept unset.
var nullabilityKinds = map[string]bool{"integer": false, "integer|null": true, "date|null": true, "uuid|null": true}

// unsetAccepted runs the real validator for one request field with that field
// unset (absent and null decode alike for numberField and idField; dateField's
// null is checked too) and reports whether the validator accepts it. The
// points adjustment check sits inside AdjustPoints behind the admin PIN and a
// database, so its row is the integration case TestIntegration_AdjustPoints
// "absent" (points_adjust_integration_test.go), which CI's integration job runs.
var unsetAccepted = map[string]func() bool{
	"rewardRequest.cost": func() bool {
		_, err := validateReward(RewardInput{Description: "Movie night"})
		return fieldOK(err, "cost")
	},
	"comboRequest.bonus_points": func() bool {
		_, err := validateCombo(ComboInput{Name: "Morning", QuestIDs: []uuid.UUID{uuid.New(), uuid.New()}})
		return fieldOK(err, "bonus_points")
	},
	"pointsAdjustmentRequest.points": func() bool { return false }, // pinned at integration: "absent" is refused
	"questRequest.points":            questUnset("points"),
	"questRequest.repeat_days":       questUnset("repeat_days"),
	"questRequest.teamwork_bonus":    questUnset("teamwork_bonus"),
	"questRequest.streak_bonus":      questUnset("streak_bonus"),
	"questRequest.min_age":           questUnset("min_age"),
	"questRequest.max_age":           questUnset("max_age"),
	"questRequest.for_member_id":     questUnset("for_member_id"),
	"questRequest.event_start_date":  questDateUnset("event_start_date"),
	"questRequest.event_end_date":    questDateUnset("event_end_date"),
	"wordOfTheDayRequest.points": func() bool {
		var v validator
		v.intField("points", NumberField{}, 0, MinWordOfTheDayPoints)
		return fieldOK(v.err(), "points")
	},
	"wordOfTheDayRequest.streak_bonus": func() bool {
		var v validator
		v.intField("streak_bonus", NumberField{}, 0, MinWordOfTheDayStreakBonus)
		return fieldOK(v.err(), "streak_bonus")
	},
}

func fieldOK(err error, field string) bool {
	if err == nil {
		return true
	}
	var ve *ValidationError
	return errors.As(err, &ve) && ve.Fields[field] == ""
}

func questUnset(field string) func() bool {
	return func() bool {
		_, err := validateQuest(QuestInput{Name: "Make the bed"}, time.Date(2030, 6, 15, 0, 0, 0, 0, time.UTC), nil)
		return fieldOK(err, field)
	}
}

// questDateUnset accepts only when both an absent and a null pair pass.
func questDateUnset(field string) func() bool {
	return func() bool {
		today := time.Date(2030, 6, 15, 0, 0, 0, 0, time.UTC)
		null := DateField{Present: true, Null: true}
		_, absentErr := validateQuest(QuestInput{Name: "Make the bed"}, today, nil)
		_, nullErr := validateQuest(QuestInput{Name: "Make the bed", EventStartDate: null, EventEndDate: null}, today, nil)
		return fieldOK(absentErr, field) && fieldOK(nullErr, field)
	}
}

var requestTypeLine = regexp.MustCompile(`^\s*"(\w+Request)": (\{.*\}),$`)

// nullabilityProblems compares each published request field of a kind in
// nullabilityKinds with what its real validator does with an unset value,
// and reports a field with no validator row, a stale row, and a mismatch.
func nullabilityProblems(contract string, accepted map[string]func() bool) ([]string, error) {
	var problems []string
	published := make(map[string]bool)
	for line := range strings.Lines(contract) {
		m := requestTypeLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if m == nil {
			continue
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(m[2]), &fields); err != nil {
			return nil, fmt.Errorf("%s: %w", m[1], err)
		}
		for _, field := range slices.Sorted(maps.Keys(fields)) {
			nullable, ruled := nullabilityKinds[fields[field]]
			if !ruled {
				continue
			}
			key := m[1] + "." + field
			published[key] = true
			probe, ok := accepted[key]
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("%s is published %q but no validator row checks its nullability", key, fields[field]))
			case probe() != nullable:
				want := "refuse"
				if nullable {
					want = "accept"
				}
				problems = append(problems, fmt.Sprintf("%s is published %q, so the validator should %s an unset value, but it does not", key, fields[field], want))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(accepted)) {
		if !published[key] {
			problems = append(problems, fmt.Sprintf("validator row %s matches no published integer, integer|null, date|null or uuid|null request field", key))
		}
	}
	return problems, nil
}

// TestRequestNullability ties the nullability the contract publishes (from
// rawFieldTypes) to the real validators, so neither can drift alone.
func TestRequestNullability(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatal(err)
	}
	contract := string(src)
	problems, err := nullabilityProblems(contract, unsetAccepted)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	if len(unsetAccepted) != 14 {
		t.Errorf("%d validator rows, want the 14 raw request fields", len(unsetAccepted))
	}
	// Flipping one entry either way, as a regenerated contract would, fails.
	for _, tc := range []struct{ label, typ, from, to, want string }{
		{"required published nullable", "rewardRequest", `"cost":"integer"`, `"cost":"integer|null"`, "rewardRequest.cost is published \"integer|null\", so the validator should accept"},
		{"nullable published required", "questRequest", `"min_age":"integer|null"`, `"min_age":"integer"`, "questRequest.min_age is published \"integer\", so the validator should refuse"},
		{"required combo published nullable", "comboRequest", `"bonus_points":"integer"`, `"bonus_points":"integer|null"`, "comboRequest.bonus_points"},
		{"nullable word points published required", "wordOfTheDayRequest", `"points":"integer|null","streak_bonus"`, `"points":"integer","streak_bonus"`, "wordOfTheDayRequest.points is published \"integer\""},
		{"new field without a row", "rewardRequest", `"cost":"integer"`, `"cost":"integer","fee":"uuid|null"`, "rewardRequest.fee is published \"uuid|null\" but no validator row"},
		{"row with no field", "rewardRequest", `"cost":"integer"`, `"price":"integer"`, "validator row rewardRequest.cost matches no published"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			prefix := `"` + tc.typ + `": {`
			start := strings.Index(contract, prefix)
			if start < 0 {
				t.Fatalf("contract has no %s", tc.typ)
			}
			end := start + strings.Index(contract[start:], "\n")
			line := contract[start:end]
			if !strings.Contains(line, tc.from) {
				t.Fatalf("%s has no %s to flip", tc.typ, tc.from)
			}
			flipped := contract[:start] + strings.Replace(line, tc.from, tc.to, 1) + contract[end:]
			problems, err := nullabilityProblems(flipped, unsetAccepted)
			if err != nil {
				t.Fatal(err)
			}
			if text := strings.Join(problems, "\n"); !strings.Contains(text, tc.want) {
				t.Fatalf("problems %q do not contain %q", text, tc.want)
			}
		})
	}
}
