package http

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/respond"
)

// apiMount is the one path the outer set forwards to the API set, and the
// API set's methodless JSON 404 fallback for unknown API paths.
const apiMount = "/api/"

// apiPrefix is what every API route path starts with; the route table's
// patterns leave it out.
const apiPrefix = "/api/v1"

// RouteObservation is what the route hook sees of one API request: the
// route's normalised key (as TableRouteKey gives it), the pattern it was registered with,
// the status it answered, and the wire types it decoded and wrote (success
// bodies only).
type RouteObservation struct {
	Key, Pattern string
	Status       int
	Decoded      []reflect.Type
	Wrote        []reflect.Type
}

// routeSet is the only holder of a ServeMux in this package: NewRouter
// registers every route through one, so the set it serves is enumerated as
// it is built and each pattern is checked before the mux sees it.
//
// The mux is a local of newRouteSet, captured only by the closures below:
// no field, method result or other file of the package can name it, so the
// one way to register on it is Handle, which checks the pattern first. The
// top set's Handler and the API set's ServeHTTP serve it without exposing it.
// A set is sealed once checked (mustMatch for the API set, Handler for the
// top set): a registration after that panics, so no route is added after the
// table check.
//
// An API set (newAPIRoutes) accepts only "METHOD /api/v1/<segments>" routes,
// each segment a literal or a {name} wildcard, plus the methodless /api/
// fallback once. A top set (newTopRoutes) refuses anything at or under /api
// (literal segments compared after the unescaping ServeMux applies) except
// the one /api/ mount, and anything under a first-segment wildcard except the
// site root /{$}. Every refusal panics at startup, as ServeMux itself does on
// a conflicting pattern.
type routeSet struct {
	register func(pattern string, h http.Handler)
	serve    func(http.ResponseWriter, *http.Request)
	handler  func() http.Handler
	keys     func() []string
	match    func(table []handlers.RouteTypes)
}

func newAPIRoutes(hook func(RouteObservation)) *routeSet {
	return newRouteSet(true, hook)
}

func newTopRoutes() *routeSet {
	return newRouteSet(false, nil)
}

func newRouteSet(api bool, hook func(RouteObservation)) *routeSet {
	mux := http.NewServeMux()
	keys := make(map[string]string) // normalised key -> registered pattern
	var fallback, mounted, sealed bool
	return &routeSet{
		register: func(pattern string, h http.Handler) {
			if sealed {
				refuse("pattern %q is registered after the set was checked", pattern)
			}
			if api {
				h = admitAPI(pattern, h, keys, &fallback, hook)
			} else {
				admitTop(pattern, keys, &mounted)
			}
			mux.Handle(pattern, h)
		},
		serve: func(w http.ResponseWriter, r *http.Request) { mux.ServeHTTP(w, r) },
		handler: func() http.Handler {
			if api {
				refuse("Handler is for the top set; mount the API set with Handle(%q, ...)", apiMount)
			}
			if !mounted {
				refuse("the top set never mounted the API at %q", apiMount)
			}
			sealed = true
			return http.HandlerFunc(mux.ServeHTTP)
		},
		keys: func() []string {
			out := make([]string, 0, len(keys))
			for key := range keys {
				out = append(out, key)
			}
			slices.Sort(out)
			return out
		},
		match: func(table []handlers.RouteTypes) {
			if problems := routeTableProblems(keys, table); len(problems) > 0 {
				refuse("NewRouter's API routes differ from handlers.APIRoutes:\n  %s", strings.Join(problems, "\n  "))
			}
			sealed = true
		},
	}
}

var (
	apiRoutePattern = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE) (/api/v1(?:/(?:[A-Za-z0-9_-]+|\{[A-Za-z_][A-Za-z0-9_]*\}))+)$`)
	wildcardSegment = regexp.MustCompile(`^\{[A-Za-z_][A-Za-z0-9_]*\}$`)
	topPattern      = regexp.MustCompile(`^(?:(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) )?(/\S*)$`)
)

// routeKey normalises a router pattern ("METHOD /api/v1/...") to the
// registry's key form, every wildcard written {id}; ok is false for a
// pattern that is not an API route.
func routeKey(pattern string) (key string, ok bool) {
	m := apiRoutePattern.FindStringSubmatch(pattern)
	if m == nil {
		return "", false
	}
	segments := strings.Split(m[2], "/")
	for i, segment := range segments {
		if wildcardSegment.MatchString(segment) {
			segments[i] = "{id}"
		}
	}
	return m[1] + " " + strings.Join(segments, "/"), true
}

// TableRouteKey is the registry key of a handlers.APIRoutes pattern ("METHOD
// /path" without the /api/v1 prefix, named wildcards): the key the router's
// registration of that route has, and the Key a RouteObservation of it
// carries. It is the one normaliser between the table and the router; ok is
// false for a pattern that is not a table route.
func TableRouteKey(pattern string) (key string, ok bool) {
	method, path, found := strings.Cut(pattern, " ")
	if !found || path == "/api" || strings.HasPrefix(path, "/api/") {
		return "", false
	}
	return routeKey(method + " " + apiPrefix + path)
}

// Handle registers h for pattern after checking the pattern is one this set
// may serve; it panics naming the pattern otherwise, or once the set is sealed.
func (s *routeSet) Handle(pattern string, h http.Handler) {
	s.register(pattern, h)
}

// HandleFunc is Handle for a handler function.
func (s *routeSet) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	s.register(pattern, http.HandlerFunc(h))
}

func admitAPI(pattern string, h http.Handler, keys map[string]string, fallback *bool, hook func(RouteObservation)) http.Handler {
	if pattern == apiMount {
		if *fallback {
			refuse("the API fallback %q is registered twice", pattern)
		}
		*fallback = true
		return h // the JSON 404 is not a route: never observed
	}
	key, ok := routeKey(pattern)
	if !ok {
		refuse("API pattern %q is not \"METHOD /api/v1/\" plus literal or {name} segments", pattern)
	}
	if prev, dup := keys[key]; dup {
		refuse("API pattern %q has the shape of %q", pattern, prev)
	}
	keys[key] = pattern
	if hook == nil {
		return h
	}
	return observed(key, pattern, hook, h)
}

func admitTop(pattern string, keys map[string]string, mounted *bool) {
	if pattern == apiMount {
		if *mounted {
			refuse("the API mount %q is registered twice", pattern)
		}
		*mounted = true
		return
	}
	m := topPattern.FindStringSubmatch(pattern)
	if m == nil {
		refuse("top-level pattern %q is not \"[METHOD ]/path\"", pattern)
	}
	path := m[2]
	rawFirst, _, _ := strings.Cut(path[1:], "/")
	switch first, err := literalSegment(rawFirst); {
	case err != nil:
		refuse("top-level pattern %q has a first segment ServeMux cannot unescape: %v", pattern, err)
	case first == "api":
		refuse("top-level pattern %q is at or under /api; API routes belong to the API set", pattern)
	case path == "/{$}":
	case strings.HasPrefix(rawFirst, "{"):
		refuse("top-level pattern %q is under a first-segment wildcard, which would also match /api", pattern)
	}
	keys[pattern] = pattern
}

// literalSegment is a pattern segment as ServeMux matches it: a wildcard
// segment (starting with "{") as written, a literal one percent-unescaped.
func literalSegment(segment string) (string, error) {
	if strings.HasPrefix(segment, "{") {
		return segment, nil
	}
	return url.PathUnescape(segment)
}

// ServeHTTP serves the set's mux, so an API set can be mounted as a handler.
func (s *routeSet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r)
}

// Handler returns a handler serving the top set's mux (never the mux itself)
// and seals the set; it panics unless the API is mounted.
func (s *routeSet) Handler() http.Handler {
	return s.handler()
}

// Keys lists the set's registered route keys, sorted: for the API set the
// normalised key of each route (the /api/ fallback is not a route).
func (s *routeSet) Keys() []string {
	return s.keys()
}

// mustMatch panics unless the API set's routes are exactly the table's,
// after normalising each table pattern with TableRouteKey; two table entries with
// one key, or a table pattern that is not an API route, panic too. It seals
// the set: a route registered after the check panics.
func (s *routeSet) mustMatch(table []handlers.RouteTypes) {
	s.match(table)
}

// routeTableProblems compares registered keys with the table's normalised
// patterns both ways.
func routeTableProblems(registered map[string]string, table []handlers.RouteTypes) []string {
	var problems []string
	declared := make(map[string]string, len(table))
	for _, route := range table {
		key, ok := TableRouteKey(route.Pattern)
		if !ok {
			problems = append(problems, fmt.Sprintf("table pattern %q is not \"METHOD /path\" of literal or {name} segments", route.Pattern))
			continue
		}
		if prev, dup := declared[key]; dup {
			problems = append(problems, fmt.Sprintf("table patterns %q and %q are one route %q", prev, route.Pattern, key))
			continue
		}
		declared[key] = route.Pattern
	}
	for key, pattern := range registered {
		if _, ok := declared[key]; !ok {
			problems = append(problems, fmt.Sprintf("router registers %q, which the table does not declare", pattern))
		}
	}
	for key, pattern := range declared {
		if _, ok := registered[key]; !ok {
			problems = append(problems, fmt.Sprintf("table declares %q, which the router does not register", pattern))
		}
	}
	slices.Sort(problems)
	return problems
}

func refuse(format string, args ...any) {
	panic(fmt.Sprintf("routes: "+format, args...)) //nolint:forbidigo // A route the registry refuses is a wiring bug found at startup, as ServeMux's own conflict panics are.
}

// observed wraps a route's handler so the hook sees one observation per
// request, after the handler returns.
func observed(key, pattern string, hook func(RouteObservation), next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trace := &respond.Trace{}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r.WithContext(respond.WithTrace(r.Context(), trace)))
		hook(RouteObservation{Key: key, Pattern: pattern, Status: sw.status, Decoded: trace.Decoded(), Wrote: trace.Wrote()})
	})
}

// statusWriter records the status a handler answers with (200 unless it
// writes a header first).
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(status int) {
	if !w.wroteHeader {
		w.status = status
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
