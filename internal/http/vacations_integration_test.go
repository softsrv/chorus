//go:build integration

package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
	internalhttp "github.com/softsrv/chorus/internal/http"
	"github.com/softsrv/chorus/internal/testnet"
)

type vacationWire struct {
	ID        uuid.UUID   `json:"id"`
	StartDate string      `json:"start_date"`
	EndDate   string      `json:"end_date"`
	MemberIDs []uuid.UUID `json:"member_ids"`
	CreatedAt time.Time   `json:"created_at"`
}

type vacationList struct {
	Items []vacationWire `json:"items"`
}

func sortedIDs(ids []uuid.UUID) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id.String())
	}
	sort.Strings(out)
	return out
}

// TestAPI_Vacations drives the vacation routes through the router against
// Postgres: 201 with {id, start_date, end_date, member_ids, created_at}, the
// list ({items: []} when empty, soonest start first, member_ids never null),
// 204 on delete and the vacation gone; an unknown JSON field is 400; a
// member id of another household is 404 with nothing written; a bad date or
// an empty member list is 422. Only the admin manages vacations: a login
// that is not the admin gets 403 on all three routes, and once an admin PIN
// is set a missing PIN is 403 admin_pin_required and a wrong one 403
// wrong_pin on all three, the list included. A non-member gets 404.
func TestAPI_Vacations(t *testing.T) {
	s := newTestServer(t)
	parent := s.signUp("vacparent")
	stranger := s.signUp("vacstranger")
	ctx := context.Background()

	newHousehold := func(name string) uuid.UUID {
		t.Helper()
		var h struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", "/api/v1/households", parent.AccessToken,
			map[string]string{"name": name, "timezone": "America/Chicago"}, &h)
		s.deleteHouseholdAfter(h.ID)
		return h.ID
	}
	// Both households belong to the same login, so the second one is an
	// "other household" of the same admin: an id from it must still be 404.
	hid := newHousehold("Vacations over HTTP")
	otherID := newHousehold("Other vacations over HTTP")
	hp := "/api/v1/households/" + hid.String()
	op := "/api/v1/households/" + otherID.String()

	newMember := func(p, name string) uuid.UUID {
		t.Helper()
		var m struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", p+"/family-members", parent.AccessToken, map[string]string{"name": name}, &m)
		return m.ID
	}
	sam := newMember(hp, "Sam")
	kim := newMember(hp, "Kim")
	otherMember := newMember(op, "Other kid")

	count := func(table string, h uuid.UUID) int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE household_id = $1`, h).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	day := func(offset int) string { return time.Now().In(loc).AddDate(0, 0, offset).Format(time.DateOnly) }
	body := func(start, end string, members ...uuid.UUID) map[string]any {
		return map[string]any{"start_date": start, "end_date": end, "member_ids": members}
	}
	// refused sends one request that must fail with status/code and checks no
	// vacation or membership row changed in either household.
	refused := func(label string, status int, code, method, path, token string, headers map[string]string, b any) apiError {
		t.Helper()
		snap := func() [4]int {
			return [4]int{count("household_vacations", hid), count("household_vacations", otherID),
				count("household_vacation_members", hid), count("household_vacation_members", otherID)}
		}
		before := snap()
		var e apiError
		if got := s.doWithHeaders(method, path, token, headers, b, &e); got != status {
			t.Fatalf("%s: status %d, want %d (%+v)", label, got, status, e)
		}
		if code != "" && e.Error.Code != code {
			t.Errorf("%s: code %q, want %q", label, e.Error.Code, code)
		}
		if after := snap(); after != before {
			t.Errorf("%s: vacation rows changed %v→%v", label, before, after)
		}
		return e
	}

	// An empty household lists {"items": []}, never null.
	var list vacationList
	s.expect(http.StatusOK, "GET", hp+"/vacations", parent.AccessToken, nil, &list)
	if list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("empty list: %+v", list.Items)
	}

	// 422 on a bad date or an empty or missing member list, with the field named.
	for _, c := range []struct {
		label, field string
		b            any
	}{
		{"past start", "start_date", body(day(-2), day(1), sam)},
		{"malformed start", "start_date", body("21/11/2026", day(1), sam)},
		{"end before start", "end_date", body(day(5), day(4), sam)},
		{"too long", "end_date", body(day(1), day(100), sam)},
		{"too far ahead", "start_date", body(day(400), day(401), sam)},
		{"no members", "member_ids", body(day(1), day(2))},
		{"missing members", "member_ids", map[string]any{"start_date": day(1), "end_date": day(2)}},
	} {
		e := refused(c.label, http.StatusUnprocessableEntity, "", "POST", hp+"/vacations", parent.AccessToken, nil, c.b)
		if e.Error.Fields[c.field] == "" {
			t.Errorf("%s: no message on fields.%s: %+v", c.label, c.field, e.Error.Fields)
		}
	}
	// An unknown JSON field is refused, and so is a wrongly typed one.
	refused("unknown field", http.StatusBadRequest, "invalid_json", "POST", hp+"/vacations", parent.AccessToken, nil,
		map[string]any{"start_date": day(1), "end_date": day(2), "member_ids": []uuid.UUID{sam}, "note": "beach"})
	refused("string member_ids", http.StatusUnprocessableEntity, "", "POST", hp+"/vacations", parent.AccessToken, nil,
		map[string]any{"start_date": day(1), "end_date": day(2), "member_ids": "sam"})

	// A member of another household, or an unknown one, is 404 and the whole
	// vacation is rolled back, even next to a valid member of this household.
	refused("other household's member", http.StatusNotFound, "not_found", "POST", hp+"/vacations", parent.AccessToken, nil, body(day(1), day(2), sam, otherMember))
	refused("unknown member", http.StatusNotFound, "not_found", "POST", hp+"/vacations", parent.AccessToken, nil, body(day(1), day(2), uuid.New()))
	// A non-member is 404 on all three routes.
	refused("non-member create", http.StatusNotFound, "not_found", "POST", hp+"/vacations", stranger.AccessToken, nil, body(day(1), day(2), sam))
	refused("non-member list", http.StatusNotFound, "not_found", "GET", hp+"/vacations", stranger.AccessToken, nil, nil)
	refused("non-member delete", http.StatusNotFound, "not_found", "DELETE", hp+"/vacations/"+uuid.NewString(), stranger.AccessToken, nil, nil)

	// 201: the later vacation first, so the list order is the soonest start.
	var later, sooner vacationWire
	s.expect(http.StatusCreated, "POST", hp+"/vacations", parent.AccessToken, body(day(20), day(24), sam, kim), &later)
	s.expect(http.StatusCreated, "POST", hp+"/vacations", parent.AccessToken, body(day(3), day(3), kim), &sooner)
	if later.ID == uuid.Nil || later.StartDate != day(20) || later.EndDate != day(24) || later.CreatedAt.IsZero() ||
		!reflect.DeepEqual(sortedIDs(later.MemberIDs), sortedIDs([]uuid.UUID{sam, kim})) {
		t.Fatalf("created: %+v", later)
	}
	if sooner.StartDate != day(3) || sooner.EndDate != day(3) || !reflect.DeepEqual(sooner.MemberIDs, []uuid.UUID{kim}) {
		t.Fatalf("one-day vacation: %+v", sooner)
	}
	// The create response has exactly the contract's keys.
	var raw map[string]any
	s.expect(http.StatusCreated, "POST", hp+"/vacations", parent.AccessToken, body(day(30), day(31), sam), &raw)
	var third vacationWire
	third.ID = uuid.MustParse(raw["id"].(string))
	for _, k := range []string{"id", "start_date", "end_date", "member_ids", "created_at"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("create response has no %q: %+v", k, raw)
		}
	}
	if len(raw) != 5 {
		t.Errorf("create response keys: %+v, want exactly id, start_date, end_date, member_ids, created_at", raw)
	}
	if n := count("household_vacations", hid); n != 3 {
		t.Fatalf("after creates: %d vacations, want 3", n)
	}

	s.expect(http.StatusOK, "GET", hp+"/vacations", parent.AccessToken, nil, &list)
	if len(list.Items) != 3 || list.Items[0].ID != sooner.ID || list.Items[1].ID != later.ID || list.Items[2].ID != third.ID {
		t.Fatalf("list order: %+v", list.Items)
	}
	if !reflect.DeepEqual(sortedIDs(list.Items[1].MemberIDs), sortedIDs([]uuid.UUID{sam, kim})) || list.Items[1].StartDate != day(20) {
		t.Fatalf("listed vacation: %+v", list.Items[1])
	}
	// The other household's list never shows them.
	s.expect(http.StatusOK, "GET", op+"/vacations", parent.AccessToken, nil, &list)
	if list.Items == nil || len(list.Items) != 0 {
		t.Fatalf("other household list: %+v", list.Items)
	}

	// Deleting an unknown vacation, or another household's, is 404.
	var otherVac vacationWire
	s.expect(http.StatusCreated, "POST", op+"/vacations", parent.AccessToken, body(day(2), day(4), otherMember), &otherVac)
	refused("delete unknown", http.StatusNotFound, "not_found", "DELETE", hp+"/vacations/"+uuid.NewString(), parent.AccessToken, nil, nil)
	refused("delete other household's", http.StatusNotFound, "not_found", "DELETE", hp+"/vacations/"+otherVac.ID.String(), parent.AccessToken, nil, nil)

	// A login that is not the admin gets 403 on all three routes, with or
	// without a PIN. The service never makes a second login, so the role is
	// flipped in the database and restored.
	setRole := func(role string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE household_members SET role = $3 WHERE household_id = $1 AND user_id = $2`, hid, parent.User.ID, role); err != nil {
			t.Fatalf("set role %s: %v", role, err)
		}
	}
	setRole("member")
	t.Cleanup(func() { setRole("admin") })
	checkNonAdmin := func(suffix string, headers map[string]string) {
		t.Helper()
		refused("non-admin create"+suffix, http.StatusForbidden, "forbidden", "POST", hp+"/vacations", parent.AccessToken, headers, body(day(40), day(41), sam))
		refused("non-admin list"+suffix, http.StatusForbidden, "forbidden", "GET", hp+"/vacations", parent.AccessToken, headers, nil)
		refused("non-admin delete"+suffix, http.StatusForbidden, "forbidden", "DELETE", hp+"/vacations/"+sooner.ID.String(), parent.AccessToken, headers, nil)
	}
	checkNonAdmin("", nil)
	setRole("admin")

	// Once an admin PIN is set, every route needs it, the list included.
	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", parent.AccessToken, map[string]string{"pin": "4321"}, nil)
	wrong := map[string]string{"X-Admin-PIN": "9999"}
	right := map[string]string{"X-Admin-PIN": "4321"}
	for _, c := range []struct {
		label, method, path string
		b                   any
	}{
		{"create", "POST", hp + "/vacations", body(day(40), day(41), sam)},
		{"list", "GET", hp + "/vacations", nil},
		{"delete", "DELETE", hp + "/vacations/" + sooner.ID.String(), nil},
	} {
		refused(c.label+" without PIN", http.StatusForbidden, "admin_pin_required", c.method, c.path, parent.AccessToken, nil, c.b)
		refused(c.label+" with wrong PIN", http.StatusForbidden, "wrong_pin", c.method, c.path, parent.AccessToken, wrong, c.b)
	}
	// A non-admin is 403 forbidden even with the right PIN.
	setRole("member")
	checkNonAdmin(" with PIN", right)
	setRole("admin")

	s.expectWithHeaders(http.StatusOK, "GET", hp+"/vacations", parent.AccessToken, right, nil, &list)
	if len(list.Items) != 3 {
		t.Fatalf("list with PIN: %+v", list.Items)
	}

	// 204: the vacation and its memberships are gone, the list drops it, and
	// a second delete is 404.
	s.expectWithHeaders(http.StatusNoContent, "DELETE", hp+"/vacations/"+later.ID.String(), parent.AccessToken, right, nil, nil)
	if n := count("household_vacations", hid); n != 2 {
		t.Fatalf("after delete: %d vacations, want 2", n)
	}
	var members int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM household_vacation_members WHERE vacation_id = $1`, later.ID).Scan(&members); err != nil || members != 0 {
		t.Fatalf("memberships of the deleted vacation: %d, %v; want 0", members, err)
	}
	s.expectWithHeaders(http.StatusOK, "GET", hp+"/vacations", parent.AccessToken, right, nil, &list)
	if len(list.Items) != 2 || list.Items[0].ID != sooner.ID || list.Items[1].ID != third.ID {
		t.Fatalf("list after delete: %+v", list.Items)
	}
	refused("delete twice", http.StatusNotFound, "not_found", "DELETE", hp+"/vacations/"+later.ID.String(), parent.AccessToken, right, nil)
	if n := count("household_vacations", otherID); n != 1 {
		t.Fatalf("other household vacations: %d, want 1", n)
	}
}

// rawDo sends body verbatim, with contentType when it is not empty, and
// returns the status and the decoded error body (zero when none).
func (s *testServer) rawDo(method, path, token, contentType string, headers map[string]string, body string) (int, apiError) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.srv.URL+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatalf("new request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var e apiError
	_ = json.NewDecoder(resp.Body).Decode(&e) // an empty or non-error body leaves e zero
	return resp.StatusCode, e
}

// vacationHousehold is one login's household with n members, built through
// the API.
func vacationHousehold(t *testing.T, s *testServer, owner tokens, name string, members ...string) (hid uuid.UUID, ids []uuid.UUID) {
	t.Helper()
	var h struct{ ID uuid.UUID }
	s.expect(http.StatusCreated, "POST", "/api/v1/households", owner.AccessToken,
		map[string]string{"name": name, "timezone": "America/Chicago"}, &h)
	s.deleteHouseholdAfter(h.ID)
	for _, m := range members {
		var created struct{ ID uuid.UUID }
		s.expect(http.StatusCreated, "POST", "/api/v1/households/"+h.ID.String()+"/family-members", owner.AccessToken,
			map[string]string{"name": m}, &created)
		ids = append(ids, created.ID)
	}
	return h.ID, ids
}

func (s *testServer) vacationRows(hid uuid.UUID) (vacations, memberships int) {
	s.t.Helper()
	ctx := context.Background()
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM household_vacations WHERE household_id = $1`, hid).Scan(&vacations); err != nil {
		s.t.Fatalf("count vacations: %v", err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM household_vacation_members WHERE household_id = $1`, hid).Scan(&memberships); err != nil {
		s.t.Fatalf("count memberships: %v", err)
	}
	return vacations, memberships
}

// TestAPI_VacationLastMemberRemoved: removing a vacation's last member through
// the family-member route leaves the vacation listed with member_ids [], never
// null, on the wire.
func TestAPI_VacationLastMemberRemoved(t *testing.T) {
	s := newTestServer(t)
	owner := s.signUp("vaclast")
	hid, m := vacationHousehold(t, s, owner, "Last member removed", "Sam")
	hp := "/api/v1/households/" + hid.String()
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format(time.DateOnly) }

	var created vacationWire
	s.expect(http.StatusCreated, "POST", hp+"/vacations", owner.AccessToken,
		map[string]any{"start_date": day(2), "end_date": day(3), "member_ids": m}, &created)
	s.expect(http.StatusNoContent, "DELETE", hp+"/family-members/"+m[0].String(), owner.AccessToken, nil, nil)

	var raw struct {
		Items []map[string]any `json:"items"`
	}
	s.expect(http.StatusOK, "GET", hp+"/vacations", owner.AccessToken, nil, &raw)
	if len(raw.Items) != 1 || raw.Items[0]["id"] != created.ID.String() {
		t.Fatalf("list after the last member left: %+v, want the vacation still listed", raw.Items)
	}
	ids, present := raw.Items[0]["member_ids"]
	if arr, ok := ids.([]any); !present || !ok || len(arr) != 0 {
		t.Errorf("member_ids on the wire: %#v, want []", ids)
	}
}

// TestAPI_VacationStranger: another admin's household is invisible. A vacation
// is seeded under the owner's household with members; a login that is not a
// member gets 404 on the list and on a delete of that vacation id, and the
// owner then still sees the same vacation with the same members.
func TestAPI_VacationStranger(t *testing.T) {
	s := newTestServer(t)
	owner, stranger := s.signUp("vacowner"), s.signUp("vacoutsider")
	hid, m := vacationHousehold(t, s, owner, "Seeded vacations", "Ann", "Ben")
	hp := "/api/v1/households/" + hid.String()
	ctx := context.Background()

	vid := uuid.New()
	if _, err := s.pool.Exec(ctx, `INSERT INTO household_vacations (id, household_id, start_date, end_date) VALUES ($1, $2, CURRENT_DATE + 2, CURRENT_DATE + 4)`, vid, hid); err != nil {
		t.Fatalf("seed vacation: %v", err)
	}
	for _, id := range m {
		if _, err := s.pool.Exec(ctx, `INSERT INTO household_vacation_members (household_id, vacation_id, member_id) VALUES ($1, $2, $3)`, hid, vid, id); err != nil {
			t.Fatalf("seed vacation member: %v", err)
		}
	}

	var e apiError
	if got := s.do("GET", hp+"/vacations", stranger.AccessToken, nil, &e); got != http.StatusNotFound || e.Error.Code != "not_found" {
		t.Errorf("stranger list: %d %q, want 404 not_found", got, e.Error.Code)
	}
	e = apiError{}
	if got := s.do("DELETE", hp+"/vacations/"+vid.String(), stranger.AccessToken, nil, &e); got != http.StatusNotFound || e.Error.Code != "not_found" {
		t.Errorf("stranger delete: %d %q, want 404 not_found", got, e.Error.Code)
	}

	var list vacationList
	s.expect(http.StatusOK, "GET", hp+"/vacations", owner.AccessToken, nil, &list)
	if len(list.Items) != 1 || list.Items[0].ID != vid || !reflect.DeepEqual(sortedIDs(list.Items[0].MemberIDs), sortedIDs(m)) {
		t.Fatalf("owner's list after the stranger's attempts: %+v, want the seeded vacation with %v", list.Items, m)
	}
}

// TestAPI_VacationCreateBodyAfterGate: the caller is authorized before the
// body is judged. An outsider (404), a non-admin (403) and a caller with no or
// a wrong admin PIN (403) get that answer whatever the body is: malformed
// JSON, wrong types, unknown fields, a wrong content type, a member id that is
// not UUID syntax. No row changes. An authorized admin gets the body's own
// error: a malformed member id is 422 naming member_ids, an empty list is 422
// naming member_ids, an impossible date is 422 naming start_date, and a
// well-formed unknown id is 404.
func TestAPI_VacationCreateBodyAfterGate(t *testing.T) {
	s := newTestServer(t)
	owner, outsider := s.signUp("vacgate"), s.signUp("vacgateout")
	hid, m := vacationHousehold(t, s, owner, "Gate before body", "Sam")
	hp := "/api/v1/households/" + hid.String()
	ctx := context.Background()
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format(time.DateOnly) }
	good := fmt.Sprintf(`{"start_date":%q,"end_date":%q,"member_ids":[%q]}`, day(2), day(3), m[0])
	bodies := []struct{ label, contentType, body string }{
		{"malformed JSON", "application/json", `{"start_date":`},
		{"empty body", "application/json", ``},
		{"trailing data", "application/json", good + ` {}`},
		{"wrong types", "application/json", `{"start_date":5,"end_date":true,"member_ids":"sam"}`},
		{"unknown field", "application/json", `{"start_date":"x","note":"beach"}`},
		{"member id not a UUID", "application/json", `{"start_date":"` + day(2) + `","end_date":"` + day(3) + `","member_ids":["not-a-uuid"]}`},
		{"wrong content type", "text/plain", good},
		{"no content type", "", good},
	}
	check := func(label string, want int, wantCode, token string, headers map[string]string, contentType, body string) {
		t.Helper()
		v0, m0 := s.vacationRows(hid)
		status, e := s.rawDo("POST", hp+"/vacations", token, contentType, headers, body)
		if status != want || e.Error.Code != wantCode {
			t.Errorf("%s: %d %q, want %d %q", label, status, e.Error.Code, want, wantCode)
		}
		if v1, m1 := s.vacationRows(hid); v1 != v0 || m1 != m0 {
			t.Errorf("%s: rows changed %d/%d -> %d/%d", label, v0, m0, v1, m1)
		}
	}

	for _, b := range bodies {
		check("outsider, "+b.label, http.StatusNotFound, "not_found", outsider.AccessToken, nil, b.contentType, b.body)
	}

	// A non-admin member of the household is 403 whatever the body is.
	setRole := func(role string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE household_members SET role = $3 WHERE household_id = $1 AND user_id = $2`, hid, owner.User.ID, role); err != nil {
			t.Fatalf("set role %s: %v", role, err)
		}
	}
	setRole("member")
	t.Cleanup(func() { setRole("admin") })
	for _, b := range bodies {
		check("non-admin, "+b.label, http.StatusForbidden, "forbidden", owner.AccessToken, nil, b.contentType, b.body)
	}
	setRole("admin")

	// With an admin PIN set, a missing or wrong PIN is 403 whatever the body is.
	s.expect(http.StatusOK, "PUT", hp+"/admin-pin", owner.AccessToken, map[string]string{"pin": "4321"}, nil)
	for _, b := range bodies {
		check("no PIN, "+b.label, http.StatusForbidden, "admin_pin_required", owner.AccessToken, nil, b.contentType, b.body)
		check("wrong PIN, "+b.label, http.StatusForbidden, "wrong_pin", owner.AccessToken, map[string]string{"X-Admin-PIN": "9999"}, b.contentType, b.body)
	}

	// The admin, with the PIN, gets the body's own error.
	pin := map[string]string{"X-Admin-PIN": "4321"}
	dates := `"start_date":"` + day(2) + `","end_date":"` + day(3) + `"`
	for _, c := range []struct {
		label, body string
		status      int
		code        string
		field       string
	}{
		{"malformed member id", `{` + dates + `,"member_ids":["not-a-uuid"]}`, http.StatusUnprocessableEntity, "validation_failed", "member_ids"},
		{"valid id next to a malformed one", fmt.Sprintf(`{`+dates+`,"member_ids":[%q,"123"]}`, m[0]), http.StatusUnprocessableEntity, "validation_failed", "member_ids"},
		{"impossible start date", fmt.Sprintf(`{"start_date":"2028-02-30","end_date":%q,"member_ids":[%q]}`, day(3), m[0]), http.StatusUnprocessableEntity, "validation_failed", "start_date"},
		{"empty member list", `{` + dates + `,"member_ids":[]}`, http.StatusUnprocessableEntity, "validation_failed", "member_ids"},
		{"well-formed unknown member id", fmt.Sprintf(`{`+dates+`,"member_ids":[%q]}`, uuid.New()), http.StatusNotFound, "not_found", ""},
	} {
		v0, m0 := s.vacationRows(hid)
		status, e := s.rawDo("POST", hp+"/vacations", owner.AccessToken, "application/json", pin, c.body)
		if status != c.status || e.Error.Code != c.code {
			t.Errorf("%s: %d %q, want %d %q", c.label, status, e.Error.Code, c.status, c.code)
		}
		if c.field != "" && e.Error.Fields[c.field] == "" {
			t.Errorf("%s: no message on fields.%s: %+v", c.label, c.field, e.Error.Fields)
		}
		if c.field == "" && len(e.Error.Fields) != 0 {
			t.Errorf("%s: unexpected fields %+v", c.label, e.Error.Fields)
		}
		if v1, m1 := s.vacationRows(hid); v1 != v0 || m1 != m0 {
			t.Errorf("%s: rows changed %d/%d -> %d/%d", c.label, v0, m0, v1, m1)
		}
	}
	// The good body still creates one.
	if status, _ := s.rawDo("POST", hp+"/vacations", owner.AccessToken, "application/json", pin, good); status != http.StatusCreated {
		t.Errorf("good body: %d, want 201", status)
	}
}

// TestAPI_VacationPINRateLimit proves all three vacation routes share the
// PIN rate limiter, GET included. With a budget of 2 per login: each verb is
// limited on its own (the third request on a route is 429 rate_limited and
// runs nothing, each route on a fresh login), and the budget is shared, so
// the list is 429 once other PIN-limited requests of the same login (a
// vacation POST and DELETE, or quest-schedule reads) spent it.
func TestAPI_VacationPINRateLimit(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping integration test")
	}
	pool, err := testnet.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	q := db.New(pool)
	mail := &mailbox{text: map[string]string{}}
	authSvc := app.NewAuthService(q, pool, mail, app.AuthServiceConfig{
		JWTSecret: secret, AccessExpiry: 15 * time.Minute, RefreshExpiry: 24 * time.Hour,
		BCryptCost: 4, PasswordMinLen: 8, AppBaseURL: "http://chorus.test", AppName: "QuestParty",
	})
	cleanupAuthEmail(t, authSvc)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	const budget = 2
	handler := internalhttp.NewRouter(ctx, internalhttp.RouterConfig{
		Queries: q, Pool: pool, AuthSvc: authSvc,
		UserSvc:      app.NewUserService(q),
		HouseholdSvc: app.NewHouseholdService(q, pool),
		FamilySvc:    app.NewFamilyService(q, pool, 4),
		JWTSecret:    secret,
		PINRateLimit: budget,
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	ts := &testServer{t: t, srv: srv, mail: mail, pool: pool}

	household := func(who string) (tokens, string, uuid.UUID) {
		t.Helper()
		u := ts.signUp(who)
		var h struct{ ID uuid.UUID }
		ts.expect(http.StatusCreated, "POST", "/api/v1/households", u.AccessToken,
			map[string]string{"name": who + " home", "timezone": "UTC"}, &h)
		ts.deleteHouseholdAfter(h.ID)
		return u, "/api/v1/households/" + h.ID.String(), h.ID
	}
	vacations := func(h uuid.UUID) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM household_vacations WHERE household_id = $1`, h).Scan(&n); err != nil {
			t.Fatalf("count vacations: %v", err)
		}
		return n
	}
	spent := func(label string, status int, method, path, token string, b any) {
		t.Helper()
		var e apiError
		if got := ts.do(method, path, token, b, &e); got != status {
			t.Fatalf("%s: status %d, want %d (%+v)", label, got, status, e)
		}
		if status == http.StatusTooManyRequests && e.Error.Code != "rate_limited" {
			t.Errorf("%s: code %q, want rate_limited", label, e.Error.Code)
		}
	}
	start, end := time.Now().UTC().AddDate(0, 0, 2).Format(time.DateOnly), time.Now().UTC().AddDate(0, 0, 3).Format(time.DateOnly)

	// List: two reads spend the budget, the third is 429.
	u, hp, _ := household("vacrllist")
	spent("list 1", http.StatusOK, "GET", hp+"/vacations", u.AccessToken, nil)
	spent("list 2", http.StatusOK, "GET", hp+"/vacations", u.AccessToken, nil)
	spent("list 3", http.StatusTooManyRequests, "GET", hp+"/vacations", u.AccessToken, nil)

	// Delete: two deletes of an unknown id, the third is 429.
	u, hp, _ = household("vacrldelete")
	spent("delete 1", http.StatusNotFound, "DELETE", hp+"/vacations/"+uuid.NewString(), u.AccessToken, nil)
	spent("delete 2", http.StatusNotFound, "DELETE", hp+"/vacations/"+uuid.NewString(), u.AccessToken, nil)
	spent("delete 3", http.StatusTooManyRequests, "DELETE", hp+"/vacations/"+uuid.NewString(), u.AccessToken, nil)

	// Create: the member create and one vacation spend the budget, and a
	// second, valid vacation is 429 and writes nothing.
	u, hp, hid := household("vacrlcreate")
	var m struct{ ID uuid.UUID }
	ts.expect(http.StatusCreated, "POST", hp+"/family-members", u.AccessToken, map[string]string{"name": "Sam"}, &m)
	req := map[string]any{"start_date": start, "end_date": end, "member_ids": []uuid.UUID{m.ID}}
	spent("create 1", http.StatusCreated, "POST", hp+"/vacations", u.AccessToken, req)
	spent("create 2", http.StatusTooManyRequests, "POST", hp+"/vacations", u.AccessToken, req)
	if n := vacations(hid); n != 1 {
		t.Fatalf("vacations after the refused create: %d, want 1", n)
	}

	// One login, one budget: other PIN-limited requests spend it and the
	// list, which never ran before, is 429.
	u, hp, hid = household("vacrlshared")
	spent("shared delete", http.StatusNotFound, "DELETE", hp+"/vacations/"+uuid.NewString(), u.AccessToken, nil)
	spent("shared create", http.StatusNotFound, "POST", hp+"/vacations", u.AccessToken,
		map[string]any{"start_date": start, "end_date": end, "member_ids": []uuid.UUID{uuid.New()}})
	spent("shared list", http.StatusTooManyRequests, "GET", hp+"/vacations", u.AccessToken, nil)

	u, hp, _ = household("vacrlsched")
	spent("schedule list", http.StatusOK, "GET", hp+"/quest-schedules", u.AccessToken, nil)
	spent("schedule delete", http.StatusNotFound, "DELETE", hp+"/quest-schedules/"+uuid.NewString(), u.AccessToken, nil)
	spent("list after schedule routes", http.StatusTooManyRequests, "GET", hp+"/vacations", u.AccessToken, nil)
	if n := vacations(hid); n != 0 {
		t.Fatalf("vacations after the refused requests: %d, want 0", n)
	}
}
