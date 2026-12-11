package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// This is a source heuristic, not a Go interface satisfaction check. It reads
// all build variants together and compares method names, not signatures or
// promoted concrete methods. It follows named interfaces declared in the
// module, not external embeddings, aliases or dot imports. It also checks
// external test packages (foo_test), without treating them as package foo.
// Unqualified references are resolved against package declarations, not lexical scope.
// An owned seam must mention a module-qualified type or a package-level
// struct from its own package in a method signature. In particular,
// handlers.accountAuthServicer (only UUID and standard-library types) is
// outside this rule, as are SMTP, pgx, and net/http seams with no module types.
func TestTestsDoNotFakeOwnedServices(t *testing.T) {
	t.Run("fixtures", testOwnedFakeFixtures)
	t.Run("module", func(t *testing.T) {
		root, module := moduleRoot(t)
		exceptions := map[ownedFakeSite]string{
			{"internal/http/middleware/auth_test.go", "stubFetcher"}: "Legacy middleware auth tests; migrate separately to the real store.",
		}
		for _, problem := range checkOwnedFakes(t, root, module, exceptions) {
			t.Error(problem)
		}
	})
}

type ownedFakeSite struct {
	file string // module-relative slash path
	name string
}

type ownedFakePackage struct {
	path string
	name string // keep a directory's foo and foo_test packages separate
}

type ownedFakeType struct {
	pkg  ownedFakePackage
	name string
}

type ownedFakeFile struct {
	name    string
	pkg     ownedFakePackage
	ast     *ast.File
	imports map[string]string // local import name -> path
}

func checkOwnedFakes(t *testing.T, root, module string, exceptions map[ownedFakeSite]string) []string {
	t.Helper()
	files, err := readOwnedFakeFiles(root, module)
	if err != nil {
		t.Fatal(err)
	}
	return ownedFakeProblems(findOwnedFakes(files, module), exceptions)
}

func readOwnedFakeFiles(root, module string) ([]ownedFakeFile, error) {
	var files []ownedFakeFile
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if filename != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "node_modules" || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filename, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, filename)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		files = append(files, ownedFakeFile{
			name: rel,
			pkg:  ownedFakePackage{path.Join(module, path.Dir(rel)), f.Name.Name},
			ast:  f,
		})
		return nil
	})
	return files, err
}

func (f ownedFakeFile) isTest() bool { return strings.HasSuffix(f.name, "_test.go") }

func (f ownedFakeFile) typeSpecs(visit func(*ast.TypeSpec)) {
	for _, decl := range f.ast.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok || g.Tok != token.TYPE {
			continue
		}
		for _, spec := range g.Specs {
			if ts, ok := spec.(*ast.TypeSpec); ok {
				visit(ts)
			}
		}
	}
}

// namedOwnedFakeType peels the syntax around named receivers and embeddings.
func namedOwnedFakeType(expr ast.Expr) ast.Expr {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return namedOwnedFakeType(expr.X)
	case *ast.IndexExpr:
		return namedOwnedFakeType(expr.X)
	case *ast.IndexListExpr:
		return namedOwnedFakeType(expr.X)
	case *ast.ParenExpr:
		return namedOwnedFakeType(expr.X)
	default:
		return expr
	}
}

type ownedFakeSeam struct {
	methods  map[string]bool
	embedded []ownedFakeType
	owned    bool
}

func findOwnedFakes(files []ownedFakeFile, module string) map[ownedFakeSite]string {
	packageNames := make(map[string]string)
	structs := make(map[ownedFakeType]bool)
	for _, f := range files {
		if f.isTest() {
			continue
		}
		packageNames[f.pkg.path] = f.pkg.name
		f.typeSpecs(func(ts *ast.TypeSpec) {
			if _, ok := ts.Type.(*ast.StructType); ok {
				structs[ownedFakeType{f.pkg, ts.Name.Name}] = true
			}
		})
	}

	seams := make(map[ownedFakeType]*ownedFakeSeam)
	for i, f := range files {
		f.imports = ownedFakeImports(f.ast, packageNames)
		files[i] = f
		if f.isTest() {
			continue
		}
		f.typeSpecs(func(ts *ast.TypeSpec) {
			iface, ok := ts.Type.(*ast.InterfaceType)
			if !ok {
				return
			}
			key := ownedFakeType{f.pkg, ts.Name.Name}
			seam := seams[key]
			if seam == nil {
				seam = &ownedFakeSeam{methods: make(map[string]bool)}
				seams[key] = seam
			}
			for _, field := range iface.Methods.List {
				if len(field.Names) == 0 {
					seam.embedded = append(seam.embedded, f.typeRef(field.Type, packageNames))
					continue
				}
				for _, name := range field.Names {
					seam.methods[name.Name] = true
				}
				seam.owned = seam.owned || f.mentionsOwnedType(field.Type, module, structs)
			}
		})
	}
	return matchOwnedFakes(files, packageNames, expandOwnedFakeSeams(seams))
}

// Collect transitive named embeddings, including methods of a non-owned
// interface embedded by an owned one. Track visited keys for source cycles
// (e.g. declarations from different build variants).
func expandOwnedFakeSeams(seams map[ownedFakeType]*ownedFakeSeam) map[ownedFakeType]map[string]bool {
	owned := make(map[ownedFakeType]map[string]bool)
	for key := range seams {
		methods := make(map[string]bool)
		seen := make(map[ownedFakeType]bool)
		isOwned := false
		var visit func(ownedFakeType)
		visit = func(ref ownedFakeType) {
			seam := seams[ref]
			if seen[ref] || seam == nil {
				return
			}
			seen[ref] = true
			isOwned = isOwned || seam.owned
			for method := range seam.methods {
				methods[method] = true
			}
			for _, base := range seam.embedded {
				visit(base)
			}
		}
		visit(key)
		if isOwned {
			owned[key] = methods
		}
	}
	return owned
}

func matchOwnedFakes(files []ownedFakeFile, packageNames map[string]string, seams map[ownedFakeType]map[string]bool) map[ownedFakeSite]string {
	methods := make(map[ownedFakeType]map[string]bool)
	for _, f := range files {
		if !f.isTest() {
			continue
		}
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			key := f.typeRef(fn.Recv.List[0].Type, packageNames)
			if methods[key] == nil {
				methods[key] = make(map[string]bool)
			}
			methods[key][fn.Name.Name] = true
		}
	}

	matches := make(map[ownedFakeSite]string)
	for _, f := range files {
		if !f.isTest() {
			continue
		}
		// An embedding can be declared inside a test function, too. Only
		// package-level types can have receiver methods.
		ast.Inspect(f.ast, func(node ast.Node) bool {
			if ts, ok := node.(*ast.TypeSpec); ok {
				if seam := fakeEmbedding(ts.Type, f, packageNames, seams); seam != "" {
					matches[ownedFakeSite{f.name, ts.Name.Name}] = seam
				}
			}
			return true
		})
		f.typeSpecs(func(ts *ast.TypeSpec) {
			site := ownedFakeSite{f.name, ts.Name.Name}
			if matches[site] != "" {
				return
			}
			have := methods[ownedFakeType{f.pkg, ts.Name.Name}]
			for seam, want := range seams {
				if !coversOwnedFakeMethods(have, want) {
					continue
				}
				label := seam.pkg.path + "." + seam.name
				if prior := matches[site]; prior == "" || label < prior {
					matches[site] = label
				}
			}
		})
	}
	return matches
}

func fakeEmbedding(expr ast.Expr, f ownedFakeFile, packageNames map[string]string, seams map[ownedFakeType]map[string]bool) string {
	var fields *ast.FieldList
	switch x := expr.(type) {
	case *ast.StructType:
		fields = x.Fields
	case *ast.InterfaceType:
		fields = x.Methods
	default:
		return ""
	}
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			ref := f.typeRef(field.Type, packageNames)
			if _, ok := seams[ref]; ok {
				return ref.pkg.path + "." + ref.name + " (embedded)"
			}
		}
	}
	return ""
}

func coversOwnedFakeMethods(have, want map[string]bool) bool {
	if len(want) == 0 || len(have) < len(want) {
		return false
	}
	for method := range want {
		if !have[method] {
			return false
		}
	}
	return true
}

func ownedFakeImports(file *ast.File, packageNames map[string]string) map[string]string {
	imports := make(map[string]string)
	for _, spec := range file.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue // the parser reports invalid import paths
		}
		name := packageNames[p]
		if spec.Name != nil {
			name = spec.Name.Name
		} else if name == "" {
			name = path.Base(p)
		}
		imports[name] = p
	}
	return imports
}

func (f ownedFakeFile) typeRef(expr ast.Expr, packageNames map[string]string) ownedFakeType {
	switch expr := namedOwnedFakeType(expr).(type) {
	case *ast.Ident:
		return ownedFakeType{f.pkg, expr.Name}
	case *ast.SelectorExpr:
		if qualifier, ok := expr.X.(*ast.Ident); ok {
			p := f.imports[qualifier.Name]
			return ownedFakeType{ownedFakePackage{p, packageNames[p]}, expr.Sel.Name}
		}
	}
	return ownedFakeType{}
}

func (f ownedFakeFile) mentionsOwnedType(expr ast.Expr, module string, structs map[ownedFakeType]bool) bool {
	owned := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if owned {
			return false
		}
		switch n := n.(type) {
		case *ast.Field:
			// Parameter and result names are not types.
			owned = f.mentionsOwnedType(n.Type, module, structs)
			return false
		case *ast.SelectorExpr:
			if qualifier, ok := n.X.(*ast.Ident); ok {
				p := f.imports[qualifier.Name]
				owned = p == module || strings.HasPrefix(p, module+"/")
			}
			return false
		case *ast.Ident:
			owned = structs[ownedFakeType{f.pkg, n.Name}]
		}
		return !owned
	})
	return owned
}

func testOwnedFakeFixtures(t *testing.T) {
	const module = "example.test/choir"
	root := t.TempDir()
	files := map[string]string{
		"store/store.go": `package records
 type User struct{}
`,
		"handlers/service.go": `package handlers
 import data "example.test/choir/store"
 type Fetcher interface { Fetch() data.User; Refresh() }
 type Attendance struct{}
 type LocalService interface { Record(*Attendance); Reset() }
 type ExternalLog interface { Flush() error }
 type Service interface { LocalService; ExternalLog }
 type ReportService interface { ExternalLog; Report() Attendance }
 type Mailer interface { Send(Attendance string) error }
 type DBPinger interface { Ping() error }
 type Empty interface{}
`,
		"handlers/service_test.go": `package handlers
 import "net/http"
 type Replica struct { Fetcher }
 type Replacement struct{}
 type Inline struct { LocalService }
 type Partial struct{}
 func (Partial) Fetch() {}
 type NamedField struct { store Fetcher }
 type Capture struct { Mailer }
 func (Capture) Send(string) error { return nil }
 type Health struct { DBPinger }
 func (Health) Ping() error { return nil }
 type Endpoint struct{}
 func (Endpoint) ServeHTTP(http.ResponseWriter, *http.Request) {}
 func fixture() { type Local struct { Fetcher }; _ = Local{} }
 type Transport func(*http.Request) (*http.Response, error)
 func (f Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
`,
		"handlers/tagged_test.go": `//go:build integration

 package handlers
 import data "example.test/choir/store"
 func (*Replacement) Fetch() data.User { return data.User{} }
 func (*Replacement) Refresh() {}
`,
		"handlers/systest.go": `//go:build systest

 package handlers
 type SnapshotService interface { Snapshot() Attendance; Ready() bool }
`,
		"handlers/external_test.go": `//go:build systest

 package handlers_test
 import "example.test/choir/handlers"
 type Inline struct { handlers.Service }
 type Replica struct{ int }
 func (Replica) Record(*handlers.Attendance) {}
 func (Replica) Reset() {}
 func (Replica) Flush() error { return nil }
 type Edge struct{}
 func (Edge) Snapshot() handlers.Attendance { return handlers.Attendance{} }
 func (Edge) Ready() bool { return true }
 type Reporter struct{}
 func (Reporter) Report() handlers.Attendance { return handlers.Attendance{} }
 func (Reporter) Flush() error { return nil }
 type ReportOnly struct{}
 func (ReportOnly) Report() handlers.Attendance { return handlers.Attendance{} }
 type Replacement struct{} // shares a name, not methods, with handlers.Replacement
 type Fetcher interface{}
 type LocalOnly struct { Fetcher } // not handlers.Fetcher
`,
		"other/consumer_test.go": `package other
 import svc "example.test/choir/handlers"
 type Probe struct { svc.Fetcher }
`,
		"vendor/ignored/broken_test.go": "not Go source",
	}
	for name, src := range files {
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	parsed, err := readOwnedFakeFiles(root, module)
	if err != nil {
		t.Fatal(err)
	}
	matches := findOwnedFakes(parsed, module)
	t.Run("detects_owned_fakes_and_allows_external_doubles", func(t *testing.T) {
		want := map[ownedFakeSite]string{
			{"handlers/service_test.go", "Replica"}:     module + "/handlers.Fetcher (embedded)",
			{"handlers/service_test.go", "Local"}:       module + "/handlers.Fetcher (embedded)",
			{"handlers/service_test.go", "Replacement"}: module + "/handlers.Fetcher",
			{"handlers/service_test.go", "Inline"}:      module + "/handlers.LocalService (embedded)",
			{"handlers/external_test.go", "Inline"}:     module + "/handlers.Service (embedded)",
			{"handlers/external_test.go", "Replica"}:    module + "/handlers.LocalService",
			{"handlers/external_test.go", "Edge"}:       module + "/handlers.SnapshotService",
			{"handlers/external_test.go", "Reporter"}:   module + "/handlers.ReportService",
			{"other/consumer_test.go", "Probe"}:         module + "/handlers.Fetcher (embedded)",
		}
		if !maps.Equal(matches, want) {
			t.Errorf("detected test types = %v, want %v", matches, want)
		}
	})
	t.Run("exception_matches_site_and_must_stay_live", func(t *testing.T) {
		exceptions := map[ownedFakeSite]string{
			{"handlers/service_test.go", "Replica"}: "legacy",
			{"handlers/service_test.go", "Partial"}: "legacy", // exists, but no longer matches
		}
		problems := ownedFakeProblems(matches, exceptions)
		if len(problems) != len(matches) {
			t.Errorf("expected one live exception and one stale exception; got %q", problems)
		}
		for _, problem := range problems {
			if strings.HasPrefix(problem, "handlers/service_test.go: test type Replica ") {
				t.Errorf("live exception did not suppress diagnostic: %s", problem)
			}
		}
		for _, want := range []string{
			"handlers/external_test.go: test type Replica fakes owned seam " + module + "/handlers.LocalService; use the real service or fake the external dependency",
			"handlers/service_test.go: stale owned-fake exception for Partial (legacy); remove it",
		} {
			if !slices.Contains(problems, want) {
				t.Errorf("missing diagnostic %q in %q", want, problems)
			}
		}
	})
}

func ownedFakeProblems(matches map[ownedFakeSite]string, exceptions map[ownedFakeSite]string) []string {
	var problems []string
	for site, seam := range matches {
		if _, excepted := exceptions[site]; !excepted {
			problems = append(problems, fmt.Sprintf("%s: test type %s fakes owned seam %s; use the real service or fake the external dependency", site.file, site.name, seam))
		}
	}
	for site, reason := range exceptions {
		if _, matched := matches[site]; !matched {
			problems = append(problems, fmt.Sprintf("%s: stale owned-fake exception for %s (%s); remove it", site.file, site.name, reason))
		}
	}
	slices.Sort(problems)
	return problems
}
