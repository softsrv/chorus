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
//
// A seam is owned when a method signature (its own or an embedded seam's,
// transitively) mentions a module-qualified type or a package-level struct
// from its own package, or when a non-test module type declares receiver
// methods covering every method name of its transitive method set. The second
// rule catches seams whose signatures carry only UUID and standard-library
// types, such as handlers.accountAuthServicer, implemented by app.AuthService.
// Either rule alone makes a seam owned; a seam is unowned only when neither
// matches, as for the pgx and net/http seams, whose signatures name no module
// type and which no module type implements. email.Mailer is owned by the second
// rule (email.SMTPMailer implements it in its own package); only its entry on
// outsideBoundarySeams below lets its fakes pass.
//
// The guard takes no exception for a particular fake: nothing names a file and
// a test type to excuse it, so every test type found to fake an owned seam is a
// problem. outsideBoundarySeams is a different thing: it names seams (never
// test types) that sit at an outside boundary, each with its reason, so the
// mail doubles that CLAUDE.md requires outside internal/email stay allowed. A
// listed seam is rejected, and its fakes still flagged, when it is owned by
// signature or when a module type outside its package covers its methods. An
// entry that matches no seam, or gives no reason, is reported too, so a stale
// allowance fails. All of this is name-based: promoted methods, anonymous
// interfaces, aliases and signature mismatches are outside it.
func TestTestsDoNotFakeOwnedServices(t *testing.T) {
	t.Run("fixtures", testOwnedFakeFixtures)
	t.Run("module", func(t *testing.T) {
		root, module := moduleRoot(t)
		for _, problem := range checkOwnedFakes(t, root, module) {
			t.Error(problem)
		}
	})
}

// outsideBoundarySeams lists seams, module-relative package path and name, that
// sit at an outside boundary, each with its reason. It never names a fake.
var outsideBoundarySeams = map[string]string{
	"internal/email.Mailer": "SMTP boundary: CLAUDE.md requires tests outside internal/email to fake the mailer, never build the real one",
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

func checkOwnedFakes(t *testing.T, root, module string) []string {
	t.Helper()
	files, err := readOwnedFakeFiles(root, module)
	if err != nil {
		t.Fatal(err)
	}
	return ownedFakeProblems(findOwnedFakes(files, module, outsideBoundarySeams))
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

type ownedFakeSeamInfo struct {
	methods map[string]bool // transitive method names
	owned   bool            // owned by signature, directly or through an embedded seam
}

// ownedFakeFindings is what the guard decides: every test type that fakes an
// owned seam, and every invalid entry of the outside-boundary seam list.
type ownedFakeFindings struct {
	fakes   map[ownedFakeSite]string
	invalid []string
}

func findOwnedFakes(files []ownedFakeFile, module string, outside map[string]string) ownedFakeFindings {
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
	info := expandOwnedFakeSeams(seams)
	owned, invalid := decideOwnedFakeSeams(info, ownedFakeImplementers(files, packageNames), module, outside)
	return ownedFakeFindings{matchOwnedFakes(files, packageNames, owned), invalid}
}

// ownedFakeImplementers collects, per non-test type, the receiver method names
// it declares. Promoted methods are not seen.
func ownedFakeImplementers(files []ownedFakeFile, packageNames map[string]string) map[ownedFakeType]map[string]bool {
	impls := make(map[ownedFakeType]map[string]bool)
	for _, f := range files {
		if f.isTest() {
			continue
		}
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			key := f.typeRef(fn.Recv.List[0].Type, packageNames)
			if impls[key] == nil {
				impls[key] = make(map[string]bool)
			}
			impls[key][fn.Name.Name] = true
		}
	}
	return impls
}

// coveringOwnedFakeImplementer returns the smallest label of a non-test type
// whose receiver methods cover want, ignoring types in skipPkg when it is set.
func coveringOwnedFakeImplementer(want map[string]bool, impls map[ownedFakeType]map[string]bool, skipPkg string) string {
	found := ""
	for impl, have := range impls {
		if impl.pkg.path == skipPkg || !coversOwnedFakeMethods(have, want) {
			continue
		}
		if label := impl.pkg.path + "." + impl.name; found == "" || label < found {
			found = label
		}
	}
	return found
}

// decideOwnedFakeSeams returns the owned seams with their method names, and
// the invalid entries of the outside-boundary list. A seam is owned by
// signature, or when a non-test module type covers its methods. A valid list
// entry waives only the implementer rule, and only for a seam that is not
// owned by signature and has no implementer outside its own package.
func decideOwnedFakeSeams(info map[ownedFakeType]ownedFakeSeamInfo, impls map[ownedFakeType]map[string]bool, module string, outside map[string]string) (map[ownedFakeType]map[string]bool, []string) {
	owned := make(map[ownedFakeType]map[string]bool)
	var invalid []string
	listed := make(map[string]bool)
	for key, seam := range info {
		id := strings.TrimPrefix(key.pkg.path, module+"/") + "." + key.name
		reason, isListed := outside[id]
		if isListed {
			listed[id] = true
		}
		valid := isListed
		switch {
		case isListed && strings.TrimSpace(reason) == "":
			valid = false
			invalid = append(invalid, fmt.Sprintf("outside-boundary seam %s: has no reason; give one or remove it", id))
		case isListed && seam.owned:
			valid = false
			invalid = append(invalid, fmt.Sprintf("outside-boundary seam %s: owned by signature (its own or an embedded seam's); it cannot be listed", id))
		case isListed:
			if impl := coveringOwnedFakeImplementer(seam.methods, impls, key.pkg.path); impl != "" {
				valid = false
				invalid = append(invalid, fmt.Sprintf("outside-boundary seam %s: implemented by module type %s outside its package; it cannot be listed", id, impl))
			}
		}
		if seam.owned || (!valid && coveringOwnedFakeImplementer(seam.methods, impls, "") != "") {
			owned[key] = seam.methods
		}
	}
	for id := range outside {
		if !listed[id] {
			invalid = append(invalid, fmt.Sprintf("outside-boundary seam %s: matches no seam; remove it", id))
		}
	}
	slices.Sort(invalid)
	return owned, slices.Compact(invalid)
}

// Collect transitive named embeddings, including methods of a non-owned
// interface embedded by an owned one. Track visited keys for source cycles
// (e.g. declarations from different build variants).
func expandOwnedFakeSeams(seams map[ownedFakeType]*ownedFakeSeam) map[ownedFakeType]ownedFakeSeamInfo {
	all := make(map[ownedFakeType]ownedFakeSeamInfo)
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
		all[key] = ownedFakeSeamInfo{methods, isOwned}
	}
	return all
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
	writeOwnedFakeFixtures(t, root, files)

	parsed, err := readOwnedFakeFiles(root, module)
	if err != nil {
		t.Fatal(err)
	}
	findings := findOwnedFakes(parsed, module, nil)
	matches := findings.fakes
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
	t.Run("every_detected_fake_is_a_problem_and_nothing_excuses_one", func(t *testing.T) {
		// ownedFakeProblems takes only the findings: no (file, type) input exists.
		problems := ownedFakeProblems(findings)
		if len(problems) != len(matches) {
			t.Errorf("got %d problems for %d detected fakes: %q", len(problems), len(matches), problems)
		}
		for _, want := range []string{
			"handlers/service_test.go: test type Replica fakes owned seam " + module + "/handlers.Fetcher (embedded); use the real service or fake the external dependency",
			"handlers/external_test.go: test type Replica fakes owned seam " + module + "/handlers.LocalService; use the real service or fake the external dependency",
		} {
			if !slices.Contains(problems, want) {
				t.Errorf("missing diagnostic %q in %q", want, problems)
			}
		}
	})
	t.Run("stdlib_only_seams_and_outside_boundary_list", testOwnedFakeSeamList)
}

// ownedFakeSeamListFixtures: stdlib-only seams, told apart by who implements them.
var ownedFakeSeamListFixtures = map[string]string{
	"svc/svc.go": `package svc
 type Account interface { Login(id string) error; Logout() }
 type Pinger interface { Ping() error }
`,
	"app/app.go": `package app
 type AuthService struct{}
 func (*AuthService) Login(id string) error { return nil }
 func (*AuthService) Logout() {}
 type Pusher struct{}
 func (Pusher) Notify(msg string) {}
`,
	"mail/mail.go": `package mail
 type Profile struct{}
 type Mailer interface { Send(to string) error }
 type SMTPMailer struct{}
 func (*SMTPMailer) Send(to string) error { return nil }
 type Roster interface { Load() Profile }
 type Wrapped interface { Roster; Name() string }
 type Notifier interface { Notify(msg string) }
 type Relay interface { Notifier }
 type Tagged interface { Wrapped; Tag() string }
 type Signal interface { Relay }
`,
	"fakes/fakes_test.go": `package fakes
 import "example.test/choir/svc"
 import "example.test/choir/mail"
 type FakeAccount struct{}
 func (FakeAccount) Login(string) error { return nil }
 func (FakeAccount) Logout() {}
 type Wrap struct { svc.Account }
 type HalfAccount struct{}
 func (HalfAccount) Login(string) error { return nil }
 type PingFake struct{}
 func (PingFake) Ping() error { return nil }
 type Box struct{}
 func (Box) Send(string) error { return nil }
 type RosterBox struct{}
 func (RosterBox) Load() {}
 type WrappedBox struct{}
 func (WrappedBox) Load() {}
 func (WrappedBox) Name() string { return "" }
 type NotifyBox struct{}
 func (NotifyBox) Notify(string) {}
 // Each embeds only its outer seam, so only that seam's matching labels it.
 type WrappedEmbed struct { mail.Wrapped }
 type RelayEmbed struct { mail.Relay }
 type TaggedEmbed struct { mail.Tagged }
 type SignalEmbed struct { mail.Signal }
`,
}

func testOwnedFakeSeamList(t *testing.T) {
	const module = "example.test/choir"
	root := t.TempDir()
	writeOwnedFakeFixtures(t, root, ownedFakeSeamListFixtures)
	parsed, err := readOwnedFakeFiles(root, module)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "outside boundary"
	flagged := func(file, name, seam string) string {
		return file + ": test type " + name + " fakes owned seam " + module + "/" + seam + "; use the real service or fake the external dependency"
	}
	account := flagged("fakes/fakes_test.go", "FakeAccount", "svc.Account")
	wrap := flagged("fakes/fakes_test.go", "Wrap", "svc.Account (embedded)")
	box := flagged("fakes/fakes_test.go", "Box", "mail.Mailer")
	roster := flagged("fakes/fakes_test.go", "RosterBox", "mail.Roster")
	wrapped := flagged("fakes/fakes_test.go", "WrappedBox", "mail.Roster")
	notify := flagged("fakes/fakes_test.go", "NotifyBox", "mail.Notifier")
	// Fakes of only the outer seams: a rejected entry for mail.Wrapped, mail.Relay,
	// mail.Tagged (two hops to mail.Roster's signature) or mail.Signal (two hops
	// to mail.Notifier's methods, covered by app.Pusher) must leave each flagged.
	wrappedEmbed := flagged("fakes/fakes_test.go", "WrappedEmbed", "mail.Wrapped (embedded)")
	relayEmbed := flagged("fakes/fakes_test.go", "RelayEmbed", "mail.Relay (embedded)")
	taggedEmbed := flagged("fakes/fakes_test.go", "TaggedEmbed", "mail.Tagged (embedded)")
	signalEmbed := flagged("fakes/fakes_test.go", "SignalEmbed", "mail.Signal (embedded)")
	all := []string{account, wrap, box, roster, wrapped, notify, wrappedEmbed, relayEmbed, taggedEmbed, signalEmbed}
	with := func(extra ...string) []string { return append(slices.Clone(all), extra...) }
	for _, tc := range []struct {
		name    string
		outside map[string]string
		want    []string
	}{
		{"unlisted_seam_with_module_implementers_is_owned", nil, all},
		{"listed_mailer_with_same_package_implementer_passes",
			map[string]string{"mail.Mailer": reason},
			slices.DeleteFunc(slices.Clone(all), func(p string) bool { return p == box })},
		{"listed_seam_owned_by_signature_is_invalid_and_still_flagged",
			map[string]string{"mail.Roster": reason},
			with("outside-boundary seam mail.Roster: owned by signature (its own or an embedded seam's); it cannot be listed")},
		{"listed_seam_owned_through_an_embedded_seam_is_invalid",
			map[string]string{"mail.Wrapped": reason},
			with("outside-boundary seam mail.Wrapped: owned by signature (its own or an embedded seam's); it cannot be listed")},
		{"listed_seam_owned_two_embeddings_down_is_invalid",
			map[string]string{"mail.Tagged": reason},
			with("outside-boundary seam mail.Tagged: owned by signature (its own or an embedded seam's); it cannot be listed")},
		{"listed_seam_implemented_in_another_package_is_invalid",
			map[string]string{"mail.Notifier": reason},
			with("outside-boundary seam mail.Notifier: implemented by module type " + module + "/app.Pusher outside its package; it cannot be listed")},
		{"listed_seam_covered_through_its_embedded_seam_is_invalid",
			map[string]string{"mail.Relay": reason},
			with("outside-boundary seam mail.Relay: implemented by module type " + module + "/app.Pusher outside its package; it cannot be listed")},
		{"listed_seam_covered_two_embeddings_down_is_invalid",
			map[string]string{"mail.Signal": reason},
			with("outside-boundary seam mail.Signal: implemented by module type " + module + "/app.Pusher outside its package; it cannot be listed")},
		{"entry_matching_no_seam_is_stale",
			map[string]string{"mail.Gone": reason},
			with("outside-boundary seam mail.Gone: matches no seam; remove it")},
		{"entry_without_a_reason_is_invalid_and_waives_nothing",
			map[string]string{"mail.Mailer": ""},
			with("outside-boundary seam mail.Mailer: has no reason; give one or remove it")},
		{"entry_with_a_blank_reason_is_invalid_and_waives_nothing",
			map[string]string{"mail.Mailer": " \t\n "},
			with("outside-boundary seam mail.Mailer: has no reason; give one or remove it")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ownedFakeProblems(findOwnedFakes(parsed, module, tc.outside))
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}
}

func writeOwnedFakeFixtures(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, src := range files {
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// ownedFakeProblems reports every detected fake and every invalid entry of the
// outside-boundary seam list. Nothing excuses a fake.
func ownedFakeProblems(findings ownedFakeFindings) []string {
	problems := slices.Clone(findings.invalid)
	for site, seam := range findings.fakes {
		problems = append(problems, fmt.Sprintf("%s: test type %s fakes owned seam %s; use the real service or fake the external dependency", site.file, site.name, seam))
	}
	slices.Sort(problems)
	return problems
}
