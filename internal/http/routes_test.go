package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/respond"
)

const someID = "00000000-0000-4000-8000-000000000001"

// concretePath fills a table pattern's wildcards with an id, giving the path
// a request for that route uses.
func concretePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	segments := strings.Split(path, "/")
	for i, segment := range segments {
		if wildcardSegment.MatchString(segment) {
			segments[i] = someID
		}
	}
	return method, apiPrefix + strings.Join(segments, "/")
}

func notFoundCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body respond.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not the JSON error envelope: %v", rec.Body.String(), err)
	}
	return body.Error.Code
}

// The real NewRouter, with a zero config, builds (its startup check found no
// route outside the table and no table route missing), serves every table
// route as that route, and answers an unknown API path with the API set's
// JSON 404, which the hook never sees.
func TestNewRouterRoutesMatchTable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen []RouteObservation
	router := NewRouter(ctx, RouterConfig{RouteHook: func(o RouteObservation) { seen = append(seen, o) }})

	if len(handlers.APIRoutes) == 0 {
		t.Fatal("handlers.APIRoutes is empty")
	}
	for _, route := range handlers.APIRoutes {
		key, ok := TableRouteKey(route.Pattern)
		if !ok {
			t.Errorf("table pattern %q has no route key", route.Pattern)
			continue
		}
		seen = nil
		method, path := concretePath(route.Pattern)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if len(seen) != 1 || seen[0].Key != key {
			t.Errorf("%s %s (table %q): observations %+v, want one with key %q", method, path, route.Pattern, seen, key)
		}
	}

	seen = nil
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/__no_such_path", nil))
	if rec.Code != http.StatusNotFound || notFoundCode(t, rec) != "not_found" {
		t.Errorf("unknown API path: status %d body %q, want the JSON not_found", rec.Code, rec.Body.String())
	}
	if len(seen) != 0 {
		t.Errorf("unknown API path was observed: %+v", seen)
	}
}

func TestTableRouteKey(t *testing.T) {
	for pattern, want := range map[string]string{
		"POST /households/{householdID}/quests":                       "POST /api/v1/households/{id}/quests",
		"GET /households/{householdID}/family-members/{memberID}/pin": "GET /api/v1/households/{id}/family-members/{id}/pin",
		"GET /me": "GET /api/v1/me",
	} {
		if got, ok := TableRouteKey(pattern); !ok || got != want {
			t.Errorf("TableRouteKey(%q) = %q, %v; want %q", pattern, got, ok, want)
		}
	}
	for _, pattern := range []string{"/me", "get /me", "GET /api/v1/me", "GET /me/", "GET /files/{rest...}", "GET /{$}", "GET host/me"} {
		if got, ok := TableRouteKey(pattern); ok {
			t.Errorf("TableRouteKey(%q) = %q; want no key", pattern, got)
		}
	}
}

func noop(http.ResponseWriter, *http.Request) {}

// mustPanic runs f and reports whether it panicked with a message holding want.
func mustPanic(t *testing.T, label, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		got := recover()
		if got == nil {
			t.Errorf("%s: no panic; want one containing %q", label, want)
			return
		}
		if msg, ok := got.(string); !ok || !strings.Contains(msg, want) {
			t.Errorf("%s: panic %v; want one containing %q", label, got, want)
		}
	}()
	f()
}

func TestRouteSetRefusals(t *testing.T) {
	const badAPI = "is not \"METHOD /api/v1/\" plus literal or {name} segments"
	for _, tc := range []struct {
		label, want string
		build       func()
	}{
		{"methodless API route", badAPI, func() { newAPIRoutes(nil).Handle("/api/v1/x", http.HandlerFunc(noop)) }},
		{"lowercase method", badAPI, func() { newAPIRoutes(nil).HandleFunc("get /api/v1/x", noop) }},
		{"unknown method", badAPI, func() { newAPIRoutes(nil).HandleFunc("FETCH /api/v1/x", noop) }},
		{"HEAD route", badAPI, func() { newAPIRoutes(nil).HandleFunc("HEAD /api/v1/x", noop) }},
		{"host", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET api.example.com/api/v1/x", noop) }},
		{"multi-segment wildcard", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v1/files/{rest...}", noop) }},
		{"end anchor", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v1/{$}", noop) }},
		{"trailing slash", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v1/x/", noop) }},
		{"bare prefix", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v1", noop) }},
		{"outside /api/v1", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v2/x", noop) }},
		{"outside /api", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /x", noop) }},
		{"partial wildcard segment", badAPI, func() { newAPIRoutes(nil).HandleFunc("GET /api/v1/x-{id}", noop) }},
		{"duplicate shape", "has the shape of", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("GET /api/v1/x/{a}", noop)
			s.HandleFunc("GET /api/v1/x/{b}", noop)
		}},
		{"second API fallback", "registered twice", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("/api/", noop)
			s.HandleFunc("/api/", noop)
		}},
		{"API route on the top set", "at or under /api", func() { newTopRoutes().HandleFunc("GET /api/v1/x", noop) }},
		{"methodless API path on the top set", "at or under /api", func() { newTopRoutes().HandleFunc("/api/v1/", noop) }},
		{"bare /api on the top set", "at or under /api", func() { newTopRoutes().HandleFunc("GET /api", noop) }},
		{"second mount", "registered twice", func() {
			s := newTopRoutes()
			s.HandleFunc("/api/", noop)
			s.HandleFunc("/api/", noop)
		}},
		{"top first-segment wildcard", "first-segment wildcard", func() { newTopRoutes().HandleFunc("/{x}/y", noop) }},
		{"top first-segment rest wildcard", "first-segment wildcard", func() { newTopRoutes().HandleFunc("GET /{x...}", noop) }},
		{"top host", "is not \"[METHOD ]/path\"", func() { newTopRoutes().HandleFunc("GET example.com/x", noop) }},
		// ServeMux unescapes literal segments, so these all serve /api paths.
		{"top escaped api", "at or under /api", func() { newTopRoutes().HandleFunc("/%61pi/v1/x", noop) }},
		{"top escaped api with method", "at or under /api", func() { newTopRoutes().HandleFunc("GET /a%70i/v1/x", noop) }},
		{"top fully escaped api", "at or under /api", func() { newTopRoutes().HandleFunc("GET /%61%70%69", noop) }},
		{"top escaped api mount", "at or under /api", func() { newTopRoutes().HandleFunc("/%61pi/", noop) }},
		{"top bad escape", "cannot unescape", func() { newTopRoutes().HandleFunc("GET /%zz/x", noop) }},
		{"Handler without the mount", "never mounted", func() {
			s := newTopRoutes()
			s.HandleFunc("GET /health", noop)
			s.Handler()
		}},
		{"Handler of the API set", "is for the top set", func() { newAPIRoutes(nil).Handler() }},
		{"table misses a route", "router registers \"GET /api/v1/x\"", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("GET /api/v1/x", noop)
			s.mustMatch(nil)
		}},
		{"table has an extra route", "table declares \"GET /y\"", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("GET /api/v1/x", noop)
			s.mustMatch([]handlers.RouteTypes{{Pattern: "GET /x"}, {Pattern: "GET /y"}})
		}},
		{"two table entries normalise to one key", "are one route", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("GET /api/v1/x/{id}", noop)
			s.mustMatch([]handlers.RouteTypes{{Pattern: "GET /x/{a}"}, {Pattern: "GET /x/{b}"}})
		}},
		{"table pattern with the prefix", "is not \"METHOD /path\"", func() {
			s := newAPIRoutes(nil)
			s.HandleFunc("GET /api/v1/x", noop)
			s.mustMatch([]handlers.RouteTypes{{Pattern: "GET /api/v1/x"}})
		}},
	} {
		mustPanic(t, tc.label, tc.want, tc.build)
	}

	// Accepted: the site root, ordinary top paths, the mount, and a table
	// written with named wildcards against the registry's {id} keys.
	top := newTopRoutes()
	top.HandleFunc("GET /{$}", noop)
	top.HandleFunc("GET /health", noop)
	top.Handle("GET /dev/", http.HandlerFunc(noop))
	top.HandleFunc("GET /app/{$}", noop)
	top.HandleFunc("GET /%61pp-x", noop) // escaped, but not api
	top.Handle("/api/", http.HandlerFunc(noop))
	if top.Handler() == nil {
		t.Error("Handler() of a mounted top set is nil")
	}
	api := newAPIRoutes(nil)
	api.HandleFunc("GET /api/v1/households/{householdID}/quests", noop)
	api.HandleFunc("POST /api/v1/households/{householdID}/quests/{questID}/accept", noop)
	api.HandleFunc("/api/", noop)
	api.mustMatch([]handlers.RouteTypes{
		{Pattern: "GET /households/{hid}/quests"},
		{Pattern: "POST /households/{householdID}/quests/{questID}/accept"},
	})
	if want := []string{"GET /api/v1/households/{id}/quests", "POST /api/v1/households/{id}/quests/{id}/accept"}; !slices.Equal(api.Keys(), want) {
		t.Errorf("Keys() = %v, want %v (the fallback is not a route)", api.Keys(), want)
	}
}

type hookBody struct {
	Name string `json:"name"`
}

type hookAnswer struct {
	OK bool `json:"ok"`
}

func TestRouteSetHook(t *testing.T) {
	route := func(w http.ResponseWriter, r *http.Request) {
		var body hookBody
		respond.TraceDecoded(r.Context(), &body)
		respond.JSON(r.Context(), w, http.StatusCreated, hookAnswer{OK: true})
	}
	fallback := func(w http.ResponseWriter, r *http.Request) {
		respond.Error(r.Context(), w, http.StatusNotFound, "not_found", "No such endpoint.")
	}
	var seen []RouteObservation
	api := newAPIRoutes(func(o RouteObservation) { seen = append(seen, o) })
	api.HandleFunc("POST /api/v1/households/{householdID}/things", route)
	api.HandleFunc("/api/", fallback)

	t.Run("a registered route is observed once", func(t *testing.T) {
		seen = nil
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/households/"+someID+"/things", nil))
		want := RouteObservation{
			Key:     "POST /api/v1/households/{id}/things",
			Pattern: "POST /api/v1/households/{householdID}/things",
			Status:  http.StatusCreated,
			Decoded: []reflect.Type{reflect.TypeFor[hookBody]()},
			Wrote:   []reflect.Type{reflect.TypeFor[hookAnswer]()},
		}
		if len(seen) != 1 || !reflect.DeepEqual(seen[0], want) {
			t.Fatalf("observations %+v, want [%+v]", seen, want)
		}
		if rec.Code != http.StatusCreated {
			t.Errorf("status %d, want 201", rec.Code)
		}
	})
	t.Run("the fallback is answered and never observed", func(t *testing.T) {
		seen = nil
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/nope", nil))
		if rec.Code != http.StatusNotFound || notFoundCode(t, rec) != "not_found" {
			t.Errorf("status %d body %q, want the JSON not_found", rec.Code, rec.Body.String())
		}
		if len(seen) != 0 {
			t.Errorf("the fallback was observed: %+v", seen)
		}
	})
	t.Run("an error answer is observed without a written type", func(t *testing.T) {
		seen = nil
		failing := newAPIRoutes(func(o RouteObservation) { seen = append(seen, o) })
		failing.HandleFunc("GET /api/v1/x", fallback)
		failing.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
		if len(seen) != 1 || seen[0].Status != http.StatusNotFound || len(seen[0].Wrote) != 0 {
			t.Errorf("observations %+v, want one 404 with no written type", seen)
		}
	})
	t.Run("no hook leaves the handler unwrapped", func(t *testing.T) {
		plain := newAPIRoutes(nil)
		var gotTrace bool
		plain.HandleFunc("GET /api/v1/x", func(w http.ResponseWriter, r *http.Request) {
			_, wrapped := w.(*statusWriter)
			gotTrace = wrapped
		})
		plain.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
		if gotTrace {
			t.Error("a nil hook still wrapped the handler")
		}
	})
}

// The refused escaped spellings are not hypothetical: a plain ServeMux
// serves an /api request with each of them.
func TestEscapedAPIPatternsMatchAPIPaths(t *testing.T) {
	for _, pattern := range []string{"/%61pi/v1/x", "GET /a%70i/v1/x"} {
		mux := http.NewServeMux()
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/x", nil))
		if rec.Code != http.StatusTeapot {
			t.Errorf("%q did not serve GET /api/v1/x (status %d); the refusal row tests nothing", pattern, rec.Code)
		}
	}
}

// No code outside the registry can reach a set's ServeMux: the set holds
// no ServeMux in any field, Handler returns a wrapper rather than the mux,
// and a registration after the set is checked (mustMatch, Handler) panics,
// so the live router can gain no route the table check did not see.
func TestRouteSetMuxUnreachable(t *testing.T) {
	muxType := reflect.TypeFor[*http.ServeMux]()
	setType := reflect.TypeFor[routeSet]()
	for i := range setType.NumField() {
		if f := setType.Field(i); f.Type == muxType || f.Type == muxType.Elem() {
			t.Errorf("routeSet.%s is a %v: the mux would be reachable from the package", f.Name, f.Type)
		}
	}
	for i := range reflect.TypeFor[*routeSet]().NumMethod() {
		m := reflect.TypeFor[*routeSet]().Method(i)
		for o := range m.Type.NumOut() {
			if m.Type.Out(o) == muxType {
				t.Errorf("routeSet.%s returns the mux", m.Name)
			}
		}
	}

	top := newTopRoutes()
	top.Handle("/api/", http.HandlerFunc(noop))
	h := top.Handler()
	if _, isMux := h.(*http.ServeMux); isMux {
		t.Error("Handler() returned the raw ServeMux")
	}
	mustPanic(t, "top route after Handler", "after the set was checked", func() { top.HandleFunc("GET /late", noop) })
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/late", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /late after the refused registration: status %d, want 404", rec.Code)
	}

	api := newAPIRoutes(nil)
	api.HandleFunc("GET /api/v1/x", noop)
	api.mustMatch([]handlers.RouteTypes{{Pattern: "GET /x"}})
	mustPanic(t, "API route after mustMatch", "after the set was checked", func() { api.HandleFunc("GET /api/v1/late", noop) })
	mustPanic(t, "API fallback after mustMatch", "after the set was checked", func() { api.HandleFunc("/api/", noop) })
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/late", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/late after the refused registration: status %d, want 404", rec.Code)
	}
	if want := []string{"GET /api/v1/x"}; !slices.Equal(api.Keys(), want) {
		t.Errorf("Keys() = %v, want %v", api.Keys(), want)
	}
}
