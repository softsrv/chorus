package handlers

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// The route table (apiRouteTable) is a hand-written statement of what each
// route decodes and answers with. This file checks every entry against the
// handler method router.go names for that route, read from source, so a
// mis-copied entry, or a later handler edit that changes a decoded or
// returned type, fails until the table and the generated file follow.

// handlerSources indexes the non-test files of the handlers package.
type handlerSources struct {
	funcs   map[string]*ast.FuncDecl // package-level functions, by name
	methods map[string]*ast.FuncDecl // methods, by "Type.Method"
	// writerUses are the references to the respond package the walk could
	// not follow: anything but a direct call of a writer or a respond type.
	writerUses []string
}

func loadHandlerSources(sources fs.FS) (*handlerSources, error) {
	entries, err := fs.ReadDir(sources, ".")
	if err != nil {
		return nil, err
	}
	index := &handlerSources{funcs: make(map[string]*ast.FuncDecl), methods: make(map[string]*ast.FuncDecl)}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := fs.ReadFile(sources, name)
		if err != nil {
			return nil, err
		}
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, spec := range file.Imports {
			if spec.Name != nil && spec.Name.Name == "." {
				return nil, fmt.Errorf("%s: dot import of %s; a type name could then mean a declaration outside package handlers", name, spec.Path.Value)
			}
		}
		index.writerUses = append(index.writerUses, respondUseProblems(positions, file)...)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Recv == nil {
				index.funcs[fn.Name.Name] = fn
			} else if recv := recvTypeName(fn); recv != "" {
				index.methods[recv+"."+fn.Name.Name] = fn
			}
		}
	}
	return index, nil
}

// respondPath is the import path of the respond package, whose writers the
// walk reads.
const respondPath = "github.com/softsrv/chorus/internal/http/respond"

// respondTypes are the respond package's exported types: a reference to one
// writes nothing. Every other respond name is a writer.
var respondTypes = map[string]bool{"ErrorBody": true, "ErrorDetail": true}

// respondUseProblems accounts for every reference to the respond package in
// a file, package-level declarations included. The walk reads a success
// body only at a direct call respond.X(...), so a writer used any other way
// (reply := respond.JSON, a writer passed as an argument or stored in a
// field or a package var) could write a body the check never sees: each such
// use, and an import of respond under another name, is a problem.
func respondUseProblems(positions *token.FileSet, file *ast.File) []string {
	var problems []string
	const pkgName = "respond" // the name the walk reads writers by
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != respondPath {
			continue
		}
		if spec.Name != nil && spec.Name.Name != pkgName {
			problems = append(problems, fmt.Sprintf("%s: imports respond as %s; import it as respond so its writers can be read", positions.Position(spec.Pos()), spec.Name.Name))
		}
	}
	direct := make(map[*ast.SelectorExpr]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				direct[sel] = true
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == pkgName && !respondTypes[sel.Sel.Name] && !direct[sel] {
			problems = append(problems, fmt.Sprintf("%s: uses the writer respond.%s other than as a direct call, so the body it writes cannot be read", positions.Position(sel.Pos()), sel.Sel.Name))
		}
		return true
	})
	return problems
}

// baseTypeName is the name of a type written T or *T, or "" for anything else.
func baseTypeName(expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func recvTypeName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return ""
	}
	return baseTypeName(fn.Recv.List[0].Type)
}

func recvIdentName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

// handlerCall is a `variable.Method` selector inside a registration.
type handlerCall struct{ variable, method string }

type registration struct {
	pattern string // "METHOD /path", the /api/v1 prefix removed
	calls   []handlerCall
}

// routerRegistrations reads NewRouter through the closed-world reader
// (readNewRouter): each registration of a /api/v1 route on the API mux with
// the handler variables it mentions, and the constructor each handler
// variable is assigned from (`x := handlers.NewX(...)`).
func routerRegistrations(src []byte, sliceValues map[string][]string) (regs []registration, constructors map[string]string, err error) {
	muxRegs, err := readNewRouter(src, sliceValues)
	if err != nil {
		return nil, nil, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), "router.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	constructors = make(map[string]string)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewRouter" || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
				return true
			}
			lhs, ok := assign.Lhs[0].(*ast.Ident)
			call, isCall := assign.Rhs[0].(*ast.CallExpr)
			if !ok || !isCall {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "handlers" && strings.HasPrefix(sel.Sel.Name, "New") {
					constructors[lhs.Name] = sel.Sel.Name
				}
			}
			return true
		})
	}
	for _, muxReg := range muxRegs {
		if !muxReg.onAPI {
			continue
		}
		route, fallback, classifyErr := apiMuxRoute(muxReg.pattern)
		switch {
		case classifyErr != nil:
			return nil, nil, fmt.Errorf("NewRouter: %w", classifyErr)
		case fallback:
			continue
		}
		reg := registration{pattern: route}
		ast.Inspect(muxReg.handler, func(m ast.Node) bool {
			if s, ok := m.(*ast.SelectorExpr); ok {
				if id, ok := s.X.(*ast.Ident); ok {
					reg.calls = append(reg.calls, handlerCall{id.Name, s.Sel.Name})
				}
			}
			return true
		})
		regs = append(regs, reg)
	}
	return regs, constructors, nil
}

// apiFallback is the API mux's one methodless pattern: its JSON 404 for
// unknown API paths (router.go). It serves no route, so the table omits it.
const apiFallback = "/api/"

var muxMethod = regexp.MustCompile(`^[A-Z]+$`)

// apiMuxRoute classifies one pattern registered on the API mux: the route it
// serves ("METHOD /path", the /api/v1 prefix removed), or fallback for the
// /api/ catch-all. Every other form (a methodless path, a host, a path
// outside /api/v1) is an error: a registration the route table cannot name
// fails rather than being skipped.
func apiMuxRoute(pattern string) (route string, fallback bool, err error) {
	if pattern == apiFallback {
		return "", true, nil
	}
	method, path, ok := strings.Cut(pattern, " ")
	if !ok {
		return "", false, fmt.Errorf("API mux pattern %q has no method; only the %s fallback may be methodless: register it as \"METHOD %s\" and declare it in the route table", pattern, apiFallback, pattern)
	}
	if !muxMethod.MatchString(method) || !strings.HasPrefix(path, apiPrefix+"/") {
		return "", false, fmt.Errorf("API mux pattern %q is not \"METHOD %s/...\", so the route table cannot declare it", pattern, apiPrefix)
	}
	return method + " " + strings.TrimPrefix(path, apiPrefix), false, nil
}

// wireWalk collects the request and response types one handler method uses.
type wireWalk struct {
	src       *handlerSources
	decoded   map[string]bool
	responded map[string]bool
	noContent bool // a respond.NoContent call was seen: an observed 204
	problems  []string
	visited   map[*ast.FuncDecl]bool
}

// errorStatuses are the net/http status names of 4xx and 5xx answers: the
// only statuses an error envelope may be written with and still be left out
// of the route table.
var errorStatuses = map[string]bool{
	"StatusBadRequest": true, "StatusUnauthorized": true, "StatusPaymentRequired": true, "StatusForbidden": true,
	"StatusNotFound": true, "StatusMethodNotAllowed": true, "StatusNotAcceptable": true, "StatusProxyAuthRequired": true,
	"StatusRequestTimeout": true, "StatusConflict": true, "StatusGone": true, "StatusLengthRequired": true,
	"StatusPreconditionFailed": true, "StatusRequestEntityTooLarge": true, "StatusRequestURITooLong": true,
	"StatusUnsupportedMediaType": true, "StatusRequestedRangeNotSatisfiable": true, "StatusExpectationFailed": true,
	"StatusTeapot": true, "StatusMisdirectedRequest": true, "StatusUnprocessableEntity": true, "StatusLocked": true,
	"StatusFailedDependency": true, "StatusTooEarly": true, "StatusUpgradeRequired": true, "StatusPreconditionRequired": true,
	"StatusTooManyRequests": true, "StatusRequestHeaderFieldsTooLarge": true, "StatusUnavailableForLegalReasons": true,
	"StatusInternalServerError": true, "StatusNotImplemented": true, "StatusBadGateway": true, "StatusServiceUnavailable": true,
	"StatusGatewayTimeout": true, "StatusHTTPVersionNotSupported": true, "StatusVariantAlsoNegotiates": true,
	"StatusInsufficientStorage": true, "StatusLoopDetected": true, "StatusNotExtended": true, "StatusNetworkAuthenticationRequired": true,
}

// isErrorStatus is true only for a status written as http.StatusX of a 4xx
// or 5xx, or as an integer literal of 400 or more; anything else (a variable,
// a computed value, a success) is not provably an error.
func isErrorStatus(expr ast.Expr) bool {
	switch status := expr.(type) {
	case *ast.SelectorExpr:
		pkg, ok := status.X.(*ast.Ident)
		return ok && pkg.Name == "http" && errorStatuses[status.Sel.Name]
	case *ast.BasicLit:
		code, err := strconv.Atoi(status.Value)
		return status.Kind == token.INT && err == nil && code >= 400 && code <= 599
	}
	return false
}

// visit reads fn's calls, and those of every function it reaches: the
// package-level helpers it calls (decodeQuestAction, writeError, notFound),
// the decoders' own bodies, and the receiver's own methods (memberAction).
// Every respond.JSON body reached is a response the route declares, except
// an error envelope written with an error status; respond.Error and
// respond.ValidationError write that envelope. A call through a field
// (h.svc.List) is never a call on the receiver, even when a method has the
// same name. decodes is false inside a decoder's own body, whose dst is the
// caller's target, already read at the call.
func (w *wireWalk) visit(fn *ast.FuncDecl, decodes bool) {
	if fn == nil || fn.Body == nil || w.visited[fn] {
		return
	}
	w.visited[fn] = true
	recv, recvType := recvIdentName(fn), recvTypeName(fn)
	bound := boundBy(fn)
	for _, name := range []string{"respond", "parseJSON", "decodeJSON"} {
		if bound[name] {
			w.problems = append(w.problems, fmt.Sprintf("%s binds the name %s itself, so its calls may not reach the package-level %s", fn.Name.Name, name, name))
		}
	}
	// A package function or receiver method referenced as a value (passed
	// to run(w, r, confirm), or bound reply := h.answer) may still run and
	// write: it is followed as if called, so its body is never skipped.
	called := make(map[ast.Expr]bool)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			called[call.Fun] = true
		}
		return true
	})
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch ref := n.(type) {
		case *ast.Ident:
			if !called[ref] && !bound[ref.Name] && w.src.funcs[ref.Name] != nil {
				if _, isDecoder := decoderNames[ref.Name]; !isDecoder {
					w.visit(w.src.funcs[ref.Name], decodes)
				}
			}
		case *ast.SelectorExpr:
			if x, ok := ref.X.(*ast.Ident); ok && !called[ref] && recv != "" && x.Name == recv {
				w.visit(w.src.methods[recvType+"."+ref.Sel.Name], decodes)
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if bound[fun.Name] {
				return true // a local closure is read in place, never the package func
			}
			if index, isDecoder := decoderNames[fun.Name]; isDecoder {
				if decodes {
					typ, problem := decodeTarget(fn, call, index, false)
					if problem != "" {
						w.problems = append(w.problems, problem)
					} else if typ != "" {
						w.decoded[typ] = true
					}
				}
				w.visit(w.src.funcs[fun.Name], false)
				return true
			}
			w.visit(w.src.funcs[fun.Name], decodes)
		case *ast.SelectorExpr:
			x, ok := fun.X.(*ast.Ident)
			switch {
			case !ok:
			case x.Name == "respond":
				w.respondCall(fn, fun.Sel.Name, call)
			case recv != "" && x.Name == recv:
				w.visit(w.src.methods[recvType+"."+fun.Sel.Name], decodes)
			}
			if fun.Sel.Name == "Write" || fun.Sel.Name == "WriteHeader" || fun.Sel.Name == "NewEncoder" {
				w.problems = append(w.problems, fmt.Sprintf("%s writes the response with %s; answer through respond so the check can read it", fn.Name.Name, types.ExprString(fun)))
			}
		}
		return true
	})
}

// respondCall classifies one call into the respond package.
func (w *wireWalk) respondCall(fn *ast.FuncDecl, name string, call *ast.CallExpr) {
	envelope := func(status ast.Expr) {
		if !isErrorStatus(status) {
			w.problems = append(w.problems, fmt.Sprintf("%s: an error envelope written with status %s, which is not provably 4xx or 5xx", fn.Name.Name, types.ExprString(status)))
		}
	}
	switch {
	case name == "NoContent":
		w.noContent = true
	case name == "ValidationError":
	case name == "Error" && len(call.Args) == 5:
		envelope(call.Args[2])
	case name == "JSON" && len(call.Args) == 4 && isErrorBody(call.Args[3]):
		envelope(call.Args[2])
	case name == "JSON":
		w.response(fn, call)
	default:
		w.problems = append(w.problems, fmt.Sprintf("%s: respond.%s is not a writer the check knows", fn.Name.Name, name))
	}
}

func isErrorBody(expr ast.Expr) bool {
	lit, ok := expr.(*ast.CompositeLit)
	return ok && types.ExprString(lit.Type) == "respond.ErrorBody"
}

// response reads the type a respond.JSON call writes: a composite literal, a
// toX(...) call's result type, or a local variable's declared type.
func (w *wireWalk) response(fn *ast.FuncDecl, call *ast.CallExpr) {
	if len(call.Args) != 4 {
		w.problems = append(w.problems, fmt.Sprintf("%s: a respond.JSON call without a body argument", fn.Name.Name))
		return
	}
	bound := boundBy(fn)
	shadowed := func(owner *ast.FuncDecl, expr ast.Expr, ownerBound map[string]bool) bool {
		names := boundTypeNames(expr, ownerBound)
		if len(names) > 0 {
			w.problems = append(w.problems, fmt.Sprintf("%s: respond.JSON writes %s, whose name %s %s declares itself; the route table names package-level types only", fn.Name.Name, types.ExprString(expr), names[0], owner.Name.Name))
		}
		return len(names) > 0
	}
	switch arg := call.Args[3].(type) {
	case *ast.CompositeLit:
		if arg.Type != nil {
			if !shadowed(fn, arg.Type, bound) {
				w.responded[types.ExprString(arg.Type)] = true
			}
			return
		}
	case *ast.CallExpr:
		if id, ok := arg.Fun.(*ast.Ident); ok && !bound[id.Name] {
			if decl := w.src.funcs[id.Name]; decl != nil && decl.Type.Results != nil && len(decl.Type.Results.List) == 1 && len(decl.Type.Results.List[0].Names) == 0 {
				result := decl.Type.Results.List[0].Type
				if !shadowed(decl, result, boundBy(decl)) {
					w.responded[types.ExprString(result)] = true
				}
				return
			}
		}
	case *ast.Ident:
		if declared := declaredTypes(fn, arg.Name); len(declared) == 1 && declared[0] != "" {
			if !shadowed(fn, ast.NewIdent(declared[0]), bound) {
				w.responded[declared[0]] = true
			}
			return
		}
	}
	w.problems = append(w.problems, fmt.Sprintf("%s: cannot resolve the type respond.JSON writes", fn.Name.Name))
}

// sourceNameOrNone is how the handlers' source spells a table entry, "" for
// no body, or a problem when the entry is not a handlers-package type.
func sourceNameOrNone(t reflect.Type) (string, error) {
	if t == nil {
		return "", nil
	}
	return sourceTypeName(t)
}

func describeType(name string) string {
	if name == "" {
		return "no body"
	}
	return name
}

func soleType(set map[string]bool) (name string, many bool) {
	switch len(set) {
	case 0:
		return "", false
	case 1:
		return slices.Collect(maps.Keys(set))[0], false
	}
	return "", true
}

// routeHandlerProblems checks every route of the table against the handler
// method router.go registers for it. It returns the patterns it resolved and
// checked, and the problems. It decides over sources and a table only.
func routeHandlerProblems(routerSrc []byte, sliceValues map[string][]string, sources fs.FS, table []routeTypes) (resolved, problems []string, err error) {
	regs, constructors, err := routerRegistrations(routerSrc, sliceValues)
	if err != nil {
		return nil, nil, err
	}
	src, err := loadHandlerSources(sources)
	if err != nil {
		return nil, nil, err
	}
	// A writer used as a value can answer any route; it fails every check.
	problems = append(problems, src.writerUses...)
	byPattern := make(map[string]routeTypes, len(table))
	for _, route := range table {
		byPattern[route.Pattern] = route
	}
	registered := make(map[string]bool)
	for _, reg := range regs {
		fail := func(format string, args ...any) {
			problems = append(problems, reg.pattern+": "+fmt.Sprintf(format, args...))
		}
		if registered[reg.pattern] {
			fail("registered twice")
			continue
		}
		registered[reg.pattern] = true
		route, declared := byPattern[reg.pattern]
		if !declared {
			fail("router.go registers it but the route table does not declare it")
			continue
		}
		// Only selectors on a handler variable (one assigned from a
		// handlers.New... constructor) name a handler; middleware.X,
		// limiter.Middleware and http.HandlerFunc are not handlers.
		var calls []handlerCall
		for _, call := range reg.calls {
			if constructors[call.variable] != "" {
				calls = append(calls, call)
			}
		}
		if len(calls) != 1 {
			fail("expected exactly one handler method in the registration, found %d", len(calls))
			continue
		}
		call := calls[0]
		ctor := constructors[call.variable]
		decl := src.funcs[ctor]
		if decl == nil || decl.Type.Results == nil || len(decl.Type.Results.List) != 1 || baseTypeName(decl.Type.Results.List[0].Type) == "" {
			fail("constructor %s does not return one named handler type", ctor)
			continue
		}
		handlerType := baseTypeName(decl.Type.Results.List[0].Type)
		method := src.methods[handlerType+"."+call.method]
		if method == nil {
			fail("%s.%s is not declared in the handlers package", handlerType, call.method)
			continue
		}
		walk := &wireWalk{src: src, decoded: map[string]bool{}, responded: map[string]bool{}, visited: map[*ast.FuncDecl]bool{}}
		walk.visit(method, true)
		for _, problem := range walk.problems {
			fail("%s.%s: %s", handlerType, call.method, problem)
		}
		resolved = append(resolved, reg.pattern)
		if len(walk.responded) == 0 && !walk.noContent && len(walk.problems) == 0 {
			fail("%s.%s: no success writer seen (no respond.JSON body and no respond.NoContent); the check cannot tell what it answers", handlerType, call.method)
		}
		if len(walk.responded) != 0 && walk.noContent {
			fail("%s.%s answers with both %v and no content; the route table declares one response", handlerType, call.method, slices.Sorted(maps.Keys(walk.responded)))
		}
		for _, side := range []struct {
			label string
			got   map[string]bool
			entry reflect.Type
		}{
			{"decodes", walk.decoded, route.Request},
			{"answers with", walk.responded, route.Response},
		} {
			want, nameErr := sourceNameOrNone(side.entry)
			got, many := soleType(side.got)
			if nameErr != nil {
				fail("%v", nameErr)
			} else if many {
				fail("%s.%s %s more than one type: %v", handlerType, call.method, side.label, slices.Sorted(maps.Keys(side.got)))
			} else if got != want && len(walk.problems) == 0 {
				fail("%s.%s %s %s but the route table declares %s", handlerType, call.method, side.label, describeType(got), describeType(want))
			}
		}
	}
	for _, route := range table {
		if !registered[route.Pattern] {
			problems = append(problems, route.Pattern+": the route table declares it but router.go does not register it")
		}
	}
	return resolved, problems, nil
}

func TestRouteTableMatchesHandlers(t *testing.T) {
	routerSrc, err := os.ReadFile("../router.go")
	if err != nil {
		t.Fatal(err)
	}
	resolved, problems, err := routeHandlerProblems(routerSrc, routerSliceValues(t), os.DirFS("."), apiRouteTable)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	// Not vacuous: every declared route's handler was found and read.
	if len(resolved) != len(apiRouteTable) {
		t.Errorf("resolved %d routes' handlers, the table declares %d", len(resolved), len(apiRouteTable))
	}
}

// A mis-copied entry must fail the check against the real router and handlers.
func TestRouteTableMismatchFails(t *testing.T) {
	routerSrc, err := os.ReadFile("../router.go")
	if err != nil {
		t.Fatal(err)
	}
	edit := func(pattern string, change func(*routeTypes)) []routeTypes {
		table := slices.Clone(apiRouteTable)
		for i := range table {
			if table[i].Pattern == pattern {
				change(&table[i])
				return table
			}
		}
		t.Fatalf("no route %q in the table", pattern)
		return nil
	}
	for _, tc := range []struct {
		label   string
		pattern string
		change  func(*routeTypes)
		want    string
	}{
		{"response of another existing type", "GET /households/{householdID}/reward-redemptions/pending",
			func(r *routeTypes) { r.Response = ty[listResponse[rewardRedemptionJSON]]() },
			"listResponse[pendingRedemptionJSON] but the route table declares listResponse[rewardRedemptionJSON]"},
		{"response of a locally declared variable", "GET /households/{householdID}/quests",
			func(r *routeTypes) { r.Response = ty[listResponse[questJSON]]() },
			"answers with questListResponse"},
		{"response through a local variable in google.go", "GET /auth/config",
			func(r *routeTypes) { r.Response = ty[tokenJSON]() },
			"answers with authConfigJSON"},
		{"response through a local variable in google_calendar.go", "POST /me/google-calendar/connect",
			func(r *routeTypes) { r.Response = ty[messageResponse]() },
			"answers with calendarStatusResponse"},
		{"request of another type", "POST /households/{householdID}/quests/{questID}/accept",
			func(r *routeTypes) { r.Request = ty[questRequest]() },
			"decodes questActionRequest but the route table declares questRequest"},
		{"request through decodeEmptyBody", "POST /households/{householdID}/quest-completions/{completionID}/approve",
			func(r *routeTypes) { r.Request = ty[questActionRequest]() },
			"decodes emptyBody"},
		{"request through memberAction", "POST /households/{householdID}/quests/{questID}/abandon",
			func(r *routeTypes) { r.Request = nil },
			"decodes questActionRequest but the route table declares no body"},
		{"response declared for a 204", "DELETE /households/{householdID}/rewards/{rewardID}",
			func(r *routeTypes) { r.Response = ty[rewardJSON]() },
			"answers with no body but the route table declares rewardJSON"},
		{"no response declared for a body", "GET /me",
			func(r *routeTypes) { r.Response = nil },
			"answers with userJSON but the route table declares no body"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, problems, err := routeHandlerProblems(routerSrc, routerSliceValues(t), os.DirFS("."), edit(tc.pattern, tc.change))
			if err != nil {
				t.Fatal(err)
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.pattern) || !strings.Contains(problems[0], tc.want) {
				t.Errorf("problems = %q, want one for %q containing %q", problems, tc.pattern, tc.want)
			}
		})
	}
}

type (
	probeRequest  struct{}
	probeResponse struct{}
	probeOther    struct{}
)

const probeSources = `package handlers
type XHandler struct{ svc svc }
func NewXHandler() *XHandler { return &XHandler{} }
func toProbe(v v) probeResponse { return probeResponse{} }
func decodeProbe(w, r) bool { var req probeRequest; return decodeJSON(w, r, &req) }
func writeError(w, r, err) { respond.JSON(r.Context(), w, 422, respond.ErrorBody{}) }
func (h *XHandler) List(w, r) { respond.JSON(r.Context(), w, 200, probeOther{}) }
func (h *XHandler) answer(w, r) { respond.JSON(r.Context(), w, 200, probeResponse{}) }
`

func TestRouteHandlerProblems(t *testing.T) {
	const getA = `api.Handle("GET /api/v1/a", limit(rl, xH.A))`
	table := func(request, response reflect.Type) []routeTypes {
		return []routeTypes{{"GET /a", request, response}}
	}
	post := func(method string) string {
		return `api.Handle("POST /api/v1/a", limit(rl, xH.` + method + `))`
	}
	postTable := func(request, response reflect.Type) []routeTypes {
		return []routeTypes{{"POST /a", request, response}}
	}
	for _, tc := range []struct {
		label    string
		register string
		methods  string
		table    []routeTypes
		want     string // a substring of the one expected problem; "" for none
	}{
		{"composite literal", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), ""},
		{"toX result type", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, toProbe(v)) }`,
			table(nil, ty[probeResponse]()), ""},
		{"local variable", getA, `func (h *XHandler) A(w, r) { resp := probeResponse{}; respond.JSON(r.Context(), w, 200, resp) }`,
			table(nil, ty[probeResponse]()), ""},
		{"generic response", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, listResponse[questJSON]{}) }`,
			table(nil, ty[listResponse[questJSON]]()), ""},
		{"only NoContent", getA, `func (h *XHandler) A(w, r) { respond.NoContent(w) }`,
			table(nil, nil), ""},
		{"decode in the handler", post("A"), `func (h *XHandler) A(w, r) { var req probeRequest; decodeJSON(w, r, &req); respond.NoContent(w) }`,
			postTable(ty[probeRequest](), nil), ""},
		{"decode through a package helper", post("A"), `func (h *XHandler) A(w, r) { if !decodeProbe(w, r) { return }; respond.NoContent(w) }`,
			postTable(ty[probeRequest](), nil), ""},
		{"decode through a receiver method", post("A"), `func (h *XHandler) A(w, r) { h.run(w, r) }
func (h *XHandler) run(w, r) { decodeProbe(w, r); respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			postTable(ty[probeRequest](), ty[probeResponse]()), ""},
		{"error helper's envelope is not a response", getA, `func (h *XHandler) A(w, r) { writeError(w, r, err); respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), ""},
		{"a call through a field is not a call on the receiver", getA, `func (h *XHandler) A(w, r) { h.svc.List(r); respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), ""},
		{"a call on the receiver is followed", getA, `func (h *XHandler) A(w, r) { h.List(w, r) }`,
			table(nil, ty[probeOther]()), ""},
		{"wrong response", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, probeOther{}) }`,
			table(nil, ty[probeResponse]()), "answers with probeOther but the route table declares probeResponse"},
		{"wrong response through toX", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, toProbe(v)) }`,
			table(nil, ty[probeOther]()), "answers with probeResponse but the route table declares probeOther"},
		{"response of a receiver method", getA, `func (h *XHandler) A(w, r) { h.answer(w, r) }`,
			table(nil, ty[probeOther]()), "answers with probeResponse"},
		{"wrong request", post("A"), `func (h *XHandler) A(w, r) { decodeProbe(w, r); respond.NoContent(w) }`,
			postTable(ty[probeOther](), nil), "decodes probeRequest but the route table declares probeOther"},
		{"handler decodes, table has none", post("A"), `func (h *XHandler) A(w, r) { decodeProbe(w, r); respond.NoContent(w) }`,
			postTable(nil, nil), "decodes probeRequest but the route table declares no body"},
		{"table has a request, handler none", post("A"), `func (h *XHandler) A(w, r) { respond.NoContent(w) }`,
			postTable(ty[probeRequest](), nil), "decodes no body but the route table declares probeRequest"},
		{"two response types", getA, `func (h *XHandler) A(w, r) { if x { respond.JSON(r.Context(), w, 200, probeOther{}); return }; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "more than one type"},
		{"two request types", post("A"), `func (h *XHandler) A(w, r) { decodeProbe(w, r); var req probeOther; decodeJSON(w, r, &req); respond.NoContent(w) }`,
			postTable(ty[probeRequest](), nil), "more than one type"},
		{"unresolvable response", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, build()) }`,
			table(nil, ty[probeResponse]()), "cannot resolve the type respond.JSON writes"},
		{"unresolvable decode target", post("A"), `func (h *XHandler) A(w, r) { decodeJSON(w, r, &h.req) }`,
			postTable(nil, nil), "not &name"},
		{"handler method missing", getA, `func (h *XHandler) B(w, r) {}`,
			table(nil, nil), "XHandler.A is not declared"},
		{"no handler in the registration", `api.Handle("GET /api/v1/a", http.NotFoundHandler())`, ``,
			table(nil, nil), "found 0"},
		{"two handlers in the registration", `api.Handle("GET /api/v1/a", both(xH.A, xH.B))`, ``,
			table(nil, nil), "found 2"},
		{"handler variable without a constructor", `api.Handle("GET /api/v1/a", limit(rl, zH.A))`, ``,
			table(nil, nil), "found 0"},
		{"registered but not declared", getA + "\n" + `api.Handle("GET /api/v1/b", xH.A)`, `func (h *XHandler) A(w, r) { respond.NoContent(w) }`,
			table(nil, nil), "GET /b: router.go registers it"},
		{"declared but not registered", getA, `func (h *XHandler) A(w, r) { respond.NoContent(w) }`,
			append(table(nil, nil), routeTypes{"GET /gone", nil, nil}), "GET /gone: the route table declares it"},
		// The finding's case: a handler-local type spelled like the
		// package-level one the table names is a different type.
		{"local request type shadowing the table's", post("A"), `func (h *XHandler) A(w, r) { type probeRequest struct{ Timezone string }; var req probeRequest; decodeJSON(w, r, &req); respond.NoContent(w) }`,
			postTable(ty[probeRequest](), nil), "a type it declares itself"},
		{"local response type shadowing the table's", getA, `func (h *XHandler) A(w, r) { type probeResponse struct{ X int }; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "probeResponse A declares itself"},
		{"local response variable of a shadowing type", getA, `func (h *XHandler) A(w, r) { type probeResponse struct{}; var resp probeResponse; respond.JSON(r.Context(), w, 200, resp) }`,
			table(nil, ty[probeResponse]()), "declares itself"},
		{"generic argument shadowed", getA, `func (h *XHandler) A(w, r) { type questJSON struct{}; respond.JSON(r.Context(), w, 200, listResponse[questJSON]{}) }`,
			table(nil, ty[listResponse[questJSON]]()), "questJSON A declares itself"},
		{"local closure spelled like a package helper is not followed", getA, `func (h *XHandler) A(w, r) { toProbe := func(v any) probeOther { return probeOther{} }; respond.JSON(r.Context(), w, 200, toProbe(v)) }`,
			table(nil, ty[probeResponse]()), "cannot resolve the type respond.JSON writes"},
		{"respond shadowed", getA, `func (h *XHandler) A(w, r) { respond := fake; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "binds the name respond itself"},
		{"table type from another package", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, MapFile{}) }`,
			table(nil, ty[fstest.MapFile]()), "not a named type declared in package handlers"},
		// The finding's case: logout adopts a shared package helper that
		// answers with a JSON confirmation; the table still says no content.
		{"package helper writes a body on a no-content route", post("A"), `func (h *XHandler) A(w, r) { confirm(w, r) }
func confirm(w, r) { respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			postTable(nil, nil), "answers with probeResponse but the route table declares no body"},
		{"package helper's body through a second helper", getA, `func (h *XHandler) A(w, r) { outer(w, r) }
func outer(w, r) { inner(w, r) }
func inner(w, r) { respond.JSON(r.Context(), w, 200, toProbe(v)) }`,
			table(nil, ty[probeOther]()), "answers with probeResponse but the route table declares probeOther"},
		{"package helper's body matches the table", getA, `func (h *XHandler) A(w, r) { confirm(w, r) }
func confirm(w, r) { respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), ""},
		{"package helper's NoContent is an observed 204", post("A"), `func (h *XHandler) A(w, r) { done(w) }
func done(w) { respond.NoContent(w) }`,
			postTable(nil, nil), ""},
		{"no writer seen is not a 204", post("A"), `func (h *XHandler) A(w, r) { writeError(w, r, err) }`,
			postTable(nil, nil), "no success writer seen"},
		{"body and no content both", getA, `func (h *XHandler) A(w, r) { if x { respond.NoContent(w); return }; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "both [probeResponse] and no content"},
		{"error envelope with a success status", getA, `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, respond.ErrorBody{}); respond.NoContent(w) }`,
			table(nil, nil), "not provably 4xx or 5xx"},
		{"respond.Error with a computed status", getA, `func (h *XHandler) A(w, r) { respond.Error(r.Context(), w, status, "c", "m"); respond.NoContent(w) }`,
			table(nil, nil), "not provably 4xx or 5xx"},
		{"respond.Error with an error status is excluded", getA, `func (h *XHandler) A(w, r) { respond.Error(r.Context(), w, http.StatusNotFound, "c", "m"); respond.ValidationError(r.Context(), w, f); respond.NoContent(w) }`,
			table(nil, nil), ""},
		{"unknown respond writer", getA, `func (h *XHandler) A(w, r) { respond.Stream(w, x); respond.NoContent(w) }`,
			table(nil, nil), "respond.Stream is not a writer the check knows"},
		{"raw write in a helper", getA, `func (h *XHandler) A(w, r) { raw(w); respond.NoContent(w) }
func raw(w) { w.Write(b) }`,
			table(nil, nil), "writes the response with w.Write"},
		// The finding's case: the created branch moves into a helper that
		// writes a different body through a function value, while the replay
		// branch still writes the declared body directly.
		{"writer function value in a helper beside a direct write", post("A"), `func (h *XHandler) A(w, r) { if created { h.created(w, r); return }; respond.JSON(r.Context(), w, 200, probeResponse{}) }
func (h *XHandler) created(w, r) { reply := respond.JSON; reply(r.Context(), w, 201, messageResponse{}) }`,
			postTable(nil, ty[probeResponse]()), "uses the writer respond.JSON other than as a direct call"},
		{"writer passed as an argument", getA, `func (h *XHandler) A(w, r) { send(respond.JSON, w, r); respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "uses the writer respond.JSON other than as a direct call"},
		{"writer stored in a field", getA, `func (h *XHandler) A(w, r) { h.out = respond.NoContent; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "uses the writer respond.NoContent other than as a direct call"},
		{"writer in a package-level var", getA, "var reply = respond.JSON\n" + `func (h *XHandler) A(w, r) { respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), "uses the writer respond.JSON other than as a direct call"},
		{"package helper passed as a value is followed", getA, `func (h *XHandler) A(w, r) { run(w, r, confirm) }
func confirm(w, r) { respond.JSON(r.Context(), w, 200, probeOther{}) }`,
			table(nil, ty[probeResponse]()), "answers with probeOther but the route table declares probeResponse"},
		{"receiver method bound as a value is followed", getA, `func (h *XHandler) A(w, r) { reply := h.answer; reply(w, r) }`,
			table(nil, ty[probeOther]()), "answers with probeResponse but the route table declares probeOther"},
		{"respond types are not writers", getA, `func (h *XHandler) A(w, r) { var b respond.ErrorBody; _ = b; _ = respond.ErrorDetail{}; respond.JSON(r.Context(), w, 200, probeResponse{}) }`,
			table(nil, ty[probeResponse]()), ""},
		{"the catch-all is not an api route", getA + "\n" + `api.HandleFunc("/api/", func(w, r) {})`, `func (h *XHandler) A(w, r) { respond.NoContent(w) }`,
			table(nil, nil), ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			router := routerFixture("xH := handlers.NewXHandler()\n" + tc.register)
			sources := fstest.MapFS{"x.go": &fstest.MapFile{Data: []byte(probeSources + tc.methods)}}
			resolved, problems, err := routeHandlerProblems([]byte(router), nil, sources, tc.table)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.want == "" && len(problems) != 0:
				t.Errorf("unexpected problems: %q", problems)
			case tc.want == "" && len(resolved) != len(tc.table):
				t.Errorf("resolved %v, want every table route", resolved)
			case tc.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], tc.want)):
				t.Errorf("problems = %q, want one containing %q", problems, tc.want)
			}
		})
	}
}

// The cross-check reads router.go with the same closed-world reader as the
// completeness check: an undeclared methodless endpoint, a mux method value
// or a computed pattern under /api/ fails it too.
func TestRouterRegistrationsRefuseUnclassifiedPatterns(t *testing.T) {
	for label, tc := range map[string]struct{ register, want string }{
		"methodless api route":               {`api.HandleFunc("/api/v1/auth/features", googleH.AuthConfig)`, "has no method"},
		"path outside /api/v1":               {`api.Handle("GET /api/v2/a", xH.A)`, "is not \"METHOD /api/v1/...\""},
		"api route on the outer mux":         {`mux.HandleFunc("GET /api/v1/b", xH.A)`, "outside the api mux"},
		"method-value alias":                 {"public := api.HandleFunc\npublic(\"GET /api/v1/auth/features\", xH.A)", "uses the mux api other than"},
		"computed outer pattern under /api/": {`for _, p := range []string{"/api/v1/b"} { mux.HandleFunc("GET "+p, xH.A) }`, "outside the api mux"},
	} {
		router := routerFixture("xH := handlers.NewXHandler()\n" + `api.HandleFunc("/api/", z)` + "\n" + tc.register)
		if _, _, err := routeHandlerProblems([]byte(router), nil, fstest.MapFS{"x.go": &fstest.MapFile{Data: []byte(probeSources)}}, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", label, err, tc.want)
		}
	}
}

func TestLoadHandlerSourcesRefusesRenamedRespond(t *testing.T) {
	src := fstest.MapFS{"x.go": &fstest.MapFile{Data: []byte("package handlers\nimport out \"" + respondPath + "\"\nfunc f(w) { out.NoContent(w) }\n")}}
	index, err := loadHandlerSources(src)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(index.writerUses, "\n"); !strings.Contains(got, "imports respond as out") {
		t.Fatalf("writerUses = %q, want a renamed-import problem", got)
	}
}

func TestLoadHandlerSourcesRefusesDotImport(t *testing.T) {
	src := fstest.MapFS{"x.go": &fstest.MapFile{Data: []byte("package handlers\nimport . \"example.com/other\"\n")}}
	if _, err := loadHandlerSources(src); err == nil || !strings.Contains(err.Error(), "dot import") {
		t.Fatalf("err = %v, want a dot-import refusal", err)
	}
}
