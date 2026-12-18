//go:build integration

package http_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// wordAgeItem is one member as the birthday read and the word-age write
// return it: word_age is the stored whole number, or null when unset.
type wordAgeItem struct {
	MemberID uuid.UUID `json:"member_id"`
	Birthday *string   `json:"birthday"`
	Age      *int32    `json:"age"`
	WordAge  *int32    `json:"word_age"`
}

// TestAPI_MemberWordAge drives PUT .../{memberID}/word-age through the full
// HTTP stack. The household's administrator sets a word age (5 to 18) and
// clears it with null; the reply and GET birthdays carry word_age for every
// member, null when unset (a key present in the raw body, never omitted); and
// the birthday and real age stay as they were. With an admin PIN set the
// route is 403 admin_pin_required without it and 403 wrong_pin with a wrong
// one; 4 and 19 are a 422 on word_age; another household's member through
// this household is 404, as is a user outside the household, and none of the
// refusals writes anything.
func TestAPI_MemberWordAge(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("wordageparent")
	outsider := s.signUp("wordageoutsider")
	ctx := context.Background()

	var h, other struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
		map[string]string{"name": "Word age over HTTP"}, &h)
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
		map[string]string{"name": "Other word age"}, &other)
	hp := "/api/v1/households/" + h.ID.String()

	var sam, ava, otherKid struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", hp+"/family-members", parent.AccessToken, map[string]string{"name": "Sam"}, &sam)
	s.expect(http.StatusCreated, "POST", hp+"/family-members", parent.AccessToken, map[string]string{"name": "Ava"}, &ava)
	s.expect(http.StatusCreated, "POST", "/api/v1/households/"+other.ID.String()+"/family-members", parent.AccessToken,
		map[string]string{"name": "OtherKid"}, &otherKid)

	stored := func(id uuid.UUID) *int32 {
		t.Helper()
		var v *int32
		if err := s.pool.QueryRow(ctx, "SELECT word_age FROM family_members WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatalf("read word_age: %v", err)
		}
		return v
	}
	same := func(got, want *int32) bool {
		return (got == nil) == (want == nil) && (got == nil || *got == *want)
	}
	ten := int32(10)

	s.expect(http.StatusOK, "PUT", hp+"/family-members/"+sam.ID.String()+"/birthday", parent.AccessToken,
		map[string]any{"birthday": "2016-05-01"}, nil)
	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", parent.AccessToken, map[string]string{"pin": "2468"}, nil)
	good := map[string]string{"X-Admin-PIN": "2468"}
	wrong := map[string]string{"X-Admin-PIN": "1111"}
	samWordAge := hp + "/family-members/" + sam.ID.String() + "/word-age"

	// Set: 200 with word_age, the birthday and the real age untouched.
	var before, set wordAgeItem
	var list struct{ Items []wordAgeItem }
	s.expectWithHeaders(http.StatusOK, "GET", hp+"/family-members/birthdays", parent.AccessToken, good, nil, &list)
	for _, it := range list.Items {
		if it.MemberID == sam.ID {
			before = it
		}
	}
	s.expectWithHeaders(http.StatusOK, "PUT", samWordAge, parent.AccessToken, good, map[string]any{"word_age": 10}, &set)
	if set.MemberID != sam.ID || !same(set.WordAge, &ten) {
		t.Errorf("PUT word-age = %+v, want Sam with word_age 10", set)
	}
	if before.Birthday == nil || set.Birthday == nil || *set.Birthday != *before.Birthday || !same(set.Age, before.Age) {
		t.Errorf("PUT word-age changed the birthday or age: before %+v, after %+v", before, set)
	}
	if got := stored(sam.ID); !same(got, &ten) {
		t.Errorf("stored word_age = %v, want 10", got)
	}

	// GET birthdays: word_age on every item, null for Ava; the key is present
	// in the raw body for each member.
	var raw struct{ Items []map[string]any }
	s.expectWithHeaders(http.StatusOK, "GET", hp+"/family-members/birthdays", parent.AccessToken, good, nil, &raw)
	if len(raw.Items) != 2 {
		t.Fatalf("GET birthdays = %+v, want 2 items", raw.Items)
	}
	for _, it := range raw.Items {
		v, ok := it["word_age"]
		if !ok {
			t.Errorf("GET birthdays item %v has no word_age key", it)
			continue
		}
		switch it["member_id"] {
		case sam.ID.String():
			if v != float64(10) {
				t.Errorf("Sam word_age = %v, want 10", v)
			}
		case ava.ID.String():
			if v != nil {
				t.Errorf("Ava word_age = %v, want null", v)
			}
		default:
			t.Errorf("GET birthdays lists %v, not a member of this household", it["member_id"])
		}
	}

	// The birthday PUT reply carries word_age too, null for Ava and 10 for Sam.
	var avaBday, samBday map[string]any
	s.expectWithHeaders(http.StatusOK, "PUT", hp+"/family-members/"+ava.ID.String()+"/birthday", parent.AccessToken, good,
		map[string]any{"birthday": "2014-03-03"}, &avaBday)
	s.expectWithHeaders(http.StatusOK, "PUT", hp+"/family-members/"+sam.ID.String()+"/birthday", parent.AccessToken, good,
		map[string]any{"birthday": "2016-05-01"}, &samBday)
	if v, ok := avaBday["word_age"]; !ok || v != nil {
		t.Errorf("PUT birthday reply for Ava word_age = %v (present %v), want null", v, ok)
	}
	if v, ok := samBday["word_age"]; !ok || v != float64(10) {
		t.Errorf("PUT birthday reply for Sam word_age = %v (present %v), want 10", v, ok)
	}
	if got := stored(sam.ID); !same(got, &ten) {
		t.Errorf("stored word_age after a birthday write = %v, want 10", got)
	}

	// Admin PIN gate: refusals write nothing.
	for _, c := range []struct {
		name    string
		headers map[string]string
		code    string
	}{{"no PIN", nil, "admin_pin_required"}, {"wrong PIN", wrong, "wrong_pin"}} {
		var e apiError
		if got := s.doWithHeaders("PUT", samWordAge, parent.AccessToken, c.headers, map[string]any{"word_age": 12}, &e); got != http.StatusForbidden || e.Error.Code != c.code {
			t.Errorf("PUT %s: %d %q, want 403 %s", c.name, got, e.Error.Code, c.code)
		}
		e = apiError{}
		if got := s.doWithHeaders("PUT", samWordAge, parent.AccessToken, c.headers, map[string]any{"word_age": nil}, &e); got != http.StatusForbidden || e.Error.Code != c.code {
			t.Errorf("PUT clear %s: %d %q, want 403 %s", c.name, got, e.Error.Code, c.code)
		}
	}
	if got := stored(sam.ID); !same(got, &ten) {
		t.Errorf("stored after PIN refusals = %v, want 10", got)
	}

	// Out of range: 422 naming word_age, nothing saved. 5 and 18 are the
	// edges that are accepted; 4 and 19 the nearest that are not.
	for _, bad := range []int{4, 19} {
		var e apiError
		if got := s.doWithHeaders("PUT", samWordAge, parent.AccessToken, good, map[string]any{"word_age": bad}, &e); got != http.StatusUnprocessableEntity || e.Error.Fields["word_age"] == "" {
			t.Errorf("PUT word_age %d: %d %+v, want 422 on word_age", bad, got, e)
		}
	}
	if got := stored(sam.ID); !same(got, &ten) {
		t.Errorf("stored after 422s = %v, want 10", got)
	}
	for _, edge := range []int32{5, 18} {
		var it wordAgeItem
		s.expectWithHeaders(http.StatusOK, "PUT", samWordAge, parent.AccessToken, good, map[string]any{"word_age": edge}, &it)
		if !same(it.WordAge, &edge) || !same(stored(sam.ID), &edge) {
			t.Errorf("word_age %d: reply %+v, stored %v", edge, it, stored(sam.ID))
		}
	}

	// Another household's member through this household: 404, unchanged.
	var e apiError
	if got := s.doWithHeaders("PUT", hp+"/family-members/"+otherKid.ID.String()+"/word-age", parent.AccessToken, good,
		map[string]any{"word_age": 12}, &e); got != http.StatusNotFound {
		t.Errorf("PUT another household's member: %d, want 404", got)
	}
	if got := stored(otherKid.ID); got != nil {
		t.Errorf("other household's member word_age = %v, want unset", *got)
	}

	// A user outside the household: 404, never 403, and nothing written.
	if got := s.doWithHeaders("PUT", samWordAge, outsider.AccessToken, good, map[string]any{"word_age": 12}, nil); got != http.StatusNotFound {
		t.Errorf("outsider PUT word-age: %d, want 404", got)
	}
	eighteen := int32(18)
	if got := stored(sam.ID); !same(got, &eighteen) {
		t.Errorf("stored after outsider = %v, want 18", got)
	}

	// Clear with null: 200 with null word_age, stored NULL, birthday kept.
	var cleared map[string]any
	s.expectWithHeaders(http.StatusOK, "PUT", samWordAge, parent.AccessToken, good, map[string]any{"word_age": nil}, &cleared)
	if v, ok := cleared["word_age"]; !ok || v != nil {
		t.Errorf("cleared word_age = %v (present %v), want null", v, ok)
	}
	if v := cleared["birthday"]; v != "2016-05-01" {
		t.Errorf("cleared reply birthday = %v, want 2016-05-01", v)
	}
	if got := stored(sam.ID); got != nil {
		t.Errorf("stored after clear = %v, want NULL", *got)
	}
}
