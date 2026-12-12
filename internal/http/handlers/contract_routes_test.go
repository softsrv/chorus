package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// renderAPIRoutes publishes the table as the API_ROUTES, API_TYPES and
// API_REQUIRED exports: one line per route, per named struct and per named
// struct a request reaches, each sorted. A route names its types as @Name
// references into API_TYPES, or null for no body. API_REQUIRED lists, for
// each struct a request reaches, the keys marked contract:"required" (an
// empty list when it has none).
//
// A marker on a struct no request reaches fails: the generator only knows a
// request's keys, so a mark on a response-only struct could never be used.
func renderAPIRoutes(table []RouteTypes) ([]byte, error) {
	enc := newWireEncoder()
	requests := newWireEncoder() // only what the requests reach
	lines := make(map[string]string, len(table))
	for _, route := range table {
		if _, dup := lines[route.Pattern]; dup {
			return nil, fmt.Errorf("route %q is declared twice", route.Pattern)
		}
		request, err := routeRef(enc, route.Pattern, route.Request)
		if err != nil {
			return nil, err
		}
		if _, err := routeRef(requests, route.Pattern, route.Request); err != nil {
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
	out.WriteString("};\nexport const API_REQUIRED = {\n")
	for _, name := range slices.Sorted(maps.Keys(enc.required)) {
		if _, reached := requests.structs[name]; !reached {
			return nil, fmt.Errorf("%s has fields marked contract:%q, but no route request reaches it", name, contractRequired)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(requests.structs)) {
		key, err := json.Marshal(name)
		if err != nil {
			return nil, err
		}
		keys, err := json.Marshal(append([]string{}, requests.required[name]...))
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&out, "  %s: %s,\n", key, keys)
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
		`export const API_REQUIRED = {`,
		`"questRequest": ["name"],`,
		`"comboRequest": ["bonus_points","name","quest_ids"],`,
		`"emptyBody": [],`,
		`"loginRequest": ["email","password"],`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered routes lack %s", want)
		}
	}
	// API_REQUIRED names every struct a request reaches and none that only a
	// response does.
	_, required, _ := strings.Cut(text, "export const API_REQUIRED = {\n")
	if strings.Contains(required, `"questJSON"`) || strings.Contains(required, `"tokenJSON"`) {
		t.Error("API_REQUIRED lists a response-only struct")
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
	type responseOnlyMarked struct {
		Name string `json:"name" contract:"required"`
	}
	type responseHolder struct {
		Inner responseOnlyMarked `json:"inner"`
	}
	type omitemptyMarked struct {
		Name string `json:"name,omitempty" contract:"required"`
	}
	type mandatoryMarked struct {
		Name string `json:"name" contract:"mandatory"`
	}
	type nestedRequest struct {
		Inner omitemptyMarked `json:"inner"`
	}
	for label, table := range map[string][]RouteTypes{
		"marker on a response-only struct":         {{"GET /a", nil, typeFor[responseOnlyMarked]()}},
		"marker on a struct nested in a response":  {{"GET /a", nil, typeFor[responseHolder]()}},
		"marker beside omitempty":                  {{"POST /a", typeFor[omitemptyMarked](), nil}},
		"marker beside omitempty in a nested type": {{"POST /a", typeFor[nestedRequest](), nil}},
		"marker value other than required":         {{"POST /a", typeFor[mandatoryMarked](), nil}},
		"duplicate route":                          {{"GET /a", nil, nil}, {"GET /a", nil, nil}},
		"unmappable type":                          {{"POST /a", typeFor[badRequest](), nil}},
		"non-struct type":                          {{"GET /a", nil, typeFor[int]()}},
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
	for _, name := range []string{"API_ROUTES", "API_TYPES", "API_REQUIRED"} {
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

// A marker reached by a request renders; the same struct reached only by a
// response is refused; the same struct reached by both renders.
func TestRenderAPIRoutesRequiredReach(t *testing.T) {
	type marked struct {
		Name string `json:"name" contract:"required"`
		Note string `json:"note"`
	}
	for label, tc := range map[string]struct {
		table []RouteTypes
		want  string // "" when the render must fail
	}{
		"request":                   {[]RouteTypes{{"POST /a", typeFor[marked](), nil}}, `"marked": ["name"],`},
		"request and response":      {[]RouteTypes{{"POST /a", typeFor[marked](), typeFor[marked]()}}, `"marked": ["name"],`},
		"response in another route": {[]RouteTypes{{"POST /a", typeFor[marked](), nil}, {"GET /b", nil, typeFor[marked]()}}, `"marked": ["name"],`},
		"response only":             {[]RouteTypes{{"GET /a", nil, typeFor[marked]()}}, ""},
	} {
		out, err := renderAPIRoutes(tc.table)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("%s: rendered %q; want an error", label, out)
		case tc.want != "" && err != nil:
			t.Errorf("%s: %v", label, err)
		case tc.want != "" && !strings.Contains(string(out), tc.want):
			t.Errorf("%s: render lacks %s:\n%s", label, tc.want, out)
		}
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

// decodeSiteProblems reads every non-test handler source and reports each
// place a request body could reach a type the route table cannot name. It
// returns the named types the handlers decode into, and the problems.
//
// Every body is decoded by parseJSON (decodeJSON and the helpers over it
// reach it): each call must pass &x for an x declared in the same function as
// `var x T` or `x := T{}` with T a named type, and T must be a request type
// of a route. parseJSON and decodeJSON may be used only as direct calls, and
// the request body may be touched only inside parseJSON.
//
// encoding/json's two decode entry points, NewDecoder and Unmarshal, are
// found by import path, whatever name the file gives the import: NewDecoder
// may be called only inside parseJSON, and Unmarshal only on a
// json.RawMessage parameter (a field the request type already carried raw).
// A reference to either that is not a call is refused, as is a dot import.
func decodeSiteProblems(sources fs.FS, requestTypes map[string]bool) (decoded []string, problems []string, err error) {
	entries, err := fs.ReadDir(sources, ".")
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := fs.ReadFile(sources, name)
		if err != nil {
			return nil, nil, err
		}
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		fileSeen, fileProblems := decodeFileProblems(positions, file, name, requestTypes)
		for _, typ := range fileSeen {
			seen[typ] = true
		}
		problems = append(problems, fileProblems...)
	}
	return slices.Sorted(maps.Keys(seen)), problems, nil
}

var decoderNames = map[string]int{"parseJSON": 1, "decodeJSON": 2} // name: index of the target argument

func decodeFileProblems(positions *token.FileSet, file *ast.File, name string, requestTypes map[string]bool) (decoded, problems []string) {
	report := func(pos token.Pos, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s", positions.Position(pos), fmt.Sprintf(format, args...)))
	}
	// A dot import would let an unbound name mean another package's type.
	for _, spec := range file.Imports {
		if spec.Name != nil && spec.Name.Name == "." {
			report(spec.Pos(), "dot import of %s; a type name could then mean a declaration outside package handlers", spec.Path.Value)
		}
	}
	aliases := jsonImportNames(file)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		inParseJSON := name == "json.go" && fn.Recv == nil && fn.Name.Name == "parseJSON"
		inDecodeJSON := name == "json.go" && fn.Recv == nil && fn.Name.Name == "decodeJSON"
		bound := boundBy(fn)
		for decoder := range decoderNames {
			if bound[decoder] {
				report(fn.Pos(), "%s binds the name %s itself, so its calls may not reach the package-level decoder", fn.Name.Name, decoder)
			}
		}
		direct := make(map[*ast.Ident]bool)        // identifiers used as the function of a call
		called := make(map[*ast.SelectorExpr]bool) // selectors used as the function of a call
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					called[sel] = true
				}
				if id, ok := n.Fun.(*ast.Ident); ok {
					if index, isDecoder := decoderNames[id.Name]; isDecoder {
						direct[id] = true
						typ, problem := decodeTarget(fn, n, index, inDecodeJSON && id.Name == "parseJSON")
						switch {
						case problem != "":
							report(n.Pos(), "%s", problem)
						case typ == "":
						case !requestTypes[typ]:
							report(n.Pos(), "%s decodes into %s, which is no route's request type", fn.Name.Name, typ)
						default:
							decoded = append(decoded, typ)
						}
					}
				}
				if entry, ok := jsonEntryPoint(n.Fun, aliases, bound); ok {
					switch {
					case entry == "NewDecoder" && !inParseJSON:
						report(n.Pos(), "%s builds its own decoder; decode request bodies with parseJSON", fn.Name.Name)
					case entry == "Unmarshal" && !unmarshalsRawMessage(fn, n):
						report(n.Pos(), "%s calls json.Unmarshal on something other than a json.RawMessage parameter; decode request bodies with parseJSON", fn.Name.Name)
					}
				}
			case *ast.SelectorExpr:
				if n.Sel.Name == "Body" && !inParseJSON {
					report(n.Pos(), "%s reads a request body; only parseJSON may", fn.Name.Name)
				}
				if _, ok := jsonEntryPoint(n, aliases, bound); ok && !called[n] {
					report(n.Pos(), "%s uses json.%s other than as a direct call", fn.Name.Name, n.Sel.Name)
				}
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && !direct[id] {
				if _, isDecoder := decoderNames[id.Name]; isDecoder {
					report(id.Pos(), "%s uses %s other than as a direct call", fn.Name.Name, id.Name)
				}
			}
			return true
		})
	}
	// A package-level use (a var holding the function) is not inside any body.
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		ast.Inspect(gen, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if _, isDecoder := decoderNames[id.Name]; isDecoder {
					report(id.Pos(), "package-level use of %s other than as a direct call", id.Name)
				}
			}
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if _, ok := jsonEntryPoint(sel, aliases, nil); ok {
					report(sel.Pos(), "package-level use of json.%s", sel.Sel.Name)
				}
			}
			return true
		})
	}
	return decoded, problems
}

// jsonImportNames lists the names file gives encoding/json: "json", or the
// alias of the import. A dot or blank import names nothing (a dot import is
// reported on its own).
func jsonImportNames(file *ast.File) map[string]bool {
	names := make(map[string]bool)
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "encoding/json" {
			continue
		}
		switch {
		case spec.Name == nil:
			names["json"] = true
		case spec.Name.Name != "." && spec.Name.Name != "_":
			names[spec.Name.Name] = true
		}
	}
	return names
}

// jsonEntryPoint reports whether expr is alias.NewDecoder or alias.Unmarshal
// for an alias of encoding/json the function has not rebound, and which.
func jsonEntryPoint(expr ast.Expr, aliases, bound map[string]bool) (string, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "NewDecoder" && sel.Sel.Name != "Unmarshal") {
		return "", false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || !aliases[pkg.Name] || bound[pkg.Name] {
		return "", false
	}
	return sel.Sel.Name, true
}

// unmarshalsRawMessage reports whether the json.Unmarshal call decodes a
// parameter of fn typed json.RawMessage that fn never reassigns or redeclares.
func unmarshalsRawMessage(fn *ast.FuncDecl, call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	arg, ok := call.Args[0].(*ast.Ident)
	if !ok {
		return false
	}
	raw := false
	for _, field := range fn.Type.Params.List {
		sel, isSel := field.Type.(*ast.SelectorExpr)
		if !isSel || sel.Sel.Name != "RawMessage" {
			continue
		}
		for _, id := range field.Names {
			raw = raw || id.Name == arg.Name
		}
	}
	if !raw || len(declaredTypes(fn, arg.Name)) != 0 {
		return false
	}
	reassigned := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if assign, ok := n.(*ast.AssignStmt); ok && assign.Tok != token.DEFINE {
			for _, lhs := range assign.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == arg.Name {
					reassigned = true
				}
			}
		}
		return true
	})
	return !reassigned
}

// decodeTarget resolves the type a decoder call fills. It returns the type's
// name, or a problem when the target cannot be resolved to a named type.
// passThrough allows decodeJSON's own dst parameter, in json.go only.
func decodeTarget(fn *ast.FuncDecl, call *ast.CallExpr, index int, passThrough bool) (typ, problem string) {
	if len(call.Args) <= index {
		return "", fmt.Sprintf("%s: a decoder call without a target", fn.Name.Name)
	}
	arg := call.Args[index]
	if passThrough {
		if id, ok := arg.(*ast.Ident); ok && id.Name == "dst" && funcHasParam(fn, "dst") {
			return "", ""
		}
	}
	if lit, ok := arg.(*ast.UnaryExpr); ok && lit.Op == token.AND {
		if _, anon := lit.X.(*ast.CompositeLit); anon {
			return "", fmt.Sprintf("%s decodes into a literal; declare a named request type", fn.Name.Name)
		}
		if id, ok := lit.X.(*ast.Ident); ok {
			types := declaredTypes(fn, id.Name)
			switch {
			case len(types) == 0:
				return "", fmt.Sprintf("%s: cannot resolve the target %s to a `var %s T` or `%s := T{}` declaration", fn.Name.Name, id.Name, id.Name, id.Name)
			case len(types) > 1:
				return "", fmt.Sprintf("%s: the target %s is declared with more than one type", fn.Name.Name, id.Name)
			case types[0] == "":
				return "", fmt.Sprintf("%s decodes into %s, an unnamed type; declare a named request type", fn.Name.Name, id.Name)
			case boundBy(fn)[types[0]]:
				return "", fmt.Sprintf("%s decodes into %s, a type it declares itself; the route table names package-level types only, so a local %s is not the one it lists", fn.Name.Name, types[0], types[0])
			default:
				return types[0], ""
			}
		}
	}
	return "", fmt.Sprintf("%s: the decode target is not &name of a local declaration", fn.Name.Name)
}

// boundBy lists every name fn binds itself: its receiver and the receiver's
// type parameters, its type parameters, parameters and results, and every
// type, var, const, := name, range variable and func-literal parameter in its
// body. Within one package, a name fn uses that is not listed resolves to the
// package-level declaration of that name, the same one the package-level
// route table names; a listed name may be another declaration spelled the
// same (a handler-local loginRequest), so the guards refuse it.
func boundBy(fn *ast.FuncDecl) map[string]bool {
	names := make(map[string]bool)
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, id := range field.Names {
				names[id.Name] = true
			}
		}
	}
	fields(fn.Recv)
	fields(fn.Type.TypeParams)
	fields(fn.Type.Params)
	fields(fn.Type.Results)
	if fn.Recv != nil {
		for _, field := range fn.Recv.List {
			recv := field.Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			switch generic := recv.(type) {
			case *ast.IndexExpr:
				addIdents(names, generic.Index)
			case *ast.IndexListExpr:
				for _, index := range generic.Indices {
					addIdents(names, index)
				}
			}
		}
	}
	if fn.Body == nil {
		return names
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			names[n.Name.Name] = true
			fields(n.TypeParams)
		case *ast.ValueSpec:
			for _, id := range n.Names {
				names[id.Name] = true
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, lhs := range n.Lhs {
					addIdents(names, lhs)
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				addIdents(names, n.Key)
				addIdents(names, n.Value)
			}
		case *ast.FuncLit:
			fields(n.Type.Params)
			fields(n.Type.Results)
		}
		return true
	})
	return names
}

func addIdents(names map[string]bool, expr ast.Expr) {
	if id, ok := expr.(*ast.Ident); ok {
		names[id.Name] = true
	}
}

func funcHasParam(fn *ast.FuncDecl, name string) bool {
	for _, field := range fn.Type.Params.List {
		for _, id := range field.Names {
			if id.Name == name {
				return true
			}
		}
	}
	return false
}

// declaredTypes lists the distinct types the function declares name with: the
// type's name, or "" for a type that has none (a struct or other literal).
func declaredTypes(fn *ast.FuncDecl, name string) []string {
	var types []string
	add := func(typ string) {
		if !slices.Contains(types, typ) {
			types = append(types, typ)
		}
	}
	named := func(expr ast.Expr) string {
		if id, ok := expr.(*ast.Ident); ok {
			return id.Name
		}
		return ""
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if id.Name != name {
					continue
				}
				switch {
				case n.Type != nil:
					add(named(n.Type))
				case i < len(n.Values):
					if lit, ok := n.Values[i].(*ast.CompositeLit); ok {
						add(named(lit.Type))
					} else {
						add("")
					}
				}
			}
		case *ast.AssignStmt:
			if n.Tok != token.DEFINE {
				return true
			}
			for i, lhs := range n.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == name && i < len(n.Rhs) {
					if lit, ok := n.Rhs[i].(*ast.CompositeLit); ok {
						add(named(lit.Type))
					} else {
						add("")
					}
				}
			}
		}
		return true
	})
	return types
}

// handlersPkg is this package's import path: the package every route type
// must be declared in, so its name in source means the type the table holds.
var handlersPkg = reflect.TypeFor[RouteTypes]().PkgPath()

var qualifiedName = regexp.MustCompile(`([\w.\-]+/)*([\w.\-]+)\.(\w+)`)

// sourceTypeName is how this package's source spells a table type: its own
// package's qualifier dropped, another package's kept as its last path
// element (listResponse[uuid.UUID]). It fails for a type declared in another
// package, or an unnamed one: the source name could then be a different
// declaration spelled the same.
func sourceTypeName(t reflect.Type) (string, error) {
	if t.Name() == "" || t.PkgPath() != handlersPkg {
		return "", fmt.Errorf("route type %s is not a named type declared in package handlers", t)
	}
	return qualifiedName.ReplaceAllStringFunc(t.Name(), func(m string) string {
		parts := qualifiedName.FindStringSubmatch(m)
		pkg := strings.TrimSuffix(m, "."+parts[3])
		if pkg == handlersPkg {
			return parts[3]
		}
		return parts[2] + "." + parts[3]
	}), nil
}

// requestTypeNames lists the source names of the table's request types, and
// a problem for each one sourceTypeName cannot name.
func requestTypeNames(table []RouteTypes) (map[string]bool, []string) {
	names := make(map[string]bool)
	var problems []string
	for _, route := range table {
		if route.Request == nil {
			continue
		}
		name, err := sourceTypeName(route.Request)
		if err != nil {
			problems = append(problems, route.Pattern+": "+err.Error())
			continue
		}
		names[name] = true
	}
	return names, problems
}

// A table type must be the package-level declaration its source name means.
func TestRequestTypeNamesRequireHandlersTypes(t *testing.T) {
	type goodRequest struct{}
	names, problems := requestTypeNames([]RouteTypes{{"POST /a", typeFor[loginRequest](), nil}, {"POST /b", typeFor[listResponse[questJSON]](), nil}})
	if len(problems) != 0 || !names["loginRequest"] || !names["listResponse[questJSON]"] {
		t.Fatalf("names = %v, problems = %v", names, problems)
	}
	for label, typ := range map[string]reflect.Type{
		"another package's type": typeFor[fstest.MapFile](),
		"unnamed type":           typeFor[struct{ A int }](),
		"pointer":                typeFor[*loginRequest](),
	} {
		if _, problems := requestTypeNames([]RouteTypes{{"POST /a", typ, nil}}); len(problems) != 1 || !strings.Contains(problems[0], "not a named type declared in package handlers") {
			t.Errorf("%s: problems = %v, want one refusing it", label, problems)
		}
	}
	// A function-local test type is declared in this package; its source name
	// is its own, and boundBy refuses the handler-side twin.
	if name, err := sourceTypeName(typeFor[goodRequest]()); err != nil || name != "goodRequest" {
		t.Errorf("sourceTypeName = %q, %v", name, err)
	}
	if name, err := sourceTypeName(typeFor[listResponse[fstest.MapFile]]()); err != nil || name != "listResponse[fstest.MapFile]" {
		t.Errorf("a foreign type argument keeps its qualifier: %q, %v", name, err)
	}
}

func TestHandlersDecodeNamedRequestTypes(t *testing.T) {
	requests, tableProblems := requestTypeNames(APIRoutes)
	for _, problem := range tableProblems {
		t.Error(problem)
	}
	decoded, problems, err := decodeSiteProblems(os.DirFS("."), requests)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	// Not vacuous: the scan must have found the decode sites it guards.
	for _, typ := range []string{"questRequest", "emptyBody", "questActionRequest", "vacationRequest", "loginRequest"} {
		if !slices.Contains(decoded, typ) {
			t.Errorf("the scan did not see a decode into %s; decoded = %v", typ, decoded)
		}
	}
}

func TestDecodeSiteProblems(t *testing.T) {
	types := map[string]bool{"goodRequest": true, "emptyBody": true}
	const header = "package handlers\n"
	const jsonImport = "import \"encoding/json\"\n"
	for _, tc := range []struct {
		label   string
		files   map[string]string
		decoded []string
		want    string // a substring of the one expected problem; "" for none
	}{
		{"var of a request type", map[string]string{"a.go": header + `func h() { var req goodRequest; decodeJSON(w, r, &req) }`}, []string{"goodRequest"}, ""},
		{"parseJSON directly", map[string]string{"a.go": header + `func h() { var req goodRequest; _ = parseJSON(r, &req) }`}, []string{"goodRequest"}, ""},
		{"short declaration", map[string]string{"a.go": header + `func h() { req := goodRequest{}; decodeJSON(w, r, &req) }`}, []string{"goodRequest"}, ""},
		{"through a wrapper's own var", map[string]string{"a.go": header + `func decodeEmpty() bool { var req emptyBody; return decodeJSON(w, r, &req) }`}, []string{"emptyBody"}, ""},
		{"json.go forwards dst", map[string]string{"json.go": header + jsonImport + `func decodeJSON(w, r, dst any) bool { return parseJSON(r, dst) == nil }
func parseJSON(r, dst any) func() { dec := json.NewDecoder(r.Body); dec.Decode(dst); return nil }`}, nil, ""},
		{"anonymous var", map[string]string{"a.go": header + `func h() { var req struct{ A int }; decodeJSON(w, r, &req) }`}, nil, "unnamed type"},
		{"anonymous var through parseJSON", map[string]string{"a.go": header + `func h() { var req struct{}; _ = parseJSON(r, &req) }`}, nil, "unnamed type"},
		{"anonymous short declaration", map[string]string{"a.go": header + `func h() { req := struct{ A int }{}; decodeJSON(w, r, &req) }`}, nil, "unnamed type"},
		{"literal target", map[string]string{"a.go": header + `func h() { decodeJSON(w, r, &struct{ A int }{}) }`}, nil, "literal"},
		{"named type not in the table", map[string]string{"a.go": header + `func h() { var req otherRequest; decodeJSON(w, r, &req) }`}, nil, "no route's request type"},
		{"unresolvable target", map[string]string{"a.go": header + `func h() { decodeJSON(w, r, &h.req) }`}, nil, "not &name"},
		{"target not declared locally", map[string]string{"a.go": header + `func h() { decodeJSON(w, r, &req) }`}, nil, "cannot resolve"},
		{"target is a pointer variable", map[string]string{"a.go": header + `func h() { req := new(goodRequest); decodeJSON(w, r, req) }`}, nil, "not &name"},
		{"declared from a call", map[string]string{"a.go": header + `func h() { req := newRequest(); decodeJSON(w, r, &req) }`}, nil, "unnamed type"},
		{"two types for one name", map[string]string{"a.go": header + `func h() { var req goodRequest; { var req emptyBody; decodeJSON(w, r, &req) } }`}, nil, "more than one type"},
		{"alias in a body", map[string]string{"a.go": header + `func h() { f := parseJSON; _ = f }`}, nil, "other than as a direct call"},
		{"decodeJSON as a value", map[string]string{"a.go": header + `func h() { use(decodeJSON) }`}, nil, "other than as a direct call"},
		{"package-level alias", map[string]string{"a.go": header + `var decode = parseJSON`}, nil, "package-level"},
		{"decodeJSON forwarding dst outside json.go", map[string]string{"a.go": header + `func decodeJSON(w, r, dst any) bool { return parseJSON(r, dst) == nil }`}, nil, "not &name"},
		{"own decoder", map[string]string{"a.go": header + jsonImport + `func h() { json.NewDecoder(in) }`}, nil, "builds its own decoder"},
		{"own decoder under an alias", map[string]string{"a.go": header + "import stdjson \"encoding/json\"\nfunc h() { stdjson.NewDecoder(in) }"}, nil, "builds its own decoder"},
		{"decoder in parseJSON elsewhere than json.go", map[string]string{"a.go": header + jsonImport + `func parseJSON(r, dst any) func() { json.NewDecoder(r); return nil }`}, nil, "builds its own decoder"},
		{"unmarshal of a body", map[string]string{"a.go": header + jsonImport + `func h() { b, _ := io.ReadAll(in); var req goodRequest; json.Unmarshal(b, &req) }`}, nil, "other than a json.RawMessage parameter"},
		{"unmarshal under an alias", map[string]string{"a.go": header + "import stdjson \"encoding/json\"\nfunc h(b []byte) { var req goodRequest; stdjson.Unmarshal(b, &req) }"}, nil, "other than a json.RawMessage parameter"},
		{"unmarshal of a byte slice parameter", map[string]string{"a.go": header + jsonImport + `func h(raw []byte) { var s string; json.Unmarshal(raw, &s) }`}, nil, "other than a json.RawMessage parameter"},
		{"unmarshal of a raw message parameter", map[string]string{"a.go": header + jsonImport + `func idField(raw json.RawMessage) { var s string; json.Unmarshal(raw, &s) }`}, nil, ""},
		{"unmarshal of a raw message parameter under an alias", map[string]string{"a.go": header + "import stdjson \"encoding/json\"\nfunc idField(raw stdjson.RawMessage) { var s string; stdjson.Unmarshal(raw, &s) }"}, nil, ""},
		{"raw message parameter reassigned", map[string]string{"a.go": header + jsonImport + `func h(raw json.RawMessage) { raw = readBody(); var s string; json.Unmarshal(raw, &s) }`}, nil, "other than a json.RawMessage parameter"},
		{"raw message parameter redeclared", map[string]string{"a.go": header + jsonImport + `func h(raw json.RawMessage) { raw := readBody(); var s string; json.Unmarshal(raw, &s) }`}, nil, "other than a json.RawMessage parameter"},
		{"unmarshal as a value", map[string]string{"a.go": header + jsonImport + `func h() { f := json.Unmarshal; _ = f }`}, nil, "other than as a direct call"},
		{"decoder as a value", map[string]string{"a.go": header + jsonImport + `func h() { use(json.NewDecoder) }`}, nil, "other than as a direct call"},
		{"package-level decoder value", map[string]string{"a.go": header + jsonImport + `var decode = json.NewDecoder`}, nil, "package-level use of json.NewDecoder"},
		{"dot import of encoding/json", map[string]string{"a.go": header + "import . \"encoding/json\"\nfunc h(b []byte) { var req goodRequest; Unmarshal(b, &req) }"}, nil, "dot import"},
		{"another package's Unmarshal", map[string]string{"a.go": header + "import \"gopkg.in/yaml.v3\"\nfunc h(b []byte) { var v any; yaml.Unmarshal(b, &v) }"}, nil, ""},
		{"a local named json", map[string]string{"a.go": header + jsonImport + `func h(json decoder) { json.NewDecoder(in) }`}, nil, ""},
		{"body read", map[string]string{"a.go": header + `func h() { b, _ := io.ReadAll(r.Body); _ = b }`}, nil, "reads a request body"},
		// The finding's case: Login scopes its own loginRequest, spelled like
		// the package type the table names, with an extra field.
		{"local type shadowing a request type", map[string]string{"a.go": header + `func h() { type goodRequest struct{ A, Timezone string }; var req goodRequest; decodeJSON(w, r, &req) }`}, nil, "a type it declares itself"},
		{"local type through a short declaration", map[string]string{"a.go": header + `func h() { type goodRequest struct{}; req := goodRequest{}; decodeJSON(w, r, &req) }`}, nil, "a type it declares itself"},
		{"local type in a nested block", map[string]string{"a.go": header + `func h() { if ok { type goodRequest struct{} }; var req goodRequest; decodeJSON(w, r, &req) }`}, nil, "a type it declares itself"},
		{"type parameter spelled like a request type", map[string]string{"a.go": header + `func h[goodRequest any]() { var req goodRequest; decodeJSON(w, r, &req) }`}, nil, "a type it declares itself"},
		{"parameter shadowing the decoder", map[string]string{"a.go": header + `func h(decodeJSON func(w, r, any) bool) { var req goodRequest; decodeJSON(w, r, &req) }`}, []string{"goodRequest"}, "binds the name decodeJSON itself"},
		{"dot import", map[string]string{"a.go": header + "import . \"example.com/other\"\nfunc h() { var req goodRequest; decodeJSON(w, r, &req) }"}, []string{"goodRequest"}, "dot import"},
		{"test files are not handlers", map[string]string{"a_test.go": header + `func h() { var req struct{}; decodeJSON(w, r, &req) }`}, nil, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			sources := fstest.MapFS{}
			for name, src := range tc.files {
				sources[name] = &fstest.MapFile{Data: []byte(src)}
			}
			decoded, problems, err := decodeSiteProblems(sources, types)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(decoded, tc.decoded) {
				t.Errorf("decoded = %v, want %v", decoded, tc.decoded)
			}
			switch {
			case tc.want == "" && len(problems) != 0:
				t.Errorf("unexpected problems: %v", problems)
			case tc.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], tc.want)):
				t.Errorf("problems = %v, want one containing %q", problems, tc.want)
			}
		})
	}
}
