package web

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const apiV1 = "/api/v1"

// Every literal API registration, whether or not routerRouteShapes can
// classify it: the shared parser skips patterns with an odd segment.
var routerAPILiteral = regexp.MustCompile(`"[A-Z]+ ` + apiV1 + `/[^"]*"`)

// apiRouteShape turns an API_ROUTES key ("GET /households/{householdID}")
// into the shape routerRouteShapes reports for the same registration.
func apiRouteShape(key string) (string, bool) {
	method, pathname, ok := strings.Cut(key, " ")
	if !ok || method == "" || !strings.HasPrefix(pathname, "/") {
		return "", false
	}
	segments := strings.Split(pathname[1:], "/")
	for i, segment := range segments {
		switch {
		case routeWildcard.MatchString(segment):
			segments[i] = routeID
		case !browserRouteSegment.MatchString(segment):
			return "", false
		}
	}
	return method + " " + apiV1 + "/" + strings.Join(segments, "/"), true
}

// apiRouteProblems compares API_ROUTES keys with the routes NewRouter
// registers on the API mux. HEAD aliases of GET routes are not declared.
func apiRouteProblems(keys []string, routerSrc []byte) []string {
	shapes, err := routerRouteShapes(routerSrc)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	registered := make(map[string]bool)
	for _, shape := range slices.Sorted(maps.Keys(shapes)) {
		if strings.HasPrefix(shape, "HEAD ") {
			if !shapes["GET "+strings.TrimPrefix(shape, "HEAD ")] {
				problems = append(problems, "router.go registers an explicit "+shape+"; declare how API_ROUTES covers it")
			}
			continue
		}
		registered[shape] = true
	}
	// A registration the shape parser skipped would otherwise go unchecked.
	if literals := len(routerAPILiteral.FindAll(routerSrc, -1)); literals != len(registered) {
		problems = append(problems, "router.go has "+strconv.Itoa(literals)+" API pattern literals but routerRouteShapes classified "+strconv.Itoa(len(registered))+"; a pattern it skips is not checked")
	}
	declared := make(map[string]string)
	for _, key := range keys {
		shape, ok := apiRouteShape(key)
		if !ok {
			problems = append(problems, "API_ROUTES key "+key+" is not METHOD /path with plain segments and {name} wildcards")
			continue
		}
		if first, dup := declared[shape]; dup {
			problems = append(problems, "API_ROUTES declares "+shape+" twice ("+first+", "+key+")")
			continue
		}
		declared[shape] = key
		if !registered[shape] {
			problems = append(problems, "API_ROUTES declares "+key+", which NewRouter does not register")
		}
	}
	for _, shape := range slices.Sorted(maps.Keys(registered)) {
		if _, ok := declared[shape]; !ok {
			problems = append(problems, "NewRouter registers "+shape+", which API_ROUTES does not declare")
		}
	}
	return problems
}

func TestBrowserAPIRoutesCoverRouter(t *testing.T) {
	src, err := os.ReadFile("../internal/http/router.go")
	if err != nil {
		t.Fatal(err)
	}
	keys := readBrowserAPIRoutes(t)
	if len(keys) == 0 {
		t.Fatal("API_ROUTES declares no route")
	}
	for _, problem := range apiRouteProblems(keys, src) {
		t.Error(problem + " (regenerate: UPDATE_CONTRACT=1 go test ./internal/http/handlers -run '^TestAPIContractFresh$' -count=1)")
	}
}

func TestBrowserAPIRoutesRejectDrift(t *testing.T) {
	const router = `package http
func NewRouter() {
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a/{aID}", x)
	api.Handle("POST /api/v1/a", x)
	api.HandleFunc("/api/", y)
}`
	for _, tc := range []struct {
		name   string
		router string
		keys   []string
		want   string // empty: no problem
	}{
		{"match, HEAD alias not declared", router, []string{"GET /a/{id}", "POST /a"}, ""},
		{"any wildcard name", router, []string{"GET /a/{x}", "POST /a"}, ""},
		{"route missing from table", router, []string{"GET /a/{id}"}, "NewRouter registers POST /api/v1/a, which API_ROUTES does not declare"},
		{"table route the router lacks", router, []string{"GET /a/{id}", "POST /a", "DELETE /a"}, "API_ROUTES declares DELETE /a, which NewRouter does not register"},
		{"method differs", router, []string{"GET /a/{id}", "PUT /a"}, "API_ROUTES declares PUT /a, which NewRouter does not register"},
		{"duplicate entry", router, []string{"GET /a/{id}", "GET /a/{other}", "POST /a"}, "API_ROUTES declares GET /api/v1/a/{id} twice"},
		{"malformed key", router, []string{"GET /a/{id}", "POST /a", "oops"}, "API_ROUTES key oops is not"},
		{"literal segment is not a wildcard", router, []string{"GET /a/pending", "POST /a"}, "which NewRouter does not register"},
		{"pattern the shape parser skips", `package http
func NewRouter() {
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle("GET /api/v1/a/{rest...}", x)
}`, []string{"GET /a"}, "a pattern it skips is not checked"},
		{"explicit HEAD route", `package http
func NewRouter() {
	mux.Handle("/api/", api)
	api.Handle("HEAD /api/v1/a", x)
}`, []string{}, "explicit HEAD /api/v1/a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := strings.Join(apiRouteProblems(tc.keys, []byte(tc.router)), "\n")
			if tc.want == "" && problems != "" {
				t.Fatalf("problems = %q, want none", problems)
			}
			if !strings.Contains(problems, tc.want) {
				t.Fatalf("problems = %q, want %q", problems, tc.want)
			}
		})
	}
}

func TestBrowserAPIRouteKeysParse(t *testing.T) {
	const ok = "// header\nexport const API_FIELDS = [\"a\"];\nexport const API_ROUTES = {\n  \"GET /a\": {\"request\":null,\"response\":\"@x\"},\n  \"GET /a\": {\"request\":null,\"response\":null},\n};\nexport const API_TYPES = {};\n"
	keys, err := apiRouteKeys(ok)
	if err != nil || !slices.Equal(keys, []string{"GET /a", "GET /a"}) {
		t.Fatalf("keys = %v, err = %v; want both keys, duplicates kept", keys, err)
	}
	for name, src := range map[string]string{
		"no export":    "export const API_FIELDS = [];\n",
		"not object":   "\nexport const API_ROUTES = [];\n",
		"truncated":    "\nexport const API_ROUTES = {\"GET /a\": {}",
		"no semicolon": "\nexport const API_ROUTES = {}\n",
	} {
		if _, err := apiRouteKeys(src); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
