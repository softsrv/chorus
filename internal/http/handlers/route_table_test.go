package handlers

import (
	"reflect"
	"regexp"
	"testing"
)

var routePatternShape = regexp.MustCompile(`^(GET|POST|PUT|DELETE) /api/v1/\S+$`)

// Every row is written "METHOD /api/v1/..." and appears once; a request is a
// named struct or nil; a response is a named struct (a listResponse[T] is one)
// or nil for a 204.
func TestAPIRoutes_RowShapeAndUniquePatterns(t *testing.T) {
	t.Parallel()

	if len(APIRoutes) == 0 {
		t.Fatal("APIRoutes is empty")
	}
	seen := map[string]bool{}
	for _, row := range APIRoutes {
		if !routePatternShape.MatchString(row.Pattern) {
			t.Errorf("pattern %q is not 'METHOD /api/v1/...'", row.Pattern)
		}
		if seen[row.Pattern] {
			t.Errorf("pattern %q appears more than once", row.Pattern)
		}
		seen[row.Pattern] = true
		for kind, typ := range map[string]reflect.Type{"request": row.Request, "response": row.Response} {
			if typ == nil {
				continue
			}
			if typ.Kind() != reflect.Struct || typ.Name() == "" {
				t.Errorf("%s %s: %v is not a named struct type", row.Pattern, kind, typ)
			}
		}
	}
}

// The shape check must be able to fail: these rows are each refused.
func TestRowShapeChecks_RefuseBadRows(t *testing.T) {
	t.Parallel()

	for _, bad := range []string{"GET /health", "GET /auth/login", "PATCH /api/v1/me", "/api/v1/me"} {
		if routePatternShape.MatchString(bad) {
			t.Errorf("pattern %q was accepted", bad)
		}
	}
	anon := reflect.TypeFor[struct{ A string }]()
	if anon.Name() != "" {
		t.Fatal("an anonymous struct has a name")
	}
	if reflect.TypeFor[map[string]string]().Kind() == reflect.Struct {
		t.Fatal("a map is a struct")
	}
}

// The four optional-body approve and reject routes decode with
// decodeEmptyBody, so their request type is its named empty type.
func TestAPIRoutes_OptionalBodyRoutesUseEmptyBody(t *testing.T) {
	t.Parallel()

	optional := []string{
		"POST /api/v1/households/{householdID}/quest-completions/{completionID}/approve",
		"POST /api/v1/households/{householdID}/quest-completions/{completionID}/reject",
		"POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/approve",
		"POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/reject",
	}
	for _, pattern := range optional {
		var found bool
		for _, row := range APIRoutes {
			if row.Pattern != pattern {
				continue
			}
			found = true
			if row.Request != reflect.TypeFor[emptyBody]() {
				t.Errorf("%s request = %v, want emptyBody", pattern, row.Request)
			}
		}
		if !found {
			t.Errorf("no row for %s", pattern)
		}
	}
}
