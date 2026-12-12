package web

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	routeID  = "{id}"
	apiMount = "/api/"
)

var routeWildcard = regexp.MustCompile(`^\{[a-zA-Z_][a-zA-Z_0-9]*\}$`)
var browserRouteSegment = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
var browserRouteID = regexp.MustCompile(`^(hid|cid|[a-zA-Z_$][\w$]*(\.[a-zA-Z_$][\w$]*)*\.(id|completion_id))$`)

// Compare exact method/segment shapes, not a ServeMux probe with dummy IDs:
// a wildcard must match an interpolation, never a literal such as pending.
func routerRouteShapes(src []byte) (map[string]bool, error) {
	file, err := parser.ParseFile(token.NewFileSet(), "router.go", src, 0)
	if err != nil {
		return nil, err
	}
	routes := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewRouter" {
			continue
		}
		if !routerMountsAPI(fn.Body) {
			return nil, fmt.Errorf("router.go: NewRouter must mount the API mux with mux.Handle(%q, ...)", apiMount)
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			mux, ok := sel.X.(*ast.Ident)
			if !ok || mux.Name != "api" || len(call.Args) != 2 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				err = fmt.Errorf("NewRouter: API mux pattern is not a string literal")
				return false
			}
			pattern, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr != nil {
				err = unquoteErr
				return false
			}
			method, pathname, ok := strings.Cut(pattern, " ")
			if !ok || !strings.HasPrefix(pathname, apiMount) {
				return true // No methodless catch-alls or other mounts.
			}
			segments := strings.Split(pathname[1:], "/")
			for i, segment := range segments {
				switch {
				case routeWildcard.MatchString(segment):
					segments[i] = routeID
				case !browserRouteSegment.MatchString(segment):
					return true // No subtree, multi-segment, or redirect match.
				}
			}
			shape := "/" + strings.Join(segments, "/")
			routes[method+" "+shape] = true
			if method == "GET" {
				routes["HEAD "+shape] = true // ServeMux also serves HEAD for GET.
			}
			return true
		})
	}
	if err == nil && len(routes) == 0 {
		err = fmt.Errorf("no API mux routes found in NewRouter")
	}
	return routes, err
}

// Require an unconditional registration on the outer mux. A methodless
// route on api itself (its JSON 404) does not forward browser traffic to it.
func routerMountsAPI(body *ast.BlockStmt) bool {
	for _, stmt := range body.List {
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
		mux, ok := sel.X.(*ast.Ident)
		if !ok || mux.Name != "mux" {
			continue
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		if pattern, err := strconv.Unquote(lit.Value); err != nil || pattern != apiMount {
			continue
		}
		// Follow the direct handler argument through unary middleware calls.
		handler := call.Args[1]
		for {
			wrapper, ok := handler.(*ast.CallExpr)
			if !ok || len(wrapper.Args) != 1 {
				break
			}
			handler = wrapper.Args[0]
		}
		api, ok := handler.(*ast.Ident)
		if ok && api.Name == "api" {
			return true
		}
	}
	return false
}

type browserRouteSource struct {
	file, src string
	tokens    []catchToken
	// Ranges for block-local const lookup and exact wrapper forwarding.
	scopes [][]int
}

func newBrowserRouteSource(file, src string) browserRouteSource {
	js := browserRouteSource{file: file, src: src, tokens: browserCatchTokens(src)}
	var stack []int
	for i, tok := range js.tokens {
		if tok.kind == "}" && len(stack) > 0 {
			stack = stack[:len(stack)-1]
		}
		js.scopes = append(js.scopes, slices.Clone(stack))
		if tok.kind == "{" {
			stack = append(stack, i)
		}
	}
	return js
}

// Split arguments at top-level commas while keeping nested groups/templates.
func (js browserRouteSource) args(open int) [][]catchToken {
	close := catchGroupEnd(js.tokens, open)
	if close <= open+1 {
		return nil
	}
	return splitTopLevel(js.tokens[open+1 : close])
}

// splitTopLevel splits a token run at its top-level commas; a trailing comma
// leaves a final empty piece.
func splitTopLevel(ts []catchToken) [][]catchToken {
	var parts [][]catchToken
	start := 0
	for i := 0; i < len(ts); i++ {
		switch ts[i].kind {
		case "(", "[", "{":
			i = catchGroupEnd(ts, i)
		case ",":
			parts = append(parts, ts[start:i])
			start = i + 1
		}
		if i < 0 {
			break
		}
	}
	return append(parts, ts[start:])
}

func (js browserRouteSource) text(ts []catchToken) string {
	if len(ts) == 0 {
		return ""
	}
	return js.src[ts[0].start:ts[len(ts)-1].end]
}

func routeQuoted(s string) (string, bool) {
	if len(s) < 2 || (s[0] != '\'' && s[0] != '"') || s[len(s)-1] != s[0] || strings.ContainsRune(s, '\\') {
		return "", false
	}
	body := s[1 : len(s)-1]
	return body, !strings.ContainsRune(body, rune(s[0]))
}

// Only complete path segments may be IDs. Query text is not used by the
// router. Token groups, rather than a regexp, delimit nested substitutions.
func (js browserRouteSource) template(ts []catchToken, interpolate func([]catchToken) (string, bool)) (string, bool) {
	if len(ts) < 2 || js.text(ts[:1]) != "`" || js.text(ts[len(ts)-1:]) != "`" {
		return "", false
	}
	var pathname strings.Builder
	start := ts[0].end
	inQuery := false
	for i := 1; i < len(ts); i++ {
		tok := ts[i]
		end := tok.start
		if i < len(ts)-1 {
			if tok.kind != "{" || end == 0 || js.src[end-1] != '$' {
				return "", false
			}
			end--
		}
		if end < start || strings.ContainsRune(js.src[start:end], '`') {
			return "", false
		}
		if !inQuery {
			chunk, _, query := strings.Cut(js.src[start:end], "?")
			if strings.ContainsAny(chunk, "\\`${}#") {
				return "", false
			}
			pathname.WriteString(chunk)
			if query {
				pathname.WriteByte('?')
				inQuery = true
			}
		}
		if i == len(ts)-1 {
			return pathname.String(), true
		}
		close := catchGroupEnd(ts, i)
		if close <= i || close >= len(ts)-1 {
			return "", false
		}
		if !inQuery {
			value, ok := interpolate(ts[i+1 : close])
			if !ok {
				return "", false
			}
			pathname.WriteString(value)
			inQuery = strings.HasSuffix(value, "?")
		}
		start = ts[close].end
		i = close
	}
	return "", false
}

func (js browserRouteSource) pathname(ts []catchToken, site int, household string) (string, bool) {
	if len(ts) == 0 {
		return "", false
	}
	if len(ts) == 1 {
		if literal, ok := routeQuoted(js.text(ts)); ok {
			pathname, _, query := strings.Cut(literal, "?")
			if strings.ContainsAny(pathname, "{}#") {
				return "", false
			}
			if query {
				pathname += "?"
			}
			return pathname, true
		}
		return js.pathConst(ts[0].kind, site, household)
	}
	if js.text(ts[:1]) == "`" {
		return js.template(ts, func(expr []catchToken) (string, bool) {
			var joined strings.Builder
			for _, tok := range expr {
				joined.WriteString(tok.kind)
			}
			name := joined.String()
			if id, encoded := strings.CutPrefix(name, "encodeURIComponent("); encoded {
				var ok bool
				name, ok = strings.CutSuffix(id, ")")
				return routeID, ok && browserRouteID.MatchString(name)
			}
			if browserRouteID.MatchString(name) {
				return routeID, true
			}
			if len(expr) == 1 {
				return js.pathConst(name, site, household)
			}
			return "", false
		})
	}
	// hpath and ctx.hpath share the grownups helper passed to tools.
	if len(ts) >= 5 && js.text(ts[:1]) == "ctx" && ts[1].kind == "." {
		ts = ts[2:]
	}
	if household != "" && len(ts) >= 3 && ts[0].kind == "hpath" && ts[1].kind == "(" && catchGroupEnd(ts, 1) == len(ts)-1 {
		if len(ts) == 3 {
			return household, true
		}
		rest, ok := js.pathname(ts[2:len(ts)-1], site, "")
		return household + rest, ok && strings.HasPrefix(rest, "/")
	}
	return "", false
}

// Path aliases in the live sources are semicolon-terminated local consts
// (base and vacation path). Only preceding declarations in ancestor blocks
// can resolve a use. Resolve each initializer at its own declaration site.
// Within that block reserve the alias spelling for route reads: anything
// else could bind or modify it. This intentionally fails closed, even for
// unrelated same-name bindings in nested scopes, rather than guessing at
// JS scoping rules for parameters, destructuring, hoisted var, etc.
func (js browserRouteSource) unambiguousPathConst(decl, start, end int) bool {
	name := js.tokens[decl].kind
	for i := start; i < end; i++ {
		if i == decl || js.tokens[i].kind != name {
			continue
		}
		// `${alias}` is an interpolation, never a binding pattern.
		if i > 0 && i+1 < end && js.tokens[i-1].kind == "{" && js.tokens[i+1].kind == "}" {
			open := js.tokens[i-1].start
			if open > 0 && js.src[open-1] == '$' {
				continue
			}
		}
		// A literal first argument rules out a parameter list.
		if i >= 3 && i+1 < end && js.tokens[i-3].kind == "(" && js.tokens[i-1].kind == "," &&
			(js.tokens[i+1].kind == "," || js.tokens[i+1].kind == ")") {
			if _, ok := routeQuoted(js.text(js.tokens[i-2 : i-1])); ok {
				continue
			}
		}
		return false
	}
	return true
}

func (js browserRouteSource) pathConst(name string, site int, household string) (string, bool) {
	if name != "base" && name != "path" {
		return "", false
	}
	for depth := len(js.scopes[site]); depth >= 0; depth-- {
		scope := js.scopes[site][:depth]
		start, stop := 0, len(js.tokens)
		if depth > 0 {
			open := scope[depth-1]
			start, stop = open+1, catchGroupEnd(js.tokens, open)
		}
		for i := start; i+2 < stop; i++ {
			if !slices.Equal(js.scopes[i], scope) || js.tokens[i+1].kind != name {
				continue
			}
			switch js.tokens[i].kind {
			case "let", "var":
				return "", false
			case "const":
				if i >= site || js.tokens[i+2].kind != "=" || !js.unambiguousPathConst(i+1, start, stop) {
					return "", false
				}
				// A for-loop initializer has a narrower scope than its
				// containing block; do not treat it as a block-local const.
				if i > 0 && js.tokens[i-1].kind == "(" {
					return "", false
				}
				for end := i + 3; end < site; end++ {
					if js.tokens[end].kind == ";" && slices.Equal(js.scopes[end], scope) {
						return js.pathname(js.tokens[i+3:end], i, household)
					}
				}
				return "", false
			}
		}
	}
	return "", false
}

func (js browserRouteSource) wrapperAt(site int) string {
	for _, open := range js.scopes[site] {
		// The wrappers are named function declarations, not callbacks.
		for i := open - 1; i >= 0; i-- {
			if js.tokens[i].kind == "(" && catchGroupEnd(js.tokens, i) == open-1 {
				if i >= 2 && js.tokens[i-2].kind == "function" && i+5 < open &&
					js.tokens[i+1].kind == "method" && js.tokens[i+2].kind == "," &&
					js.tokens[i+3].kind == "path" && js.tokens[i+4].kind == "," && js.tokens[i+5].kind == "body" {
					return js.tokens[i-1].kind
				}
				break
			}
		}
	}
	return ""
}

func (js browserRouteSource) forwards(site int, callee string, args [][]catchToken) bool {
	if js.text(args[0]) != "method" || js.text(args[1]) != "path" {
		return false
	}
	wrapper := js.wrapperAt(site)
	switch js.file {
	case "app/js/api.js", "static/js/api.js":
		return callee == "request" && (wrapper == "api" || wrapper == "publicApi")
	case "app/js/grownups.js":
		return callee == "api" && wrapper == "admin"
	case "static/js/household.js":
		return callee == "api" && wrapper == "adminRequest"
	}
	return false
}

func (js browserRouteSource) prefix() (string, error) {
	prefix := ""
	for i, tok := range js.tokens {
		if tok.kind != "fetch" || i+1 >= len(js.tokens) || js.tokens[i+1].kind != "(" {
			continue
		}
		args := js.args(i + 1)
		line, col := browserCatchLocation(js.src[:tok.start])
		if prefix != "" || js.wrapperAt(i) != "request" || len(args) != 2 || len(args[1]) < 4 ||
			args[1][0].kind != "{" || args[1][1].kind != "method" || args[1][2].kind != "," {
			return "", fmt.Errorf("%s:%d:%d: cannot resolve API fetch method/path forwarding", js.file, line, col)
		}
		var ok bool
		const marker = "${path}`"
		prefix, ok = strings.CutSuffix(strings.TrimPrefix(js.text(args[0]), "`"), marker)
		if !ok || !strings.HasPrefix(js.text(args[0]), "`/") || strings.ContainsAny(prefix, "$`?\\") {
			return "", fmt.Errorf("%s:%d:%d: cannot resolve API fetch prefix", js.file, line, col)
		}
	}
	if prefix == "" {
		return "", fmt.Errorf("%s: missing API fetch prefix", js.file)
	}
	return prefix, nil
}

func (js browserRouteSource) householdPrefix() (string, error) {
	for i := 0; i+12 < len(js.tokens); i++ {
		template := i + 8
		var head []string
		for _, tok := range js.tokens[i:template] {
			head = append(head, tok.kind)
		}
		if strings.Join(head, " ") != "const hpath = ( rest = literal )" || js.text(js.tokens[i+6:i+7]) != "''" || js.tokens[template].kind != "=>" {
			continue
		}
		for end := template + 1; end < len(js.tokens); end++ {
			if js.tokens[end].kind != ";" {
				continue
			}
			// Keep the helper tied to its source; only the ID and trailing
			// rest parameter may be interpolated here.
			text := js.text(js.tokens[template+1 : end])
			base, ok := strings.CutSuffix(text, "${store.household.id}${rest}`")
			if ok && len(base) > 3 && strings.HasPrefix(base, "`/") && strings.HasSuffix(base, "/") && browserRouteSegment.MatchString(base[2:len(base)-1]) {
				return base[1:] + routeID, nil
			}
			break
		}
	}
	return "", fmt.Errorf("%s: cannot resolve hpath definition", js.file)
}

// browserAPICall is one direct API call site: where it is, its source text,
// its split arguments and, when the method and path resolve, the route it
// names.
type browserAPICall struct {
	site             int // index of the callee token
	where            string
	text             string // the call's source, from its receiver (ctx.admin) to its closing paren
	args             [][]catchToken
	resolved         bool
	indirect         bool   // called through .call/.apply/.bind: never resolved, always reported
	method, pathname string // pathname has no query and no /api/v1 prefix
}

// calls lists the direct API calls of the source, skipping the forwarders
// (their callers are listed instead). The route and payload guards share it.
//
// A helper is read when it is called, plainly or optionally: helper(...),
// helper?.(...), recv.helper(...) and recv?.helper(...) (the receiver, as in
// ctx.admin, is part of the call's text). A call through .call, .apply or
// .bind shifts or hides the arguments, so it is listed as an indirect call
// that never resolves: both guards report it rather than skip it.
func (js browserRouteSource) calls(household string) []browserAPICall {
	var calls []browserAPICall
	for i, tok := range js.tokens {
		switch tok.kind {
		case "api", "publicApi", "admin", "adminRequest", "request":
		default:
			continue
		}
		if i > 0 && js.tokens[i-1].kind == "function" {
			continue
		}
		open, indirect := js.callOpen(i)
		if open < 0 {
			continue
		}
		line, col := browserCatchLocation(js.src[:tok.start])
		call := browserAPICall{site: i, where: fmt.Sprintf("%s:%d:%d: %s", js.file, line, col, tok.kind)}
		first := i
		switch {
		case i >= 2 && js.tokens[i-1].kind == "." && browserAPISelector.MatchString(js.tokens[i-2].kind):
			first = i - 2 // ctx.admin(...)
		case i >= 3 && js.tokens[i-1].kind == "." && js.tokens[i-2].kind == "?" && browserAPISelector.MatchString(js.tokens[i-3].kind):
			first = i - 3 // ctx?.admin(...)
		}
		if end := catchGroupEnd(js.tokens, open); end > i {
			call.text = js.src[js.tokens[first].start:js.tokens[end].end]
		} else {
			call.text = js.src[js.tokens[first].start:]
		}
		if indirect {
			call.indirect = true
			call.where += fmt.Sprintf(" (indirect call %s)", call.text)
			calls = append(calls, call)
			continue
		}
		call.args = js.args(open)
		if len(call.args) >= 2 {
			if js.forwards(i, tok.kind, call.args) {
				continue
			}
			method, methodOK := routeQuoted(js.text(call.args[0]))
			pathname, pathOK := js.pathname(call.args[1], i, household)
			if methodOK && pathOK && strings.HasPrefix(pathname, "/") {
				pathname, _, _ = strings.Cut(pathname, "?")
				call.method, call.pathname, call.resolved = method, pathname, true
			} else {
				call.where += fmt.Sprintf("(%s, %s)", js.text(call.args[0]), js.text(call.args[1]))
			}
		}
		calls = append(calls, call)
	}
	return calls
}

// callOpen finds the ( that calls the helper token at i: right after it, or
// after ?. for an optional call. indirect is true for helper.call(,
// helper.apply( and helper.bind( (and their optional forms), whose ( opens
// arguments that are not the helper's own. It returns -1 when the token is
// not called (an import, a shorthand property, a reference).
func (js browserRouteSource) callOpen(i int) (open int, indirect bool) {
	kind := func(j int) string {
		if j < len(js.tokens) {
			return js.tokens[j].kind
		}
		return ""
	}
	j := i + 1
	member := false
	switch {
	case kind(j) == "?" && kind(j+1) == ".":
		j += 2 // helper?.( or helper?.call(
		member = kind(j) != "("
	case kind(j) == ".":
		j++
		member = true
	}
	if !member {
		if kind(j) == "(" {
			return j, false
		}
		return -1, false
	}
	switch kind(j) {
	case "call", "apply", "bind":
		k := j + 1
		if kind(k) == "?" && kind(k+1) == "." {
			k += 2
		}
		if kind(k) == "(" {
			return k, true
		}
	}
	return -1, false
}

func (js browserRouteSource) violations(routes map[string]bool, prefix, household string) []string {
	var violations []string
	for _, call := range js.calls(household) {
		if call.resolved {
			if shape := call.method + " " + prefix + call.pathname; !routes[shape] {
				violations = append(violations, call.where+": NewRouter does not serve "+shape)
			}
			continue
		}
		violations = append(violations, call.where+": cannot resolve API method/path")
	}
	return violations
}

func TestBrowserRoutesRejectDrift(t *testing.T) {
	const getPending = "api('GET', `/households/${hid}/quests/pending`)"
	const router = `package http
func NewRouter() {
	api.Handle("GET /api/v1/households/{householdID}/quests/pending", handler)
	api.Handle("GET /api/v1/households/{householdID}/quests/{questID}", handler)
	api.Handle("POST /api/v1/auth/refresh", handler)
	api.Handle("POST /api/v1/households/{householdID}/quests/{questID}/done", handler)
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/reward-history", handler)
	api.HandleFunc("/api/", notFound)
	mux.Handle("/api/", noStore(apiRL.Middleware(api)))
}`
	const mount = `mux.Handle("/api/", noStore(apiRL.Middleware(api)))`
	for _, tc := range []struct{ name, replacement string }{
		{"renamed mount", `mux.Handle("/backend/", noStore(apiRL.Middleware(api)))`},
		{"removed mount", ""},
		{"wrong handler", `mux.Handle("/api/", noStore(other))`},
		{"method-specific mount", `mux.Handle("GET /api/", api)`},
		{"nested mount", `if dev { mux.Handle("/api/", api) }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep the refresh registration and inner API catch-all intact.
			src := strings.Replace(router, mount, tc.replacement, 1)
			_, err := routerRouteShapes([]byte(src))
			if err == nil || !strings.Contains(err.Error(), `must mount the API mux with mux.Handle("/api/",`) {
				t.Fatalf("got %v, want a diagnostic for the missing API mount", err)
			}
		})
	}
	tests := []struct {
		name, js, remove, want string
	}{
		{"valid", getPending, "", ""},
		{"method", strings.Replace(getPending, "GET", "PUT", 1), "", "does not serve PUT"},
		{"literal endpoint", strings.Replace(getPending, "pending", "pendng", 1), "", "does not serve GET"},
		{"removed route not masked by ID", getPending, `api.Handle("GET /api/v1/households/{householdID}/quests/pending", handler)`, "does not serve GET"},
		{"ID route", "api('GET', `/households/${hid}/quests/${q.id}`)", "", ""},
		{"redirect", strings.Replace(getPending, "pending", "./pending", 1), "", "does not serve GET"},
		{"unknown method", strings.Replace(getPending, "'GET'", "verb", 1), "", "cannot resolve"},
		{"unknown path", "api('GET', buildPath())", "", "cannot resolve"},
		{"refresh path", "request('POST', '/auth/refersh', {}, {})", "", "does not serve POST"},
		{"quest action", "act((body) => api('POST', `/households/${h.id}/quests/${q.id}/finish`, body))", "", "does not serve POST"},
		{"family read", "load(() => adminRequest('GET', `/households/${h.id}/family-members/${m.id}/rewards-history`))", "", "does not serve GET"},
		{"ctx hpath", "ctx.admin('GET', ctx.hpath('/quests/pending'))", "", ""},
		{"local alias", "function outer() { const base = `/households/${hid}/quests`; function inner() { api('GET', `${base}/pending`); } }", "", ""},
		{"unrelated alias", "function one() { const base = `/households/${hid}/quests`; } function two() { api('GET', `${base}/pending`); }", "", "cannot resolve"},
		{"function parameter", `const base = '/auth/refresh'; function load(base) { return request('POST', base); } load('/auth/refersh');`, "", "cannot resolve"},
		{"default parameter", `const base = '/auth/refresh'; function load(base = '/auth/refersh') { return request('POST', base); }`, "", "cannot resolve"},
		{"destructured parameter", `const base = '/auth/refresh'; function load({ value: base }) { return request('POST', base); }`, "", "cannot resolve"},
		{"arrow parameter", `const base = '/auth/refresh'; const load = base => request('POST', base);`, "", "cannot resolve"},
		{"rest parameter", `const base = '/auth/refresh'; const load = (...base) => request('POST', base);`, "", "cannot resolve"},
		{"method parameter", `const base = '/auth/refresh'; const loader = { load(base) { return request('POST', base); } };`, "", "cannot resolve"},
		{"catch binding", `const base = '/auth/refresh'; try {} catch (base) { request('POST', base); }`, "", "cannot resolve"},
		{"destructured declaration", `const base = '/auth/refresh'; { const [base] = ['/auth/refersh']; request('POST', base); }`, "", "cannot resolve"},
		{"multiple declarators", `const base = '/auth/refresh'; { let tmp, base = '/auth/refersh'; request('POST', base); }`, "", "cannot resolve"},
		{"hoisted var", `const base = '/auth/refresh'; function load() { if (ready) { var base = '/auth/refersh'; } request('POST', base); }`, "", "cannot resolve"},
		{"let binding", `const base = '/auth/refresh'; { let base = '/auth/refersh'; request('POST', base); }`, "", "cannot resolve"},
		{"function binding", `const base = '/auth/refresh'; { request('POST', base); function base() {} }`, "", "cannot resolve"},
		{"class binding", `const base = '/auth/refresh'; { class base {} request('POST', base); }`, "", "cannot resolve"},
		{"loop const out of scope", `for (const base = '/auth/refresh'; ready;) {} request('POST', base);`, "", "cannot resolve"},
		{"loop binding", `const base = '/auth/refresh'; for (const base of routes) { request('POST', base); }`, "", "cannot resolve"},
		{"unshadowed direct alias", `const base = '/auth/refresh'; function load(other) { return request('POST', base); }`, "", ""},
		{"nested query", "api('GET', `/households/${hid}/quests/pending?limit=100${offset ? `&offset=${offset}` : ''}`)", "", ""},
		{"expression after query", "api('GET', `/households/${hid}/quests/pending?limit=100` + `/extra`)", "", "cannot resolve"},
		{"query in alias", "const base = `/households/${hid}/quests/pending?limit=100`; api('GET', `${base}/extra`)", "", ""},
		{"literal placeholder", "api('GET', '/households/{id}/quests/{id}')", "", "cannot resolve"},
		// Optional and indirect calls of the helpers are read or reported, never skipped.
		{"optional call", "api?.('GET', `/households/${hid}/quests/pending`)", "", ""},
		{"optional call drift", "api?.('PUT', `/households/${hid}/quests/pending`)", "", "does not serve PUT"},
		{"optional publicApi drift", "publicApi?.('POST', '/auth/refersh', {})", "", "does not serve POST"},
		{"optional request drift", "request?.('POST', '/auth/refersh', {}, {})", "", "does not serve POST"},
		{"optional adminRequest drift", "adminRequest?.('PUT', `/households/${h.id}/quests/pending`)", "", "does not serve PUT"},
		{"optional admin drift", "admin?.('PUT', `/households/${hid}/quests/pending`)", "", "does not serve PUT"},
		{"optional ctx.admin drift", "ctx.admin?.('PUT', ctx.hpath('/quests/pending'))", "", "does not serve PUT"},
		{"optional receiver drift", "ctx?.admin('PUT', ctx.hpath('/quests/pending'))", "", "does not serve PUT"},
		{"call through .call", "api.call(null, 'GET', `/households/${hid}/quests/pending`)", "", "cannot resolve"},
		{"call through optional .call", "publicApi?.call(null, 'POST', '/auth/refresh')", "", "cannot resolve"},
		{"call through .apply", "admin.apply(null, args)", "", "cannot resolve"},
		{"call through .bind", "api.bind(null, 'GET')(`/households/${hid}/quests/pending`)", "", "cannot resolve"},
		{"uncalled reference", "const send = api; const helpers = { admin, request };", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			routerSrc := router
			if tc.remove != "" {
				routerSrc = strings.Replace(router, tc.remove, "", 1)
			}
			routes, err := routerRouteShapes([]byte(routerSrc))
			if err != nil {
				t.Fatal(err)
			}
			js := newBrowserRouteSource("example.js", tc.js)
			got := js.violations(routes, "/api/v1", "/households/{id}")
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)) {
				t.Fatalf("violations = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestBrowserRoutesWrapperForwarding(t *testing.T) {
	routes := map[string]bool{"POST /api/v1/auth/refresh": true}
	for _, tc := range []struct{ file, wrapper, inner string }{
		{"app/js/api.js", "api", "request"},
		{"app/js/api.js", "publicApi", "request"},
		{"app/js/grownups.js", "admin", "api"},
		{"static/js/api.js", "api", "request"},
		{"static/js/api.js", "publicApi", "request"},
		{"static/js/household.js", "adminRequest", "api"},
	} {
		t.Run(tc.file+"/"+tc.wrapper, func(t *testing.T) {
			forward := fmt.Sprintf("function %s(method, path, body) { return %s(method, path, body); }\n", tc.wrapper, tc.inner)
			for _, c := range []struct{ args, want string }{
				{"'POST', '/auth/refresh', body", ""},
				{"'PUT', '/auth/refresh', body", "NewRouter does not serve PUT /api/v1/auth/refresh"},
				{"'POST', path, body", "cannot resolve API method/path"},
			} {
				src := newBrowserRouteSource(tc.file, forward+tc.wrapper+"("+c.args+");")
				got := src.violations(routes, "/api/v1", "")
				if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
					t.Errorf("%s(%s): got %v, want %q", tc.wrapper, c.args, got, c.want)
				}
			}
		})
	}
}

func TestBrowserRoutesMatchNewRouter(t *testing.T) {
	src, err := os.ReadFile("../internal/http/router.go")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routerRouteShapes(src)
	if err != nil {
		t.Fatal(err)
	}
	read := func(file string) browserRouteSource {
		t.Helper()
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return newBrowserRouteSource(file, string(src))
	}
	household, err := read("app/js/grownups.js").householdPrefix()
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"app/js", "static/js"} {
		t.Run(root, func(t *testing.T) {
			prefix, err := read(path.Join(root, "api.js")).prefix()
			if err != nil {
				t.Fatal(err)
			}
			problems, err := browserRouteViolationsInFS(os.DirFS("."), root, routes, prefix, household)
			if err != nil {
				t.Fatal(err)
			}
			for _, violation := range problems {
				t.Error(violation)
			}
		})
	}
}

// browserRouteViolationsInFS reads every file under root that is served as
// JavaScript (nested folders and .mjs included) and returns the API calls whose
// method and path the router does not serve, each under its path from fsys.
func browserRouteViolationsInFS(fsys fs.FS, root string, routes map[string]bool, prefix, household string) ([]string, error) {
	files, err := servedJSFiles(fsys, root)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	var out []string
	for _, name := range names {
		out = append(out, newBrowserRouteSource(name, files[name]).violations(routes, prefix, household)...)
	}
	return out, nil
}

func TestBrowserRouteViolationsServedAsJS(t *testing.T) {
	routes := map[string]bool{"GET /api/v1/ping": true}
	fsys := fstest.MapFS{
		"app/js/ok.js":            {Data: []byte("api('GET', '/ping');")},
		"app/js/deep/er/bad.mjs":  {Data: []byte("api('GET', '/nowhere');")},
		"app/js/deep/er/bad.txt":  {Data: []byte("api('GET', '/nowhere');")},
		"app/js/deep/er/bad.json": {Data: []byte("api('GET', '/nowhere');")},
		// The generated contract is read like any module (claim 3.6).
		"app/js/contract.gen.js": {Data: []byte("api('GET', '/gen-nowhere');")},
	}
	got, err := browserRouteViolationsInFS(fsys, "app/js", routes, "/api/v1", "/households/{id}")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		!strings.Contains(got[0], "app/js/contract.gen.js") || !strings.Contains(got[0], "gen-nowhere") ||
		!strings.Contains(got[1], "app/js/deep/er/bad.mjs") {
		t.Errorf("violations = %v, want one naming app/js/contract.gen.js and one naming app/js/deep/er/bad.mjs", got)
	}
}
