package web

import (
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const apiV1 = "/api/v1"

// apiFallback is the API mux's one methodless pattern, its JSON 404 for
// unknown API paths. It serves no route, so API_ROUTES omits it.
const apiFallback = "/api/"

// apiMuxPatterns reads every pattern NewRouter registers on the api mux
// through the closed-world reader (readNewRouter, router_reader_test.go):
// a use of a mux the reader cannot account for (a method value, the mux
// passed to a helper), a non-literal API pattern, or an outer pattern not
// shown to stay outside /api is an error, never a skip.
func apiMuxPatterns(src []byte) ([]string, error) {
	embedSrc, err := os.ReadFile("embed.go")
	if err != nil {
		return nil, err
	}
	sliceValues, err := stringSliceVars(embedSrc)
	if err != nil {
		return nil, err
	}
	regs, err := readNewRouter(src, sliceValues)
	if err != nil {
		return nil, err
	}
	var api []string
	for _, reg := range regs {
		if reg.onAPI {
			api = append(api, reg.pattern)
		}
	}
	return api, nil
}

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
			continue // the GET route's alias; an explicit HEAD is reported below
		}
		registered[shape] = true
	}
	// A registration the shape parser skipped would otherwise go unchecked:
	// every API mux pattern but the fallback must be a classified route.
	patterns, err := apiMuxPatterns(routerSrc)
	if err != nil {
		return []string{err.Error()}
	}
	routes := 0
	for _, pattern := range patterns {
		method, path, hasMethod := strings.Cut(pattern, " ")
		switch {
		case pattern == apiFallback:
		case !hasMethod:
			problems = append(problems, "router.go registers the methodless API pattern "+strconv.Quote(pattern)+"; only the "+apiFallback+" fallback may be methodless")
		case method == "HEAD":
			problems = append(problems, "router.go registers an explicit "+pattern+"; declare how API_ROUTES covers it")
		case !strings.HasPrefix(path, apiV1+"/"):
			problems = append(problems, "router.go registers "+strconv.Quote(pattern)+" on the API mux outside "+apiV1)
		default:
			routes++
		}
	}
	if routes != len(registered) {
		problems = append(problems, "router.go has "+strconv.Itoa(routes)+" API route patterns but routerRouteShapes classified "+strconv.Itoa(len(registered))+"; a pattern it skips is not checked")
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
	api := http.NewServeMux()
	mux := http.NewServeMux()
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
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle("GET /api/v1/a/{rest...}", x)
}`, []string{"GET /a"}, "a pattern it skips is not checked"},
		{"explicit HEAD route", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("HEAD /api/v1/a", x)
}`, []string{}, "explicit HEAD /api/v1/a"},
		{"explicit HEAD beside its GET", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle("HEAD /api/v1/a", x)
}`, []string{"GET /a"}, "explicit HEAD /api/v1/a"},
		// An undeclared methodless endpoint on the API mux is a live route.
		{"undeclared methodless endpoint", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.HandleFunc("/api/v1/auth/features", googleH.AuthConfig)
	api.HandleFunc("/api/", y)
}`, []string{"GET /a"}, `methodless API pattern "/api/v1/auth/features"`},
		{"methodless subtree", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle("/api/v1/", x)
}`, []string{"GET /a"}, `methodless API pattern "/api/v1/"`},
		{"route outside /api/v1", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle("GET /api/v2/a", x)
}`, []string{"GET /a"}, "on the API mux outside /api/v1"},
		{"API path on the outer mux", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	mux.HandleFunc("GET /api/v1/b", y)
}`, []string{"GET /a"}, "outside the api mux"},
		{"computed API mux pattern", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	api.Handle(prefix+"/b", x)
}`, []string{"GET /a"}, "not a string literal"},
		// The finding's case: a method value registers a live API route
		// that no direct api.Handle call shows.
		{"method-value alias of the api mux", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	public := api.HandleFunc
	public("GET /api/v1/auth/features", googleH.AuthConfig)
}`, []string{"GET /a"}, "uses the mux api other than"},
		{"api mux passed to a helper", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	registerExtras(api)
}`, []string{"GET /a"}, "uses the mux api other than"},
		{"computed outer pattern under /api/", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	for _, p := range []string{"/{$}", "/api/v1/b"} {
		mux.HandleFunc("GET "+p, page)
	}
}`, []string{"GET /a"}, `the API path "GET /api/v1/b" outside the api mux`},
		{"computed outer pattern of unknown values", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	for _, p := range pages() {
		mux.HandleFunc("GET "+p, page)
	}
}`, []string{"GET /a"}, "cannot be shown to stay outside /api"},
		{"computed outer pages outside /api pass", `package http
func NewRouter() {
	api := http.NewServeMux()
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	api.Handle("GET /api/v1/a", x)
	for _, p := range []string{"/{$}", "/verify-email"} {
		mux.HandleFunc("GET "+p, page)
	}
	for _, p := range web.AppAssetPaths {
		mux.Handle("GET "+p, files)
	}
	return wrap(mux)
}`, []string{"GET /a"}, ""},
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
