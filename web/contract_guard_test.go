package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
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

func TestBrowserAPIFields(t *testing.T) {
	fields := readBrowserAPIFields(t)
	for _, client := range []struct {
		name string
		root fs.FS
	}{{"app", App(false)}, {"static", Static(false)}} {
		t.Run(client.name, func(t *testing.T) {
			err := fs.WalkDir(client.root, "js", func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() || !strings.HasSuffix(path, ".js") {
					return nil
				}
				src, err := fs.ReadFile(client.root, path)
				if err != nil {
					return err
				}
				for _, problem := range browserAPIFieldProblems(client.name+"/"+path, string(src), fields) {
					t.Error(problem)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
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

const apiRoutesExport = "export const API_ROUTES = "

// readBrowserAPIRoutes returns the keys of the generated API_ROUTES object in
// file order, duplicates kept, so the guard can see a route declared twice.
func readBrowserAPIRoutes(t *testing.T) []string {
	t.Helper()
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := apiRouteKeys(string(src))
	if err != nil {
		t.Fatalf("app/%s: %v", apiFieldModule, err)
	}
	return keys
}

func apiRouteKeys(module string) ([]string, error) {
	_, value, found := strings.Cut(module, "\n"+apiRoutesExport)
	if !found {
		return nil, fmt.Errorf("missing export API_ROUTES")
	}
	// The generator writes one entry per line with a trailing comma, which
	// JS accepts and JSON does not: drop it before the closing brace.
	body, rest, closed := strings.Cut(value, "\n};")
	if !closed {
		return nil, fmt.Errorf("API_ROUTES object is not closed")
	}
	body = strings.TrimSuffix(strings.TrimRight(body, " \n"), ",") + "\n}"
	decoder := json.NewDecoder(strings.NewReader(body))
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("API_ROUTES is not an object literal")
	}
	var keys []string
	for decoder.More() {
		tok, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("decode API_ROUTES: %w", err)
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("API_ROUTES has a non-string key %v", tok)
		}
		var entry json.RawMessage
		if err := decoder.Decode(&entry); err != nil {
			return nil, fmt.Errorf("decode API_ROUTES %q: %w", key, err)
		}
		keys = append(keys, key)
	}
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('}') {
		return nil, fmt.Errorf("API_ROUTES object is not closed")
	}
	if !strings.HasPrefix(rest, "\n") && rest != "" {
		return nil, fmt.Errorf("API_ROUTES is not followed by a line end")
	}
	return keys, nil
}
