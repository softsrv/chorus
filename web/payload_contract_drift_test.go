package web

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// The real-tree run of the request-body guard and its drift fixtures; the
// reader and the exceptions list are in payload_contract_test.go.

func TestBrowserPayloadFields(t *testing.T) {
	contract := readAPIContract(t)
	for _, client := range []struct {
		tree      string
		fs        fs.FS
		household bool // the family app's grown-up calls go through hpath
	}{
		{"app", App(false), true},
		{"static", Static(false), false},
	} {
		t.Run(client.tree, func(t *testing.T) {
			files, err := payloadSources(client.fs, client.tree)
			if err != nil || len(files) == 0 {
				t.Fatalf("list %s/js: %v (%d files)", client.tree, err, len(files))
			}
			apiFile := client.tree + "/js/api.js"
			prefix, err := newBrowserRouteSource(apiFile, files[apiFile]).prefix()
			if err != nil {
				t.Fatal(err)
			}
			household := ""
			if client.household {
				const grownups = "app/js/grownups.js"
				if household, err = newBrowserRouteSource(grownups, files[grownups]).householdPrefix(); err != nil {
					t.Fatal(err)
				}
			}
			var entries []browserPayloadException
			for _, e := range browserPayloadUnresolvedBodies {
				if strings.HasPrefix(e.file, client.tree+"/") {
					entries = append(entries, e)
				}
			}
			for _, problem := range browserPayloadProblems(files, contract, prefix, household, entries, browserPayloadUnresolvedCount[client.tree]) {
				t.Error(problem)
			}
		})
	}
	t.Run("every entry names a client", func(t *testing.T) {
		total := 0
		for _, n := range browserPayloadUnresolvedCount {
			total += n
		}
		if len(browserPayloadUnresolvedBodies) != total {
			t.Fatalf("%d entries, want %d", len(browserPayloadUnresolvedBodies), total)
		}
		for _, e := range browserPayloadUnresolvedBodies {
			if !strings.HasPrefix(e.file, "app/") && !strings.HasPrefix(e.file, "static/") {
				t.Errorf("exception %s %s names no client tree", e.file, e.call)
			}
		}
	})
}

const browserPayloadMiniContract = `export const API_FIELDS = ["x"];
export const API_ROUTES = {
  "POST /things": {"request":"@thing","response":null},
  "DELETE /things/{thingID}": {"request":null,"response":null},
  "POST /things/{thingID}/pin": {"request":"@pinBody","response":null},
  "POST /things/{thingID}/empty": {"request":"@emptyBody","response":null},
};
export const API_TYPES = {
  "emptyBody": {},
  "pinBody": {"pin":"string|null"},
  "thing": {"name":"string","points":"integer|null","ok":"bool","ids":"[uuid]","when":"date|null","opt?":"string","owner":"@pinBody|null"},
};
export const API_REQUIRED = {
  "emptyBody": [],
  "pinBody": [],
  "thing": [],
};
`

func TestBrowserPayloadRejectDrift(t *testing.T) {
	contract, err := loadAPIContract(browserPayloadMiniContract)
	if err != nil {
		t.Fatal(err)
	}
	const pin = "api('POST', `/things/${t.id}/pin`, "
	const toBodyOf = "function f() { const toBody = (v) => ({ name: v.name, %s }); return api('POST', '/things', toBody(v)); }"
	const pinCall = "api('POST', `/things/${t.id}/pin`, payload)"
	listed := func(nth int) browserPayloadException {
		return browserPayloadException{"static/js/x.js", pinCall, nth, "built elsewhere"}
	}
	type table = []browserPayloadException
	tests := []struct {
		name, js string
		table    table
		want     []string // substrings, one problem each; none means clean
	}{
		// 1.1: keys.
		{"valid literal", `api('POST', '/things', { name: 'a', points: 3, ok: true, ids: [], when: null, opt: 'x', owner: null })`, nil, nil},
		{"unknown key", `api('POST', '/things', { name: 'a', pionts: 3 })`, nil, []string{`static/js/x.js:1:37: body key "pionts" is not a field of thing`}},
		{"key on another route's type", `api('POST', '/things', { pin: 'a' })`, nil, []string{`"pin" is not a field of thing`}},
		{"quoted unknown key", `api('POST', '/things', { 'nmae': 'a' })`, nil, []string{`"nmae" is not a field`}},
		{"unknown shorthand key", `const pinn = 1; api('POST', '/things', { name: 'a', pinn })`, nil, []string{`"pinn" is not a field`}},
		{"known shorthand key", `api('POST', '/things', { name, ok })`, nil, nil},
		{"unknown key after an allowed spread", `api('POST', '/things', { ...v, nmae: 1 })`, table{{"static/js/x.js", "api('POST', '/things', { ...v, nmae: 1 })", 0, "v is built elsewhere"}}, []string{`"nmae" is not a field`}},
		{"unlisted spread", `api('POST', '/things', { ...v, name: 'a' })`, nil, []string{`spread ...v of POST /things cannot be read`}},
		{"partly unreadable conditional spread", `api('POST', '/things', { ...(v ? payload : { bogus: 1 }) })`, nil, []string{`spread ...(v ? payload : { bogus: 1 })`, `"bogus" is not a field`}},
		{"unknown key in a conditional spread", `api('POST', '/things', { ...(v ? {} : { bogus: 1 }), name: 'a' })`, nil, []string{`"bogus" is not a field`}},
		{"known key in a conditional spread", `api('POST', '/things', { ...(v ? {} : { points: 1 }), name: 'a' })`, nil, nil},
		{"computed key", `api('POST', '/things', { [k]: 1 })`, nil, []string{`a member of the POST /things body cannot be read`}},
		{"unknown key via toBody", fmt.Sprintf(toBodyOf, "bogus: 1"), nil, []string{`"bogus" is not a field of thing`}},
		{"known key via toBody", fmt.Sprintf(toBodyOf, "points: toNum(v.points)"), nil, nil},
		{"nearest enclosing toBody wins", "function a() { const toBody = (v) => ({ bogus: 1 }); } " + fmt.Sprintf(toBodyOf, "ok: true"), nil, nil},
		{"toBody in a sibling block is not visible", "function a() { const toBody = (v) => ({ name: 1 }); } function b() { return api('POST', '/things', toBody(v)); }", nil, []string{`body toBody(v) of POST /things cannot be read`}},
		{"body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, { force: true })`, nil, []string{`DELETE /things/{id} takes no body`}},
		{"identifier body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, body)`, nil, []string{`takes no body`}},
		{"no body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `)`, nil, nil},
		{"explicit undefined with options", `api('DELETE', ` + "`/things/${t.id}`" + `, (undefined), opts)`, nil, nil},
		{"undefined is only exempt as the whole body", `api('DELETE', ` + "`/things/${t.id}`" + `, undefined ?? body)`, nil, []string{`takes no body`}},
		{"null is a body", `api('DELETE', ` + "`/things/${t.id}`" + `, null)`, nil, []string{`takes no body`}},
		{"unknown route", `api('PUT', '/things', { name: 'a' })`, nil, []string{`API_ROUTES has no PUT /things`}},
		{"unresolved route with body", `api('POST', route, { name: 'a' })`, nil, []string{`cannot resolve API method/path for body check`}},
		{"literal null is not an object", `api('POST', '/things', null)`, nil, []string{`expects a thing object, not a null literal`}},
		{"empty body type takes no keys", `api('POST', ` + "`/things/${t.id}/empty`" + `, { a: 1 })`, nil, []string{`"a" is not a field of emptyBody`}},
		{"empty body type takes {}", `api('POST', ` + "`/things/${t.id}/empty`" + `, {})`, nil, nil},
		// 1.2: literal kinds.
		{"string on integer", `api('POST', '/things', { points: 'x' })`, nil, []string{`"points" is a string literal ('x'), but thing.points is integer|null`}},
		{"number on string", pin + `{ pin: 5 })`, nil, []string{`"pin" is a integer literal (5), but pinBody.pin is string|null`}},
		{"negative number on string", pin + `{ pin: -5 })`, nil, []string{`pinBody.pin is string|null`}},
		{"fraction on integer", `api('POST', '/things', { points: 1.5 })`, nil, []string{`is a number literal (1.5)`}},
		{"whole float on integer", `api('POST', '/things', { points: 2.0, name: 'a' })`, nil, nil},
		{"null on non-nullable", `api('POST', '/things', { name: null })`, nil, []string{`is a null literal (null), but thing.name is string`}},
		{"null on nullable", pin + `{ pin: null })`, nil, nil},
		{"bool on string", `api('POST', '/things', { name: true })`, nil, []string{`is a bool literal`}},
		{"string on bool", `api('POST', '/things', { ok: 'yes' })`, nil, []string{`thing.ok is bool`}},
		{"template on integer", "api('POST', '/things', { points: `${n}` })", nil, []string{`is a string literal`}},
		{"string on a date", `api('POST', '/things', { when: '2026-01-02' })`, nil, nil},
		{"number on a date", `api('POST', '/things', { when: 20260102 })`, nil, []string{`thing.when is date|null`}},
		{"object on array", `api('POST', '/things', { ids: {} })`, nil, []string{`is a object literal`}},
		{"string on array", `api('POST', '/things', { ids: 'a' })`, nil, []string{`thing.ids is [uuid]`}},
		{"array on string", `api('POST', '/things', { name: [] })`, nil, []string{`is a array literal`}},
		{"object on object", `api('POST', '/things', { owner: { pin: 'a' } })`, nil, nil},
		{"string on an object field", `api('POST', '/things', { owner: 'a' })`, nil, []string{`thing.owner is @pinBody|null`}},
		{"kind via toBody", fmt.Sprintf(toBodyOf, "points: 'x'"), nil, []string{`is a string literal ('x')`}},
		{"computed values are not literals", `api('POST', '/things', { points: v ? 'x' : 1, name: a + 'b', ok: !!v, ids: [].concat(a) })`, nil, nil},
		{"concatenated templates are not one literal", "api('POST', '/things', { points: `a` + `b` })", nil, nil},
		// 1.3: unreadable bodies, one exception entry per call site.
		{"unnamed identifier body", pin + `payload)`, nil, []string{`static/js/x.js:1:1: api: body payload of POST /things/{id}/pin cannot be read`}},
		{"named identifier body", pin + `payload)`, table{listed(0)}, nil},
		{"unnamed call body", pin + `build())`, nil, []string{`body build() of POST`}},
		{"a second identical site is ambiguous", pin + `payload); ` + pin + `payload)`, table{listed(0)}, []string{`ambiguous, it matches 2 call sites`, `exceptions match 0 call sites, want 1`}},
		{"ordinals cover their sites", pin + `payload); ` + pin + `payload)`, table{listed(1), listed(2)}, nil},
		{"an ordinal past the sites is stale", pin + `payload)`, table{listed(1), listed(2)}, []string{"exception static/js/x.js " + pinCall + ": stale", `exceptions match 1 call sites, want 2`}},
		{"entry for another body text", pin + `payload)`, table{{"static/js/x.js", "api('POST', `/things/${t.id}/pin`, other)", 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"entry for another route", pin + `payload)`, table{{"static/js/x.js", "api('POST', '/things', payload)", 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"entry for another file", pin + `payload)`, table{{"static/js/y.js", pinCall, 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"stale entry with no site", `api('POST', '/things', { name: 'a' })`, table{listed(0)}, []string{"exception static/js/x.js " + pinCall + ": stale", `want 1`}},
		{"entry on a route with no request type is stale", `api('DELETE', ` + "`/things/${t.id}`" + `, payload)`, table{{"static/js/x.js", "api('DELETE', `/things/${t.id}`, payload)", 0, "r"}}, []string{`takes no body`, `stale, no unresolved call site matches`, `want 1`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := browserPayloadProblems(map[string]string{"static/js/x.js": tc.js}, contract, "", "", tc.table, len(tc.table))
			if len(got) != len(tc.want) {
				t.Fatalf("problems = %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
					t.Fatalf("problems = %q, want one containing %q", got, want)
				}
			}
		})
	}
}

// Exercise the live guard's walk and generated schema without executing a JS call.
func TestBrowserPayloadRejectsGeneratedSchemaDrift(t *testing.T) {
	contract := readAPIContract(t)
	for _, tc := range []struct{ name, body, want string }{
		{"valid", `{ email: 'a@example.test', password: 'example', device_name: 'browser' }`, ""},
		{"field from register", `{ email: 'a@example.test', password: 'example', device_name: 'browser', display_name: 'Example' }`, `"display_name" is not a field of loginRequest`},
		{"wrong literal kind", `{ email: 'a@example.test', password: (8), device_name: 'browser' }`, `loginRequest.password is string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const bad = `publicApi('POST', '/auth/login', { display_name: true });`
			files, err := payloadSources(fstest.MapFS{
				"js/nested/unexercised.mjs": {Data: []byte(`publicApi('POST', '/auth/login', ` + tc.body + `);`)},
				"js/nested/styles.css":      {Data: []byte(bad)},
			}, "static")
			if err != nil {
				t.Fatal(err)
			}
			if got := browserPayloadProblems(files, contract, "/api/v1", "", nil, 0); tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("valid body rejected: %v", got)
				}
			} else if len(got) != 1 || !strings.HasPrefix(got[0], "static/js/nested/unexercised.mjs:") || !strings.Contains(got[0], tc.want) {
				t.Fatalf("got %q, want a diagnostic at unexercised.mjs containing %q", got, tc.want)
			}
		})
	}
}

// The body guard reads the contract through loadAPIContract; the live module
// parses, and a malformed one is refused (more readers' refusals are in
// TestBrowserContractReadersRejectMalformedExports).
func TestBrowserPayloadContractParse(t *testing.T) {
	contract := readAPIContract(t)
	for route, r := range contract.routes {
		if r.request != "" && contract.kinds[r.request] == nil {
			t.Errorf("%s: request type %s is not in API_TYPES", route, r.request)
		}
	}
	const (
		types = "export const API_TYPES = {\n  \"thing\": {},\n};\n"
		reqd  = "export const API_REQUIRED = {\n  \"thing\": [],\n};\n"
	)
	for _, tc := range []struct{ name, src, want string }{
		{"no routes", types + reqd, "no API_ROUTES export"},
		{"unclosed", "export const API_ROUTES = {\n" + types + reqd, "API_ROUTES line"},
		{"unknown request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"@nope\",\"response\":null},\n};\n" + types + reqd, "not in API_TYPES"},
		{"unnamed request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"thing\",\"response\":null},\n};\n" + types + reqd, "not null or @Name"},
		{"same shape twice", "export const API_ROUTES = {\n  \"POST /a/{x}\": {\"request\":null,\"response\":null},\n  \"POST /a/{y}\": {\"request\":null,\"response\":null},\n};\n" + types + reqd, "same shape"},
		{"bad line", "export const API_ROUTES = {\n  nonsense\n};\n" + types + reqd, "not one entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadAPIContract(tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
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
  "tagBody": {"label":"string"},
  "thingRequest": {"name":"string","size":"integer","tag?":"@tagBody"},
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
		{"extra key", post + "{ name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"extra key in a quoted spelling", post + "{ name: n, size: 1, 'extra': 1 })", `body key "extra" is not a field`},
		{"misspelt key", post + "{ name: n, sise: 1 })", `body key "sise" is not a field|missing required "size"`},
		{"missing required key", post + "{ name: n })", `missing required "size"`},
		{"empty body to a type with a required key", post + "{})", `missing required "name"|missing required "size"`},
		{"absent body to a type with a required key", "admin('POST', hpath('/things'))", `missing required "name"|missing required "size"`},
		{"undefined body to a type with a required key", post + "undefined)", `missing required "name"|missing required "size"`},
		{"required key given as undefined", post + "{ name: n, size: undefined })", `missing required "size"`},
		{"required key given as parenthesised undefined", post + "{ name: (undefined), size: 1 })", `missing required "name"`},
		{"required key given as undefined in a quoted spelling", post + "{ 'name': undefined, size: 1 })", `missing required "name"`},
		{"required key given as undefined on one ternary branch", post + "p ? { name: n, size: 1 } : { name: n, size: undefined })", `missing required "size"`},
		{"required key given as undefined in a spread", post + "{ name: n, ...(p ? { size: 1 } : { size: undefined }) })", `missing required "size"`},
		{"unknown key given as undefined is not sent", post + "{ name: n, size: 1, extra: undefined })", ""},
		{"undefined shorthand is not sent", post + "{ name: n, size: 1, undefined })", ""},
		{"only undefined keys to a route with no request type", "admin('POST', hpath('/bare'), { x: undefined })", ""},
		// Last write wins; only the final undefined write removes a key.
		{"conditional spread overwrites a required key with undefined", post + "{ name: n, size: 1, ...(c ? { size: undefined } : {}) })", `missing required "size"`},
		{"login-shaped conditional spread drops the password", post + "{ name: n, size: s, ...(clearSaved ? { name: undefined } : {}) })", `missing required "name"`},
		{"later explicit undefined overwrites a required key", post + "{ name: n, size: 1, size: undefined })", `missing required "size"`},
		{"later void overwrites a required key", post + "{ name: n, size: 1, name: void 0 })", `missing required "name"`},
		{"later quoted undefined overwrites a required key", post + "{ name: n, size: 1, 'size': (undefined) })", `missing required "size"`},
		{"spread undefined overwrites an earlier spread value", post + "{ ...{ name: n }, size: 1, ...{ name: undefined } })", `missing required "name"`},
		{"undefined shorthand overwrites an earlier undefined key", "admin('POST', hpath('/bare'), { undefined: 1, undefined })", ""},
		{"undefined write then a real value passes", post + "{ name: undefined, size: 1, name: n })", ""},
		{"spread undefined then a real value passes", post + "{ ...(c ? { size: undefined } : {}), name: n, size: 1 })", ""},
		{"real value spread after undefined passes", post + "{ name: n, size: undefined, ...(c ? { size: 1 } : { size: 2 }) })", ""},
		{"undefined on one spread branch only after a real value", post + "{ name: n, size: undefined, ...(c ? { size: 1 } : {}) })", `missing required "size"`},
		{"sole undefined write still fails", post + "{ name: n, size: undefined })", `missing required "size"`},
		{"overwritten extra key is still reported when sent", post + "{ name: n, size: 1, extra: undefined, extra: 1 })", `body key "extra" is not a field`},
		{"required key missing on one ternary branch", post + "p ? { name: n, size: 1 } : { name: n })", `missing required "size"`},
		{"extra key on the else branch", post + "p ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"extra key past a nested ternary", post + "p ? q ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 } : { name: n, size: 1 })", `body key "extra" is not a field`},
		{"key to an emptyBody route", "admin('POST', hpath(`/things/${t.id}/ping`), { x: 1 })", `body key "x" is not a field`},
		{"non-empty body to a route with no request type", "admin('POST', hpath('/bare'), { x: 1 })", "takes no body"},
		{"body to a route not in API_ROUTES", "admin('POST', hpath('/nowhere'), { x: 1 })", "API_ROUTES has no"},
		{"body to a known path with the wrong method", "admin('DELETE', hpath('/things'), { x: 1 })", "API_ROUTES has no"},
		{"body with an unresolvable path", "admin('POST', somePath(), { x: 1 })", "cannot resolve API method/path for body check"},
		{"nested key is not a top-level key", post + "{ name: n, size: 1, tag: { extra: 1 } })", ""},
		{"nested object does not supply a required key", post + "{ name: n, tag: { size: 1 } })", `missing required "size"`},
		{"unresolvable identifier", post + "body)", "no exception lists"},
		{"unresolvable spread", post + "{ ...body, name: n })", "no exception lists"},
		{"unresolvable computed key", post + "{ [k]: 1 })", "no exception lists"},
		{"unresolvable call", post + "build(n))", "no exception lists"},
		{"unresolvable branch", post + "p ? body : { name: n, size: 1 })", "no exception lists"},
		{"unresolvable method", post + "{ get name() { return 1; }, size: 1 })", "no exception lists"},
		// Optional and indirect calls of every guarded helper are read or reported.
		{"optional admin call with an extra key", "admin?.('POST', hpath('/things'), { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"optional api call missing required keys", "api?.('POST', hpath('/things'), {})", `missing required "name"|missing required "size"`},
		{"optional publicApi call missing a required key", "publicApi?.('POST', hpath('/things'), { name: n })", `missing required "size"`},
		{"optional adminRequest call to a route with no type", "adminRequest?.('POST', hpath('/bare'), { x: 1 })", "takes no body"},
		{"optional request call to an unknown route", "request?.('POST', hpath('/nowhere'), { x: 1 })", "API_ROUTES has no"},
		{"optional ctx.admin call with an extra key", "ctx.admin?.('POST', ctx.hpath('/things'), { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"optional receiver call missing a required key", "ctx?.admin('POST', ctx.hpath('/things'), { size: 1 })", `missing required "name"`},
		{"clean optional call", "admin?.('POST', hpath('/things'), { name: n, size: 1 })", ""},
		{"call through .call", "admin.call(null, 'POST', hpath('/things'), {})", "indirect call"},
		{"call through .apply", "api.apply(null, ['POST', hpath('/things'), {}])", "indirect call"},
		{"call through .bind", "publicApi.bind(null)('POST', hpath('/things'), {})", "indirect call"},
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
			// Each "|"-separated fragment is one expected problem.
			wants := strings.Split(tc.want, "|")
			if len(got) != len(wants) {
				t.Fatalf("problems = %v, want %d matching %q", got, len(wants), wants)
			}
			for _, want := range wants {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
					t.Fatalf("problems = %q, want one containing %q", got, want)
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
		alts, gaps, literal := js.bodyAlternatives(0, js.tokens)
		got := make([][]string, len(alts))
		for i, alt := range alts {
			got[i] = []string{}
			for _, f := range alt {
				got[i] = append(got[i], f.name)
			}
		}
		if len(gaps) != 0 || literal != "" || !slices.EqualFunc(got, tc.want, slices.Equal[[]string]) {
			t.Errorf("bodyAlternatives(%q) = %v, %v, %q, want %v", tc.src, got, gaps, literal, tc.want)
		}
	}
}

func TestBrowserPayloadExceptionsRejectBlankReason(t *testing.T) {
	const call = "admin('POST', hpath('/quests'), body)"
	site := func(where string) unresolvedSite { return unresolvedSite{"app/js/a.js", call, where, "body body"} }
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
		if browserPayloadUnresolvedCount["app"] != 13 {
			t.Fatalf("the family app's list is pinned at %d sites, want 13", browserPayloadUnresolvedCount["app"])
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
