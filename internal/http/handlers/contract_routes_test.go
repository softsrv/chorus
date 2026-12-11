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
	"strings"
	"testing"
	"testing/fstest"
)

// routeTypes declares one /api/v1 route's wire types: the body it decodes
// (nil when it reads none) and the body it answers with (nil for a 204).
// Pattern is the router's own, minus the /api/v1 prefix.
//
// The error envelope (respond.ErrorBody) is the answer of every route on
// failure and is not repeated per route; it is published through API_FIELDS.
type routeTypes struct {
	Pattern  string
	Request  reflect.Type
	Response reflect.Type
}

const apiPrefix = "/api/v1"

func ty[T any]() reflect.Type { return reflect.TypeFor[T]() }

// apiRouteTable is the one owner of which wire types each route reads and
// writes. TestRouterRoutesAreDeclared keeps it equal to router.go's routes,
// and TestHandlersDecodeNamedRequestTypes keeps handlers from decoding a type
// it does not name.
var apiRouteTable = []routeTypes{
	{"POST /auth/register", ty[registerRequest](), ty[messageResponse]()},
	{"POST /auth/login", ty[loginRequest](), ty[tokenJSON]()},
	{"POST /auth/refresh", ty[refreshRequest](), ty[tokenJSON]()},
	{"POST /auth/verify-email", ty[verifyEmailRequest](), ty[tokenJSON]()},
	{"POST /auth/forgot-password", ty[forgotPasswordRequest](), ty[messageResponse]()},
	{"POST /auth/reset-password", ty[resetPasswordRequest](), nil},
	{"POST /auth/logout", nil, nil},
	{"GET /auth/config", nil, ty[authConfigJSON]()},
	{"POST /auth/google", ty[googleSignInRequest](), ty[tokenJSON]()},

	{"GET /me", nil, ty[userJSON]()},
	{"DELETE /me", ty[deleteAccountRequest](), nil},
	{"POST /me/resend-verification", nil, ty[messageResponse]()},
	{"PUT /me", ty[updateProfileRequest](), ty[userJSON]()},
	{"POST /me/password", ty[changePasswordRequest](), nil},
	{"GET /me/sessions", nil, ty[listResponse[sessionJSON]]()},
	{"DELETE /me/sessions/{id}", nil, nil},
	{"GET /me/google-calendar", nil, ty[calendarStatusResponse]()},
	{"POST /me/google-calendar/connect", ty[calendarConnectRequest](), ty[calendarStatusResponse]()},
	{"DELETE /me/google-calendar", nil, ty[calendarStatusResponse]()},
	{"GET /me/google-calendar/calendars", nil, ty[myCalendarsResponse]()},

	{"GET /households", nil, ty[listResponse[householdJSON]]()},
	{"POST /households", ty[householdRequest](), ty[householdJSON]()},
	{"GET /households/{householdID}", nil, ty[householdJSON]()},
	{"PUT /households/{householdID}", ty[householdRequest](), ty[householdJSON]()},
	{"DELETE /households/{householdID}", nil, nil},

	{"GET /households/{householdID}/family-members", nil, ty[listResponse[memberResponse]]()},
	{"POST /households/{householdID}/family-members", ty[createMemberRequest](), ty[memberResponse]()},
	{"GET /households/{householdID}/family-members/birthdays", nil, ty[listResponse[birthdayJSON]]()},
	{"GET /households/{householdID}/family-members/{memberID}", nil, ty[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}", ty[renameMemberRequest](), ty[memberResponse]()},
	{"DELETE /households/{householdID}/family-members/{memberID}", nil, nil},
	{"PUT /households/{householdID}/family-members/{memberID}/pin", ty[setMemberPinRequest](), ty[memberResponse]()},
	{"DELETE /households/{householdID}/family-members/{memberID}/pin", nil, ty[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}/avatar", ty[setAvatarRequest](), ty[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}/birthday", ty[setBirthdayRequest](), ty[birthdayJSON]()},
	{"POST /households/{householdID}/family-members/{memberID}/verify", ty[verifyMemberPinRequest](), ty[memberResponse]()},
	{"GET /households/{householdID}/family-members/{memberID}/points-history", nil, ty[listResponse[pointsAwardJSON]]()},
	{"POST /households/{householdID}/family-members/{memberID}/points-adjustments", ty[pointsAdjustmentRequest](), ty[memberResponse]()},
	{"GET /households/{householdID}/admin-pin", nil, ty[adminPinStatusResponse]()},
	{"PUT /households/{householdID}/admin-pin", ty[adminPinRequest](), ty[adminPinStatusResponse]()},
	{"DELETE /households/{householdID}/admin-pin", nil, nil},
	{"POST /households/{householdID}/admin-pin/verify", ty[adminPinRequest](), ty[emptyBody]()},

	{"GET /quest-library", nil, ty[listResponse[libraryQuestJSON]]()},
	{"GET /households/{householdID}/quests", nil, ty[questListResponse]()},
	{"POST /households/{householdID}/quests", ty[questRequest](), ty[questJSON]()},
	{"POST /households/{householdID}/quests/from-library", ty[fromLibraryRequest](), ty[questJSON]()},
	{"GET /households/{householdID}/quests/pending", nil, ty[listResponse[pendingCompletionJSON]]()},
	{"GET /households/{householdID}/quests/{questID}", nil, ty[questJSON]()},
	{"PUT /households/{householdID}/quests/{questID}", ty[questRequest](), ty[questJSON]()},
	{"DELETE /households/{householdID}/quests/{questID}", nil, nil},
	{"POST /households/{householdID}/quests/{questID}/accept", ty[questActionRequest](), ty[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/abandon", ty[questActionRequest](), ty[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/done", ty[questActionRequest](), ty[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/share", ty[shareRequest](), ty[questJSON]()},
	{"POST /households/{householdID}/quest-completions/{completionID}/approve", ty[emptyBody](), ty[approveResponse]()},
	{"POST /households/{householdID}/quest-completions/{completionID}/reject", ty[emptyBody](), ty[completionResponse]()},
	{"GET /households/{householdID}/word-of-the-day", nil, ty[wordOfTheDayJSON]()},
	{"PUT /households/{householdID}/word-of-the-day", ty[wordOfTheDayRequest](), ty[wordOfTheDayJSON]()},
	{"POST /households/{householdID}/quest-schedules", ty[questScheduleRequest](), ty[questScheduleJSON]()},
	{"GET /households/{householdID}/quest-schedules", nil, ty[listResponse[questScheduleJSON]]()},
	{"DELETE /households/{householdID}/quest-schedules/{scheduleID}", nil, nil},
	{"POST /households/{householdID}/vacations", ty[vacationRequest](), ty[vacationJSON]()},
	{"GET /households/{householdID}/vacations", nil, ty[listResponse[vacationJSON]]()},
	{"DELETE /households/{householdID}/vacations/{vacationID}", nil, nil},
	{"GET /households/{householdID}/family-members/{memberID}/upcoming-quests", nil, ty[listResponse[upcomingQuestJSON]]()},

	{"GET /reward-library", nil, ty[listResponse[libraryRewardJSON]]()},
	{"GET /households/{householdID}/rewards", nil, ty[listResponse[rewardJSON]]()},
	{"POST /households/{householdID}/rewards", ty[rewardRequest](), ty[rewardJSON]()},
	{"POST /households/{householdID}/rewards/from-library", ty[fromLibraryRequest](), ty[rewardJSON]()},
	{"GET /households/{householdID}/rewards/{rewardID}", nil, ty[rewardJSON]()},
	{"PUT /households/{householdID}/rewards/{rewardID}", ty[rewardRequest](), ty[rewardJSON]()},
	{"DELETE /households/{householdID}/rewards/{rewardID}", nil, nil},
	{"POST /households/{householdID}/rewards/{rewardID}/redeem", ty[questActionRequest](), ty[rewardRedemptionJSON]()},
	{"GET /households/{householdID}/family-members/{memberID}/reward-redemptions/pending", nil, ty[listResponse[rewardRedemptionJSON]]()},
	{"GET /households/{householdID}/family-members/{memberID}/reward-history", nil, ty[listResponse[rewardRedemptionJSON]]()},
	{"GET /households/{householdID}/reward-redemptions/pending", nil, ty[listResponse[pendingRedemptionJSON]]()},
	{"POST /households/{householdID}/reward-redemptions/{redemptionID}/approve", ty[emptyBody](), ty[approveRedemptionResponse]()},
	{"POST /households/{householdID}/reward-redemptions/{redemptionID}/reject", ty[emptyBody](), ty[redemptionResponse]()},

	{"GET /households/{householdID}/combos", nil, ty[listResponse[comboJSON]]()},
	{"POST /households/{householdID}/combos", ty[comboRequest](), ty[comboJSON]()},
	{"GET /households/{householdID}/combos/{comboID}", nil, ty[comboJSON]()},
	{"PUT /households/{householdID}/combos/{comboID}", ty[comboRequest](), ty[comboJSON]()},
	{"DELETE /households/{householdID}/combos/{comboID}", nil, nil},

	{"GET /households/{householdID}/calendar", nil, ty[householdCalendarJSON]()},
	{"PUT /households/{householdID}/calendar", ty[setCalendarRequest](), ty[householdCalendarJSON]()},
	{"DELETE /households/{householdID}/calendar", nil, nil},
	{"GET /households/{householdID}/events", nil, ty[householdEntriesResponse]()},
	{"PUT /households/{householdID}/calendar/entries/{eventID}/tags", ty[setTagsRequest](), ty[taggedEntryJSON]()},
}

// renderAPIRoutes publishes the table as the API_ROUTES and API_TYPES
// exports: one line per route and one per named struct, both sorted. A route
// names its types as @Name references into API_TYPES, or null for no body.
func renderAPIRoutes(table []routeTypes) ([]byte, error) {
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

// routerAPIPatterns reads the /api/v1 registrations of router.go's NewRouter
// as "METHOD /path" with the prefix removed, through the closed-world reader
// (readNewRouter): any use of a mux it cannot account for, or an API mux
// pattern apiMuxRoute cannot classify, is an error rather than a skip.
func routerAPIPatterns(src []byte, sliceValues map[string][]string) (map[string]bool, error) {
	regs, err := readNewRouter(src, sliceValues)
	if err != nil {
		return nil, err
	}
	patterns := make(map[string]bool)
	for _, reg := range regs {
		if !reg.onAPI {
			continue
		}
		route, fallback, classifyErr := apiMuxRoute(reg.pattern)
		switch {
		case classifyErr != nil:
			return nil, fmt.Errorf("NewRouter: %w", classifyErr)
		case !fallback:
			patterns[route] = true
		}
	}
	if len(patterns) == 0 {
		return nil, fmt.Errorf("no %s routes found in NewRouter", apiPrefix)
	}
	return patterns, nil
}

func tablePatterns(table []routeTypes) map[string]bool {
	set := make(map[string]bool, len(table))
	for _, route := range table {
		set[route.Pattern] = true
	}
	return set
}

func TestRouterRoutesAreDeclared(t *testing.T) {
	src, err := os.ReadFile("../router.go")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := routerAPIPatterns(src, routerSliceValues(t))
	if err != nil {
		t.Fatal(err)
	}
	declared := tablePatterns(apiRouteTable)
	if len(declared) != len(apiRouteTable) {
		t.Fatalf("the route table declares %d routes but %d distinct patterns", len(apiRouteTable), len(declared))
	}
	for _, pattern := range slices.Sorted(maps.Keys(routes)) {
		if !declared[pattern] {
			t.Errorf("router.go registers %q, which the route table does not declare", pattern)
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(declared)) {
		if !routes[pattern] {
			t.Errorf("the route table declares %q, which router.go does not register", pattern)
		}
	}
}

// routerFixture wraps registrations in a NewRouter that builds and mounts
// the api mux the way router.go does, as the closed-world reader requires.
func routerFixture(body string) string {
	return "package http\nfunc NewRouter() http.Handler {\n api := http.NewServeMux()\n mux := http.NewServeMux()\n mux.Handle(\"/api/\", noStore(api))\n" + body + "\n return mux\n}\n"
}

func TestRouterAPIPatterns(t *testing.T) {
	ok := routerFixture(`
	api.Handle("GET /api/v1/a/{id}", x)
	api.HandleFunc("POST /api/v1/b", y)
	api.HandleFunc("/api/", z)
	other.Handle("GET /skipped", x)
	for _, p := range []string{"/{$}", "/verify-email"} { mux.HandleFunc("GET "+p, page) }`)
	got, err := routerAPIPatterns([]byte(ok), nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"GET /a/{id}": true, "POST /b": true}; !maps.Equal(got, want) {
		t.Fatalf("patterns = %v, want %v", got, want)
	}
	for label, tc := range map[string]struct{ src, want string }{
		"computed pattern": {routerFixture(`api.Handle(prefix+"GET /api/v1/a", x)`), "not a string literal"},
		"no routes":        {routerFixture(``), "no /api/v1 routes"},
		// An undeclared methodless endpoint on the API mux is a live route.
		"methodless api route": {routerFixture(`
	api.Handle("GET /api/v1/a", x)
	api.HandleFunc("/api/v1/auth/features", googleH.AuthConfig)`), `"/api/v1/auth/features" has no method`},
		"methodless subtree":                    {routerFixture(`api.Handle("GET /api/v1/a", x); api.Handle("/api/v1/", x)`), "has no method"},
		"path outside /api/v1":                  {routerFixture(`api.Handle("GET /api/v1/a", x); api.Handle("GET /api/v2/a", x)`), "is not \"METHOD /api/v1/...\""},
		"host pattern":                          {routerFixture(`api.Handle("GET /api/v1/a", x); api.Handle("GET example.com/api/v1/a", x)`), "is not \"METHOD /api/v1/...\""},
		"lowercase method":                      {routerFixture(`api.Handle("GET /api/v1/a", x); api.Handle("get /api/v1/b", x)`), "is not \"METHOD /api/v1/...\""},
		"api route on the outer mux":            {routerFixture(`api.Handle("GET /api/v1/a", x); mux.HandleFunc("GET /api/v1/b", y)`), "outside the api mux"},
		"methodless api route on the outer mux": {routerFixture(`api.Handle("GET /api/v1/a", x); mux.Handle("/api/v1/b", y)`), "outside the api mux"},
		// The finding's case: a method value registers a live API route.
		"method-value alias of the api mux": {routerFixture(`
	api.Handle("GET /api/v1/a", x)
	public := api.HandleFunc
	public("GET /api/v1/auth/features", googleH.AuthConfig)`), "uses the mux api other than"},
		"computed outer pattern under /api/": {routerFixture(`
	api.Handle("GET /api/v1/a", x)
	for _, p := range []string{"/health", "/api/v1/b"} { mux.HandleFunc("GET "+p, page) }`), "outside the api mux"},
		"computed outer pattern of unknown values": {routerFixture(`
	api.Handle("GET /api/v1/a", x)
	for _, p := range pages { mux.HandleFunc("GET "+p, page) }`), "cannot be shown to stay outside /api"},
	} {
		_, err := routerAPIPatterns([]byte(tc.src), nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one containing %q", label, err, tc.want)
		}
	}
}

func TestAPIRouteTableRenders(t *testing.T) {
	out, err := renderAPIRoutes(apiRouteTable)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		`"POST /households/{householdID}/quests": {"request":"@questRequest","response":"@questJSON"},`,
		`"DELETE /households/{householdID}": {"request":null,"response":null},`,
		`"listResponse[questScheduleJSON]": {"items":"[@questScheduleJSON]"},`,
		`"emptyBody": {},`,
		`"cost":"raw"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("rendered routes lack %s", want)
		}
	}
	if strings.Count(text, "\n") > 400 {
		t.Errorf("the routes render to %d lines; one line per route and type is expected", strings.Count(text, "\n"))
	}
}

func TestRenderAPIRoutesRefusals(t *testing.T) {
	type badRequest struct {
		Fields map[string]string `json:"fields"`
	}
	for label, table := range map[string][]routeTypes{
		"duplicate route": {{"GET /a", nil, nil}, {"GET /a", nil, nil}},
		"unmappable type": {{"POST /a", ty[badRequest](), nil}},
		"non-struct type": {{"GET /a", nil, ty[int]()}},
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
		out, err := renderAPIRoutes([]routeTypes{{"POST /a", typ, typ}})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	type body struct {
		Name string `json:"name"`
	}
	before := render(ty[body]())
	func() {
		type body struct {
			Name string `json:"name"`
			Age  int    `json:"age"`
		}
		if render(ty[body]()) == before {
			t.Error("adding a field did not change the rendered contract")
		}
	}()
	func() {
		type body struct {
			Name int `json:"name"`
		}
		if render(ty[body]()) == before {
			t.Error("retyping a field did not change the rendered contract")
		}
	}()
	func() {
		type body struct {
			Name string `json:"title"`
		}
		if render(ty[body]()) == before {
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
		direct := make(map[*ast.Ident]bool) // identifiers used as the function of a call
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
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
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewDecoder" && !inParseJSON {
					report(n.Pos(), "%s builds its own decoder; decode request bodies with parseJSON", fn.Name.Name)
				}
			case *ast.SelectorExpr:
				if n.Sel.Name == "Body" && !inParseJSON {
					report(n.Pos(), "%s reads a request body; only parseJSON may", fn.Name.Name)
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
			return true
		})
	}
	return decoded, problems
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

// boundTypeNames lists the names in a type expression that bound binds, so
// the expression may not mean the package-level type it spells. A package
// qualifier counts (a local respond or uuid); the name after it does not.
func boundTypeNames(expr ast.Expr, bound map[string]bool) []string {
	var shadowed []string
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && bound[id.Name] {
				shadowed = append(shadowed, id.Name)
			}
			return false
		case *ast.Ident:
			if bound[n.Name] {
				shadowed = append(shadowed, n.Name)
			}
		}
		return true
	})
	return shadowed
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
var handlersPkg = reflect.TypeFor[routeTypes]().PkgPath()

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
func requestTypeNames(table []routeTypes) (map[string]bool, []string) {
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
	names, problems := requestTypeNames([]routeTypes{{"POST /a", ty[loginRequest](), nil}, {"POST /b", ty[listResponse[questJSON]](), nil}})
	if len(problems) != 0 || !names["loginRequest"] || !names["listResponse[questJSON]"] {
		t.Fatalf("names = %v, problems = %v", names, problems)
	}
	for label, typ := range map[string]reflect.Type{
		"another package's type": ty[fstest.MapFile](),
		"unnamed type":           ty[struct{ A int }](),
		"pointer":                ty[*loginRequest](),
	} {
		if _, problems := requestTypeNames([]routeTypes{{"POST /a", typ, nil}}); len(problems) != 1 || !strings.Contains(problems[0], "not a named type declared in package handlers") {
			t.Errorf("%s: problems = %v, want one refusing it", label, problems)
		}
	}
	// A function-local test type is declared in this package; its source name
	// is its own, and boundBy refuses the handler-side twin.
	if name, err := sourceTypeName(ty[goodRequest]()); err != nil || name != "goodRequest" {
		t.Errorf("sourceTypeName = %q, %v", name, err)
	}
	if name, err := sourceTypeName(ty[listResponse[fstest.MapFile]]()); err != nil || name != "listResponse[fstest.MapFile]" {
		t.Errorf("a foreign type argument keeps its qualifier: %q, %v", name, err)
	}
}

func TestHandlersDecodeNamedRequestTypes(t *testing.T) {
	requests, tableProblems := requestTypeNames(apiRouteTable)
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
		{"json.go forwards dst", map[string]string{"json.go": header + `func decodeJSON(w, r, dst any) bool { return parseJSON(r, dst) == nil }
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
		{"own decoder", map[string]string{"a.go": header + `func h() { json.NewDecoder(in) }`}, nil, "builds its own decoder"},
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
