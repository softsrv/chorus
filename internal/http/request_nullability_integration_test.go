//go:build integration

package http_test

import (
	"maps"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// TestRequestNullability ties the nullability the contract publishes for each
// hand-decoded request field to the server: it sends the field as JSON null
// through the real router, handler, service and database, and a field
// published T|null must not be refused on that field, while one published T
// must be. The cases must cover exactly the raw fields the contract
// publishes, so a new raw field, or one whose published type changes, cannot
// go unchecked. numberField reads null as unset for integer and integer|null
// alike, so only the validator's answer tells the two apart.
func TestRequestNullability(t *testing.T) {
	src, err := os.ReadFile(contractModule)
	if err != nil {
		t.Fatal(err)
	}
	published, err := publishedRawFields(string(src))
	if err != nil {
		t.Fatal(err)
	}

	s := newTestServer(t)
	parent := s.signUp("nullable")
	var h struct {
		ID uuid.UUID `json:"id"`
	}
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken, map[string]string{"name": "Nullable Home"}, &h)
	hp := "/api/v1/households/" + h.ID.String()
	var kid struct {
		ID uuid.UUID `json:"id"`
	}
	s.expect(http.StatusCreated, "POST", hp+"/family-members", parent.AccessToken, map[string]string{"name": "Kid"}, &kid)
	// Word of the Day needs a picked kid with a birthday; a combo needs two
	// real quests of the household. With these, only the probed field can
	// stand between the request and a success.
	s.expect(http.StatusOK, "PUT", hp+"/family-members/"+kid.ID.String()+"/birthday", parent.AccessToken, map[string]any{"birthday": "2016-05-01"}, nil)
	var q1, q2 struct {
		ID uuid.UUID `json:"id"`
	}
	s.expect(http.StatusCreated, "POST", hp+"/quests", parent.AccessToken, map[string]any{"name": "Combo one", "points": 1}, &q1)
	s.expect(http.StatusCreated, "POST", hp+"/quests", parent.AccessToken, map[string]any{"name": "Combo two", "points": 1}, &q2)
	kids := []uuid.UUID{kid.ID}

	// Each case is a body valid but for the field under test, sent null.
	type request struct {
		method, path string
		body         map[string]any
	}
	quest := func(field string) request {
		return request{"POST", hp + "/quests", map[string]any{"name": "Null " + field, field: nil}}
	}
	cases := map[string]request{
		"pointsAdjustmentRequest.points":   {"POST", hp + "/family-members/" + kid.ID.String() + "/points-adjustments", map[string]any{"points": nil, "reason": "x"}},
		"rewardRequest.cost":               {"POST", hp + "/rewards", map[string]any{"description": "Null cost", "cost": nil}},
		"comboRequest.bonus_points":        {"POST", hp + "/combos", map[string]any{"name": "Null bonus", "bonus_points": nil, "quest_ids": []uuid.UUID{q1.ID, q2.ID}}},
		"setWordAgeRequest.word_age":       {"PUT", hp + "/family-members/" + kid.ID.String() + "/word-age", map[string]any{"word_age": nil}},
		"wordOfTheDayRequest.points":       {"PUT", hp + "/word-of-the-day", map[string]any{"enabled": true, "member_ids": kids, "points": nil, "streak_bonus": 0}},
		"wordOfTheDayRequest.streak_bonus": {"PUT", hp + "/word-of-the-day", map[string]any{"enabled": true, "member_ids": kids, "points": 0, "streak_bonus": nil}},
		"questRequest.points":              quest("points"),
		"questRequest.repeat_days":         quest("repeat_days"),
		"questRequest.teamwork_bonus":      quest("teamwork_bonus"),
		"questRequest.streak_bonus":        quest("streak_bonus"),
		"questRequest.min_age":             quest("min_age"),
		"questRequest.max_age":             quest("max_age"),
		"questRequest.event_start_date":    quest("event_start_date"),
		"questRequest.event_end_date":      quest("event_end_date"),
		"questRequest.for_member_id":       quest("for_member_id"),
	}
	if got, want := slices.Sorted(maps.Keys(cases)), slices.Sorted(maps.Keys(published)); !slices.Equal(got, want) {
		t.Fatalf("nullability cases %v, want exactly the published raw fields %v", got, want)
	}

	for _, key := range slices.Sorted(maps.Keys(cases)) {
		t.Run(key, func(t *testing.T) {
			c := cases[key]
			field := key[slices.Index([]byte(key), '.')+1:]
			var answer apiError
			status := s.do(c.method, c.path, parent.AccessToken, c.body, &answer)
			if problem := nullabilityProblem(key, published[key], field, status, answer.Error.Fields); problem != "" {
				t.Error(problem)
			}
		})
	}
}
