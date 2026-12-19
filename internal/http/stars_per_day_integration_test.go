//go:build integration

package http_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestAPI_StarsPerDay drives the grown-ups' stars-per-day read through the
// router: 30 days oldest first ending today, a grown-up's gift counted on
// today, the admin PIN required once set, and another household's member 404.
func TestAPI_StarsPerDay(t *testing.T) {
	s := newTestServer(t)
	admin := s.signUp("starsdayadmin")
	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", admin.AccessToken,
		map[string]string{"name": "Stars Home", "timezone": "UTC"}, &h)
	s.deleteHouseholdAfter(h.ID)
	hp := "/api/v1/households/" + h.ID.String()

	today := time.Now().UTC().Format(time.DateOnly)
	var sam struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", hp+"/family-members", admin.AccessToken, map[string]string{"name": "Sam"}, &sam)
	s.expect(http.StatusOK, "POST", hp+"/family-members/"+sam.ID.String()+"/points-adjustments", admin.AccessToken,
		map[string]any{"points": 12, "reason": "Helped"}, nil)

	path := hp + "/family-members/" + sam.ID.String() + "/stars-per-day"
	var got struct {
		Days []struct {
			Date  string `json:"date"`
			Stars int64  `json:"stars"`
		} `json:"days"`
		MemberSince string `json:"member_since"`
	}
	s.expect(http.StatusOK, "GET", path, admin.AccessToken, nil, &got)
	if time.Now().UTC().Format(time.DateOnly) != today {
		t.Skip("UTC midnight passed during setup or the read; the expected day moved")
	}
	if len(got.Days) != 30 {
		t.Fatalf("len(days) = %d, want 30", len(got.Days))
	}
	if last := got.Days[len(got.Days)-1]; last.Date != today || last.Stars != 12 {
		t.Errorf("last day = %+v, want %s with 12 stars", last, today)
	}
	if got.MemberSince != today {
		t.Errorf("member_since = %q, want %q", got.MemberSince, today)
	}

	other := s.signUp("starsdayother")
	var oh struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", other.AccessToken,
		map[string]string{"name": "Other Home", "timezone": "UTC"}, &oh)
	s.deleteHouseholdAfter(oh.ID)
	s.expect(http.StatusNotFound, "GET", path, other.AccessToken, nil, nil)
	s.expect(http.StatusNotFound, "GET", "/api/v1/households/"+oh.ID.String()+"/family-members/"+sam.ID.String()+"/stars-per-day", other.AccessToken, nil, nil)

	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", admin.AccessToken, map[string]string{"pin": "4321"}, nil)
	s.expect(http.StatusForbidden, "GET", path, admin.AccessToken, nil, nil)
	s.expectWithHeaders(http.StatusOK, "GET", path, admin.AccessToken, map[string]string{"X-Admin-PIN": "4321"}, nil, nil)
}
