package archtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const pagingApp = "github.com/softsrv/chorus/internal/app"
const pagingHandlers = "github.com/softsrv/chorus/internal/http/handlers"

// Only these five decisions are in scope. The blocks pin the actual producer
// and consumer together: an owner call alone could be dead or just a decoy.
// Pin whole statements (ignoring formatting/comments), not file text. Reject
// any use of the paging locals outside their pinned blocks.
var pagingSites = []struct {
	file, receiver, name string
	locals, owner        string
	block                string
}{
	{"json.go", "", "historyPage", "r l o limit offset", "DefaultPageSize ClampHistoryPage", `
		l, err := queryInt(r, "limit", app.DefaultPageSize)
		if err != nil { return 0, 0, err }
		o, err := queryInt(r, "offset", 0)
		if err != nil { return 0, 0, err }
		limit, offset = app.ClampHistoryPage(l, o)
		return limit, offset, nil
	`},
	{"family_service.go", "FamilyService", "PointsHistory", "limit offset pageLimit pageOffset", "historyServicePage", `
		pageLimit, pageOffset := historyServicePage(limit, offset)
		rows, err := s.q.ListMemberPointsAwards(ctx, db.ListMemberPointsAwardsParams{
			HouseholdID: householdID, MemberID: memberID, Limit: pageLimit, Offset: pageOffset,
		})
	`},
	{"reward_service.go", "RewardService", "RewardHistory", "limit offset pageLimit pageOffset", "historyServicePage", `
		pageLimit, pageOffset := historyServicePage(limit, offset)
		rows, err := s.q.ListMemberRewardHistory(ctx, db.ListMemberRewardHistoryParams{
			HouseholdID: householdID, MemberID: memberID, Limit: pageLimit, Offset: pageOffset,
		})
	`},
	{"quests.go", "QuestHandler", "List", "r p quests more next", "DefaultPageSize", `
		hid, ok := pathUUID(w, r, "householdID")
		if !ok {
			return
		}
		var p app.QuestPage
		var err error
		if p.Limit, err = queryInt(r, "limit", app.DefaultPageSize); err != nil {
			writeError(w, r, err)
			return
		}
		if p.Offset, err = queryInt(r, "offset", 0); err != nil {
			writeError(w, r, err)
			return
		}
		quests, more, err := h.svc.List(r.Context(), currentUser(r), hid, p)
		if err != nil {
			writeError(w, r, err)
			return
		}
		resp := questListResponse{Items: mapSlice(quests, toQuest)}
		if more {
			next := p.Offset + len(quests)
			resp.NextOffset = &next
		}
		respond.JSON(r.Context(), w, http.StatusOK, resp)
	`},
	{"quest_service.go", "QuestService", "List", "p v rows quests", "MaxPageSize", `
		var v validator
		if p.Limit < 1 || p.Limit > MaxPageSize {
			v.fail("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
		}
		if p.Offset < 0 {
			v.fail("offset", "must not be negative")
		} else if p.Offset > math.MaxInt32-MaxPageSize {
			v.fail("offset", "is too large")
		}
		if err := v.err(); err != nil {
			return nil, false, err
		}
		rows, err := s.q.ListHouseholdQuests(ctx, db.ListHouseholdQuestsParams{
			HouseholdID: householdID, RowLimit: int32(p.Limit + 1), RowOffset: int32(p.Offset),
		})
		if err != nil {
			return nil, false, fmt.Errorf("list quests: %w", err)
		}
		quests := make([]QuestView, len(rows))
		for i, r := range rows {
			quests[i] = viewOfListRow(r)
		}
		if len(quests) > p.Limit {
			quests = quests[:p.Limit]
			if err := decorate(ctx, s.q, householdID, quests); err != nil {
				return nil, false, err
			}
			return quests, true, nil
		}
		if err := decorate(ctx, s.q, householdID, quests); err != nil {
			return nil, false, err
		}
		return quests, false, nil
	`},
}

// Use the toolchain's own file selection and export data for real dependencies
// (including package-level aliases). No extra Go dependency or build step.
func pagingPackages(t *testing.T) (types.Importer, map[string][]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "list", "-export", "-deps", "-json", pagingApp, pagingHandlers)
	buf, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list paging packages: %v\n%s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	exports := map[string]string{}
	sources := map[string][]string{}
	dec := json.NewDecoder(bytes.NewReader(buf))
	for dec.More() {
		var p struct {
			ImportPath, Dir, Export string
			GoFiles                 []string
		}
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		if p.ImportPath == pagingApp || p.ImportPath == pagingHandlers {
			for _, file := range p.GoFiles {
				sources[p.ImportPath] = append(sources[p.ImportPath], filepath.Join(p.Dir, file))
			}
		}
	}
	return importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	}), sources
}

func pagingCheck(t *testing.T, path string, files []string, importer types.Importer, mutate func(string, string) string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, filename := range files {
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, filename, mutate(filepath.Base(filename), string(data)), parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}}
	cfg := types.Config{Importer: importer}
	pkg, err := cfg.Check(path, fset, parsed, info)
	if err != nil {
		t.Fatal(err)
	}
	owner := pkg
	if path != pagingApp {
		owner, err = importer.Import(pagingApp)
		if err != nil {
			t.Fatal(err)
		}
	}
	var sizes []constant.Value
	for _, name := range []string{"DefaultPageSize", "MaxPageSize"} {
		c, ok := owner.Scope().Lookup(name).(*types.Const)
		if !ok {
			t.Fatalf("app.%s is not a constant", name)
		}
		sizes = append(sizes, c.Val())
	}
	var problems []string
	for i, site := range pagingSites {
		if (path == pagingHandlers) != (site.file == "json.go" || site.file == "quests.go") {
			continue
		}
		body := pagingBody(fset, parsed, site.file, site.receiver, site.name)
		label := site.file + ":" + site.name
		if body == nil || !pagingWired(t, body, info, owner, i) {
			problems = append(problems, label+": paging operands must be wired to the app policy")
		}
		if body == nil {
			continue
		}
		for n := range ast.Preorder(body) {
			expr, ok := n.(ast.Expr)
			if !ok {
				continue
			}
			val := info.Types[expr].Value
			if val == nil || (val.Kind() != constant.Int && val.Kind() != constant.Float && val.Kind() != constant.Complex) {
				continue
			}
			obj := pagingObject(info, expr)
			if obj == owner.Scope().Lookup("DefaultPageSize") || obj == owner.Scope().Lookup("MaxPageSize") {
				continue
			}
			for _, size := range sizes {
				if constant.Compare(val, token.EQL, size) {
					problems = append(problems, fmt.Sprintf("%s:%d: copied page size %s", label, fset.Position(expr.Pos()).Line, val))
					break
				}
			}
		}
	}
	return problems
}

func pagingBody(fset *token.FileSet, files []*ast.File, file, receiver, name string) *ast.BlockStmt {
	for _, f := range files {
		if filepath.Base(fset.PositionFor(f.Pos(), false).Filename) != file {
			continue
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
				if fn.Recv == nil && receiver == "" {
					return fn.Body
				}
				if fn.Recv != nil && types.ExprString(fn.Recv.List[0].Type) == "*"+receiver {
					return fn.Body
				}
			}
		}
	}
	return nil
}

func pagingObject(info *types.Info, e ast.Expr) types.Object {
	switch n := ast.Unparen(e).(type) {
	case *ast.Ident:
		return info.Uses[n]
	case *ast.SelectorExpr:
		return info.Uses[n.Sel]
	}
	return nil
}

// The printer without source positions ignores formatting and comments. Its
// structural output is independent of source line breaks and available to both
// production and fixture scans.
func pagingShape(t *testing.T, stmt ast.Stmt) string {
	t.Helper()
	var out bytes.Buffer
	if err := printer.Fprint(&out, token.NewFileSet(), stmt); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func pagingWired(t *testing.T, body *ast.BlockStmt, info *types.Info, owner *types.Package, index int) bool {
	t.Helper()
	site := pagingSites[index]
	template, err := parser.ParseFile(token.NewFileSet(), "paging.go", "package fixture; func f(){"+site.block+"}", parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var want *ast.BlockStmt
	for _, d := range template.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			want = fn.Body
		}
	}
	if want == nil {
		t.Fatal("missing paging template body")
	}
	shapes := make([]string, len(body.List))
	for i, stmt := range body.List {
		shapes[i] = pagingShape(t, stmt)
	}
	for start := 0; start+len(want.List) <= len(shapes); start++ {
		matched := true
		for j, stmt := range want.List {
			if shapes[start+j] != pagingShape(t, stmt) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		// The handler templates already include the complete bodies; keep
		// a new early success return from bypassing their pinned operands.
		if (site.file == "json.go" || site.file == "quests.go") && len(shapes) != len(want.List) {
			return false
		}
		lo, hi := body.List[start].Pos(), body.List[start+len(want.List)-1].End()
		// Resolve each tracked name at its use, including a same-spelled
		// local shadowing an owner function or constant.
		owners := strings.Fields(site.owner)
		locals := strings.Fields(site.locals)
		seen := map[string]bool{}
		for n := range ast.Preorder(body) {
			id, ok := n.(*ast.Ident)
			if !ok {
				continue
			}
			if id.Pos() >= lo && id.Pos() < hi && slices.Contains(owners, id.Name) {
				if obj := owner.Scope().Lookup(id.Name); obj == nil || info.Uses[id] != obj {
					return false
				}
				seen[id.Name] = true
			}
			if (id.Pos() < lo || id.Pos() >= hi) && slices.Contains(locals, id.Name) {
				return false
			}
		}
		return len(seen) == len(owners)
	}
	return false
}

func TestPagingPolicyOwnership(t *testing.T) {
	imp, files := pagingPackages(t)
	for _, path := range []string{pagingApp, pagingHandlers} {
		for _, p := range pagingCheck(t, path, files[path], imp, func(_, source string) string { return source }) {
			t.Error(p)
		}
	}
	for _, tc := range []struct {
		name, path, file, before, after, want string
	}{
		{"history default expression", pagingHandlers, "json.go", `queryInt(r, "limit", app.DefaultPageSize)`, `queryInt(r, "limit", 25*2)`, "copied page size"},
		{"points ignores normalized offset", pagingApp, "family_service.go", `Offset:      pageOffset,`, `Offset:      pageOffset-pageOffset,`, "paging operands"},
		{"reward copies cap", pagingApp, "reward_service.go", `Limit:       pageLimit,`, `Limit:       min(pageLimit, 100),`, "copied page size"},
		{"quest handler alias", pagingHandlers, "quests.go", `var p app.QuestPage`, "const other = app.DefaultPageSize\n\t_ = other\n\tvar p app.QuestPage", "copied page size"},
		{"quest service wrong cap with decoy", pagingApp, "quest_service.go", `p.Limit > MaxPageSize`, `p.Limit > MaxPageSize-1`, "paging operands"},
		{"points shadowed owner", pagingApp, "family_service.go", `pageLimit, pageOffset := historyServicePage(limit, offset)`, "historyServicePage := func(l, o int32) (int32, int32) { return l, o }\n\tpageLimit, pageOffset := historyServicePage(limit, offset)", "paging operands"},
		{"quest handler rewrites parsed limit", pagingHandlers, "quests.go", `quests, more, err := h.svc.List`, "p.Limit = 1\n\tquests, more, err := h.svc.List", "paging operands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := pagingCheck(t, tc.path, files[tc.path], imp, func(file, source string) string {
				if file != tc.file {
					return source
				}
				if strings.Count(source, tc.before) != 1 {
					t.Fatalf("fixture %q must match exactly once in %s", tc.before, file)
				}
				return strings.Replace(source, tc.before, tc.after, 1)
			})
			if !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.HasPrefix(problem, tc.file+":") && strings.Contains(problem, tc.want)
			}) {
				t.Errorf("wanted %q in %s, got %v", tc.want, tc.file, problems)
			}
		})
	}
}
