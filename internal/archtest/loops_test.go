package archtest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type loopSite struct {
	file, function string
	fingerprint    string
}

type loopException struct {
	site   loopSite
	reason string
}

// TestLoopsHaveABudget is a source convention, not a termination proof. It
// governs ForStmt (including conditional loops), not RangeStmt or recursion.
func TestLoopsHaveABudget(t *testing.T) {
	root, _ := moduleRoot(t)
	approved := []loopException{{
		site: loopSite{
			file:        "internal/app/quest_rollover.go",
			function:    "RolloverDueHouseholds",
			fingerprint: "9c026a92458c6d8b757ff5910d4b02d888077445e02668e538f555ba64db2cbb",
		},
		reason: "Keyset pagination returns on a short page, listing error or cancellation and advances the cursor after each full page.",
	}}
	for _, err := range checkLoopBudgets(root, approved) {
		t.Error(err)
	}
}

func checkLoopBudgets(root string, approved []loopException) []error {
	var problems []error
	matches := make(map[loopSite][]string)
	exceptions := make(map[loopSite]bool)
	for _, entry := range approved {
		if exceptions[entry.site] {
			problems = append(problems, fmt.Errorf("%s:%s: duplicate loop exception", entry.site.file, entry.site.function))
		}
		if strings.TrimSpace(entry.reason) == "" {
			problems = append(problems, fmt.Errorf("%s:%s: loop exception has no reason", entry.site.file, entry.site.function))
		}
		exceptions[entry.site] = true
	}

	files := 0
	for _, dir := range []string{"cmd", "internal"} {
		start := filepath.Join(root, dir)
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path == start && !d.IsDir() {
				return fmt.Errorf("%s is not a directory", dir)
			}
			// WalkDir visits only start and paths below it.
			file := dir + filepath.ToSlash(strings.TrimPrefix(path, start))
			if d.IsDir() {
				if file == "internal/db" || d.Name() == "vendor" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			// Object resolution gives each local declaration a distinct binding.
			// Build tags do not affect discovery.
			f, err := parser.ParseFile(fset, file, src, parser.ParseComments)
			if err != nil {
				return err
			}
			if ast.IsGenerated(f) {
				return nil
			}
			files++
			visitLoops(f, func(loop *ast.ForStmt, fn loopFunction) {
				if countedLoop(loop) || lifetimeLoop(loop, fn) {
					return
				}
				pos := fset.PositionFor(loop.Pos(), false) // physical file and line, not //line directives
				location := fmt.Sprintf("%s:%d", file, pos.Line)
				site := loopSite{file, fn.name, loopFingerprint(src[pos.Offset:fset.PositionFor(loop.End(), false).Offset])}
				if exceptions[site] {
					matches[site] = append(matches[site], location)
				} else {
					problems = append(problems, fmt.Errorf("%s: for loop has no recognized budget", location))
				}
			})
			return nil
		})
		if err != nil {
			problems = append(problems, fmt.Errorf("scan %s for loop budgets: %w", dir, err))
		}
	}
	if files == 0 {
		problems = append(problems, fmt.Errorf("loop budget scan found no production Go files"))
	}
	for _, entry := range approved {
		if sites := matches[entry.site]; len(sites) != 1 {
			problems = append(problems, fmt.Errorf("%s:%s: loop exception matches %d unbudgeted loops (want exactly one): %v", entry.site.file, entry.site.function, len(sites), sites))
		}
	}
	return problems
}

// Tokens preserve changes to the loop but ignore formatting and comments.
// Keep semicolons (including implicit ones) because they delimit statements.
func loopFingerprint(src []byte) string {
	var s scanner.Scanner
	s.Init(token.NewFileSet().AddFile("", -1, len(src)), src, nil, 0)
	var normalized strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			lit = ";"
		}
		fmt.Fprintf(&normalized, "%d:%q\n", tok, lit)
	}
	sum := sha256.Sum256([]byte(normalized.String()))
	return hex.EncodeToString(sum[:])
}

type loopFunction struct {
	name    string
	body    *ast.BlockStmt
	context map[token.Pos]bool // parameters whose type is the standard library context.Context
}

func visitLoops(f *ast.File, visit func(*ast.ForStmt, loopFunction)) {
	var contextImport string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err == nil && path == "context" {
			contextImport = "context"
			if imp.Name != nil {
				contextImport = imp.Name.Name
			}
			break
		}
	}
	function := func(name string, typ *ast.FuncType, body *ast.BlockStmt) loopFunction {
		fn := loopFunction{name, body, make(map[token.Pos]bool)}
		for _, param := range typ.Params.List {
			sel, ok := ast.Unparen(param.Type).(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Context" {
				continue
			}
			pkg, ok := ast.Unparen(sel.X).(*ast.Ident)
			// The parser doesn't resolve imports; a resolved object here is a
			// local/file binding shadowing the import, not a package qualifier.
			if !ok || pkg.Obj != nil || pkg.Name != contextImport {
				continue
			}
			for _, id := range param.Names {
				if id.Obj != nil {
					fn.context[binding(id)] = true
				}
			}
		}
		return fn
	}
	var walk func(ast.Node, loopFunction)
	walk = func(node ast.Node, fn loopFunction) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body != nil {
					name := n.Name.Name
					if n.Recv != nil {
						name = receiverBaseName(n.Recv.List[0].Type) + "." + name
					}
					walk(n.Body, function(name, n.Type, n.Body))
				}
				return false
			case *ast.FuncLit:
				walk(n.Body, function(fn.name+"$literal", n.Type, n.Body))
				return false
			case *ast.ForStmt:
				visit(n, fn)
			}
			return true
		})
	}
	walk(f, loopFunction{})
}

func receiverBaseName(expr ast.Expr) string {
	switch r := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return r.Name
	case *ast.StarExpr:
		return receiverBaseName(r.X)
	case *ast.IndexExpr:
		return receiverBaseName(r.X)
	case *ast.IndexListExpr:
		return receiverBaseName(r.X)
	}
	return ""
}

func countedLoop(loop *ast.ForStmt) bool {
	init, ok := loop.Init.(*ast.AssignStmt)
	if !ok || init.Tok != token.DEFINE || len(init.Lhs) != 1 || len(init.Rhs) != 1 {
		return false
	}
	id, ok := init.Lhs[0].(*ast.Ident)
	if !ok || id.Obj == nil || id.Obj.Decl != init {
		return false
	}
	start, ok := intLiteral(init.Rhs[0])
	if !ok || start != 0 || loop.Cond == nil {
		return false
	}
	cond, ok := ast.Unparen(loop.Cond).(*ast.BinaryExpr)
	if !ok || cond.Op != token.LSS || !references(cond.X, binding(id)) {
		return false
	}
	bound, ok := intLiteral(cond.Y)
	if !ok || bound <= 0 {
		return false
	}
	post, ok := loop.Post.(*ast.IncDecStmt)
	return ok && post.Tok == token.INC && references(post.X, binding(id)) &&
		!unstableBinding(loop.Body, binding(id)) && !hasLoopBranch(loop.Body, token.GOTO)
}

func intLiteral(expr ast.Expr) (int64, bool) {
	lit, ok := ast.Unparen(expr).(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	n, err := strconv.ParseInt(lit.Value, 0, strconv.IntSize)
	return n, err == nil
}

// binding uses the parser-resolved declaration's physical position, distinct
// even for names declared together. Only local variable references need to
// be resolved; this scan does not type-check all platform variants together.
func binding(id *ast.Ident) token.Pos {
	if id.Obj == nil {
		return token.NoPos
	}
	return id.Obj.Pos()
}

func references(expr ast.Expr, decl token.Pos) bool {
	if expr == nil {
		return false
	}
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && binding(id) == decl
}

// Only local writes, address-taking and closure capture can let another
// statement change this binding. Passing the value as an argument is fine.
func unstableBinding(body *ast.BlockStmt, decl token.Pos) bool {
	bad := false
	ast.Inspect(body, func(n ast.Node) bool {
		if bad {
			return false
		}
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				bad = bad || references(lhs, decl)
			}
		case *ast.IncDecStmt:
			bad = references(n.X, decl)
		case *ast.RangeStmt:
			bad = references(n.Key, decl) || references(n.Value, decl)
		case *ast.UnaryExpr:
			bad = n.Op == token.AND && references(n.X, decl)
		case *ast.FuncLit:
			ast.Inspect(n.Body, func(child ast.Node) bool {
				id, ok := child.(*ast.Ident)
				bad = bad || (ok && binding(id) == decl)
				return !bad
			})
			return false
		}
		return !bad
	})
	return bad
}

func hasLoopBranch(node ast.Node, kinds ...token.Token) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // a branch in a closure can't target this loop
		case *ast.BranchStmt:
			for _, kind := range kinds {
				found = found || n.Tok == kind
			}
		}
		return !found
	})
	return found
}

func lifetimeLoop(loop *ast.ForStmt, fn loopFunction) bool {
	if loop.Init != nil || loop.Cond != nil || loop.Post != nil || hasLoopBranch(loop.Body, token.GOTO) {
		return false
	}
	for _, stmt := range loop.Body.List {
		if sel, ok := stmt.(*ast.SelectStmt); ok && cancellationSelect(sel, fn) {
			return true
		}
		if hasLoopBranch(stmt, token.CONTINUE, token.BREAK) {
			return false
		}
	}
	return false
}

func cancellationSelect(sel *ast.SelectStmt, fn loopFunction) bool {
	returnsOnCancel := false
	for _, stmt := range sel.Body.List {
		clause, ok := stmt.(*ast.CommClause)
		if !ok || clause.Comm == nil {
			return false
		}
		var received ast.Expr
		switch comm := clause.Comm.(type) {
		case *ast.ExprStmt:
			received = comm.X
		case *ast.AssignStmt:
			if len(comm.Rhs) == 1 {
				received = comm.Rhs[0]
			}
		}
		unary, ok := ast.Unparen(received).(*ast.UnaryExpr)
		if !ok || unary.Op != token.ARROW {
			continue
		}
		call, ok := ast.Unparen(unary.X).(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			continue
		}
		method, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || method.Sel.Name != "Done" {
			continue
		}
		id, ok := ast.Unparen(method.X).(*ast.Ident)
		if !ok || !fn.context[binding(id)] || unstableBinding(fn.body, binding(id)) {
			continue
		}
		if len(clause.Body) != 1 {
			return false
		}
		if _, ok := clause.Body[0].(*ast.ReturnStmt); !ok {
			return false
		}
		returnsOnCancel = true
	}
	return returnsOnCancel
}

func TestLoopBudgetDetector(t *testing.T) {
	const cancel = `select { case <-ctx.Done(): return; case <-tick: }`
	for _, tc := range []struct {
		name, before, loop string
		bad                bool
	}{
		{name: "counted", loop: `for i := 0; i < 0x4; i++ { use(i); { i := 1; i++ } }`},
		{name: "cleanup", loop: `for { wait := tick; select { case <-ctx.Done(): return; case <-wait: }; work() }`},
		{name: "work and return before select", loop: `for { if retry { work() } else if stop { return }; ` + cancel + `; continue }`},
		{name: "open ended", loop: `for {}`, bad: true},
		{name: "arbitrary conditional retry", loop: `for retry { work() }`, bad: true},
		{name: "reset counter", loop: `for i := 0; i < 4; i++ { if retry { i = 0 } }`, bad: true},
		{name: "mutate counter in range", loop: `for i := 0; i < 4; i++ { for i = range items {} }`, bad: true},
		{name: "counter address", loop: `for i := 0; i < 4; i++ { use(&i) }`, bad: true},
		{name: "counter captured", loop: `for i := 0; i < 4; i++ { use(func() { use(i) }) }`, bad: true},
		{name: "counter goto", loop: `for i := 0; i < 4; i++ { again: work(); goto again }`, bad: true},
		{name: "counter not fresh", before: `i := 0`, loop: `for i = 0; i < 4; i++ {}`, bad: true},
		{name: "nonpositive bound", loop: `for i := 0; i < 0; i++ {}`, bad: true},
		{name: "huge bound", loop: `for i := 0; i < 1_000_000_000_000_000_000_000; i++ {}`, bad: true},
		{name: "nested select", loop: `for { if stop { ` + cancel + ` } }`, bad: true},
		{name: "closure select", loop: `for { func() { ` + cancel + ` }() }`, bad: true},
		{name: "default case", loop: `for { select { case <-ctx.Done(): return; default: } }`, bad: true},
		{name: "nonreturning cancellation", loop: `for { select { case <-ctx.Done(): break; case <-tick: } }`, bad: true},
		{name: "conditional return", loop: `for { select { case <-ctx.Done(): if stop { return }; case <-tick: } }`, bad: true},
		{name: "duplicate cancellation without return", loop: `for { select { case <-ctx.Done(): return; case <-ctx.Done(): } }`, bad: true},
		{name: "assigned cancellation receive", loop: `for { select { case <-tick: case _ = <-ctx.Done(): return } }`},
		{name: "shadowed context", loop: `for { ctx := fake; ` + cancel + ` }`, bad: true},
		{name: "fake context import", loop: `for { ` + cancel + ` }`, bad: true},
		{name: "context not a parameter", before: `ctx := fake`, loop: `for { ` + cancel + ` }`, bad: true},
		{name: "reassigned context", before: `ctx = fake`, loop: `for { ` + cancel + ` }`, bad: true},
		{name: "escaping context", before: `use(&ctx)`, loop: `for { ` + cancel + ` }`, bad: true},
		{name: "captured context", before: `use(func() { ctx = fake })`, loop: `for { ` + cancel + ` }`, bad: true},
		{name: "conditional continue", loop: `for { if retry { { continue } }; ` + cancel + ` }`, bad: true},
		{name: "forward goto", loop: `for { if retry { goto bypass }; ` + cancel + `; bypass: work() }`, bad: true},
		{name: "backward goto", loop: `for { ` + cancel + `; again: work(); goto again }`, bad: true},
		{name: "loop in closure", loop: `func() { for retry { work() } }()`, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := loopFixtureRoot(t)
			const file = "internal/probe/worker.go"
			path, param := "context", "ctx alias.Context"
			if tc.name == "fake context import" {
				path = "example.com/context"
			}
			if tc.name == "context not a parameter" {
				param = ""
			}
			writeLoopFixture(t, root, file, "package probe\nimport alias "+strconv.Quote(path)+"\nfunc worker("+param+") {\n"+tc.before+"\n"+tc.loop+"\n}\n")
			if tc.bad {
				requireLoopProblems(t, checkLoopBudgets(root, nil), file+":5: for loop has no recognized budget")
			} else {
				requireLoopProblems(t, checkLoopBudgets(root, nil))
			}
		})
	}
}

func TestLoopBudgetDiscovery(t *testing.T) {
	const file = "cmd/probe/target.go"
	const bad = "package probe\nfunc worker() { for {} }\n"
	t.Run("covered despite build tag", func(t *testing.T) {
		root := loopFixtureRoot(t)
		writeLoopFixture(t, root, file, "//go:build loop_detector_fixture_tag\n\n"+bad)
		for _, excluded := range []string{
			"cmd/probe/target_test.go", "internal/db/db.go", "internal/a/vendor/v.go",
			"internal/testdata/t.go", "cmd/.hidden/h.go", "cmd/_ignored/i.go", "web/x.go",
		} {
			writeLoopFixture(t, root, excluded, bad)
		}
		writeLoopFixture(t, root, "internal/probe/generated.go", "// Code generated by fixture. DO NOT EDIT.\n\n"+bad)
		writeLoopFixture(t, root, "internal/probe/range.go", "package probe\nfunc worker() { for range ch {}; for range iterate {} }\n")
		requireLoopProblems(t, checkLoopBudgets(root, nil), file+":4: for loop has no recognized budget")
	})
	t.Run("missing root", func(t *testing.T) {
		root := t.TempDir()
		writeLoopFixture(t, root, "internal/ok.go", "package internal\n")
		requireLoopProblems(t, checkLoopBudgets(root, nil), "scan cmd for loop budgets:")
	})
	t.Run("empty inputs", func(t *testing.T) {
		requireLoopProblems(t, checkLoopBudgets(loopFixtureRoot(t), nil), "loop budget scan found no production Go files")
	})
	t.Run("parse error", func(t *testing.T) {
		root := loopFixtureRoot(t)
		writeLoopFixture(t, root, "internal/ok.go", "package internal\n")
		writeLoopFixture(t, root, file, "package probe\nfunc ?\n")
		requireLoopProblems(t, checkLoopBudgets(root, nil), "scan cmd for loop budgets: "+file+":2:")
	})
}

func TestLoopBudgetExceptions(t *testing.T) {
	const file = "internal/probe/worker.go"
	const loop = `for { page() }`
	const unbudgeted = file + ":4: for loop has no recognized budget"
	const stale = file + ":Worker.page: loop exception matches 0 unbudgeted loops"
	entry := loopException{loopSite{file, "Worker.page", loopFingerprint([]byte(loop))}, "short pages terminate"}
	for _, tc := range []struct {
		name, body string
		entries    []loopException
		want       []string
	}{
		{"one exact match", loop, []loopException{entry}, nil},
		{"formatting or comments", `for    { /* cursor */ page() }`, []loopException{entry}, nil},
		{"blank reason", loop, []loopException{{entry.site, " \t"}}, []string{file + ":Worker.page: loop exception has no reason"}},
		{"removed loop", `return`, []loopException{entry}, []string{stale}},
		{"changed loop", `for { changed() }`, []loopException{entry}, []string{unbudgeted, stale}},
		{"newly bounded", `for i := 0; i < 4; i++ { page() }`, []loopException{{loopSite{file, "Worker.page", loopFingerprint([]byte(`for i := 0; i < 4; i++ { page() }`))}, entry.reason}}, []string{stale}},
		{"duplicate match", loop + "\n" + loop, []loopException{entry}, []string{file + ":Worker.page: loop exception matches 2 unbudgeted loops (want exactly one): [" + file + ":4 " + file + ":5]"}},
		{"duplicate entry", loop, []loopException{entry, entry}, []string{file + ":Worker.page: duplicate loop exception"}},
		{"distinct sibling", loop + "\nfor {}", []loopException{entry}, []string{file + ":5: for loop has no recognized budget"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := loopFixtureRoot(t)
			writeLoopFixture(t, root, file, "package probe\ntype Worker[T any] struct{}\nfunc (*Worker[T]) page() {\n"+tc.body+"\n}\n")
			requireLoopProblems(t, checkLoopBudgets(root, tc.entries), tc.want...)
		})
	}
}

func loopFixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"cmd", "internal"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeLoopFixture(t *testing.T, root, file, source string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireLoopProblems(t *testing.T, got []error, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v; want diagnostics %q", got, want)
	}
	for i, prefix := range want {
		if !strings.HasPrefix(got[i].Error(), prefix) {
			t.Errorf("diagnostic %d = %q; want prefix %q", i, got[i], prefix)
		}
	}
}
