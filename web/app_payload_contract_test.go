package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// Keys are indexed by exact method and relative path shape, like the route
// guard. A nil key set represents request:null, not a missing route row.
type browserPayloadRoute struct {
	pattern string
	keys    map[string]bool
}

type browserPayloadCatalog map[string]browserPayloadRoute

func browserPayloadExport(src, name string) (string, error) {
	matches := contractExport.FindAllStringSubmatchIndex(src, -1)
	var value string
	found := false
	for i, m := range matches {
		if src[m[2]:m[3]] != name {
			continue
		}
		if found {
			return "", fmt.Errorf("duplicate %s export", name)
		}
		found = true
		end := len(src)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		var ok bool
		value, ok = strings.CutSuffix(strings.TrimSpace(src[m[1]:end]), ";")
		if !ok {
			return "", fmt.Errorf("%s export must end in a semicolon", name)
		}
	}
	if !found {
		return "", fmt.Errorf("missing %s export", name)
	}
	return value, nil
}

// Decode an exact JSON object without silently taking the last occurrence of
// a key. The outer exports, route rows and field sets must be unambiguous.
func browserPayloadObject(src string) (map[string]json.RawMessage, error) {
	if !json.Valid([]byte(src)) || !strings.HasPrefix(strings.TrimSpace(src), "{") {
		return nil, fmt.Errorf("expected a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(src))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	entries := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("expected a JSON object key")
		}
		if _, exists := entries[key]; exists {
			return nil, fmt.Errorf("duplicate JSON key %q", key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		entries[key] = value
	}
	return entries, nil
}

func browserAppPayloadShape(pattern string) (string, error) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || !browserRouteSegment.MatchString(method) || !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("invalid route %q", pattern)
	}
	segments := strings.Split(path[1:], "/")
	for i, segment := range segments {
		switch {
		case routeWildcard.MatchString(segment):
			segments[i] = routeID
		case !browserRouteSegment.MatchString(segment):
			return "", fmt.Errorf("invalid route %q", pattern)
		}
	}
	return method + " /" + strings.Join(segments, "/"), nil
}

func browserPayloadExportObject(src, name string) (map[string]json.RawMessage, error) {
	value, err := browserPayloadExport(src, name)
	if err != nil {
		return nil, err
	}
	// The generator writes a JS trailing comma after the final export row.
	// Allow it only at the outer boundary; rows and type objects are JSON.
	if body, ok := strings.CutSuffix(strings.TrimSpace(value), "}"); ok {
		body = strings.TrimRight(body, " \t\r\n")
		value = strings.TrimSuffix(body, ",") + "}"
	}
	entries, err := browserPayloadObject(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s must not be empty", name)
	}
	return entries, nil
}

func browserPayloadTypes(src string) (map[string]map[string]bool, error) {
	entries, err := browserPayloadExportObject(src, "API_TYPES")
	if err != nil {
		return nil, err
	}
	types := make(map[string]map[string]bool, len(entries))
	for name, raw := range entries {
		fields, err := browserPayloadObject(string(raw))
		if err != nil {
			return nil, fmt.Errorf("API_TYPES %q: %w", name, err)
		}
		keys := make(map[string]bool, len(fields))
		for field, rawType := range fields {
			key := strings.TrimSuffix(field, "?")
			var descriptor string
			if !browserAPISelector.MatchString(key) || keys[key] || json.Unmarshal(rawType, &descriptor) != nil || descriptor == "" {
				return nil, fmt.Errorf("API_TYPES %q: invalid or ambiguous field %q", name, field)
			}
			keys[key] = true
		}
		types[name] = keys
	}
	return types, nil
}

func loadBrowserPayloadCatalog(src string) (browserPayloadCatalog, error) {
	types, err := browserPayloadTypes(src)
	if err != nil {
		return nil, err
	}
	entries, err := browserPayloadExportObject(src, "API_ROUTES")
	if err != nil {
		return nil, err
	}
	catalog := make(browserPayloadCatalog, len(entries))
	for _, pattern := range slices.Sorted(maps.Keys(entries)) {
		shape, err := browserAppPayloadShape(pattern)
		if err != nil {
			return nil, fmt.Errorf("API_ROUTES: %w", err)
		}
		if previous, exists := catalog[shape]; exists {
			return nil, fmt.Errorf("API_ROUTES: duplicate normalized shape %q (%q and %q)", shape, previous.pattern, pattern)
		}
		row, err := browserPayloadObject(string(entries[pattern]))
		if err != nil {
			return nil, fmt.Errorf("API_ROUTES %q: %w", pattern, err)
		}
		raw, ok := row["request"]
		if !ok {
			return nil, fmt.Errorf("API_ROUTES %q: missing request descriptor", pattern)
		}
		route := browserPayloadRoute{pattern: pattern}
		if string(raw) != "null" {
			var ref string
			if err := json.Unmarshal(raw, &ref); err != nil || !strings.HasPrefix(ref, "@") || len(ref) == 1 {
				return nil, fmt.Errorf("API_ROUTES %q: invalid request descriptor %s", pattern, raw)
			}
			route.keys, ok = types[ref[1:]]
			if !ok {
				return nil, fmt.Errorf("API_ROUTES %q: unknown request type %q", pattern, ref)
			}
		}
		catalog[shape] = route
	}
	return catalog, nil
}

func browserPayloadKeys(js browserRouteSource, body []catchToken) map[catchToken]string {
	keys := make(map[catchToken]string)
	start := 1
	for i := 1; i < len(body); i++ {
		switch body[i].kind {
		case "(", "[", "{":
			i = catchGroupEnd(body, i)
		case ",", "}":
			property := body[start:i]
			switch {
			case len(property) == 1 && browserAPISelector.MatchString(property[0].kind):
				keys[property[0]] = property[0].kind
			case len(property) >= 2 && property[1].kind == ":":
				key := property[0].kind
				if quoted, ok := routeQuoted(js.text(property[:1])); ok {
					key = quoted
				}
				keys[property[0]] = key
			}
			start = i + 1
		}
	}
	return keys
}

func browserAppPayloadProblems(js browserRouteSource, household string, fields map[string]bool, catalog browserPayloadCatalog) []string {
	var problems []string
	for i, tok := range js.tokens {
		switch tok.kind {
		case "api", "publicApi", "admin", "adminRequest", "request":
		default:
			continue
		}
		if i+1 >= len(js.tokens) || js.tokens[i+1].kind != "(" || i > 0 && js.tokens[i-1].kind == "function" {
			continue
		}
		args := js.args(i + 1)
		if len(args) < 3 || js.forwards(i, tok.kind, args) {
			continue
		}
		body := args[2]
		if len(body) < 2 || body[0].kind != "{" || catchGroupEnd(body, 0) != len(body)-1 {
			continue
		}
		method, _ := routeQuoted(js.text(args[0]))
		switch method {
		case "POST", "PUT", "PATCH", "DELETE":
		default:
			continue
		}
		path, ok := js.pathname(args[1], i, household)
		if !ok || !strings.HasPrefix(path, "/") {
			continue // Unresolved methods and paths belong to the route guard.
		}
		path, _, _ = strings.Cut(path, "?")
		shape := method + " " + path
		route, ok := catalog[shape]
		if !ok {
			line, col := browserCatchLocation(js.src[:tok.start])
			problems = append(problems, fmt.Sprintf("%s:%d:%d: %s: no generated request entry", js.file, line, col, shape))
			continue
		}
		for key, name := range browserPayloadKeys(js, body) {
			if fields[name] && !route.keys[name] {
				line, col := browserCatchLocation(js.src[:key.start])
				problems = append(problems, fmt.Sprintf("%s:%d:%d: %s: request does not declare key %q", js.file, line, col, route.pattern, name))
			}
		}
	}
	slices.Sort(problems)
	return problems
}

func browserPayloadContractSource(t *testing.T) string {
	t.Helper()
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}

func readBrowserPayloadCatalog(t *testing.T) browserPayloadCatalog {
	t.Helper()
	catalog, err := loadBrowserPayloadCatalog(browserPayloadContractSource(t))
	if err != nil {
		t.Fatalf("app/%s: %v", apiFieldModule, err)
	}
	return catalog
}

func TestBrowserPayloadsMatchRouteRequests(t *testing.T) {
	catalog := readBrowserPayloadCatalog(t)
	fields := readBrowserAPIFields(t)
	files := appJS(t)
	household, err := newBrowserRouteSource("app/js/grownups.js", files["js/grownups.js"]).householdPrefix()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == apiFieldModule {
			continue
		}
		for _, problem := range browserAppPayloadProblems(newBrowserRouteSource("app/"+name, files[name]), household, fields, catalog) {
			t.Error(problem)
		}
	}
}

func TestBrowserPayloadsRejectBadCatalog(t *testing.T) {
	src := browserPayloadContractSource(t)
	const reward = `"POST /households/{householdID}/rewards": {"request":"@rewardRequest","response":"@rewardJSON"},`
	for _, tc := range []struct {
		name, from, to, want string
	}{
		{"missing routes", "export const API_ROUTES = ", "export const RENAMED_ROUTES = ", "missing API_ROUTES export"},
		{"missing types", "export const API_TYPES = ", "export const RENAMED_TYPES = ", "missing API_TYPES export"},
		{"malformed routes", "export const API_ROUTES = {", "export const API_ROUTES = [", "API_ROUTES: expected a JSON object"},
		{"malformed types", "export const API_TYPES = {", "export const API_TYPES = [", "API_TYPES: expected a JSON object"},
		{"trailing comma inside route row", reward, strings.Replace(reward, "},", ",},", 1), "API_ROUTES: expected a JSON object"},
		{"missing request descriptor", reward, strings.Replace(reward, `"request":"@rewardRequest",`, "", 1), "missing request descriptor"},
		{"malformed request descriptor", reward, strings.Replace(reward, `"@rewardRequest"`, `[]`, 1), "invalid request descriptor"},
		{"dangling request type", reward, strings.Replace(reward, "@rewardRequest", "@unknownRewardRequest", 1), `unknown request type "@unknownRewardRequest"`},
		{"duplicate route key", reward, reward + "\n" + reward, `duplicate JSON key "POST /households/{householdID}/rewards"`},
		{"duplicate normalized shape", reward, reward + "\n" + strings.Replace(reward, "{householdID}", "{other}", 1), `duplicate normalized shape "POST /households/{id}/rewards"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(src, tc.from, tc.to, 1)
			if changed == src {
				t.Fatalf("cannot find catalog fixture %q", tc.from)
			}
			if _, err := loadBrowserPayloadCatalog(changed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("catalog error = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("missing route row", func(t *testing.T) {
		changed := strings.Replace(src, reward, "", 1)
		catalog, err := loadBrowserPayloadCatalog(changed)
		if err != nil {
			t.Fatal(err)
		}
		// An empty literal must still do the route lookup even when it has no
		// known keys to check. Contrast the catalogued @emptyBody controls.
		js := newBrowserRouteSource("app/js/grownups.js", `admin('POST', hpath('/rewards'), {});`)
		want := []string{"app/js/grownups.js:1:1: POST /households/{id}/rewards: no generated request entry"}
		if got := browserAppPayloadProblems(js, "/households/{id}", readBrowserAPIFields(t), catalog); !slices.Equal(got, want) {
			t.Fatalf("payload diagnostics = %v, want %v", got, want)
		}
	})
}

func TestBrowserPayloadsRejectWrongRouteKeys(t *testing.T) {
	catalog := readBrowserPayloadCatalog(t)
	fields := readBrowserAPIFields(t)
	const file = "app/js/grownups.js"
	const household = "/households/{id}"
	const quest = `admin('POST', hpath('/quests'), { points: n });`
	const approve = "admin('POST', hpath(`/quest-completions/${c.id}/approve`), {});"
	router, err := os.ReadFile("../internal/http/router.go")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routerRouteShapes(router)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, src string
		want            []string
	}{
		{"quest key on quest", file, quest, nil},
		{"quest key on reward", file, strings.Replace(quest, "/quests", "/rewards", 1), []string{
			`app/js/grownups.js:2:38: POST /households/{householdID}/rewards: request does not declare key "points"`,
		}},
		{"quoted key through ctx.admin", "app/js/tools.js", `ctx.admin('POST', ctx.hpath('/rewards'), { 'points': n });`, []string{
			`app/js/tools.js:2:46: POST /households/{householdID}/rewards: request does not declare key "points"`,
		}},
		{"shorthand key on wrong method", "app/js/auth.js", `api('PUT', '/me', { email });`, []string{
			`app/js/auth.js:2:23: PUT /me: request does not declare key "email"`,
		}},
		{"shorthand key on right method", "app/js/auth.js", `api('DELETE', '/me', { email });`, nil},
		{"refresh", "app/js/api.js", `request('POST', '/auth/refresh', { 'refresh_token': rt, device_name: device }, {});`, nil},
		{"empty action", file, approve, nil},
		{"nonempty action", file, strings.Replace(approve, "{}", "{ points }", 1), []string{
			`app/js/grownups.js:2:64: POST /households/{householdID}/quest-completions/{completionID}/approve: request does not declare key "points"`,
		}},
		{"no body", "app/js/api.js", `publicApi('POST', '/auth/logout');`, nil},
		{"known key on no-body route", "app/js/api.js", `publicApi('POST', '/auth/logout', { points });`, []string{
			`app/js/api.js:2:39: POST /auth/logout: request does not declare key "points"`,
		}},
		{"forwarder", file, `function admin(method, path, body) { return api(method, path, body); }`, nil},
		{"indirect body", file, `const body = { points }; admin('POST', hpath('/rewards'), body);`, nil},
		{"nested and computed keys, spread and unknown names", file,
			`admin('POST', hpath('/rewards?x=1'), { description: f({ points: n }, { points }), ['points']: n, ...points, local: n });`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := newBrowserRouteSource(tc.file, "\n  "+tc.src)
			if got := js.violations(routes, "/api/v1", household); len(got) != 0 {
				t.Fatalf("route guard: %v", got)
			}
			if got := browserAPIFieldProblems(tc.file, js.src, fields); len(got) != 0 {
				t.Fatalf("spelling guard: %v", got)
			}
			if got := browserAppPayloadProblems(js, household, fields, catalog); !slices.Equal(got, tc.want) {
				t.Fatalf("payload diagnostics = %v, want %v", got, tc.want)
			}
		})
	}
}
