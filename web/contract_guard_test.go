package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const apiFieldModule = "js/contract.gen.js"

func readBrowserAPIFields(t *testing.T) map[string]bool {
	t.Helper()
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	// The generator puts API_FIELDS first. Leave subsequent exports to their
	// own checks; the handler-side freshness test verifies the whole module.
	_, exports, _ := strings.Cut(string(src), "\n")
	value, found := strings.CutPrefix(exports, "export const API_FIELDS = ")
	if !found {
		t.Fatalf("app/%s: missing first export API_FIELDS", apiFieldModule)
	}
	var fields []string
	decoder := json.NewDecoder(strings.NewReader(value))
	if err := decoder.Decode(&fields); err != nil {
		t.Fatalf("app/%s: decode API_FIELDS: %v", apiFieldModule, err)
	}
	if len(fields) == 0 || !strings.HasPrefix(strings.TrimSpace(value[decoder.InputOffset():]), ";") {
		t.Fatalf("app/%s: expected a nonempty API_FIELDS array followed by a semicolon", apiFieldModule)
	}
	set := make(map[string]bool, len(fields))
	for _, field := range fields {
		set[field] = true
	}
	return set
}

var contractExport = regexp.MustCompile(`(?m)^export const ([A-Za-z_$][A-Za-z0-9_$]*) = `)

// contractExportOrder is the generated contract's fixed export order:
// API_FIELDS first (readBrowserAPIFields depends on it), the existing exports
// in place, and API_ROUTES, API_TYPES then API_REQUIRED appended last.
var contractExportOrder = []string{"API_FIELDS", "LIMITS", "AVATAR_BUDDIES", "AVATAR_COLORS", "API_ROUTES", "API_TYPES", "API_REQUIRED"}

// contractExportOrderProblems reports when the module's exports are not
// exactly contractExportOrder: an export moved, missing, added or repeated.
func contractExportOrderProblems(src string) []string {
	var names []string
	for _, m := range contractExport.FindAllStringSubmatch(src, -1) {
		names = append(names, m[1])
	}
	if slices.Equal(names, contractExportOrder) {
		return nil
	}
	return []string{fmt.Sprintf("exports are %v, want exactly %v", names, contractExportOrder)}
}

func TestBrowserContractExportOrder(t *testing.T) {
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range contractExportOrderProblems(string(src)) {
		t.Errorf("app/%s: %s", apiFieldModule, problem)
	}
	const (
		fields  = "export const API_FIELDS = [\"a_b\"];\n"
		limits  = "export const LIMITS = {\n  \"X\": 1\n};\n"
		buddies = "export const AVATAR_BUDDIES = [\"x\"];\n"
		colors  = "export const AVATAR_COLORS = [\"y\"];\n"
		other   = "export const OTHER = [];\n"
		routes  = "export const API_ROUTES = {\n};\n"
		types   = "export const API_TYPES = {\n};\n"
		reqd    = "export const API_REQUIRED = {\n};\n"
	)
	for _, tc := range []struct {
		label, src string
		want       int
	}{
		{"generator order", fields + limits + buddies + colors + routes + types + reqd, 0},
		{"avatar exports swapped", fields + limits + colors + buddies + routes + types + reqd, 1},
		{"avatar export removed", fields + limits + buddies + routes + types + reqd, 1},
		{"LIMITS moved after the avatar exports", fields + buddies + colors + limits + routes + types + reqd, 1},
		{"export added in the middle", fields + limits + buddies + colors + other + routes + types + reqd, 1},
		{"API_FIELDS not first", limits + fields + buddies + colors + routes + types + reqd, 1},
		{"no API_FIELDS", limits + buddies + colors + routes + types + reqd, 1},
		{"export appended after the required keys", fields + limits + buddies + colors + routes + types + reqd + other, 1},
		{"route types swapped", fields + limits + buddies + colors + types + routes + reqd, 1},
		{"required keys before the types", fields + limits + buddies + colors + routes + reqd + types, 1},
		{"required keys missing", fields + limits + buddies + colors + routes + types, 1},
		{"route types missing", fields + limits + buddies + colors, 1},
		{"duplicate export", fields + limits + limits + buddies + colors + routes + types + reqd, 1},
		{"empty module", "", 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := contractExportOrderProblems(tc.src); len(got) != tc.want {
				t.Fatalf("got %v, want %d problems", got, tc.want)
			}
		})
	}
}

// apiTypeKeys reads the field keys of every type in the module's API_TYPES
// export, as the generator writes it: one `"Name": {fields},` line per type.
// A trailing ? (an omitempty field) is not part of the spelling.
func apiTypeKeys(src string) (map[string][]string, error) {
	_, body, found := strings.Cut(src, "export const API_TYPES = {\n")
	if !found {
		return nil, fmt.Errorf("no API_TYPES export")
	}
	body, _, found = strings.Cut(body, "};\n")
	if !found {
		return nil, fmt.Errorf("API_TYPES is not terminated")
	}
	types := make(map[string][]string)
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		line = strings.TrimSuffix(strings.TrimSpace(line), ",")
		rest, ok := strings.CutPrefix(line, `"`)
		if !ok {
			return nil, fmt.Errorf("API_TYPES line %q is not one type", line)
		}
		name, fields, ok := strings.Cut(rest, `": `)
		if !ok {
			return nil, fmt.Errorf("API_TYPES line %q is not one type", line)
		}
		var decoded map[string]string
		if err := json.Unmarshal([]byte(fields), &decoded); err != nil {
			return nil, fmt.Errorf("API_TYPES type %s: %w", name, err)
		}
		for key := range decoded {
			types[name] = append(types[name], strings.TrimSuffix(key, "?"))
		}
	}
	return types, nil
}

// TestBrowserAPITypeKeysAreAPIFields: every key an API_TYPES type declares is
// a spelling in API_FIELDS.
func TestBrowserAPITypeKeysAreAPIFields(t *testing.T) {
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	types, err := apiTypeKeys(string(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(types) == 0 {
		t.Fatal("API_TYPES lists no type")
	}
	fields := readBrowserAPIFields(t)
	for name, keys := range types {
		for _, key := range keys {
			if !fields[key] {
				t.Errorf("API_TYPES %s declares %q, which is not in API_FIELDS", name, key)
			}
		}
	}
	// The check can fail: a key outside API_FIELDS is reported, an optional
	// marker is not part of the spelling.
	got, err := apiTypeKeys("export const API_TYPES = {\n  \"T\": {\"a_b?\":\"string\",\"zz_unknown\":\"integer\"},\n};\n")
	if err != nil || len(got["T"]) != 2 || !slices.Contains(got["T"], "a_b") || fields["zz_unknown"] {
		t.Fatalf("apiTypeKeys = %v, %v", got, err)
	}
	if _, err := apiTypeKeys("export const API_FIELDS = [];\n"); err == nil {
		t.Fatal("a module without API_TYPES was accepted")
	}
}

// Exceptions name a particular token sequence, not a line number, receiver
// name, or entire file. A copied sequence is still allowed at most once.
var browserAPIFieldExceptions = map[string][]struct {
	snippet string
	keys    []string
}{
	"static/js/auth.js": {
		// Google Identity SDK options, not API request fields.
		{`gis.initialize({ client_id: cfg.google_client_id, callback: onCredential });`, []string{"client_id"}},
		{`gis.renderButton($btn, { type: 'standard', theme: 'outline', size: 'large', text: 'signin_with', click_listener:`, []string{"click_listener"}},
	},
	"static/js/account.js": {
		// Google OAuth SDK options, not API request fields.
		{`oauth2.initCodeClient({ client_id: cfg.google_client_id, scope: CALENDAR_SCOPES, ux_mode: 'popup', callback: onCalendarCode, error_callback: () => calFailed(), }).requestCode()`, []string{"client_id", "ux_mode", "error_callback"}},
	},
	"static/js/dom.js": {
		// Local diagnostic record; this flag is never sent to the API.
		{`record = { operation, cause: 'http', status: err.status, code_present: typeof err.code`, []string{"code_present"}},
	},
	"static/js/quests.js": {
		// A key inside the open error fields map, not an envelope field.
		{`err.fields.target_pin) throw err;`, []string{"target_pin"}},
	},
	"app/js/grownups.js": {
		// Vacation form's alias for the open error fields map. Do not exempt
		// other uses of f, or new spellings even within this form.
		{`const f = err.fields || {};
		  if (f.start_date) start.setError(f.start_date);
		  if (f.end_date) end.setError(f.end_date);
		  if (f.member_ids) whoErr.textContent = f.member_ids;
		  if (!f.start_date && !f.end_date && !f.member_ids) toast(errorText(err), 'error');`, []string{"start_date", "end_date", "member_ids"}},
	},
}

func browserAPIFieldExemptTokens(file string, text []string) map[int]bool {
	allowed := make(map[int]bool)
	for _, exception := range browserAPIFieldExceptions[file] {
		tokens := browserCatchTokens(exception.snippet)
		pattern := browserAPIFieldTokenText(exception.snippet, tokens)
		match := -1
		for i := range text {
			if i+len(pattern) <= len(text) && slices.Equal(text[i:i+len(pattern)], pattern) {
				if match != -1 {
					match = -1
					break
				}
				match = i
			}
		}
		if match >= 0 {
			for i, tok := range pattern {
				if slices.Contains(exception.keys, tok) {
					allowed[match+i] = true
				}
			}
		}
	}
	return allowed
}

func browserAPIFieldTokenText(src string, tokens []catchToken) []string {
	text := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		text = append(text, src[tok.start:tok.end])
	}
	return text
}

var (
	browserWireField   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$`)
	browserAPISelector = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
)

// A spelling check, not endpoint schema or dataflow validation. Check
// lower-case snake_case selectors and explicit colon keys (including quoted
// keys), plus selectors on the token/error receivers of both API modules.
// Computed keys, shorthand properties and other single-word names are outside
// this lexical check. The shared tokenizer visits template substitutions.
func browserAPIFieldProblems(file, src string, fields map[string]bool) []string {
	tokens := browserCatchTokens(src)
	text := browserAPIFieldTokenText(src, tokens)
	exempt := browserAPIFieldExemptTokens(file, text)
	var problems []string
	for i, tok := range tokens {
		name := tok.kind
		if tok.kind == "literal" && len(text[i]) >= 2 && (text[i][0] == '\'' || text[i][0] == '"') {
			name = text[i][1 : len(text[i])-1]
		}
		if fields[name] || exempt[i] {
			continue
		}
		if !guardedBrowserAPIField(file, name, tokens, i) {
			continue
		}
		line, col := browserCatchLocation(src[:tok.start])
		problems = append(problems, fmt.Sprintf("%s:%d:%d: undeclared API field %q", file, line, col, name))
	}
	return problems
}

func guardedBrowserAPIField(file, name string, tokens []catchToken, i int) bool {
	wireName := browserWireField.MatchString(name)
	if i < 1 {
		return false
	}
	prev := tokens[i-1].kind
	if wireName && (prev == "{" || prev == ",") && i+1 < len(tokens) && tokens[i+1].kind == ":" {
		return true
	}
	if prev != "." || !browserAPISelector.MatchString(tokens[i].kind) || tokens[i].kind != name {
		return false
	}
	receiver := i - 2
	if receiver >= 0 && tokens[receiver].kind == "?" {
		receiver--
	}
	if receiver < 0 || tokens[receiver].kind == "." { // includes ...spread
		return false
	}
	if wireName {
		return true
	}
	if file != "app/js/api.js" && file != "static/js/api.js" {
		return false
	}
	if receiver > 0 && tokens[receiver-1].kind == "." { // e.g. obj.data, not the local data binding
		return false
	}
	switch tokens[receiver].kind {
	case "t", "body", "data":
		return true
	default:
		return false
	}
}

// browserAPIFieldProblemsInFS checks every file under root's js/ tree that is
// served as JavaScript, naming each file name+"/"+path.
func browserAPIFieldProblemsInFS(name string, root fs.FS, fields map[string]bool) ([]string, error) {
	files, err := servedJSFiles(root, "js")
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var problems []string
	for _, p := range paths {
		problems = append(problems, browserAPIFieldProblems(name+"/"+p, files[p], fields)...)
	}
	return problems, nil
}

func TestBrowserAPIFieldsServedAsJS(t *testing.T) {
	fields := map[string]bool{"user": true}
	root := fstest.MapFS{
		"js/planted.mjs": {Data: []byte("x.bad_field_name")},
		"js/notes.txt":   {Data: []byte("x.bad_field_name")},
		"js/ok.js":       {Data: []byte("x.user")},
		// The generated contract is scanned like any module (claim 3.6).
		apiFieldModule: {Data: []byte("x.gen_bad_field")},
	}
	got, err := browserAPIFieldProblemsInFS("app", root, fields)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		!strings.HasPrefix(got[0], "app/js/contract.gen.js:") || !strings.Contains(got[0], "gen_bad_field") ||
		!strings.HasPrefix(got[1], "app/js/planted.mjs:") {
		t.Errorf("problems = %v, want one under app/js/contract.gen.js (gen_bad_field) and one under app/js/planted.mjs", got)
	}
}

func TestBrowserAPIFields(t *testing.T) {
	fields := readBrowserAPIFields(t)
	if !fields["password_min_bytes"] {
		t.Error("API_FIELDS is missing the public auth config's password_min_bytes field")
	}
	for _, client := range []struct {
		name string
		root fs.FS
	}{{"app", App(false)}, {"static", Static(false)}} {
		t.Run(client.name, func(t *testing.T) {
			problems, err := browserAPIFieldProblemsInFS(client.name, client.root, fields)
			if err != nil {
				t.Fatal(err)
			}
			for _, problem := range problems {
				t.Error(problem)
			}
		})
	}
}

func TestBrowserAPIFieldSpellings(t *testing.T) {
	// Fix the miniature inventory so deliberate typos stay undeclared even
	// if the real Go inventory grows. TestBrowserAPIFields checks that inventory.
	fields := map[string]bool{
		"user": true, "fields": true, "error": true, "for_member_id": true, "refresh_token": true,
	}
	for _, client := range []string{"app", "static"} {
		for _, tc := range []struct {
			label, source string
			want          []string
		}{
			{"dotted", `q.for_memeber_id`, []string{`2:5: undeclared API field "for_memeber_id"`}},
			{"optional", `q?.for_memeber_id`, []string{`2:6: undeclared API field "for_memeber_id"`}},
			{"refresh key", `({ refresh_tokne: rt })`, []string{`2:6: undeclared API field "refresh_tokne"`}},
			{"quoted key", `({ ...body, 'refresh_tokne': rt })`, []string{`2:15: undeclared API field "refresh_tokne"`}},
			{"error envelope", `data?.erorr`, []string{`2:9: undeclared API field "erorr"`}},
			{"error detail", `body?.mesage`, []string{`2:9: undeclared API field "mesage"`}},
			{"token user", `t.usr`, []string{`2:5: undeclared API field "usr"`}},
			{"template interpolation", "`text q.for_memeber_id ${q?.for_memeber_id}`", []string{`2:31: undeclared API field "for_memeber_id"`}},
			{"declared names", `t.user; body?.fields; data?.error; q?.for_member_id; ({ 'refresh_token': rt })`, nil},
			{"literal text and comments", "// q.for_memeber_id\n/* {refresh_tokne: rt} */ 'q.for_memeber_id'; /q.for_memeber_id/; `q.for_memeber_id`", nil},
			{"unguarded forms", `q[dynamic_key]; q["unknown_key"]; ({ some_key, another: true }); store.data.erorr; unknown.erorr; f?.[dynamic_key]; [...snake_case]`, nil},
		} {
			t.Run(client+"/"+tc.label, func(t *testing.T) {
				file := client + "/js/api.js"
				got := browserAPIFieldProblems(file, "\n  "+tc.source, fields)
				var want []string
				for _, diagnostic := range tc.want {
					want = append(want, file+":"+diagnostic)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("got %v, want %v", got, want)
				}
			})
		}
	}
}

func TestBrowserAPIFieldExceptionsAreSiteSpecific(t *testing.T) {
	fields := readBrowserAPIFields(t)
	// Exercise the exception boundaries even if some DTO declares one of
	// these spellings. Only the shipped-source check uses the full inventory.
	localFields := fields
	delete(localFields, "target_pin")
	delete(localFields, "client_id")
	delete(localFields, "start_dtae")
	const file = "static/js/auth.js"
	const valid = `gis.initialize({ client_id: cfg.google_client_id, callback: onCredential });`
	for _, tc := range []struct {
		label, file, src string
		count            int
	}{
		{"SDK site", file, valid, 0},
		{"same key elsewhere", file, valid + ` api('POST', p, { client_id: id });`, 1},
		{"same snippet in other client", "app/js/auth.js", valid, 1},
		{"duplicate snippet", file, valid + valid, 2},
		{"validation alias does not exempt new keys", "app/js/grownups.js", `const f = err.fields || {}; f.start_dtae;`, 1},
		{"error map site", "static/js/quests.js", `if (err.fields.target_pin) throw err;`, 0},
		{"error-map exception does not exempt request keys", "static/js/quests.js", `if (err.fields.target_pin) throw err; api('POST', p, { target_pin: pin });`, 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := browserAPIFieldProblems(tc.file, tc.src, localFields); len(got) != tc.count {
				t.Fatalf("got %v, want %d diagnostics", got, tc.count)
			}
		})
	}
}
