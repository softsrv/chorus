package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// renderAPIRoutes publishes the table as the API_ROUTES and API_TYPES
// exports: one line per route and one per named struct, both sorted. A route
// names its types as @Name references into API_TYPES, or null for no body.
func renderAPIRoutes(table []RouteTypes) ([]byte, error) {
	enc := newWireEncoder()
	lines := make(map[string]string, len(table))
	for _, route := range table {
		if _, dup := lines[route.Pattern]; dup {
			return nil, fmt.Errorf("route %q is declared twice", route.Pattern)
		}
		request, err := routeRef(enc, route.Pattern, route.Request)
		if err != nil {
			return nil, err
		}
		response, err := routeRef(enc, route.Pattern, route.Response)
		if err != nil {
			return nil, err
		}
		key, err := json.Marshal(route.Pattern)
		if err != nil {
			return nil, err
		}
		lines[route.Pattern] = fmt.Sprintf("  %s: {\"request\":%s,\"response\":%s},\n", key, request, response)
	}
	var out bytes.Buffer
	out.WriteString("export const API_ROUTES = {\n")
	for _, pattern := range slices.Sorted(maps.Keys(lines)) {
		out.WriteString(lines[pattern])
	}
	out.WriteString("};\nexport const API_TYPES = {\n")
	for _, name := range slices.Sorted(maps.Keys(enc.structs)) {
		key, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		fields, err := json.Marshal(enc.structs[name])
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&out, "  %s: %s,\n", key, fields)
	}
	out.WriteString("};\n")
	return out.Bytes(), nil
}

func routeRef(enc *wireEncoder, pattern string, t reflect.Type) (string, error) {
	if t == nil {
		return "null", nil
	}
	ref, err := enc.ref(t)
	if err != nil {
		return "", fmt.Errorf("route %q: %w", pattern, err)
	}
	encoded, err := json.Marshal(ref)
	return string(encoded), err
}

func TestAPIRouteTableRenders(t *testing.T) {
	out, err := renderAPIRoutes(APIRoutes)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		`"POST /api/v1/households/{householdID}/quests": {"request":"@questRequest","response":"@questJSON"},`,
		`"DELETE /api/v1/households/{householdID}": {"request":null,"response":null},`,
		`"listResponse[questScheduleJSON]": {"items":"[@questScheduleJSON]"},`,
		`"emptyBody": {},`,
		`"cost":"integer"`,
		`"min_age":"integer|null"`,
		`"event_start_date":"date|null"`,
		`"for_member_id":"uuid|null"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered routes lack %s", want)
		}
	}
	if strings.Contains(text, `"raw"`) {
		t.Error("a field is rendered as the raw kind")
	}
	if strings.Count(text, "\n") > 400 {
		t.Errorf("the routes render to %d lines; one line per route and type is expected", strings.Count(text, "\n"))
	}
}

func TestRenderAPIRoutesRefusals(t *testing.T) {
	type badRequest struct {
		Fields map[string]string `json:"fields"`
	}
	for label, table := range map[string][]RouteTypes{
		"duplicate route": {{"GET /a", nil, nil}, {"GET /a", nil, nil}},
		"unmappable type": {{"POST /a", typeFor[badRequest](), nil}},
		"non-struct type": {{"GET /a", nil, typeFor[int]()}},
	} {
		if out, err := renderAPIRoutes(table); err == nil {
			t.Errorf("%s: rendered %q; want an error", label, out)
		}
	}
}

func TestAPIContractRoutesStale(t *testing.T) {
	original, err := os.ReadFile(contractModulePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"API_ROUTES", "API_TYPES"} {
		t.Run(name, func(t *testing.T) {
			prefix := "export const " + name + " = {\n"
			before, rest, found := strings.Cut(string(original), prefix)
			body, after, terminated := strings.Cut(rest, "};\n")
			if !found || !terminated || body == "" {
				t.Fatalf("checked-in contract has no complete %s export", name)
			}
			lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
			edits := map[string]string{
				"changed line": strings.Replace(body, lines[0], lines[0][:len(lines[0])-2]+` ,`, 1),
				"dropped line": strings.Join(lines[1:], "\n") + "\n",
				"extra line":   body + "  \"extra\": {},\n",
			}
			for label, edited := range edits {
				t.Run(label, func(t *testing.T) {
					stale := before + prefix + edited + "};\n" + after
					if stale == string(original) {
						t.Fatal("test must change the export")
					}
					path := filepath.Join(t.TempDir(), "contract.gen.js")
					if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := checkAPIContract(os.DirFS("."), path, false); err == nil || !strings.Contains(err.Error(), "is stale") {
						t.Fatalf("stale %s: got %v, want a stale error", name, err)
					}
				})
			}
		})
	}
}

func TestRenderAPIRoutesFollowsStructFields(t *testing.T) {
	render := func(typ reflect.Type) string {
		out, err := renderAPIRoutes([]RouteTypes{{"POST /a", typ, typ}})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	type body struct {
		Name string `json:"name"`
	}
	before := render(typeFor[body]())
	func() {
		type body struct {
			Name string `json:"name"`
			Age  int    `json:"age"`
		}
		if render(typeFor[body]()) == before {
			t.Error("adding a field did not change the rendered contract")
		}
	}()
	func() {
		type body struct {
			Name int `json:"name"`
		}
		if render(typeFor[body]()) == before {
			t.Error("retyping a field did not change the rendered contract")
		}
	}()
	func() {
		type body struct {
			Name string `json:"title"`
		}
		if render(typeFor[body]()) == before {
			t.Error("renaming a field did not change the rendered contract")
		}
	}()
}
