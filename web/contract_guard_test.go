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

// contractExportOrder is the generated app module's fixed export order:
// API_FIELDS first (readBrowserAPIFields depends on it), the existing exports
// (including the generated age hints) in place, then API_ROUTES, API_TYPES, API_REQUIRED and the shared error
// types last, as renderAPIContract writes them.
var contractExportOrder = []string{"API_FIELDS", "LIMITS", "AVATAR_BUDDIES", "AVATAR_COLORS", "AGE_STARS_HINT", "AGE_COMBO_BONUS_HINT", "API_ROUTES", "API_TYPES", "API_REQUIRED", "API_ERROR_TYPES"}

// contractExportOrderProblems reports when the module's exports differ from
// the expected order: an export moved, missing, added or repeated.
func contractExportOrderProblems(src string, want []string) []string {
	var names []string
	for _, m := range contractExport.FindAllStringSubmatch(src, -1) {
		names = append(names, m[1])
	}
	if slices.Equal(names, want) {
		return nil
	}
	return []string{fmt.Sprintf("exports are %v, want exactly %v", names, want)}
}

func TestBrowserContractExportOrder(t *testing.T) {
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range contractExportOrderProblems(string(src), contractExportOrder) {
		t.Errorf("app/%s: %s", apiFieldModule, problem)
	}
	const (
		fields  = "export const API_FIELDS = [\"a_b\"];\n"
		limits  = "export const LIMITS = {\n  \"X\": 1\n};\n"
		buddies = "export const AVATAR_BUDDIES = [\"x\"];\n"
		colors  = "export const AVATAR_COLORS = [\"y\"];\n"
		hints   = "export const AGE_STARS_HINT = \"x\";\nexport const AGE_COMBO_BONUS_HINT = \"y\";\n"
		other   = "export const OTHER = [];\n"
		routes  = "export const API_ROUTES = {\n};\n"
		types   = "export const API_TYPES = {\n};\n"
		reqd    = "export const API_REQUIRED = {\n};\n"
		errors  = "export const API_ERROR_TYPES = {\n};\n"
		legacy  = fields + limits + buddies + colors + hints + routes + types
	)
	for _, tc := range []struct {
		label, src string
		want       int
	}{
		{"generator order", legacy + reqd + errors, 0},
		{"avatar exports swapped", fields + limits + colors + hints + buddies + routes + types + reqd + errors, 1},
		{"avatar export removed", fields + limits + buddies + routes + types + reqd + errors, 1},
		{"LIMITS moved after the avatar exports", fields + buddies + colors + hints + limits + routes + types + reqd + errors, 1},
		{"export added in the middle", fields + limits + buddies + colors + hints + other + routes + types + reqd + errors, 1},
		{"API_FIELDS not first", limits + fields + buddies + colors + hints + routes + types + reqd + errors, 1},
		{"no API_FIELDS", limits + buddies + colors + hints + routes + types + reqd + errors, 1},
		{"export appended after the error types", legacy + reqd + errors + other, 1},
		{"export between the required keys and the error types", legacy + reqd + other + errors, 1},
		{"route types swapped", fields + limits + buddies + colors + hints + types + routes + reqd + errors, 1},
		{"required keys before the types", fields + limits + buddies + colors + hints + routes + reqd + types + errors, 1},
		{"required keys after the error types", legacy + errors + reqd, 1},
		{"required keys missing", legacy + errors, 1},
		{"route types missing", fields + limits + buddies + colors + hints + reqd + errors, 1},
		{"error types missing", legacy + reqd, 1},
		{"error types before route types", fields + limits + buddies + colors + hints + errors + routes + types + reqd, 1},
		{"duplicate export", fields + limits + limits + buddies + colors + hints + routes + types + reqd + errors, 1},
		{"empty module", "", 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := contractExportOrderProblems(tc.src, contractExportOrder); len(got) != tc.want {
				t.Fatalf("got %v, want %d problems", got, tc.want)
			}
		})
	}
}

// apiTypeKeys reads the field keys of every type in the module's API_TYPES
// export, as the generator writes it: one `"Name": {fields},` line per type.
// A trailing ? (an omitempty field) is not part of the spelling.
func apiTypeKeys(src string) (map[string][]string, error) {
	decoded, err := browserAPITypes(src)
	if err != nil {
		return nil, err
	}
	return apiTypeKeysOf(decoded), nil
}

// apiTypeKeysOf lists each type's field keys from its field kinds.
func apiTypeKeysOf(decoded map[string]map[string]string) map[string][]string {
	types := make(map[string][]string, len(decoded))
	for name, fields := range decoded {
		types[name] = make([]string, 0, len(fields)) // an empty type is still declared
		for key := range fields {
			types[name] = append(types[name], key)
		}
	}
	return types
}

// apiRoute is one API_ROUTES row: the request and response type names, with
// the leading @ cut; an empty name is a route with no body (null).
type apiRoute struct{ request, response string }

var apiRouteKey = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) /\S*$`)

// apiExportBody returns the lines between an export's opening line and its
// closing "};" line, for the generator's one-entry-per-line exports.
func apiExportBody(src, name string) ([]string, error) {
	_, body, found := strings.Cut(src, "export const "+name+" = {\n")
	if !found {
		return nil, fmt.Errorf("no %s export", name)
	}
	body, _, found = strings.Cut(body, "};\n")
	if !found {
		return nil, fmt.Errorf("%s is not terminated", name)
	}
	if body == "" {
		return nil, fmt.Errorf("%s lists no entry", name)
	}
	return strings.Split(strings.TrimSuffix(body, "\n"), "\n"), nil
}

// apiExportEntry splits one `"key": value,` line of a generated export.
func apiExportEntry(export, line string) (key, value string, err error) {
	line = strings.TrimSuffix(strings.TrimSpace(line), ",")
	rest, ok := strings.CutPrefix(line, `"`)
	if ok {
		key, value, ok = strings.Cut(rest, `": `)
	}
	if !ok || key == "" {
		return "", "", fmt.Errorf("%s line %q is not one entry", export, line)
	}
	return key, value, nil
}

// decodeWholeJSON decodes value as exactly one JSON value into v: anything
// but whitespace after it (an extra ] or }, a second value) is an error.
// Decoder.More is no such check: it reports false at a closing bracket or
// brace as well as at the end of the input.
func decodeWholeJSON(value string, v any, disallowUnknown bool) error {
	decoder := json.NewDecoder(strings.NewReader(value))
	if disallowUnknown {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(v); err != nil {
		return err
	}
	if rest := strings.TrimSpace(value[decoder.InputOffset():]); rest != "" {
		return fmt.Errorf("unexpected %q after the JSON value", rest)
	}
	return nil
}

// browserAPITypes reads API_TYPES: one `"Name": {"key":"kind",...},` line per
// type, the field kinds keyed by spelling with an optional ? cut. The body,
// field-spelling and required-key checks all read types through it.
func browserAPITypes(src string) (map[string]map[string]string, error) {
	lines, err := apiExportBody(src, "API_TYPES")
	if err != nil {
		return nil, err
	}
	types := make(map[string]map[string]string, len(lines))
	for _, line := range lines {
		name, value, err := apiExportEntry("API_TYPES", line)
		if err != nil {
			return nil, err
		}
		if _, dup := types[name]; dup {
			return nil, fmt.Errorf("API_TYPES lists %q twice", name)
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(value), &fields); err != nil {
			return nil, fmt.Errorf("API_TYPES %s: %w", name, err)
		}
		types[name] = make(map[string]string, len(fields))
		for field, kind := range fields {
			types[name][strings.TrimSuffix(field, "?")] = kind
		}
	}
	return types, nil
}

// apiRoutes reads the module's API_ROUTES export, as the generator writes it:
// one `"METHOD /path": {"request":T,"response":T},` line per route, each T
// null or an "@Name" string. The map is keyed by the route's own spelling.
func apiRoutes(src string) (map[string]apiRoute, error) {
	lines, err := apiExportBody(src, "API_ROUTES")
	if err != nil {
		return nil, err
	}
	routes := make(map[string]apiRoute, len(lines))
	for _, line := range lines {
		key, value, err := apiExportEntry("API_ROUTES", line)
		if err != nil {
			return nil, err
		}
		if !apiRouteKey.MatchString(key) {
			return nil, fmt.Errorf("API_ROUTES key %q is not METHOD /path", key)
		}
		if _, dup := routes[key]; dup {
			return nil, fmt.Errorf("API_ROUTES lists %q twice", key)
		}
		var decoded struct{ Request, Response *string }
		err = decodeWholeJSON(value, &decoded, true)
		if err != nil || decoded.Request == nil && !strings.Contains(value, `"request":null`) || decoded.Response == nil && !strings.Contains(value, `"response":null`) {
			return nil, fmt.Errorf("API_ROUTES %s: want {\"request\":T,\"response\":T}, got %s (%v)", key, value, err)
		}
		route := apiRoute{}
		for i, ref := range []*string{decoded.Request, decoded.Response} {
			name := ""
			if ref != nil {
				var ok bool
				if name, ok = strings.CutPrefix(*ref, "@"); !ok || name == "" {
					return nil, fmt.Errorf("API_ROUTES %s: type %q is not null or @Name", key, *ref)
				}
			}
			if i == 0 {
				route.request = name
			} else {
				route.response = name
			}
		}
		routes[key] = route
	}
	return routes, nil
}

// apiRequired reads the module's API_REQUIRED export: one
// `"Type": ["key",...],` line per request type. Every type must be one of
// types and every required key one of its keys.
func apiRequired(src string, types map[string][]string) (map[string][]string, error) {
	lines, err := apiExportBody(src, "API_REQUIRED")
	if err != nil {
		return nil, err
	}
	required := make(map[string][]string, len(lines))
	for _, line := range lines {
		name, value, err := apiExportEntry("API_REQUIRED", line)
		if err != nil {
			return nil, err
		}
		if _, dup := required[name]; dup {
			return nil, fmt.Errorf("API_REQUIRED lists %q twice", name)
		}
		keys, known := types[name]
		if !known {
			return nil, fmt.Errorf("API_REQUIRED type %s is not in API_TYPES", name)
		}
		var decoded []string
		if err := decodeWholeJSON(value, &decoded, false); err != nil || decoded == nil {
			return nil, fmt.Errorf("API_REQUIRED type %s: want a JSON array of keys, got %s (%v)", name, value, err)
		}
		for _, key := range decoded {
			if !slices.Contains(keys, key) {
				return nil, fmt.Errorf("API_REQUIRED type %s requires %q, which the type does not declare", name, key)
			}
		}
		required[name] = decoded
	}
	return required, nil
}

// apiContract is the generated module's per-endpoint facts, cross-checked:
// every route's request type is declared in API_TYPES and has an
// API_REQUIRED entry. It is the one reader the body guard and the contract
// tests share.
type apiContract struct {
	// routes is keyed by METHOD + the path with every {wildcard} spelled {id},
	// the shape a browser call's path resolves to.
	routes   map[string]apiRoute
	types    map[string][]string
	kinds    map[string]map[string]string // type -> field (no ?) -> wire kind
	required map[string][]string
}

func apiRouteShape(key string) string {
	method, pathname, _ := strings.Cut(key, " ")
	segments := strings.Split(pathname, "/")
	for i, segment := range segments {
		if routeWildcard.MatchString(segment) {
			segments[i] = routeID
		}
	}
	return method + " " + strings.Join(segments, "/")
}

func loadAPIContract(src string) (apiContract, error) {
	kinds, err := browserAPITypes(src)
	if err != nil {
		return apiContract{}, err
	}
	types := apiTypeKeysOf(kinds)
	raw, err := apiRoutes(src)
	if err != nil {
		return apiContract{}, err
	}
	required, err := apiRequired(src, types)
	if err != nil {
		return apiContract{}, err
	}
	contract := apiContract{routes: make(map[string]apiRoute, len(raw)), types: types, kinds: kinds, required: required}
	for key, route := range raw {
		shape := apiRouteShape(key)
		if _, dup := contract.routes[shape]; dup {
			return apiContract{}, fmt.Errorf("API_ROUTES %q has the same shape as another route", key)
		}
		contract.routes[shape] = route
		if route.request == "" {
			continue
		}
		if _, ok := types[route.request]; !ok {
			return apiContract{}, fmt.Errorf("API_ROUTES %s: request type %s is not in API_TYPES", key, route.request)
		}
		if _, ok := required[route.request]; !ok {
			return apiContract{}, fmt.Errorf("API_ROUTES %s: request type %s has no API_REQUIRED entry", key, route.request)
		}
	}
	return contract, nil
}

func TestBrowserContractReadersRejectMalformedExports(t *testing.T) {
	const (
		types  = "export const API_TYPES = {\n  \"T\": {\"a\":\"string\",\"b?\":\"string\"},\n};\n"
		routes = "export const API_ROUTES = {\n  \"POST /api/v1/t\": {\"request\":\"@T\",\"response\":null},\n};\n"
		reqd   = "export const API_REQUIRED = {\n  \"T\": [\"a\"],\n};\n"
	)
	good := routes + types + reqd
	got, err := loadAPIContract(good)
	if err != nil || got.routes["POST /api/v1/t"].request != "T" || !slices.Equal(got.required["T"], []string{"a"}) {
		t.Fatalf("loadAPIContract(good) = %+v, %v", got, err)
	}
	for _, tc := range []struct{ label, src, want string }{
		{"routes missing", types + reqd, "no API_ROUTES"},
		{"routes unterminated", types + reqd + strings.TrimSuffix(routes, "};\n"), "API_ROUTES is not terminated"},
		{"routes empty", strings.Replace(routes, "  \"POST /api/v1/t\": {\"request\":\"@T\",\"response\":null},\n", "", 1) + types + reqd, "lists no entry"},
		{"routes line not an entry", strings.Replace(good, `"POST /api/v1/t": {`, `POST /api/v1/t {`, 1), "not one entry"},
		{"route key without a method", strings.Replace(good, `"POST /api/v1/t"`, `"/api/v1/t"`, 1), "not METHOD /path"},
		{"route key with an unknown verb", strings.Replace(good, `"POST /api/v1/t"`, `"FETCH /api/v1/t"`, 1), "not METHOD /path"},
		{"route not json", strings.Replace(good, `{"request":"@T","response":null}`, `{request:"@T"}`, 1), "want"},
		{"route missing response", strings.Replace(good, `,"response":null`, ``, 1), "want"},
		{"route missing request", strings.Replace(good, `"request":"@T",`, ``, 1), "want"},
		{"route with an extra field", strings.Replace(good, `"response":null}`, `"response":null,"x":1}`, 1), "want"},
		{"route type without @", strings.Replace(good, `"@T"`, `"T"`, 1), "not null or @Name"},
		{"route type a bare @", strings.Replace(good, `"@T"`, `"@"`, 1), "not null or @Name"},
		{"route listed twice", strings.Replace(good, "};\nexport const API_TYPES", "  \"POST /api/v1/t\": {\"request\":null,\"response\":null},\n};\nexport const API_TYPES", 1), "twice"},
		{"two routes one shape", strings.Replace(good, "};\nexport const API_TYPES", "  \"POST /api/v1/{x}\": {\"request\":null,\"response\":null},\n  \"POST /api/v1/{y}\": {\"request\":null,\"response\":null},\n};\nexport const API_TYPES", 1), "same shape"},
		{"request type not declared", strings.Replace(good, `"@T"`, `"@Missing"`, 1), "not in API_TYPES"},
		{"required missing", routes + types, "no API_REQUIRED"},
		{"required unterminated", strings.TrimSuffix(good, "};\n"), "API_REQUIRED is not terminated"},
		{"required empty", routes + types + "export const API_REQUIRED = {\n};\n", "lists no entry"},
		{"required line not an entry", strings.Replace(good, `"T": ["a"]`, `T: ["a"]`, 1), "not one entry"},
		{"required not an array", strings.Replace(good, `["a"]`, `"a"`, 1), "JSON array"},
		{"required with trailing text", strings.Replace(good, `["a"],`, `["a"] x,`, 1), "JSON array"},
		{"required with an extra closing bracket", strings.Replace(good, `["a"],`, `["a"]],`, 1), "JSON array"},
		{"required with an extra closing brace", strings.Replace(good, `["a"],`, `["a"]},`, 1), "JSON array"},
		{"required with a second value", strings.Replace(good, `["a"],`, `["a"] [],`, 1), "JSON array"},
		{"route with an extra closing brace", strings.Replace(good, `"response":null},`, `"response":null}},`, 1), "want"},
		{"route with an extra closing bracket", strings.Replace(good, `"response":null},`, `"response":null}],`, 1), "want"},
		{"route with a second value", strings.Replace(good, `"response":null},`, `"response":null} {},`, 1), "want"},
		{"required null", strings.Replace(good, `["a"]`, `null`, 1), "JSON array"},
		{"required key not in its type", strings.Replace(good, `["a"]`, `["a","zz"]`, 1), `requires "zz"`},
		{"required key only an optional spelling", strings.Replace(good, `["a"]`, `["a","b?"]`, 1), `requires "b?"`},
		{"required type not in API_TYPES", strings.Replace(good, `"T": ["a"]`, `"U": ["a"]`, 1), "not in API_TYPES"},
		{"required type listed twice", routes + types + "export const API_REQUIRED = {\n  \"T\": [\"a\"],\n  \"T\": [],\n};\n", "twice"},
		{"request type without a required entry", routes + strings.Replace(types, "};\n", "  \"U\": {\"a\":\"string\"},\n};\n", 1) + strings.Replace(reqd, `"T": ["a"]`, `"U": []`, 1), "request type T has no API_REQUIRED"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := loadAPIContract(tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("loadAPIContract error = %v, want one containing %q", err, tc.want)
			}
		})
	}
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
	if !fields["password_min_length"] {
		t.Error("API_FIELDS is missing the public auth config's password_min_length field")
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
