package http_test

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The required-ness tie. A request key is "required" (contract:"required",
// published as API_REQUIRED) when the server refuses a body lacking it on
// every route that decodes its type and in every user state. HOW it refuses
// is not part of the mark: each route, state variant and key declares its own
// answer here (a 422 naming the key, or a named status and error code), and
// TestRequestRequired (integration) drives the real server to prove every
// declaration. The pure functions below judge one answer, check the marks
// against the declarations, and check the declarations against the generated
// contract, so each can fail without a database.

// rejection is the one answer a server must give to a body lacking a key it
// refuses: a status, an error code and, for a 422, the field it names.
type rejection struct {
	status int
	code   string
	field  string // a 422 names this field; "" for any other status
}

// expect is what dropping one key must do. A nil rej means the absence is
// accepted: the route still answers 2xx. with names keys dropped together
// with the probed one (a start date and its end date).
type expect struct {
	rej  *rejection
	with []string
}

func acc() expect { return expect{} }

// r422 is a 422 validation_failed naming field.
func r422(field string) expect {
	return expect{rej: &rejection{http.StatusUnprocessableEntity, "validation_failed", field}}
}

// rs is a refusal by status and error code, naming no field.
func rs(status int, code string) expect { return expect{rej: &rejection{status: status, code: code}} }

// requiredDecl declares, for one route and one user state (variant), the
// answer to dropping each key of the route's request type from a baseline
// body the server accepts. keys holds every key of the baseline body.
type requiredDecl struct {
	route   string
	variant string
	keys    map[string]expect
}

func (d requiredDecl) id() string { return d.route + " | " + d.variant }

const (
	routeBase  = "/api/v1/households/{householdID}"
	memberBase = routeBase + "/family-members/{memberID}"
	questBase  = routeBase + "/quests/{questID}"
)

func d(route, variant string, keys map[string]expect) requiredDecl {
	return requiredDecl{route: route, variant: variant, keys: keys}
}

// questKeys are the keys of a plain questRequest body: only the name is
// refused; every other key has a default.
func questKeys() map[string]expect {
	return map[string]expect{"name": r422("name"), "points": acc(), "repeat_days": acc(), "notes": acc(),
		"shareable": acc(), "teamwork_bonus": acc(), "streak_bonus": acc(), "min_age": acc(), "max_age": acc(),
		"for_member_id": acc()}
}

// questEventKeys are the keys of a special-event questRequest body: an end
// date alone is fine, a start date dropped from a window is refused, and a
// window dropped whole makes a normal quest.
func questEventKeys() map[string]expect {
	return map[string]expect{"name": r422("name"), "event_start_date": r422("event_start_date"), "event_end_date": acc()}
}

// questStartOnlyKeys are the keys of a one-day event body: without its start
// date the body is a normal quest, which is accepted.
func questStartOnlyKeys() map[string]expect {
	return map[string]expect{"name": r422("name"), "event_start_date": acc()}
}

func questDecls(route string) []requiredDecl {
	return []requiredDecl{d(route, "plain", questKeys()), d(route, "event window", questEventKeys()),
		d(route, "one-day event", questStartOnlyKeys())}
}

// requiredDecls is the declared answer for every route that has a request
// type with keys, one entry per state variant.
var requiredDecls = slices.Concat([]requiredDecl{
	d("POST /api/v1/auth/forgot-password", "registered email", map[string]expect{"email": acc()}),
	d("POST /api/v1/auth/google", "valid id token", map[string]expect{"id_token": r422("id_token"), "device_name": acc(), "timezone": acc()}),
	d("POST /api/v1/auth/login", "password account", map[string]expect{
		"email": rs(401, "invalid_credentials"), "password": rs(401, "invalid_credentials"), "device_name": acc()}),
	d("POST /api/v1/auth/refresh", "live refresh token", map[string]expect{
		"refresh_token": rs(401, "invalid_refresh_token"), "device_name": acc()}),
	d("POST /api/v1/auth/register", "new account", map[string]expect{
		"email": r422("email"), "password": r422("password"), "display_name": r422("display_name"), "timezone": acc()}),
	d("POST /api/v1/auth/reset-password", "mailed token", map[string]expect{
		"token": rs(400, "invalid_token"), "password": r422("password")}),
	d("POST /api/v1/auth/verify-email", "mailed token", map[string]expect{
		"token": rs(400, "invalid_token"), "device_name": acc()}),
	d("POST /api/v1/households", "signed in", map[string]expect{"name": r422("name"), "timezone": acc()}),
	d("POST "+routeBase+"/admin-pin/verify", "admin pin set", map[string]expect{"pin": rs(403, "wrong_pin")}),
	d("POST "+routeBase+"/combos", "two quests", map[string]expect{
		"name": r422("name"), "bonus_points": r422("bonus_points"), "quest_ids": r422("quest_ids")}),
	d("POST "+routeBase+"/family-members", "signed in", map[string]expect{"name": r422("name"), "pin": acc()}),
	d("POST "+memberBase+"/points-adjustments", "member", map[string]expect{"points": r422("points"), "reason": acc()}),
	d("POST "+memberBase+"/verify", "member without a PIN", map[string]expect{"pin": acc()}),
	d("POST "+memberBase+"/verify", "member with a PIN", map[string]expect{"pin": rs(403, "wrong_pin")}),
	d("POST "+routeBase+"/quest-schedules", "quest and member", map[string]expect{
		"quest_id": rs(404, "not_found"), "member_id": rs(404, "not_found"), "date": r422("date"), "repeat": acc()}),
	d("POST "+routeBase+"/quests/from-library", "library quest", map[string]expect{"library_id": r422("library_id")}),
	d("POST "+questBase+"/accept", "available quest", map[string]expect{"member_id": r422("member_id"), "pin": acc()}),
	d("POST "+questBase+"/abandon", "accepted quest", map[string]expect{"member_id": r422("member_id"), "pin": acc()}),
	d("POST "+questBase+"/done", "accepted quest", map[string]expect{"member_id": r422("member_id"), "pin": acc()}),
	d("POST "+questBase+"/share", "shareable accepted quest", map[string]expect{
		"member_id": r422("member_id"), "pin": acc(), "target_member_id": r422("target_member_id"), "target_pin": acc()}),
	d("POST "+routeBase+"/rewards", "signed in", map[string]expect{"description": r422("description"), "cost": r422("cost")}),
	d("POST "+routeBase+"/rewards/from-library", "library reward", map[string]expect{"library_id": r422("library_id")}),
	d("POST "+routeBase+"/rewards/{rewardID}/redeem", "free reward", map[string]expect{"member_id": r422("member_id"), "pin": acc()}),
	d("POST "+routeBase+"/vacations", "member", map[string]expect{
		"start_date": r422("start_date"), "end_date": r422("end_date"), "member_ids": r422("member_ids")}),
	d("POST /api/v1/me/google-calendar/connect", "calendar enabled", map[string]expect{
		"code": rs(400, "google_calendar_failed"), "platform": acc()}),
	d("POST /api/v1/me/password", "password account", map[string]expect{
		"current_password": rs(401, "invalid_credentials"), "new_password": r422("new_password")}),
	d("PUT /api/v1/me", "signed in", map[string]expect{"display_name": r422("display_name")}),
	d("DELETE /api/v1/me", "password account", map[string]expect{"password": rs(401, "invalid_credentials"), "email": acc()}),
	d("DELETE /api/v1/me", "Google-only account", map[string]expect{"password": acc(), "email": r422("email")}),
	d("PUT "+routeBase, "admin", map[string]expect{"name": r422("name"), "timezone": acc()}),
	d("PUT "+routeBase+"/admin-pin", "no admin pin yet", map[string]expect{"pin": r422("pin")}),
	d("PUT "+routeBase+"/calendar", "connected calendar", map[string]expect{"calendar_id": r422("calendar_id")}),
	d("PUT "+routeBase+"/calendar/entries/{eventID}/tags", "tagged entry", map[string]expect{"tags": acc()}),
	d("PUT "+routeBase+"/combos/{comboID}", "two quests", map[string]expect{
		"name": r422("name"), "bonus_points": r422("bonus_points"), "quest_ids": r422("quest_ids")}),
	d("PUT "+memberBase, "member", map[string]expect{"name": r422("name")}),
	d("PUT "+memberBase+"/avatar", "set an avatar", map[string]expect{"buddy": r422("buddy"), "color": r422("color")}),
	d("PUT "+memberBase+"/avatar", "clear the avatar", map[string]expect{"buddy": acc(), "color": acc()}),
	d("PUT "+memberBase+"/birthday", "member", map[string]expect{"birthday": acc()}),
	d("PUT "+memberBase+"/pin", "member", map[string]expect{"pin": r422("pin")}),
	d("PUT "+routeBase+"/rewards/{rewardID}", "reward", map[string]expect{"description": r422("description"), "cost": r422("cost")}),
	d("PUT "+routeBase+"/word-of-the-day", "enabled for a kid", map[string]expect{
		"enabled": acc(), "member_ids": r422("member_ids"), "points": acc(), "streak_bonus": acc()}),
	d("PUT "+routeBase+"/word-of-the-day", "disabled", map[string]expect{
		"enabled": acc(), "member_ids": acc(), "points": acc(), "streak_bonus": acc()}),
}, questDecls("POST "+routeBase+"/quests"), questDecls("PUT "+questBase))

// requiredProblem judges the server's answer to a body with key dropped, the
// baseline being accepted: status, error code and the 422's field map are
// the response's. A key declared accepted must answer 2xx: a refusal of any
// status (a 401, 403, 400, 404 or a 422) is a problem. A key declared
// rejected must answer exactly the declared status and code and, for a 422,
// name the declared field; an acceptance or any other refusal is a problem.
// "" is none.
func requiredProblem(label string, want *rejection, status int, code string, fields map[string]string) string {
	success := status >= 200 && status <= 299
	if want == nil {
		if success {
			return ""
		}
		return fmt.Sprintf("%s is declared accepted but its absence was refused with status %d code %q fields %v", label, status, code, fields)
	}
	switch {
	case success:
		return fmt.Sprintf("%s is declared rejected (%d %s) but its absence was accepted with status %d", label, want.status, want.code, status)
	case status != want.status:
		return fmt.Sprintf("%s is declared rejected with status %d but answered %d code %q", label, want.status, status, code)
	case code != want.code:
		return fmt.Sprintf("%s is declared rejected with code %q but answered status %d code %q", label, want.code, status, code)
	}
	if want.field != "" {
		if _, ok := fields[want.field]; !ok {
			return fmt.Sprintf("%s is declared rejected naming field %q but the 422 names %v", label, want.field, fields)
		}
	}
	return ""
}

// baselineProblem judges the answer to a baseline body: it must be a 2xx. A
// 404 is a problem like any refusal: a case decided by a route that is not
// served proves nothing.
func baselineProblem(label string, status int, code string) string {
	if status >= 200 && status <= 299 {
		return ""
	}
	return fmt.Sprintf("%s: the baseline body was refused with status %d code %q, so no key could be probed", label, status, code)
}

// markProblems checks the published marks (type -> required keys) against the
// declarations. typeOf maps a route to its request type. For each type, a key
// is marked when and only when every route and variant that decodes the type
// declares a rejection of it: a marked key must be probed, and rejected, in
// every variant of every route of its type; an unmarked key must be accepted
// by at least one variant.
func markProblems(required map[string][]string, typeOf map[string]string, decls []requiredDecl) []string {
	var out []string
	byType := map[string][]requiredDecl{}
	for _, dl := range decls {
		typ, ok := typeOf[dl.route]
		if !ok {
			out = append(out, fmt.Sprintf("%s has no request type", dl.id()))
			continue
		}
		byType[typ] = append(byType[typ], dl)
	}
	for _, typ := range slices.Sorted(maps.Keys(byType)) {
		keys := map[string]bool{}
		for _, dl := range byType[typ] {
			for k := range dl.keys {
				keys[k] = true
			}
		}
		marked := required[typ]
		for _, k := range marked {
			if !keys[k] {
				out = append(out, fmt.Sprintf("%s.%s is marked required but no declaration probes it", typ, k))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			isMarked := slices.Contains(marked, k)
			rejecting, total := 0, 0
			for _, dl := range byType[typ] {
				e, probed := dl.keys[k]
				switch {
				case !probed && isMarked:
					out = append(out, fmt.Sprintf("%s.%s is marked required but %s does not probe it", typ, k, dl.id()))
				case !probed:
				case e.rej == nil && isMarked:
					out = append(out, fmt.Sprintf("%s.%s is marked required but %s accepts its absence", typ, k, dl.id()))
				default:
					total++
					if e.rej != nil {
						rejecting++
					}
				}
			}
			if !isMarked && total > 0 && rejecting == total {
				out = append(out, fmt.Sprintf("%s.%s is not marked required but every variant (%d) rejects its absence", typ, k, total))
			}
		}
	}
	return out
}

// caseSetProblems checks the declarations against the generated routes:
// routes maps each route to its request type ("" for none) and types each
// type's keys. Every route whose request type has keys must have at least one
// declaration, a declaration must name such a route, its keys must be keys of
// the type, and the keys the declarations of a route probe together must be
// exactly the type's keys. A (route, variant) pair is declared once.
func caseSetProblems(routes map[string]string, types map[string][]string, decls []requiredDecl) []string {
	var out []string
	seen := map[string]bool{}
	probed := map[string]map[string]bool{}
	for _, dl := range decls {
		if seen[dl.id()] {
			out = append(out, fmt.Sprintf("%s is declared twice", dl.id()))
		}
		seen[dl.id()] = true
		typ := routes[dl.route]
		if typ == "" || len(types[typ]) == 0 {
			out = append(out, fmt.Sprintf("%s is not a route with a request type that has keys", dl.id()))
			continue
		}
		if probed[dl.route] == nil {
			probed[dl.route] = map[string]bool{}
		}
		if len(dl.keys) == 0 {
			out = append(out, fmt.Sprintf("%s probes no key", dl.id()))
		}
		for k := range dl.keys {
			if !slices.Contains(types[typ], k) {
				out = append(out, fmt.Sprintf("%s probes %q, which %s does not have", dl.id(), k, typ))
			}
			probed[dl.route][k] = true
		}
	}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		typ := routes[route]
		if typ == "" || len(types[typ]) == 0 {
			continue
		}
		if probed[route] == nil {
			out = append(out, fmt.Sprintf("%s (%s) has no declaration", route, typ))
			continue
		}
		for _, k := range types[typ] {
			if !probed[route][k] {
				out = append(out, fmt.Sprintf("%s: no variant probes %s.%s", route, typ, k))
			}
		}
	}
	return out
}

var (
	apiRouteLine   = regexp.MustCompile(`^\s*"([A-Z]+ /[^"]*)": \{"request":(null|"@([^"]+)")`)
	apiAnyTypeLine = regexp.MustCompile(`^\s*"([^"]+)": (\{.*\}),?$`)
	apiTypeKey     = regexp.MustCompile(`"([a-z_]+)\??":"`)
	apiRequiredRow = regexp.MustCompile(`^\s*"(\w+)": \[(.*)\],?$`)
	quotedKey      = regexp.MustCompile(`"([a-z_]+)"`)
)

// exportBody returns the lines of one export of a generated contract, or an
// error when the contract has no such export.
func exportBody(src, name string) ([]string, error) {
	_, rest, ok := strings.Cut(src, "export const "+name+" = {")
	if !ok {
		return nil, fmt.Errorf("no %s in the contract", name)
	}
	rest, _, _ = strings.Cut(rest, "\n};")
	return strings.Split(rest, "\n"), nil
}

// routeRequestTypes reads API_ROUTES: each route's request type, "" when the
// route has none.
func routeRequestTypes(src string) (map[string]string, error) {
	lines, err := exportBody(src, "API_ROUTES")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range lines {
		if m := apiRouteLine.FindStringSubmatch(line); m != nil {
			out[m[1]] = m[3]
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("API_ROUTES has no routes")
	}
	return out, nil
}

// publishedTypeKeys reads API_TYPES: each type's keys, an optional key's
// trailing ? dropped.
func publishedTypeKeys(src string) (map[string][]string, error) {
	lines, err := exportBody(src, "API_TYPES")
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, line := range lines {
		m := apiAnyTypeLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		keys := []string{}
		for _, f := range apiTypeKey.FindAllStringSubmatch(m[2], -1) {
			keys = append(keys, f[1])
		}
		out[m[1]] = keys
	}
	return out, nil
}

// publishedRequired reads API_REQUIRED: each request type's required keys. A
// type with none is present with an empty list.
func publishedRequired(src string) (map[string][]string, error) {
	lines, err := exportBody(src, "API_REQUIRED")
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, line := range lines {
		m := apiRequiredRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		keys := []string{}
		for _, k := range quotedKey.FindAllStringSubmatch(m[2], -1) {
			keys = append(keys, k[1])
		}
		out[m[1]] = keys
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("API_REQUIRED has no types")
	}
	return out, nil
}

// readContract reads the three exports the tie needs from the real contract.
func readContract(t *testing.T) (routes map[string]string, types, required map[string][]string) {
	t.Helper()
	src, err := os.ReadFile(contractModule)
	if err != nil {
		t.Fatal(err)
	}
	if routes, err = routeRequestTypes(string(src)); err != nil {
		t.Fatal(err)
	}
	if types, err = publishedTypeKeys(string(src)); err != nil {
		t.Fatal(err)
	}
	if required, err = publishedRequired(string(src)); err != nil {
		t.Fatal(err)
	}
	return routes, types, required
}

// TestRequiredDeclarations is the database-free half of the tie: the real
// declarations cover exactly the real generated routes and types, and agree
// with the published marks.
func TestRequiredDeclarations(t *testing.T) {
	routes, types, required := readContract(t)
	for _, p := range caseSetProblems(routes, types, requiredDecls) {
		t.Error(p)
	}
	for _, p := range markProblems(required, routes, requiredDecls) {
		t.Error(p)
	}
}

func TestRequiredProblem(t *testing.T) {
	r422name := &rejection{422, "validation_failed", "name"}
	login := &rejection{401, "invalid_credentials", ""}
	for _, tc := range []struct {
		label  string
		want   *rejection
		status int
		code   string
		fields map[string]string
		out    string // "" is no problem
	}{
		{"422 naming the key", r422name, 422, "validation_failed", map[string]string{"name": "is required"}, ""},
		{"422 naming the key beside another", r422name, 422, "validation_failed", map[string]string{"name": "x", "pin": "y"}, ""},
		{"422 naming another field", r422name, 422, "validation_failed", map[string]string{"pin": "y"}, "names map[pin:y]"},
		{"422 with no fields", r422name, 422, "validation_failed", nil, "names map[]"},
		{"a different 4xx", r422name, 400, "bad_request", nil, "status 422 but answered 400"},
		{"a 404 for a 422", r422name, 404, "not_found", nil, "answered 404"},
		{"422 with another code", r422name, 422, "insufficient_points", map[string]string{"name": "x"}, `code "validation_failed"`},
		{"named status and code", login, 401, "invalid_credentials", nil, ""},
		{"named status, other code", login, 401, "unauthenticated", nil, `code "invalid_credentials"`},
		{"named code, other status", login, 403, "invalid_credentials", nil, "status 401"},
		{"accepted where rejection declared", r422name, 200, "", nil, "was accepted"},
		{"created where rejection declared", login, 201, "", nil, "was accepted"},
		{"accepted as declared", nil, 200, "", nil, ""},
		{"no content as declared", nil, 204, "", nil, ""},
		{"422 where acceptance declared", nil, 422, "validation_failed", map[string]string{"name": "x"}, "declared accepted"},
		{"401 where acceptance declared", nil, 401, "invalid_credentials", nil, "declared accepted"},
		{"403 where acceptance declared", nil, 403, "wrong_pin", nil, "declared accepted"},
		{"400 where acceptance declared", nil, 400, "invalid_token", nil, "declared accepted"},
		{"404 where acceptance declared", nil, 404, "not_found", nil, "declared accepted"},
		{"500 where acceptance declared", nil, 500, "internal_error", nil, "declared accepted"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got := requiredProblem("t.k", tc.want, tc.status, tc.code, tc.fields)
			switch {
			case tc.out == "" && got != "":
				t.Fatalf("unexpected problem: %s", got)
			case tc.out != "" && !strings.Contains(got, tc.out):
				t.Fatalf("problem %q does not contain %q", got, tc.out)
			}
		})
	}
	for status, bad := range map[int]bool{200: false, 201: false, 204: false, 400: true, 401: true, 403: true, 404: true, 422: true, 500: true} {
		if got := baselineProblem("r", status, "c") != ""; got != bad {
			t.Errorf("baseline status %d: problem %v, want %v", status, got, bad)
		}
	}
}

func TestMarkProblems(t *testing.T) {
	typeOf := map[string]string{"POST /a": "aRequest", "PUT /a": "aRequest"}
	two := []requiredDecl{
		d("POST /a", "v", map[string]expect{"k": r422("k"), "o": acc()}),
		d("PUT /a", "v", map[string]expect{"k": rs(404, "not_found"), "o": acc()}),
	}
	for _, tc := range []struct {
		label    string
		required map[string][]string
		decls    []requiredDecl
		out      string // "" is clean
	}{
		{"consistent", map[string][]string{"aRequest": {"k"}}, two, ""},
		{"marked key one variant accepts", map[string][]string{"aRequest": {"k", "o"}}, two, "accepts its absence"},
		{"marked key a route accepts", map[string][]string{"aRequest": {"k"}}, []requiredDecl{
			d("POST /a", "v", map[string]expect{"k": r422("k")}), d("PUT /a", "v", map[string]expect{"k": acc()})}, "accepts its absence"},
		{"unmarked key every variant rejects", map[string][]string{"aRequest": {}}, two, "every variant (2) rejects"},
		{"marked key a variant does not probe", map[string][]string{"aRequest": {"k"}}, []requiredDecl{
			d("POST /a", "v", map[string]expect{"k": r422("k")}), d("POST /a", "w", map[string]expect{"o": acc()})}, "does not probe it"},
		{"mark nothing probes", map[string][]string{"aRequest": {"k", "gone"}}, two, "no declaration probes it"},
		{"unmarked key with a mixed answer", map[string][]string{"aRequest": {}}, []requiredDecl{
			d("POST /a", "x", map[string]expect{"k": r422("k")}), d("POST /a", "y", map[string]expect{"k": acc()})}, ""},
		{"declaration for an unknown route", map[string][]string{}, []requiredDecl{d("GET /nope", "v", nil)}, "has no request type"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got := strings.Join(markProblems(tc.required, typeOf, tc.decls), "\n")
			switch {
			case tc.out == "" && got != "":
				t.Fatalf("unexpected problems: %s", got)
			case tc.out != "" && !strings.Contains(got, tc.out):
				t.Fatalf("problems %q do not contain %q", got, tc.out)
			}
		})
	}
}

func TestCaseSetProblems(t *testing.T) {
	routes := map[string]string{"POST /a": "aRequest", "GET /b": "", "POST /e": "emptyBody"}
	types := map[string][]string{"aRequest": {"k", "o"}, "emptyBody": {}}
	full := []requiredDecl{d("POST /a", "v", map[string]expect{"k": r422("k"), "o": acc()})}
	for _, tc := range []struct {
		label string
		decls []requiredDecl
		out   string
	}{
		{"exact", full, ""},
		{"split across variants", []requiredDecl{
			d("POST /a", "x", map[string]expect{"k": r422("k")}), d("POST /a", "y", map[string]expect{"o": acc()})}, ""},
		{"route without a case", nil, "POST /a (aRequest) has no declaration"},
		{"key no variant probes", []requiredDecl{d("POST /a", "v", map[string]expect{"k": r422("k")})}, "no variant probes aRequest.o"},
		{"key the type lacks", []requiredDecl{d("POST /a", "v", map[string]expect{"k": r422("k"), "o": acc(), "z": acc()})}, `probes "z"`},
		{"case for a route with no request", append([]requiredDecl{d("GET /b", "v", map[string]expect{"k": acc()})}, full...), "GET /b | v is not a route"},
		{"case for a key-less type", append([]requiredDecl{d("POST /e", "v", map[string]expect{"k": acc()})}, full...), "POST /e | v is not a route"},
		{"case for an unknown route", append([]requiredDecl{d("POST /zz", "v", map[string]expect{"k": acc()})}, full...), "POST /zz | v is not a route"},
		{"duplicate variant", append(slices.Clone(full), full...), "declared twice"},
		{"no key probed", append(slices.Clone(full), d("POST /a", "w", nil)), "probes no key"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got := strings.Join(caseSetProblems(routes, types, tc.decls), "\n")
			switch {
			case tc.out == "" && got != "":
				t.Fatalf("unexpected problems: %s", got)
			case tc.out != "" && !strings.Contains(got, tc.out):
				t.Fatalf("problems %q do not contain %q", got, tc.out)
			}
		})
	}
}

func TestPublishedRequired(t *testing.T) {
	routes, types, required := readContract(t)
	if got := required["loginRequest"]; !slices.Equal(got, []string{"email", "password"}) {
		t.Errorf("loginRequest required = %v", got)
	}
	if got, ok := required["deleteAccountRequest"]; !ok || len(got) != 0 {
		t.Errorf("deleteAccountRequest required = %v, %v, want present and empty", got, ok)
	}
	if routes["POST /api/v1/auth/login"] != "loginRequest" || routes["GET /api/v1/me"] != "" {
		t.Errorf("routes read wrong: %q %q", routes["POST /api/v1/auth/login"], routes["GET /api/v1/me"])
	}
	if !slices.Equal(types["loginRequest"], []string{"device_name", "email", "password"}) {
		t.Errorf("loginRequest keys = %v", types["loginRequest"])
	}
	fixture := "export const API_ROUTES = {\n  \"GET /x\": {\"request\":null,\"response\":null},\n  \"POST /x\": {\"request\":\"@xRequest\",\"response\":null},\n};\n" +
		"export const API_TYPES = {\n  \"xRequest\": {\"a_b\":\"string\",\"c?\":\"string\"},\n};\n" +
		"export const API_REQUIRED = {\n  \"xRequest\": [\"a_b\"],\n  \"yRequest\": [],\n};\n"
	if r, err := routeRequestTypes(fixture); err != nil || r["POST /x"] != "xRequest" || r["GET /x"] != "" || len(r) != 2 {
		t.Errorf("fixture routes %v, %v", r, err)
	}
	if k, err := publishedTypeKeys(fixture); err != nil || !slices.Equal(k["xRequest"], []string{"a_b", "c"}) {
		t.Errorf("fixture types %v, %v", k, err)
	}
	if r, err := publishedRequired(fixture); err != nil || !slices.Equal(r["xRequest"], []string{"a_b"}) || len(r["yRequest"]) != 0 || len(r) != 2 {
		t.Errorf("fixture required %v, %v", r, err)
	}
	noRequired := "export const API_FIELDS = [];\nexport const API_TYPES = {\n};\n"
	if _, err := publishedRequired(noRequired); err == nil {
		t.Error("a contract without API_REQUIRED was read")
	}
	if _, err := routeRequestTypes(noRequired); err == nil {
		t.Error("a contract without API_ROUTES was read")
	}
	if _, err := publishedRequired("export const API_REQUIRED = {\n};\n"); err == nil {
		t.Error("an empty API_REQUIRED was read")
	}
}
