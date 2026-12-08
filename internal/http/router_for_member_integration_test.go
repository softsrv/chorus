//go:build integration

package http_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// TestAPI_QuestForMember drives "just for" quests through the HTTP stack:
// for_member_id round-trips on POST/PUT/GET and is null for anyone, a bad id
// or one with shareable is 422 on for_member_id, another member's accept is
// 409 not_for_member and leaves the quest in the pool, and its member accepts.
func TestAPI_QuestForMember(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("forparent")

	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
		map[string]string{"name": "Just for over HTTP", "timezone": "America/Chicago"}, &h)
	hp := "/api/v1/households/" + h.ID.String()
	newMember := func(name string) uuid.UUID {
		t.Helper()
		var m struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", hp+"/family-members", parent.AccessToken, map[string]string{"name": name}, &m)
		return m.ID
	}
	sam := newMember("Sam")
	alex := newMember("Alex")

	type forQuest struct {
		ID          uuid.UUID  `json:"id"`
		Available   bool       `json:"available"`
		ClaimedBy   *uuid.UUID `json:"claimed_by"`
		ForMemberID *uuid.UUID `json:"for_member_id"`
	}
	var q forQuest
	s.expect(http.StatusCreated, "POST", hp+"/quests", parent.AccessToken,
		map[string]any{"name": "Math practice", "for_member_id": sam}, &q)
	if q.ForMemberID == nil || *q.ForMemberID != sam || !q.Available || q.ClaimedBy != nil {
		t.Fatalf("created %+v, want for Sam, available, unclaimed", q)
	}
	var open forQuest
	s.expect(http.StatusCreated, "POST", hp+"/quests", parent.AccessToken, map[string]any{"name": "Dishes"}, &open)
	if open.ForMemberID != nil {
		t.Fatalf("open quest for_member_id = %v, want null", open.ForMemberID)
	}

	for _, body := range []map[string]any{
		{"name": "Bad", "for_member_id": "nope"},
		{"name": "Bad", "for_member_id": 7},
		{"name": "Bad", "for_member_id": uuid.New()},
		{"name": "Bad", "for_member_id": sam, "shareable": true},
	} {
		var e ageErr
		s.expect(http.StatusUnprocessableEntity, "POST", hp+"/quests", parent.AccessToken, body, &e)
		if _, ok := e.Error.Fields["for_member_id"]; !ok {
			t.Errorf("POST %v: fields %v, want for_member_id", body, e.Error.Fields)
		}
	}

	ap := hp + "/quests/" + q.ID.String() + "/accept"
	var refused ageErr
	s.expect(http.StatusConflict, "POST", ap, parent.AccessToken, map[string]any{"member_id": alex}, &refused)
	if refused.Error.Code != "not_for_member" {
		t.Errorf("other member's accept: %+v", refused.Error)
	}
	var got forQuest
	s.expect(http.StatusOK, "GET", hp+"/quests/"+q.ID.String(), parent.AccessToken, nil, &got)
	if !got.Available || got.ClaimedBy != nil {
		t.Errorf("after refused accept: %+v, want available", got)
	}
	s.expect(http.StatusOK, "POST", ap, parent.AccessToken, map[string]any{"member_id": sam}, &got)
	if got.ClaimedBy == nil || *got.ClaimedBy != sam {
		t.Errorf("Sam's accept: claimed_by = %v", got.ClaimedBy)
	}

	// PUT moves it to Alex: Sam's hold goes back to the pool.
	s.expect(http.StatusOK, "PUT", hp+"/quests/"+q.ID.String(), parent.AccessToken,
		map[string]any{"name": "Math practice", "for_member_id": alex}, &got)
	if got.ForMemberID == nil || *got.ForMemberID != alex || got.ClaimedBy != nil {
		t.Errorf("after PUT to Alex: %+v", got)
	}
	// And a PUT without it is for anyone again.
	s.expect(http.StatusOK, "PUT", hp+"/quests/"+q.ID.String(), parent.AccessToken,
		map[string]any{"name": "Math practice"}, &got)
	if got.ForMemberID != nil {
		t.Errorf("after PUT without for_member_id: %v, want null", got.ForMemberID)
	}
}
