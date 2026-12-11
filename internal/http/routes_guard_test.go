package http

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// muxReferences are the net/http names that build, hold or register on a
// ServeMux; only routes.go may use them, so every route goes through a
// routeSet.
var muxReferences = map[string]bool{"ServeMux": true, "NewServeMux": true, "DefaultServeMux": true, "Handle": true, "HandleFunc": true}

// muxReferenceProblems reports, as file:line, every reference through the
// net/http import (under whatever local name the file gives it) to a
// muxReferences name, and every dot import of net/http, in each file but
// routes.go.
func muxReferenceProblems(files map[string]string) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if filepath.Base(name) == "routes.go" && filepath.Dir(name) == "." {
			continue
		}
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		local := ""
		for _, spec := range file.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: import path %s: %v", positions.Position(spec.Pos()), spec.Path.Value, err))
				continue
			}
			if path != "net/http" {
				continue
			}
			switch {
			case spec.Name == nil:
				local = "http"
			case spec.Name.Name == ".":
				problems = append(problems, fmt.Sprintf("%s: dot import of net/http; its mux names could then be used unqualified", positions.Position(spec.Pos())))
			case spec.Name.Name != "_":
				local = spec.Name.Name
			}
		}
		if local == "" {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == local && muxReferences[sel.Sel.Name] {
				problems = append(problems, fmt.Sprintf("%s: %s.%s outside routes.go; register routes through a routeSet", positions.Position(sel.Pos()), local, sel.Sel.Name))
			}
			return true
		})
	}
	return problems
}

// readGoSources reads every non-test .go file directly in dir, keyed by its
// path relative to this package's directory.
func readGoSources(t *testing.T, dir string, into map[string]string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		into[path] = string(src)
	}
}

func TestServeMuxOnlyInRouteSet(t *testing.T) {
	files := make(map[string]string)
	readGoSources(t, ".", files)
	readGoSources(t, filepath.Join("..", "..", "cmd", "app"), files)
	if _, ok := files["router.go"]; !ok {
		t.Fatal("router.go was not scanned")
	}
	for _, problem := range muxReferenceProblems(files) {
		t.Error(problem)
	}
	// Not vacuous: routes.go itself does build a mux, and the scan finds it
	// when it is not exempt.
	if got := muxReferenceProblems(map[string]string{"other.go": files["routes.go"]}); len(got) == 0 {
		t.Error("routes.go's own ServeMux was not found when scanned under another name")
	}

	const head = "package http\n"
	for label, src := range map[string]string{
		"NewServeMux":         head + "import \"net/http\"\nfunc f() { m := http.NewServeMux(); _ = m }",
		"new ServeMux":        head + "import \"net/http\"\nfunc f() { m := new(http.ServeMux); _ = m }",
		"ServeMux literal":    head + "import \"net/http\"\nfunc f() { m := &http.ServeMux{}; _ = m }",
		"ServeMux var":        head + "import \"net/http\"\nfunc f() { var m http.ServeMux; _ = m }",
		"aliased import":      head + "import nh \"net/http\"\nfunc f() { _ = nh.NewServeMux() }",
		"http.Handle":         head + "import \"net/http\"\nfunc f(h http.Handler) { http.Handle(\"/x\", h) }",
		"http.HandleFunc":     head + "import \"net/http\"\nfunc f() { http.HandleFunc(\"/x\", nil) }",
		"DefaultServeMux":     head + "import \"net/http\"\nvar m = http.DefaultServeMux",
		"dot import":          head + "import . \"net/http\"\nfunc f() { _ = NewServeMux() }",
		"package-level value": head + "import \"net/http\"\nvar register = http.HandleFunc",
	} {
		if got := muxReferenceProblems(map[string]string{"router.go": src}); len(got) == 0 {
			t.Errorf("%s: no problem reported", label)
		}
	}
	ok := head + "import \"net/http\"\nfunc f(h http.Handler) http.Handler { var _ http.HandlerFunc; return http.StripPrefix(\"/x\", h) }"
	if got := muxReferenceProblems(map[string]string{"router.go": ok}); len(got) != 0 {
		t.Errorf("handler-only use was refused: %v", got)
	}
	// Only this package's own routes.go is exempt, not one in cmd/app.
	if got := muxReferenceProblems(map[string]string{filepath.Join("..", "..", "cmd", "app", "routes.go"): head + "import \"net/http\"\nvar m = http.NewServeMux()"}); len(got) == 0 {
		t.Error("a routes.go outside internal/http was exempt")
	}
}
