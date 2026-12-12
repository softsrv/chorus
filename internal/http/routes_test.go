package http

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/http/handlers"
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
	NewRouter(ctx, RouterConfig{routeTable: table})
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
