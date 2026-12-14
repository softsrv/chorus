package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/respond"
)

// newRouterPanic builds the router with table and returns what it panicked
// with ("" when it built).
func newRouterPanic(t *testing.T, table []handlers.RouteTypes) (msg string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	// The router reads the password minimum from the auth service at build time.
	auth := app.NewAuthService(nil, nil, nil, app.AuthServiceConfig{BCryptCost: bcrypt.MinCost})
	NewRouter(ctx, RouterConfig{AuthSvc: auth, routeTable: table})
	return ""
}

// The real router with the real table builds: every route it registers is a
// row of handlers.APIRoutes and every row is registered.
func TestNewRouterBuildsWithTheRealTable(t *testing.T) {
	t.Parallel()
	if len(handlers.APIRoutes) == 0 {
		t.Fatal("handlers.APIRoutes is empty")
	}
	if msg := newRouterPanic(t, nil); msg != "" {
		t.Fatalf("NewRouter with the real table panicked: %s", msg)
	}
}

func TestNewRouterRefusesATableThatDisagrees(t *testing.T) {
	t.Parallel()
	routes := handlers.APIRoutes
	dropped, kept := routes[0].Pattern, slices.Clone(routes[1:])
	doubled := append(slices.Clone(routes), routes[1])
	added := append(slices.Clone(routes), handlers.RouteTypes{Pattern: "GET /api/v1/not-registered"}, handlers.RouteTypes{Pattern: "POST /api/v1/also-missing"})
	// Same path, other method: only the full pattern tells them apart.
	otherMethod := slices.Clone(routes)
	otherMethod[0].Pattern = strings.Replace(otherMethod[0].Pattern, "POST ", "PUT ", 1)

	for _, tc := range []struct {
		name  string
		table []handlers.RouteTypes
		want  []string
	}{
		{"row removed", kept, []string{fmt.Sprintf("router registers %q, which the table does not declare", dropped)}},
		{"row listed twice", doubled, []string{fmt.Sprintf("table lists %q 2 times", routes[1].Pattern)}},
		{"rows not registered", added, []string{`table declares "GET /api/v1/not-registered"`, `table declares "POST /api/v1/also-missing"`}},
		{"method differs", otherMethod, []string{
			fmt.Sprintf("router registers %q", routes[0].Pattern),
			fmt.Sprintf("table declares %q", otherMethod[0].Pattern),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := newRouterPanic(t, tc.table)
			if msg == "" {
				t.Fatal("NewRouter built with a table that disagrees with its routes")
			}
			for _, want := range tc.want {
				if !strings.Contains(msg, want) {
					t.Errorf("panic %q does not name %q", msg, want)
				}
			}
		})
	}
}

func TestCheckRoutes(t *testing.T) {
	t.Parallel()
	row := func(p string) handlers.RouteTypes { return handlers.RouteTypes{Pattern: p} }
	cases := []struct {
		name       string
		registered []string
		table      []handlers.RouteTypes
		want       []string
	}{
		{"equal", []string{"GET /api/v1/a", "POST /api/v1/a"}, []handlers.RouteTypes{row("POST /api/v1/a"), row("GET /api/v1/a")}, nil},
		{"fallback ignored", []string{"GET /api/v1/a", "/api/"}, []handlers.RouteTypes{row("GET /api/v1/a")}, nil},
		{"wildcard names are compared as written", []string{"GET /api/v1/a/{id}"}, []handlers.RouteTypes{row("GET /api/v1/a/{householdID}")}, []string{
			`router registers "GET /api/v1/a/{id}", which the table does not declare`,
			`table declares "GET /api/v1/a/{householdID}", which the router does not register`,
		}},
		{"every difference is named", []string{"GET /api/v1/a", "GET /api/v1/b"}, []handlers.RouteTypes{row("GET /api/v1/a"), row("GET /api/v1/a"), row("GET /api/v1/c")}, []string{
			`router registers "GET /api/v1/b", which the table does not declare`,
			`table declares "GET /api/v1/c", which the router does not register`,
			`table lists "GET /api/v1/a" 2 times`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := checkRoutes(tc.registered, tc.table)
			if !slices.Equal(got, tc.want) {
				t.Errorf("checkRoutes = %q, want %q", got, tc.want)
			}
		})
	}
}

// A RouteHook sees each API route request once, with the pattern it was
// registered under, the status it answered and the types the handler decoded
// and wrote; the /api/ fallback is not a route and is not observed.
func TestRouteHookObservesTypes(t *testing.T) {
	t.Parallel()
	var seen []RouteObservation
	reg := newRouteRegistry(func(o RouteObservation) { seen = append(seen, o) })
	reg.HandleFunc("POST /api/v1/x", func(w http.ResponseWriter, r *http.Request) {
		respond.TraceDecoded(r.Context(), &struct{ A int }{})
		respond.JSON(r.Context(), w, http.StatusAccepted, map[string]string{"a": "b"})
	})
	reg.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })

	for _, target := range []string{"/api/v1/x", "/api/v1/nope"} {
		method := http.MethodPost
		reg.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, target, nil))
	}
	if len(seen) != 1 {
		t.Fatalf("observations = %+v, want exactly the one route request", seen)
	}
	got := seen[0]
	if got.Pattern != "POST /api/v1/x" || got.Status != http.StatusAccepted ||
		len(got.Decoded) != 1 || got.Decoded[0] != reflect.TypeFor[struct{ A int }]() ||
		len(got.Wrote) != 1 || got.Wrote[0] != reflect.TypeFor[map[string]string]() {
		t.Errorf("observation = %+v, want POST /api/v1/x, 202, decoded struct{A int}, wrote map[string]string", got)
	}
}
