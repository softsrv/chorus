// Code shared by the route guards of two packages: this file and
// web/router_reader_test.go are one source, the package clause apart.
// TestRouterReaderCopiesMatch holds them equal; edit both together.

package handlers

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// The route guards read router.go closed-world: every reference to a mux
// NewRouter builds is accounted for, and any use the reader cannot account
// for fails with its position, rather than being skipped. Recognising only
// the registration forms it knows (api.Handle(...)) would let a method value
// (public := api.HandleFunc) or the mux handed to a helper register a live
// route no guard sees.

// muxRegistration is one direct Handle/HandleFunc call on a NewRouter mux.
type muxRegistration struct {
	onAPI   bool
	pattern string   // the literal pattern; on the API mux always one
	handler ast.Expr // the handler argument
}

// readNewRouter reads every mux registration in router.go's NewRouter.
//
// A mux is a variable defined as `name := http.NewServeMux()`. The API mux is
// the one the outer mux mounts, unconditionally, with
// outer.Handle("/api/", wrappers(api)). A reference to a mux is allowed only
// as the receiver of a direct Handle/HandleFunc call, as the API mux at its
// mount, or (for a mux other than the API mux) inside the return statement
// that serves it. On the API mux a pattern must be a string literal. On any
// other mux a pattern must be shown, from source, never to fall under /api:
// a literal, a "+" of such parts, or a range variable over a slice of string
// literals or over a package-level slice whose values are given in
// sliceValues (keyed "pkg.Name"). Anything else is a problem.
func readNewRouter(src []byte, sliceValues map[string][]string) ([]muxRegistration, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "router.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		if d, ok := decl.(*ast.FuncDecl); ok && d.Recv == nil && d.Name.Name == "NewRouter" && d.Body != nil {
			fn = d
		}
	}
	if fn == nil {
		return nil, fmt.Errorf("router.go declares no NewRouter")
	}
	var problems []string
	report := func(pos token.Pos, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("%s: %s", fset.Position(pos), fmt.Sprintf(format, args...)))
	}

	// The muxes, and the identifiers that define them.
	muxes := make(map[string]bool)
	allowed := make(map[*ast.Ident]bool)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !isNewServeMux(assign.Rhs[0]) {
			return true
		}
		if id, ok := assign.Lhs[0].(*ast.Ident); ok {
			if muxes[id.Name] {
				report(id.Pos(), "NewRouter defines the mux %s twice", id.Name)
			}
			muxes[id.Name] = true
			allowed[id] = true
		}
		return true
	})

	// The mount: outer.Handle("/api/", wrappers(api)) at the top level.
	apiName := ""
	var mount *ast.CallExpr
	for _, stmt := range fn.Body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Handle" {
			continue
		}
		outer, ok := sel.X.(*ast.Ident)
		if !ok || !muxes[outer.Name] || stringLit(call.Args[0]) != apiFallback {
			continue
		}
		handler := call.Args[1]
		for {
			wrapper, ok := handler.(*ast.CallExpr)
			if !ok || len(wrapper.Args) != 1 {
				break
			}
			handler = wrapper.Args[0]
		}
		if id, ok := handler.(*ast.Ident); ok && muxes[id.Name] && mount == nil {
			apiName, mount = id.Name, call
			allowed[id] = true
		}
	}
	if mount == nil {
		return nil, fmt.Errorf("router.go: NewRouter must mount a mux it builds with outer.Handle(%q, ...)", apiFallback)
	}

	var regs []muxRegistration
	var stack []ast.Node
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		defer func() { stack = append(stack, n) }()
		if call, ok := n.(*ast.CallExpr); ok && isNewServeMux(call) {
			if assign, ok := parentOf(stack).(*ast.AssignStmt); !ok || assign.Tok != token.DEFINE || len(assign.Rhs) != 1 || assign.Rhs[0] != call {
				report(call.Pos(), "NewRouter builds a mux that is not bound with name := http.NewServeMux(), so its registrations cannot be read")
			}
		}
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeMux" {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" {
				report(sel.Pos(), "NewRouter builds a mux from http.ServeMux; bind it with name := http.NewServeMux() so its registrations can be read")
			}
		}
		id, ok := n.(*ast.Ident)
		if !ok || !muxes[id.Name] || allowed[id] {
			return true
		}
		parent := parentOf(stack)
		if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == id {
			return true // a field or method name, not a reference
		}
		onAPI := id.Name == apiName
		if sel, ok := parent.(*ast.SelectorExpr); ok && sel.X == id && (sel.Sel.Name == "Handle" || sel.Sel.Name == "HandleFunc") && len(stack) >= 2 {
			if call, ok := stack[len(stack)-2].(*ast.CallExpr); ok && call.Fun == sel && len(call.Args) == 2 {
				if call == mount {
					return true
				}
				if onAPI {
					pattern, isLit := stringLitOK(call.Args[0])
					if !isLit {
						report(call.Args[0].Pos(), "an API mux pattern is not a string literal, so the route table cannot be checked against it")
						return true
					}
					regs = append(regs, muxRegistration{onAPI: true, pattern: pattern, handler: call.Args[1]})
					return true
				}
				values, why := patternValues(call.Args[0], stack, sliceValues)
				if why != "" {
					report(call.Args[0].Pos(), "%s registers the computed pattern %s, which cannot be shown to stay outside /api: %s", id.Name, exprString(call.Args[0]), why)
					return true
				}
				for _, pattern := range values {
					if underAPI(pattern) {
						report(call.Args[0].Pos(), "%s registers the API path %q outside the api mux, where the route table cannot see it", id.Name, pattern)
						continue
					}
					regs = append(regs, muxRegistration{pattern: pattern, handler: call.Args[1]})
				}
				return true
			}
		}
		if !onAPI && inReturn(stack) {
			return true // the outer mux served through the middleware chain
		}
		report(id.Pos(), "NewRouter uses the mux %s other than as the receiver of a direct Handle/HandleFunc call or at its mount, so a route it registers could go unchecked", id.Name)
		return true
	})
	if len(problems) > 0 {
		return regs, fmt.Errorf("NewRouter: %s", strings.Join(problems, "\nNewRouter: "))
	}
	return regs, nil
}

func isNewServeMux(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "NewServeMux" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "http"
}

func parentOf(stack []ast.Node) ast.Node {
	if len(stack) == 0 {
		return nil
	}
	return stack[len(stack)-1]
}

func inReturn(stack []ast.Node) bool {
	for _, n := range stack {
		if _, ok := n.(*ast.ReturnStmt); ok {
			return true
		}
	}
	return false
}

func stringLitOK(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func stringLit(expr ast.Expr) string {
	s, _ := stringLitOK(expr)
	return s
}

func exprString(expr ast.Expr) string {
	if s, ok := stringLitOK(expr); ok {
		return strconv.Quote(s)
	}
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.BinaryExpr:
		return exprString(e.X) + e.Op.String() + exprString(e.Y)
	case *ast.SelectorExpr:
		return exprString(e.X) + "." + e.Sel.Name
	}
	return "an expression"
}

// patternValues evaluates a computed outer-mux pattern to every value it can
// take, or says why it cannot.
func patternValues(expr ast.Expr, stack []ast.Node, sliceValues map[string][]string) ([]string, string) {
	if s, ok := stringLitOK(expr); ok {
		return []string{s}, ""
	}
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return patternValues(e.X, stack, sliceValues)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, "only string literals joined with + are read"
		}
		left, why := patternValues(e.X, stack, sliceValues)
		if why != "" {
			return nil, why
		}
		right, why := patternValues(e.Y, stack, sliceValues)
		if why != "" {
			return nil, why
		}
		var out []string
		for _, l := range left {
			for _, r := range right {
				out = append(out, l+r)
			}
		}
		return out, ""
	case *ast.Ident:
		return rangeValues(e.Name, stack, sliceValues)
	}
	return nil, "only string literals, + and range variables over known string slices are read"
}

// rangeValues reads the values of name when it is the value variable of an
// enclosing `for _, name := range xs` that never reassigns it, with xs a
// slice of string literals or a known package-level slice.
func rangeValues(name string, stack []ast.Node, sliceValues map[string][]string) ([]string, string) {
	for i := len(stack) - 1; i >= 0; i-- {
		loop, ok := stack[i].(*ast.RangeStmt)
		if !ok {
			continue
		}
		value, ok := loop.Value.(*ast.Ident)
		if !ok || value.Name != name {
			continue
		}
		if key, ok := loop.Key.(*ast.Ident); loop.Tok != token.DEFINE || !ok || key.Name != "_" {
			return nil, name + " is not the value of `for _, " + name + " := range ...`"
		}
		reassigned := false
		ast.Inspect(loop.Body, func(n ast.Node) bool {
			if assign, ok := n.(*ast.AssignStmt); ok {
				for _, lhs := range assign.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
						reassigned = true
					}
				}
			}
			return true
		})
		if reassigned {
			return nil, name + " is reassigned in its loop"
		}
		switch xs := loop.X.(type) {
		case *ast.CompositeLit:
			var out []string
			for _, elt := range xs.Elts {
				s, ok := stringLitOK(elt)
				if !ok {
					return nil, "the ranged slice holds a value that is not a string literal"
				}
				out = append(out, s)
			}
			return out, ""
		case *ast.SelectorExpr:
			if pkg, ok := xs.X.(*ast.Ident); ok {
				if values, known := sliceValues[pkg.Name+"."+xs.Sel.Name]; known {
					return values, ""
				}
			}
			return nil, "the ranged slice " + exprString(xs) + " has no values the guard can read"
		}
		return nil, "the ranged expression is not a slice of string literals"
	}
	return nil, name + " is not a range variable"
}

// underAPI is true when a pattern's path is /api or below it, or starts with
// a wildcard that could match api.
func underAPI(pattern string) bool {
	path := pattern
	if _, rest, hasMethod := strings.Cut(pattern, " "); hasMethod {
		path = strings.TrimLeft(rest, " ")
	}
	if i := strings.Index(path, "/"); i > 0 {
		path = path[i:] // drop a host
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if strings.HasPrefix(first, "{") && first != "{$}" {
		return true
	}
	return first == "api" || strings.HasPrefix(path, "/api") && (len(path) == 4 || path[4] == '/')
}

// stringSliceVars reads the package-level `var Name = []string{...}`
// declarations of a Go source file, keyed "pkg.Name".
func stringSliceVars(src []byte) (map[string][]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "src.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != len(vs.Values) {
				continue
			}
			for i, id := range vs.Names {
				lit, ok := vs.Values[i].(*ast.CompositeLit)
				if !ok {
					continue
				}
				var values []string
				for _, elt := range lit.Elts {
					s, ok := stringLitOK(elt)
					if !ok {
						values = nil
						break
					}
					values = append(values, s)
				}
				if values != nil {
					out[file.Name.Name+"."+id.Name] = values
				}
			}
		}
	}
	return out, nil
}
