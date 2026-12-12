package http

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/respond"
)

// RouteObservation is what RouterConfig.RouteHook sees of one API request:
// the route's registered pattern (the key of its handlers.APIRoutes row), the
// status it answered, and the wire types it decoded and wrote (success
// bodies only).
type RouteObservation struct {
	Pattern string
	Status  int
	Decoded []reflect.Type
	Wrote   []reflect.Type
}

// statusRecorder remembers the status a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the real writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// observed serves next with a respond.Trace on the request and reports what
// it recorded to hook once next returns.
func observed(pattern string, hook func(RouteObservation), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace := &respond.Trace{}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(respond.WithTrace(r.Context(), trace)))
		hook(RouteObservation{Pattern: pattern, Status: rec.status, Decoded: trace.Decoded(), Wrote: trace.Wrote()})
	})
}

// apiMount is the methodless fallback the API mux registers; it is not a route.
const apiMount = "/api/"

// routeRegistry is the API mux NewRouter registers on: a ServeMux that also
// remembers each pattern it was given, so NewRouter can compare the routes it
// serves with handlers.APIRoutes before it returns.
type routeRegistry struct {
	mux      *http.ServeMux
	patterns []string
	hook     func(RouteObservation) // nil = routes are not observed
}

func newRouteRegistry(hook func(RouteObservation)) *routeRegistry {
	return &routeRegistry{mux: http.NewServeMux(), hook: hook}
}

// Handle registers h for pattern, as ServeMux.Handle does.
func (r *routeRegistry) Handle(pattern string, h http.Handler) {
	if r.hook != nil && pattern != apiMount {
		h = observed(pattern, r.hook, h)
	}
	r.mux.Handle(pattern, h)
	r.patterns = append(r.patterns, pattern)
}

// HandleFunc is Handle for a handler function.
func (r *routeRegistry) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(h))
}

// ServeHTTP serves the registered routes.
func (r *routeRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mux.ServeHTTP(w, req)
}

// mustMatch panics, naming every difference, unless the routes registered so
// far are exactly the table's rows.
func (r *routeRegistry) mustMatch(table []handlers.RouteTypes) {
	if problems := checkRoutes(r.patterns, table); len(problems) > 0 {
		panic("routes: NewRouter's API routes differ from handlers.APIRoutes:\n  " + strings.Join(problems, "\n  ")) //nolint:forbidigo // A route the table does not match is a wiring bug found at startup, as ServeMux's own conflict panics are.
	}
}

// checkRoutes compares the registered patterns with the table's, each in its
// full "METHOD /api/v1/..." form with nothing stripped, and returns one
// sorted problem per route registered but not in the table, per table row not
// registered, and per row listed more than once. The methodless /api/ fallback
// is not a route and is ignored.
func checkRoutes(registered []string, table []handlers.RouteTypes) []string {
	declared := make(map[string]int, len(table))
	for _, row := range table {
		declared[row.Pattern]++
	}
	seen := make(map[string]bool, len(registered))
	var problems []string
	for _, pattern := range registered {
		if pattern == apiMount || seen[pattern] {
			continue
		}
		seen[pattern] = true
		if declared[pattern] == 0 {
			problems = append(problems, fmt.Sprintf("router registers %q, which the table does not declare", pattern))
		}
	}
	for pattern, n := range declared {
		switch {
		case n > 1:
			problems = append(problems, fmt.Sprintf("table lists %q %d times", pattern, n))
		case !seen[pattern]:
			problems = append(problems, fmt.Sprintf("table declares %q, which the router does not register", pattern))
		}
	}
	slices.Sort(problems)
	return problems
}
