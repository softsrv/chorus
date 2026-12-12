package web

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// The family app's request bodies are checked against the generated contract
// (API_ROUTES, API_TYPES, API_REQUIRED): a source check over every call of the
// API helpers in web/app/js, not a JavaScript parser. A body is read when it is
// an object literal, or a conditional (cond ? {...} : {...}) of them. Only an
// object literal's own top-level keys count; a nested object is a value.
// A body the reader cannot resolve (an identifier, a call, a spread, a
// computed key) passes only through browserPayloadUnresolvedBodies.

// bodyBranches reads a body's tokens as the alternatives it can take, each the
// top-level keys of one object literal. ok is false when any alternative
// cannot be read statically.
func (js browserRouteSource) bodyBranches(body []catchToken) (branches [][]string, ok bool) {
	body = unwrapCatchParens(body)
	if len(body) == 0 {
		return nil, false
	}
	if body[0].kind == "{" && catchGroupEnd(body, 0) == len(body)-1 {
		keys, ok := js.objectKeys(body)
		return [][]string{keys}, ok
	}
	question, colon := js.ternary(body)
	if question < 0 {
		return nil, false
	}
	var all [][]string
	for _, branch := range [][]catchToken{body[question+1 : colon], body[colon+1:]} {
		got, ok := js.bodyBranches(branch)
		if !ok {
			return nil, false
		}
		all = append(all, got...)
	}
	return all, true
}

// ternary finds the top-level ? and its matching : in a conditional, skipping
// ?. and ??; it returns -1, -1 when the tokens are not one.
func (js browserRouteSource) ternary(ts []catchToken) (question, colon int) {
	question = -1
	nested := 0
	for i := 0; i < len(ts); i++ {
		switch ts[i].kind {
		case "(", "[", "{":
			end := catchGroupEnd(ts, i)
			if end < 0 {
				return -1, -1
			}
			i = end
		case "?":
			if i+1 < len(ts) && (ts[i+1].kind == "." || ts[i+1].kind == "?") || i > 0 && ts[i-1].kind == "?" {
				continue
			}
			if question < 0 {
				question = i
			} else {
				nested++
			}
		case ":":
			if question < 0 {
				return -1, -1
			}
			if nested == 0 {
				return question, i
			}
			nested--
		}
	}
	return -1, -1
}

// objectKeys reads the top-level keys of an object literal's tokens ({ ... }).
// A spread, computed key, method or any other entry shape is unreadable.
func (js browserRouteSource) objectKeys(obj []catchToken) ([]string, bool) {
	inner := obj[1 : len(obj)-1]
	keys := []string{}
	start := 0
	for i := 0; i <= len(inner); i++ {
		if i < len(inner) {
			switch inner[i].kind {
			case "(", "[", "{":
				end := catchGroupEnd(inner, i)
				if end < 0 {
					return nil, false
				}
				i = end
				continue
			case ",":
			default:
				continue
			}
		}
		entry := inner[start:i]
		start = i + 1
		if len(entry) == 0 { // a trailing comma
			continue
		}
		key := ""
		switch {
		case len(entry) >= 2 && entry[1].kind == ":":
			if quoted, ok := routeQuoted(js.text(entry[:1])); ok {
				key = quoted
			} else if browserAPISelector.MatchString(entry[0].kind) {
				key = entry[0].kind
			}
		case len(entry) == 1 && browserAPISelector.MatchString(entry[0].kind):
			key = entry[0].kind // shorthand
		}
		if key == "" {
			return nil, false
		}
		keys = append(keys, key)
	}
	return keys, true
}

// bodyProblems checks one call's body against its route's request type. It
// reports unresolved when the body cannot be read (then no problem is raised
// here: the exceptions list decides).
func (c apiContract) bodyProblems(js browserRouteSource, call browserCall, prefix string) (problems []string, unresolved bool) {
	hasBody := call.body != nil
	if call.method == "" || !call.pathOK {
		if hasBody {
			problems = append(problems, call.where+": cannot resolve the route of a call that sends a body")
		}
		return problems, false
	}
	shape := call.method + " " + prefix + call.pathname
	route, found := c.routes[shape]
	if !found {
		if hasBody {
			problems = append(problems, call.where+": sends a body to "+shape+", which is not in API_ROUTES")
		}
		return problems, false
	}
	branches := [][]string{{}} // no body is an empty one
	if hasBody {
		var ok bool
		if branches, ok = js.bodyBranches(call.body); !ok {
			return nil, true
		}
	}
	if route.request == "" {
		for _, keys := range branches {
			if len(keys) > 0 {
				problems = append(problems, fmt.Sprintf("%s: %s takes no body but is sent %v", call.where, shape, keys))
				break
			}
		}
		return problems, false
	}
	declared, required := c.types[route.request], c.required[route.request]
	for _, keys := range branches {
		for _, key := range keys {
			if !slices.Contains(declared, key) {
				problems = append(problems, fmt.Sprintf("%s: %s sends %q, which %s does not declare", call.where, shape, key, route.request))
			}
		}
		for _, key := range required {
			if !slices.Contains(keys, key) {
				problems = append(problems, fmt.Sprintf("%s: %s body is missing required %q of %s on one branch", call.where, shape, key, route.request))
			}
		}
	}
	return problems, false
}

// unresolvedSite is one live call whose body cannot be read.
type unresolvedSite struct{ file, text, where string }

// browserPayloadScan checks every API call in files (name -> source) and
// returns the body problems and the unresolved-body sites, in file order.
func browserPayloadScan(files map[string]string, c apiContract, prefix, household string) (problems []string, sites []unresolvedSite) {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		js := newBrowserRouteSource(name, files[name])
		for _, call := range js.calls(household) {
			got, unresolved := c.bodyProblems(js, call, prefix)
			problems = append(problems, got...)
			if unresolved {
				sites = append(sites, unresolvedSite{name, call.text, call.where})
			}
		}
	}
	return problems, sites
}

// browserPayloadException lists one unresolvable body: the file and the exact
// call text it matches, an ordinal when the same text appears more than once in
// the file (1-based; 0 means the text is unique), and why it cannot be read.
type browserPayloadException struct {
	file, call string
	nth        int
	reason     string
}

// browserPayloadUnresolvedCount is the number of call sites the list covers,
// one per entry.
const browserPayloadUnresolvedCount = 13

const (
	bodyFromForm   = "the body is a local built from form fields, not a literal at the call"
	bodyFromHelper = "the body is built by memberBody (store.js), the acting member's id and PIN"
)

var browserPayloadUnresolvedBodies = []browserPayloadException{
	{"app/js/grownups.js", "admin('PUT', hpath(`/combos/${c.id}`), body)", 0, "combo " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/combos'), body)", 0, "combo " + bodyFromForm},
	{"app/js/grownups.js", "admin('PUT', hpath(`/quests/${q.id}`), body)", 0, "quest " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/quests'), body)", 0, "quest " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/quests'), { ...body, for_member_id: id })", 0, "the quest form's local body spread with the target member"},
	{"app/js/grownups.js", "admin('PUT', hpath(`/rewards/${r.id}`), body)", 0, "reward " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/rewards'), body)", 0, "reward " + bodyFromForm},
	{"app/js/tools.js", "ctx.admin('PUT', ctx.hpath('/word-of-the-day'), body)", 0, "word of the day " + bodyFromForm},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/accept`, memberBody(member.id))", 0, "accept " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/done`, memberBody(member.id))", 0, "done " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/abandon`, memberBody(member.id))", 0, "abandon " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/share`, { ...memberBody(member.id), target_member_id: target.id, target_pin: targetPin })", 0, "share spreads " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/rewards/${r.id}/redeem`, memberBody(member.id))", 0, "redeem " + bodyFromHelper},
}

// unresolvedBodyListProblems checks the exceptions against the live unresolved
// sites, one to one: an entry with no site is stale, an entry matching several
// sites is ambiguous, a site no entry matches is unlisted, a blank reason or a
// wrong matched count fails.
func unresolvedBodyListProblems(entries []browserPayloadException, sites []unresolvedSite, wantMatched int) []string {
	var problems []string
	type textKey struct{ file, text string }
	byText := map[textKey][]int{}
	for i, site := range sites {
		k := textKey{site.file, site.text}
		byText[k] = append(byText[k], i)
	}
	claimed := map[int]bool{}
	seen := map[browserPayloadException]bool{}
	matched := 0
	for _, e := range entries {
		label := fmt.Sprintf("exception %s %s", e.file, e.call)
		if strings.TrimSpace(e.reason) == "" {
			problems = append(problems, label+": the reason is blank")
		}
		key := e
		key.reason = ""
		if seen[key] {
			problems = append(problems, label+": listed twice")
			continue
		}
		seen[key] = true
		candidates := byText[textKey{e.file, e.call}]
		switch {
		case e.nth < 0:
			problems = append(problems, label+": nth is negative")
		case len(candidates) == 0 || e.nth > len(candidates):
			problems = append(problems, label+": stale, no unresolved call site matches")
		case e.nth == 0 && len(candidates) > 1:
			problems = append(problems, fmt.Sprintf("%s: ambiguous, it matches %d call sites (set nth)", label, len(candidates)))
			for _, i := range candidates {
				claimed[i] = true // reported once, here
			}
		default:
			site := candidates[0]
			if e.nth > 0 {
				site = candidates[e.nth-1]
			}
			if claimed[site] {
				problems = append(problems, label+": matches a site another entry already covers")
				continue
			}
			claimed[site] = true
			matched++
		}
	}
	for i, site := range sites {
		if !claimed[i] {
			problems = append(problems, fmt.Sprintf("%s: body cannot be read and no exception lists the call %s", site.where, site.text))
		}
	}
	if matched != wantMatched {
		problems = append(problems, fmt.Sprintf("exceptions match %d call sites, want %d", matched, wantMatched))
	}
	return problems
}

func browserPayloadProblems(files map[string]string, c apiContract, prefix, household string, entries []browserPayloadException, wantMatched int) []string {
	problems, sites := browserPayloadScan(files, c, prefix, household)
	return append(problems, unresolvedBodyListProblems(entries, sites, wantMatched)...)
}

func TestBrowserPayloadFields(t *testing.T) {
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := loadAPIContract(string(src))
	if err != nil {
		t.Fatal(err)
	}
	read := func(file string) browserRouteSource {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return newBrowserRouteSource(file, string(data))
	}
	household, err := read("app/js/grownups.js").householdPrefix()
	if err != nil {
		t.Fatal(err)
	}
	prefix, err := read("app/js/api.js").prefix()
	if err != nil {
		t.Fatal(err)
	}
	files, err := servedJSFiles(os.DirFS("."), "app/js")
	if err != nil || len(files) == 0 {
		t.Fatalf("list app/js: %v (%d files)", err, len(files))
	}
	for _, problem := range browserPayloadProblems(files, contract, prefix, household, browserPayloadUnresolvedBodies, browserPayloadUnresolvedCount) {
		t.Error(problem)
	}
}

const payloadFixtureModule = `export const API_ROUTES = {
  "POST /api/v1/households/{householdID}/things": {"request":"@thingRequest","response":null},
  "PUT /api/v1/households/{householdID}/things/{thingID}": {"request":"@optionalRequest","response":null},
  "POST /api/v1/households/{householdID}/things/{thingID}/ping": {"request":"@emptyBody","response":null},
  "POST /api/v1/households/{householdID}/bare": {"request":null,"response":null},
};
export const API_TYPES = {
  "emptyBody": {},
  "optionalRequest": {"note":"string","tag?":"string"},
  "thingRequest": {"name":"string","size":"integer","tag?":"string"},
};
export const API_REQUIRED = {
  "emptyBody": [],
  "optionalRequest": [],
  "thingRequest": ["name","size"],
};
`

func TestBrowserPayloadRejectsDrift(t *testing.T) {
	contract, err := loadAPIContract(payloadFixtureModule)
	if err != nil {
		t.Fatal(err)
	}
	const post = "admin('POST', hpath('/things'), "
	for _, tc := range []struct{ name, js, want string }{
		{"clean literal", post + "{ name: n, size: 1 })", ""},
		{"clean optional key", post + "{ name: n, size: 1, tag: t })", ""},
		{"clean quoted keys", post + "{ 'name': n, \"size\": 1 })", ""},
		{"clean ternary", post + "p ? { name: n, size: 1, tag: p } : { name: n, size: 1 })", ""},
		{"clean parenthesised ternary", post + "(p ? { name: n, size: 1 } : { name: n, size: 2 }))", ""},
		{"clean nested object", post + "{ name: n, size: 1, tag: { bogus: [1, { deep: 2 }] } })", ""},
		{"clean nested ternary value", post + "{ name: n, size: a ? 1 : 2, tag: b ?? c })", ""},
		{"clean optional chaining", post + "{ name: a?.b, size: 1 })", ""},
		{"clean trailing comma", post + "{ name: n, size: 1, })", ""},
		{"clean template body path", "api('PUT', hpath(`/things/${t.id}`), { note: n })", ""},
		{"clean empty body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`), {})", ""},
		{"clean undefined body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`), undefined)", ""},
		{"clean absent body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`))", ""},
		{"clean query", "admin('PUT', hpath(`/things/${t.id}?force=1`), { note: n })", ""},
		{"clean empty body to emptyBody route", "admin('POST', hpath(`/things/${t.id}/ping`), {})", ""},
		{"clean empty body to a route with no type", "admin('POST', hpath('/bare'), {})", ""},
		{"clean absent body to a route with no type", "admin('POST', hpath('/bare'))", ""},
		{"extra key", post + "{ name: n, size: 1, extra: 1 })", `sends "extra"`},
		{"extra key in a quoted spelling", post + "{ name: n, size: 1, 'extra': 1 })", `sends "extra"`},
		{"misspelt key", post + "{ name: n, sise: 1 })", `sends "sise"|missing required "size"`},
		{"missing required key", post + "{ name: n })", `missing required "size"`},
		{"empty body to a type with a required key", post + "{})", `missing required "name"|missing required "size"`},
		{"absent body to a type with a required key", "admin('POST', hpath('/things'))", `missing required "name"|missing required "size"`},
		{"undefined body to a type with a required key", post + "undefined)", `missing required "name"|missing required "size"`},
		{"required key missing on one ternary branch", post + "p ? { name: n, size: 1 } : { name: n })", `missing required "size"`},
		{"extra key on the else branch", post + "p ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 })", `sends "extra"`},
		{"extra key past a nested ternary", post + "p ? q ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 } : { name: n, size: 1 })", `sends "extra"`},
		{"key to an emptyBody route", "admin('POST', hpath(`/things/${t.id}/ping`), { x: 1 })", `sends "x"`},
		{"non-empty body to a route with no request type", "admin('POST', hpath('/bare'), { x: 1 })", "takes no body"},
		{"body to a route not in API_ROUTES", "admin('POST', hpath('/nowhere'), { x: 1 })", "not in API_ROUTES"},
		{"body to a known path with the wrong method", "admin('DELETE', hpath('/things'), { x: 1 })", "not in API_ROUTES"},
		{"body with an unresolvable path", "admin('POST', somePath(), { x: 1 })", "cannot resolve the route"},
		{"nested key is not a top-level key", post + "{ name: n, size: 1, tag: { extra: 1 } })", ""},
		{"nested object does not supply a required key", post + "{ name: n, tag: { size: 1 } })", `missing required "size"`},
		{"unresolvable identifier", post + "body)", "no exception lists"},
		{"unresolvable spread", post + "{ ...body, name: n })", "no exception lists"},
		{"unresolvable computed key", post + "{ [k]: 1 })", "no exception lists"},
		{"unresolvable call", post + "build(n))", "no exception lists"},
		{"unresolvable branch", post + "p ? body : { name: n, size: 1 })", "no exception lists"},
		{"unresolvable method", post + "{ get name() { return 1; }, size: 1 })", "no exception lists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"app/js/x.js": tc.js + ";"}
			got := browserPayloadProblems(files, contract, "/api/v1", "/households/{id}", nil, 0)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("problems = %v, want none", got)
				}
				return
			}
			// Each "|"-separated fragment is one expected problem, in order.
			wants := strings.Split(tc.want, "|")
			if len(got) != len(wants) {
				t.Fatalf("problems = %v, want %d matching %q", got, len(wants), wants)
			}
			for i, want := range wants {
				if !strings.Contains(got[i], want) {
					t.Fatalf("problem %d = %q, want it to contain %q", i, got[i], want)
				}
			}
		})
	}
}

func TestBrowserPayloadReadsKeysNotNesting(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want [][]string
	}{
		{"{ a: 1, 'b': { c: 2 }, d }", [][]string{{"a", "b", "d"}}},
		{"c ? { a: 1 } : d ? { b: 1 } : { }", [][]string{{"a"}, {"b"}, {}}},
		{"x?.y ? { a: 1 } : { b: x ?? 1 }", [][]string{{"a"}, {"b"}}},
	} {
		js := newBrowserRouteSource("x.js", tc.src)
		got, ok := js.bodyBranches(js.tokens)
		if !ok || !slices.EqualFunc(got, tc.want, slices.Equal[[]string]) {
			t.Errorf("bodyBranches(%q) = %v, %v, want %v", tc.src, got, ok, tc.want)
		}
	}
}

func TestBrowserPayloadExceptionsRejectBlankReason(t *testing.T) {
	const call = "admin('POST', hpath('/quests'), body)"
	site := func(where string) unresolvedSite { return unresolvedSite{"app/js/a.js", call, where} }
	entry := browserPayloadException{"app/js/a.js", call, 0, "built from the form"}
	for _, tc := range []struct {
		name    string
		entries []browserPayloadException
		sites   []unresolvedSite
		want    int
		problem string // empty: clean
	}{
		{"one entry, one site", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1")}, 1, ""},
		{"blank reason", []browserPayloadException{{"app/js/a.js", call, 0, ""}}, []unresolvedSite{site("a.js:1")}, 1, "reason is blank"},
		{"whitespace-only reason", []browserPayloadException{{"app/js/a.js", call, 0, " \t\n  "}}, []unresolvedSite{site("a.js:1")}, 1, "reason is blank"},
		{"stale entry", []browserPayloadException{entry}, nil, 0, "stale"},
		{"entry for another file", []browserPayloadException{{"app/js/b.js", call, 0, "why"}}, []unresolvedSite{site("a.js:1")}, 0, "stale"},
		{"unlisted site", nil, []unresolvedSite{site("a.js:1")}, 0, "no exception lists"},
		{"two identical calls under one entry", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1"), site("a.js:2")}, 1, "ambiguous"},
		{"a second identical call beside a listed one", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1"), site("a.js:9")}, 1, "ambiguous"},
		{"ordinals cover identical calls", []browserPayloadException{{"app/js/a.js", call, 1, "r"}, {"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1"), site("a.js:2")}, 2, ""},
		{"ordinal leaves a third identical call unlisted", []browserPayloadException{{"app/js/a.js", call, 1, "r"}, {"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1"), site("a.js:2"), site("a.js:3")}, 2, "no exception lists"},
		{"ordinal past the sites", []browserPayloadException{{"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1")}, 0, "stale"},
		{"negative ordinal", []browserPayloadException{{"app/js/a.js", call, -1, "r"}}, []unresolvedSite{site("a.js:1")}, 0, "nth is negative"},
		{"entry listed twice", []browserPayloadException{entry, entry}, []unresolvedSite{site("a.js:1")}, 1, "listed twice"},
		{"two entries for one site", []browserPayloadException{entry, {"app/js/a.js", call, 1, "r"}}, []unresolvedSite{site("a.js:1")}, 1, "already covers"},
		{"wrong count", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1")}, 13, "want 13"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := unresolvedBodyListProblems(tc.entries, tc.sites, tc.want)
			if tc.problem == "" && len(got) != 0 || tc.problem != "" && (len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), tc.problem)) {
				t.Fatalf("problems = %v, want %q", got, tc.problem)
			}
		})
	}
	t.Run("the real list", func(t *testing.T) {
		if len(browserPayloadUnresolvedBodies) != browserPayloadUnresolvedCount {
			t.Fatalf("%d entries, want %d", len(browserPayloadUnresolvedBodies), browserPayloadUnresolvedCount)
		}
		for _, e := range browserPayloadUnresolvedBodies {
			if strings.TrimSpace(e.reason) == "" {
				t.Errorf("exception %s %s has a blank reason", e.file, e.call)
			}
		}
	})
}

// A second identical unreadable call beside the listed grownups.js:840 call is
// ambiguous end to end, through the scan and the list check.
func TestBrowserPayloadSecondIdenticalCallFails(t *testing.T) {
	contract, err := loadAPIContract(payloadFixtureModule)
	if err != nil {
		t.Fatal(err)
	}
	const call = "admin('POST', hpath('/things'), body)"
	entries := []browserPayloadException{{"app/js/g.js", call, 0, "built from the form"}}
	one := map[string]string{"app/js/g.js": "if (q) {} else await " + call + ";"}
	if got := browserPayloadProblems(one, contract, "/api/v1", "/households/{id}", entries, 1); len(got) != 0 {
		t.Fatalf("one listed call: %v", got)
	}
	two := map[string]string{"app/js/g.js": "await " + call + "; later(); await " + call + ";"}
	got := strings.Join(browserPayloadProblems(two, contract, "/api/v1", "/households/{id}", entries, 1), "\n")
	if !strings.Contains(got, "ambiguous") {
		t.Fatalf("two identical calls: %q, want an ambiguous problem", got)
	}
}
