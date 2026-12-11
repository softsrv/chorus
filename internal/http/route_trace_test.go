package http_test

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	internalhttp "github.com/softsrv/chorus/internal/http"
	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/respond"
)

// routeCollector gathers the router's observations (RouterConfig.RouteHook)
// across a test run and compares them with the route table: the request type
// each route really decoded and the response type it really wrote on
// success must be exactly its handlers.APIRoutes entry.
type routeCollector struct {
	mu  sync.Mutex
	obs []internalhttp.RouteObservation
}

// Hook is the RouteHook: safe for concurrent requests.
func (c *routeCollector) Hook(o internalhttp.RouteObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.obs = append(c.obs, o)
}

// Problems lists every observation that disagrees with table, and, when
// requireCoverage is set, every table route never answered 2xx or (when it
// declares a request type) never seen decoding. Types compare by
// reflect.Type identity. Each problem is listed once, sorted.
func (c *routeCollector) Problems(table []handlers.RouteTypes, requireCoverage bool) []string {
	c.mu.Lock()
	obs := slices.Clone(c.obs)
	c.mu.Unlock()

	found := map[string]bool{}
	add := func(format string, args ...any) { found[fmt.Sprintf(format, args...)] = true }

	entries := make(map[string]handlers.RouteTypes, len(table))
	for _, route := range table {
		key, ok := internalhttp.TableRouteKey(route.Pattern)
		if !ok {
			add("table pattern %q has no route key", route.Pattern)
			continue
		}
		entries[key] = route
	}

	answered, decoded := map[string]bool{}, map[string]bool{}
	for _, o := range obs {
		entry, ok := entries[o.Key]
		if !ok {
			add("%s (%s): observed, but the table declares no such route", o.Key, o.Pattern)
			continue
		}
		for _, got := range o.Decoded {
			decoded[o.Key] = true
			switch {
			case entry.Request == nil:
				add("%s: handler decodes %v, but the table declares no request type", entry.Pattern, got)
			case got != entry.Request:
				add("%s: handler decodes %v, but the table declares %v", entry.Pattern, got, entry.Request)
			}
		}
		if o.Status < 200 || o.Status > 299 {
			continue // an error answer carries the common envelope
		}
		answered[o.Key] = true
		switch {
		case len(o.Wrote) > 1:
			add("%s: one %d answer wrote %d bodies %v, want one", entry.Pattern, o.Status, len(o.Wrote), o.Wrote)
		case entry.Response == nil && len(o.Wrote) == 1:
			add("%s: handler answers %d with %v, but the table declares no response body", entry.Pattern, o.Status, o.Wrote[0])
		case entry.Response != nil && len(o.Wrote) == 0:
			add("%s: handler answers %d with no JSON body, but the table declares %v", entry.Pattern, o.Status, entry.Response)
		case entry.Response != nil && o.Wrote[0] != entry.Response:
			add("%s: handler answers %d with %v, but the table declares %v", entry.Pattern, o.Status, o.Wrote[0], entry.Response)
		}
	}

	if requireCoverage {
		for key, entry := range entries {
			if !answered[key] {
				add("%s: no integration test answered it 2xx", entry.Pattern)
			}
			if entry.Request != nil && !decoded[key] {
				add("%s: no integration test sent it a body to decode into %v", entry.Pattern, entry.Request)
			}
		}
	}

	problems := make([]string, 0, len(found))
	for p := range found {
		problems = append(problems, p)
	}
	slices.Sort(problems)
	return problems
}

// coverageRequired decides whether the end-of-run check also demands that
// every table route was reached: only an unfiltered, non-short run with a
// database. A run with no database skips every integration test, so it
// never fails on coverage (CL-144); mismatches are reported in every run.
func coverageRequired(testRun string, short bool, dsn string) bool {
	return testRun == "" && !short && dsn != ""
}

// runFilter is the run's test filter: -test.run's value, or -test.skip's
// (prefixed) when only that is set, so a run that leaves tests out never
// counts as unfiltered. It is read after flag parsing, at the end of the run.
func runFilter() string {
	value := func(name string) string {
		if f := flag.Lookup(name); f != nil {
			return f.Value.String()
		}
		return ""
	}
	if run := value("test.run"); run != "" {
		return run
	}
	if skip := value("test.skip"); skip != "" {
		return "skip:" + skip
	}
	return ""
}

type (
	traceReq  struct{ A string }
	traceReq2 struct{ B string }
	traceResp struct{ C string }
	traceAlt  struct{ D string }
)

func TestRouteTraceComparator(t *testing.T) {
	req, req2 := reflect.TypeFor[traceReq](), reflect.TypeFor[traceReq2]()
	resp, alt := reflect.TypeFor[traceResp](), reflect.TypeFor[traceAlt]()
	table := []handlers.RouteTypes{
		{Pattern: "POST /things/{thingID}", Request: req, Response: resp},
		{Pattern: "GET /things", Request: nil, Response: resp},
		{Pattern: "DELETE /things/{thingID}", Request: nil, Response: nil},
	}
	const (
		post = "POST /api/v1/things/{id}"
		get  = "GET /api/v1/things"
		del  = "DELETE /api/v1/things/{id}"
	)
	obs := func(key string, status int, decoded, wrote []reflect.Type) internalhttp.RouteObservation {
		return internalhttp.RouteObservation{Key: key, Pattern: key, Status: status, Decoded: decoded, Wrote: wrote}
	}
	types := func(ts ...reflect.Type) []reflect.Type { return ts }
	// Every route reached as declared: no problem with coverage required.
	clean := []internalhttp.RouteObservation{
		obs(post, 201, types(req), types(resp)),
		obs(get, 200, nil, types(resp)),
		obs(del, 204, nil, nil),
	}

	cases := []struct {
		name     string
		extra    []internalhttp.RouteObservation
		drop     string // a key whose clean observation is left out
		coverage bool
		want     string // "" = no problem
	}{
		{name: "all as declared", coverage: true},
		{name: "swapped response type", extra: types2(obs(get, 200, nil, types(alt))), want: "answers 200 with http_test.traceAlt, but the table declares http_test.traceResp"},
		{name: "differing request type", extra: types2(obs(post, 201, types(req2), types(resp))), want: "decodes http_test.traceReq2, but the table declares http_test.traceReq"},
		{name: "decode with no request declared", extra: types2(obs(get, 200, types(req), types(resp))), want: "decodes http_test.traceReq, but the table declares no request type"},
		{name: "response declared but nothing written", extra: types2(obs(get, 200, nil, nil)), want: "answers 200 with no JSON body, but the table declares http_test.traceResp"},
		{name: "body written where a 204 is declared", extra: types2(obs(del, 200, nil, types(resp))), want: "answers 200 with http_test.traceResp, but the table declares no response body"},
		{name: "two writes in one request", extra: types2(obs(post, 201, types(req), types(resp, resp))), want: "wrote 2 bodies"},
		{name: "unknown key", extra: types2(obs("GET /api/v1/nowhere", 200, nil, nil)), want: "the table declares no such route"},
		{name: "unanswered route", drop: get, coverage: true, want: "GET /things: no integration test answered it 2xx"},
		{name: "declared request never decoded", drop: post, extra: types2(obs(post, 200, nil, types(resp))), coverage: true, want: "no integration test sent it a body to decode into http_test.traceReq"},
		{name: "unanswered route without coverage", drop: get},
		{name: "error answer checks only the decode", extra: types2(obs(get, 404, nil, nil), obs(post, 422, types(req), nil))},
		{name: "error answer still checks the decode", extra: types2(obs(post, 422, types(req2), nil)), want: "decodes http_test.traceReq2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &routeCollector{}
			for _, o := range clean {
				if o.Key != tc.drop {
					c.Hook(o)
				}
			}
			for _, o := range tc.extra {
				c.Hook(o)
			}
			problems := c.Problems(table, tc.coverage)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("problems %q, want none", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("problems %q, want exactly one containing %q", problems, tc.want)
			}
		})
	}

	t.Run("a repeated problem is listed once", func(t *testing.T) {
		c := &routeCollector{}
		for range 3 {
			c.Hook(obs(get, 200, nil, types(alt)))
		}
		if problems := c.Problems(table, false); len(problems) != 1 {
			t.Fatalf("problems %q, want one", problems)
		}
	})
}

// What respond.JSON records flows into the comparator unchanged: a route
// declared to answer a traceResp value fails when its handler writes a
// *traceResp instead, or a typed nil *traceResp (which encodes as null).
func TestRouteTraceResponsePointerIdentity(t *testing.T) {
	table := []handlers.RouteTypes{{Pattern: "GET /things", Response: reflect.TypeFor[traceResp]()}}
	for _, tc := range []struct {
		name string
		body any
		want string // "" = no problem
	}{
		{"value as declared", traceResp{C: "x"}, ""},
		{"pointer write", &traceResp{C: "x"}, "answers 200 with *http_test.traceResp, but the table declares http_test.traceResp"},
		{"typed nil pointer write", (*traceResp)(nil), "answers 200 with *http_test.traceResp, but the table declares http_test.traceResp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := &respond.Trace{}
			rec := httptest.NewRecorder()
			respond.JSON(respond.WithTrace(context.Background(), trace), rec, http.StatusOK, tc.body)
			c := &routeCollector{}
			c.Hook(internalhttp.RouteObservation{Key: "GET /api/v1/things", Pattern: "GET /api/v1/things", Status: rec.Code, Decoded: trace.Decoded(), Wrote: trace.Wrote()})
			problems := c.Problems(table, false)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("problems %q, want none", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("problems %q, want exactly one containing %q", problems, tc.want)
			}
		})
	}
}

func types2(o ...internalhttp.RouteObservation) []internalhttp.RouteObservation { return o }

// A real request through the real router, with the hook set, is observed
// with the table's own response type for GET /auth/config.
func TestRouteTraceAuthConfig(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &routeCollector{}
	router := internalhttp.NewRouter(ctx, internalhttp.RouterConfig{RouteHook: c.Hook})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/auth/config: status %d", rec.Code)
	}

	var want reflect.Type
	for _, route := range handlers.APIRoutes {
		if route.Pattern == "GET /auth/config" {
			want = route.Response
		}
	}
	if want == nil || want.Name() != "authConfigJSON" {
		t.Fatalf("table response for GET /auth/config = %v, want authConfigJSON", want)
	}
	c.mu.Lock()
	seen := slices.Clone(c.obs)
	c.mu.Unlock()
	if len(seen) != 1 || seen[0].Key != "GET /api/v1/auth/config" || seen[0].Status != http.StatusOK ||
		len(seen[0].Decoded) != 0 || len(seen[0].Wrote) != 1 || seen[0].Wrote[0] != want {
		t.Fatalf("observations %+v, want one 200 writing %v", seen, want)
	}
	if problems := c.Problems(handlers.APIRoutes, false); len(problems) != 0 {
		t.Fatalf("problems %q, want none", problems)
	}
}

func TestCoverageRequired(t *testing.T) {
	const dsn = "postgres://db"
	for _, tc := range []struct {
		name    string
		testRun string
		short   bool
		dsn     string
		want    bool
	}{
		{"unfiltered with a database", "", false, dsn, true},
		{"no database: never required", "", false, "", false},
		{"filtered run", "^TestAPI_EndToEnd$", false, dsn, false},
		{"skip-filtered run", "skip:TestX", false, dsn, false},
		{"short run", "", true, dsn, false},
		{"filtered, short, no database", "x", true, "", false},
	} {
		if got := coverageRequired(tc.testRun, tc.short, tc.dsn); got != tc.want {
			t.Errorf("%s: coverageRequired(%q, %v, %q) = %v, want %v", tc.name, tc.testRun, tc.short, tc.dsn, got, tc.want)
		}
	}
}

func TestRunFilter(t *testing.T) {
	run, skip := flag.Lookup("test.run"), flag.Lookup("test.skip")
	if run == nil || skip == nil {
		t.Fatal("test.run or test.skip flag not registered")
	}
	oldRun, oldSkip := run.Value.String(), skip.Value.String()
	t.Cleanup(func() {
		if err := run.Value.Set(oldRun); err != nil {
			t.Errorf("restore test.run: %v", err)
		}
		if err := skip.Value.Set(oldSkip); err != nil {
			t.Errorf("restore test.skip: %v", err)
		}
	})
	for _, tc := range []struct{ run, skip, want string }{
		{"", "", ""},
		{"^TestA$", "", "^TestA$"},
		{"", "TestB", "skip:TestB"},
		{"^TestA$", "TestB", "^TestA$"},
	} {
		if err := run.Value.Set(tc.run); err != nil {
			t.Fatal(err)
		}
		if err := skip.Value.Set(tc.skip); err != nil {
			t.Fatal(err)
		}
		if got := runFilter(); got != tc.want {
			t.Errorf("run %q skip %q: runFilter() = %q, want %q", tc.run, tc.skip, got, tc.want)
		}
	}
}
