package archtest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

var numericGoRoots = []string{"internal/app", "internal/http", "internal/users"}

const goNumericLedgerPath = "testdata/numeric_sites.jsonl"

type goNumericSite struct {
	Owner   string `json:"owner"`
	Anchor  string `json:"anchor"`
	Literal string `json:"literal"`
	Count   int    `json:"count"`
}

type goNumericGroup struct {
	File   string          `json:"file"`
	Kind   string          `json:"kind"`
	Reason string          `json:"reason"`
	Sites  []goNumericSite `json:"sites"`
}

type goNumericKey struct{ file, owner, anchor, literal string }
type goNumericInventory map[goNumericKey][]token.Position

func hasASCIIDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
}

// Only the version digit in the direct route argument of the local api mux is
// outside the inventory; other digits in the path, and other arguments, count.
func versionOnlyAPIRoute(file *ast.File, parents []ast.Node, lit *ast.BasicLit, text string) bool {
	if len(parents) < 2 {
		return false
	}
	fn, ok := parents[1].(*ast.FuncDecl)
	if !ok || fn.Recv != nil || fn.Name.Name != "NewRouter" || fn.Body == nil {
		return false
	}
	method, route, ok := strings.Cut(text, " /api/v1/")
	if !ok || method == "" || strings.ContainsAny(method, " \t/") || hasASCIIDigit(method+route) {
		return false
	}
	call, ok := parents[len(parents)-1].(*ast.CallExpr)
	if !ok || len(call.Args) != 2 || call.Args[0] != lit {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
		return false
	}
	api, ok := sel.X.(*ast.Ident)
	if !ok || api.Name != "api" || api.Obj == nil {
		return false
	}
	binding, ok := api.Obj.Decl.(*ast.AssignStmt)
	if !ok || !slices.ContainsFunc(fn.Body.List, func(stmt ast.Stmt) bool { return stmt == binding }) ||
		binding.Tok != token.DEFINE || len(binding.Lhs) != 1 || len(binding.Rhs) != 1 {
		return false
	}
	newMux, ok := binding.Rhs[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	// The mux is the routeRegistry NewRouter builds (it wraps a ServeMux and
	// compares the registered patterns with handlers.APIRoutes).
	if registry, ok := newMux.Fun.(*ast.Ident); ok && registry.Name == "newRouteRegistry" && registry.Obj == nil && len(newMux.Args) == 1 {
		return true
	}
	if len(newMux.Args) != 0 {
		return false
	}
	constructor, ok := newMux.Fun.(*ast.SelectorExpr)
	if !ok || constructor.Sel.Name != "NewServeMux" {
		return false
	}
	pkg, ok := constructor.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return false
	}
	return slices.ContainsFunc(file.Imports, func(imp *ast.ImportSpec) bool {
		importPath, err := strconv.Unquote(imp.Path.Value)
		return err == nil && importPath == "net/http" &&
			(imp.Name == nil && pkg.Name == "http" || imp.Name != nil && imp.Name.Name == pkg.Name)
	})
}

// versionOnlyRouteRow is the same exclusion for a handlers.APIRoutes row: the
// pattern is the first element of a RouteTypes literal in the package-level
// APIRoutes slice, and its only digit is the API version.
func versionOnlyRouteRow(parents []ast.Node, lit *ast.BasicLit, text string) bool {
	method, route, ok := strings.Cut(text, " /api/v1/")
	if !ok || method == "" || strings.ContainsAny(method, " \t/") || hasASCIIDigit(method+route) {
		return false
	}
	if len(parents) < 4 {
		return false
	}
	row, ok := parents[len(parents)-1].(*ast.CompositeLit)
	if !ok || len(row.Elts) == 0 || row.Elts[0] != lit {
		return false
	}
	list, ok := parents[len(parents)-2].(*ast.CompositeLit)
	if !ok {
		return false
	}
	spec, ok := parents[len(parents)-3].(*ast.ValueSpec)
	return ok && len(spec.Names) == 1 && spec.Names[0].Name == "APIRoutes" && len(spec.Values) == 1 && spec.Values[0] == list
}

func goNumericOwner(parents []ast.Node, source string, fset *token.FileSet) string {
	var names []string
	for _, parent := range parents {
		switch n := parent.(type) {
		case *ast.FuncDecl:
			if n.Recv != nil && len(n.Recv.List) > 0 {
				recv := n.Recv.List[0].Type
				names = append(names, source[fset.PositionFor(recv.Pos(), false).Offset:fset.PositionFor(recv.End(), false).Offset])
			}
			names = append(names, n.Name.Name)
		case *ast.ValueSpec:
			for _, name := range n.Names {
				names = append(names, name.Name)
			}
		case *ast.TypeSpec:
			names = append(names, n.Name.Name)
		}
	}
	return strings.Join(names, ".")
}

func scanGoNumericSites(root string, read func(string) ([]byte, error)) (goNumericInventory, error) {
	inventory := make(goNumericInventory)
	for _, scope := range numericGoRoots {
		files := 0
		// No build matcher: platform- and tag-specific production files count too.
		err := walkGoTree(filepath.Join(root, scope), func(_, name string) (bool, error) {
			return !strings.HasSuffix(name, "_test.go"), nil
		}, func(abs, rel string) error {
			name := path.Join(scope, rel)
			src, err := read(abs)
			if err != nil {
				return fmt.Errorf("read %s: %w", name, err)
			}
			files++
			return inventory.addFile(name, string(src))
		})
		if err != nil {
			return nil, fmt.Errorf("scan %s: %w", scope, err)
		}
		if files == 0 {
			return nil, fmt.Errorf("scan %s: no production Go files", scope)
		}
	}
	return inventory, nil
}

func (inventory goNumericInventory) addFile(name, source string) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, 0) // Resolve local identifiers for the mux exclusion.
	if err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	lines := strings.Split(source, "\n")
	var literalErr error
	ast.PreorderStack(file, nil, func(node ast.Node, parents []ast.Node) bool {
		if literalErr != nil {
			return false
		}
		switch n := node.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			switch n.Kind {
			case token.INT, token.FLOAT, token.IMAG:
			case token.STRING:
				text, err := strconv.Unquote(n.Value)
				if err != nil {
					literalErr = fmt.Errorf("decode string at %s: %w", fset.PositionFor(n.Pos(), false), err)
					return false
				}
				if !hasASCIIDigit(text) ||
					(name == "internal/http/router.go" && versionOnlyAPIRoute(file, parents, n, text)) ||
					(name == "internal/http/handlers/route_table.go" && versionOnlyRouteRow(parents, n, text)) {
					return true
				}
			default:
				return true
			}
			pos := fset.PositionFor(n.Pos(), false)
			key := goNumericKey{name, goNumericOwner(parents, source, fset), strings.TrimSpace(lines[pos.Line-1]), n.Value}
			inventory[key] = append(inventory[key], pos)
		}
		return true
	})
	return literalErr
}

func loadGoNumericLedger(r io.Reader) (map[goNumericKey]int, error) {
	entries := make(map[goNumericKey]int)
	scanner := bufio.NewScanner(r)
	line := 0
	for scanner.Scan() {
		line++
		var group goNumericGroup
		decoder := json.NewDecoder(strings.NewReader(scanner.Text()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&group); err != nil {
			return nil, fmt.Errorf("%s:%d: decode: %w", goNumericLedgerPath, line, err)
		}
		var extra json.RawMessage
		if err := decoder.Decode(&extra); err != io.EOF {
			return nil, fmt.Errorf("%s:%d: expected exactly one JSON object", goNumericLedgerPath, line)
		}
		if !validNumericGoFile(group.File) || (group.Kind != "owner" && group.Kind != "legacy") ||
			strings.TrimSpace(group.Reason) == "" || len(group.Sites) == 0 {
			return nil, fmt.Errorf("%s:%d: invalid classification (need scoped file, owner or legacy kind, nonblank reason and sites)", goNumericLedgerPath, line)
		}
		for _, site := range group.Sites {
			key := goNumericKey{group.File, site.Owner, site.Anchor, site.Literal}
			if strings.TrimSpace(site.Owner) == "" || strings.TrimSpace(site.Anchor) == "" || strings.TrimSpace(site.Literal) == "" || site.Count <= 0 {
				return nil, fmt.Errorf("%s:%d: invalid site %+v", goNumericLedgerPath, line, site)
			}
			if _, ok := entries[key]; ok {
				return nil, fmt.Errorf("%s:%d: duplicate site %+v", goNumericLedgerPath, line, key)
			}
			entries[key] = site.Count
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("%s:%d: read: %w", goNumericLedgerPath, line+1, err)
	}
	return entries, nil
}

func validNumericGoFile(name string) bool {
	if name != path.Clean(name) || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
		!slices.ContainsFunc(numericGoRoots, func(root string) bool { return strings.HasPrefix(name, root+"/") }) {
		return false
	}
	for dir := range strings.SplitSeq(path.Dir(name), "/") {
		if strings.HasPrefix(dir, ".") || strings.HasPrefix(dir, "_") || dir == "testdata" || dir == "vendor" || dir == "node_modules" {
			return false
		}
	}
	return true
}

func goNumericProblems(inventory goNumericInventory, entries map[goNumericKey]int) []string {
	var problems []string
	for key, positions := range inventory {
		if count := entries[key]; len(positions) > count {
			for _, pos := range positions[count:] {
				problems = append(problems, fmt.Sprintf("%s: unclassified numeric site %q in %s: %s", pos, key.literal, key.owner, key.anchor))
			}
		}
	}
	for key, count := range entries {
		if got := len(inventory[key]); count > got {
			problems = append(problems, fmt.Sprintf("%s: stale site in %s, %q on %q: ledger count %d, found %d", key.file, key.owner, key.literal, key.anchor, count, got))
		}
	}
	slices.Sort(problems)
	return problems
}

// TestGoNumericSites runs in the default Go unit gate, without build tags.
// The ledger is deliberately not generated on test runs. Reuse the existing
// owner where possible; otherwise classify the exact site and explain why.
func TestGoNumericSites(t *testing.T) {
	root, _ := moduleRoot(t)
	inventory, err := scanGoNumericSites(root, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "internal/archtest", goNumericLedgerPath))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := loadGoNumericLedger(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range goNumericProblems(inventory, entries) {
		t.Error(problem)
	}
}

func numericFixtureTree(t *testing.T, files fstest.MapFS) string {
	t.Helper()
	root := t.TempDir()
	for _, scope := range numericGoRoots {
		files[scope+"/base.go"] = &fstest.MapFile{Data: []byte("package fixture\n")}
	}
	if err := os.CopyFS(root, files); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGoNumericSitesRejectUnclassifiedCopies(t *testing.T) {
	const baseline = `{"file":"internal/app/page.go","kind":"owner","reason":"shared page cap","sites":[{"owner":"MaxPageSize","anchor":"const MaxPageSize = 100","literal":"100","count":1}]}`
	entries, err := loadGoNumericLedger(strings.NewReader(baseline))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ title, file, src, want string }{
		{title: "unchanged baseline"},
		{"local cap copy", "internal/app/quest.go", "package fixture\nfunc list() { const cap = 100; _ = cap }", `"100" in list.cap`},
		{"numeric password error", "internal/users/password.go", `package fixture; const problem = "must be at most \x37\x32 bytes"`, `in problem`},
		{"new tagged file", "internal/http/handlers/unseen_plan9.go", "//go:build imaginary\n\npackage fixture\nconst cap = 100", `"100" in cap`},
		{"generated marker is not a waiver", "internal/app/extra.go", "// Code generated by fixture. DO NOT EDIT.\npackage fixture\nconst cap = 100", `"100" in cap`},
		{"float", "internal/app/extra.go", "package fixture\nconst ratio = .5", `".5" in ratio`},
		{"imaginary", "internal/app/extra.go", "package fixture\nconst z = 2i", `"2i" in z`},
		{"test file excluded", "internal/users/extra_test.go", "package fixture\nconst cap = 100", ""},
		{"testdata excluded", "internal/users/testdata/extra.go", "package fixture\nconst cap = 100", ""},
	} {
		t.Run(tc.title, func(t *testing.T) {
			files := fstest.MapFS{"internal/app/page.go": {Data: []byte("package fixture\nconst MaxPageSize = 100\n")}}
			if tc.file != "" {
				files[tc.file] = &fstest.MapFile{Data: []byte(tc.src)}
			}
			inventory, err := scanGoNumericSites(numericFixtureTree(t, files), os.ReadFile)
			if err != nil {
				t.Fatal(err)
			}
			problems := goNumericProblems(inventory, entries)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("unexpected problems: %v", problems)
				}
			} else if len(problems) != 1 || !strings.HasPrefix(problems[0], tc.file+":") || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("want one problem at %s containing %q, got %v", tc.file, tc.want, problems)
			}
		})
	}
}

func TestGoNumericSitesRejectWrongMultiplicity(t *testing.T) {
	const baseline = `{"file":"internal/app/page.go","kind":"legacy","reason":"old cap","sites":[{"owner":"list","anchor":"use(100)","literal":"100","count":1}]}`
	entries, err := loadGoNumericLedger(strings.NewReader(baseline))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"extra identical occurrence", "use(100)\nuse(100)", "page.go:4:5: unclassified numeric site"},
		{"removed occurrence", "", "page.go: stale site in list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inventory := make(goNumericInventory)
			if err := inventory.addFile("internal/app/page.go", "package fixture\nfunc list() {\n"+tc.body+"\n}"); err != nil {
				t.Fatal(err)
			}
			if got := goNumericProblems(inventory, entries); len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("want one problem containing %q, got %v", tc.want, got)
			}
		})
	}
}

func TestGoNumericSiteScanErrors(t *testing.T) {
	t.Run("walk", func(t *testing.T) {
		if _, err := scanGoNumericSites(t.TempDir(), os.ReadFile); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "scan internal/app:") {
			t.Fatalf("want error for missing internal/app, got %v", err)
		}
	})
	t.Run("read", func(t *testing.T) {
		root := numericFixtureTree(t, fstest.MapFS{})
		read := func(string) ([]byte, error) { return nil, os.ErrPermission }
		if _, err := scanGoNumericSites(root, read); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "read internal/app/base.go:") {
			t.Fatalf("want read error at fixture path, got %v", err)
		}
	})
	t.Run("parse", func(t *testing.T) {
		root := numericFixtureTree(t, fstest.MapFS{"internal/http/handlers/broken_plan9.go": {Data: []byte("package fixture\nconst cap = ?\n")}})
		_, err := scanGoNumericSites(root, os.ReadFile)
		if err == nil || !strings.Contains(err.Error(), "parse internal/http/handlers/broken_plan9.go: internal/http/handlers/broken_plan9.go:2:") {
			t.Fatalf("want parse error at broken declaration, got %v", err)
		}
	})
}

func TestGoNumericLedgerErrors(t *testing.T) {
	const valid = `{"file":"internal/app/page.go","kind":"owner","reason":"shared cap","sites":[{"owner":"MaxPageSize","anchor":"const MaxPageSize = 100","literal":"100","count":1}]}`
	for _, tc := range []struct{ name, record, want string }{
		{"invalid JSON", "{", ":1: decode:"},
		{"trailing object", valid + " {}", ":1: expected exactly one JSON object"},
		{"unknown field", strings.Replace(valid, `"kind"`, `"typo"`, 1), ":1: decode:"},
		{"blank reason", strings.Replace(valid, `"shared cap"`, `" \t"`, 1), ":1: invalid classification"},
		{"wrong kind", strings.Replace(valid, `"owner","reason"`, `"skip","reason"`, 1), ":1: invalid classification"},
		{"outside scope", strings.Replace(valid, "internal/app/", "cmd/app/", 1), ":1: invalid classification"},
		{"testdata path", strings.Replace(valid, "internal/app/", "internal/app/testdata/", 1), ":1: invalid classification"},
		{"zero count", strings.Replace(valid, `"count":1`, `"count":0`, 1), ":1: invalid site"},
		{"duplicate site", valid + "\n" + valid, ":2: duplicate site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadGoNumericLedger(strings.NewReader(tc.record)); err == nil || !strings.Contains(err.Error(), goNumericLedgerPath+tc.want) {
				t.Fatalf("want %s%s, got %v", goNumericLedgerPath, tc.want, err)
			}
		})
	}
}

func TestGoNumericSitesExclusions(t *testing.T) {
	const routerFixture = `package http
import "net/http"
import _ "example.com/v2"
func NewRouter() {
    api := http.NewServeMux()
    mux := http.NewServeMux()
    api.Handle("GET /api/v1/plain", handler)
    api.HandleFunc("GET /api/v1/config", handler)
    api.Handle("GET /api/v1/path2", handler)
    api.Handle("GET /api/v2/plain", handler)
    api.Handle("GET /api/v1/ok", "GET /api/v1/not-pattern")
    mux.Handle("GET /api/v1/outer", handler)
    if enabled {
        api := otherMux()
        api.Handle("GET /api/v1/shadowed", handler)
    }
    _ = "GET /api/v1/non-pattern"
}
func anotherRouter() {
    api := http.NewServeMux()
    api.Handle("GET /api/v1/other-function", handler)
}
`
	inventory := make(goNumericInventory)
	if err := inventory.addFile("internal/http/router.go", routerFixture); err != nil {
		t.Fatal(err)
	}
	var got []string
	for key := range inventory {
		got = append(got, key.literal)
	}
	slices.Sort(got)
	want := []string{`"GET /api/v1/non-pattern"`, `"GET /api/v1/not-pattern"`, `"GET /api/v1/other-function"`, `"GET /api/v1/outer"`, `"GET /api/v1/path2"`, `"GET /api/v1/shadowed"`, `"GET /api/v2/plain"`}
	if !slices.Equal(got, want) {
		t.Errorf("inventoried %v, want %v", got, want)
	}
}
