package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// A record identifies one launch by file, enclosing declaration (including the
// receiver for methods), and printed statement. Two identical launches in the
// same declaration are ambiguous, not two uses of one approval.
type asyncLaunchKey struct {
	file, scope, statement string
}

type asyncLaunchOwner struct {
	asyncLaunchKey
	reason string
}

// Add a record only after identifying who reports or receives the failure, or
// why the task has no fallible work. Shutdown and draining are not observers.
var asyncLaunchOwners = []asyncLaunchOwner{
	{asyncLaunchKey{"cmd/app/main.go", "main", "go app.RunTokenCleanup(cleanupCtx, queries)"},
		"The token cleanup worker logs database failures from its cleanup pass; main cancels cleanupCtx at shutdown."},
	{asyncLaunchKey{"cmd/app/main.go", "main", "go app.RunQuestExpiry(cleanupCtx, questSvc)"},
		"The quest expiry worker logs sweep failures; main cancels cleanupCtx at shutdown."},
	{asyncLaunchKey{"cmd/app/main.go", "main", "go app.RunQuestRollover(cleanupCtx, queries, pool)"},
		"The rollover worker reports sweep and individual household failures; main cancels cleanupCtx at shutdown."},
	{asyncLaunchKey{"cmd/app/main.go", "main", `go func() {
	slog.LogAttrs(cleanupCtx, slog.LevelInfo, "listening", slog.String("addr", srv.Addr))
	if listenErr := srv.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
		slog.LogAttrs(cleanupCtx, slog.LevelError, "listen", slog.Any("error", listenErr))
		os.Exit(1)
	}
}()`}, "The server goroutine logs unexpected ListenAndServe failures and exits nonzero; graceful shutdown is not a failure."},
	{asyncLaunchKey{"internal/app/auth_service.go", "(*AuthService).goSend", `go func() {
	defer s.finishSend()
	fn()
}()`}, "The email callbacks passed to goSend log delivery errors themselves; the defer only marks the send as finished."},
	{asyncLaunchKey{"internal/app/google_idtoken.go", "(*idTokenVerifier).key", "go v.refresh(context.WithoutCancel(ctx), f)"},
		"The timeout-bounded refresh worker logs fetch failures and publishes the error to waiting key lookups via the shared flight."},
	{asyncLaunchKey{"internal/http/middleware/ratelimit.go", "NewRateLimiter", "go rl.sweep(ctx)"},
		"The sweeper only waits for a tick or cancellation and removes expired entries from a sync.Map; this has no fallible result, and main cancels the router context at shutdown."},
}

func TestGoStatementsHaveOwners(t *testing.T) {
	t.Run("detector fires", asyncOwnerFixtures)
	root, _ := moduleRoot(t)
	issues, err := asyncCheckOwners(os.DirFS(root), asyncLaunchOwners)
	if err != nil {
		t.Fatal(err)
	}
	for _, issue := range issues {
		t.Error(issue)
	}
}

func asyncCheckOwners(tree fs.FS, owners []asyncLaunchOwner) ([]string, error) {
	var issues []string
	launches := make(map[asyncLaunchKey][]token.Position)
	for _, root := range []string{"cmd", "internal", "web"} {
		err := fs.WalkDir(tree, root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if asyncIgnoredName(name) || name == "vendor" || name == "node_modules" || name == "testdata" || path == "internal/db" {
					return fs.SkipDir
				}
				return nil
			}
			if asyncIgnoredName(name) || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			// Do not filter by build tags: a production launch need not build on
			// the CI runner's GOOS or under its default tags to require an owner.
			return asyncCollectLaunches(tree, path, launches)
		})
		if err != nil {
			return nil, err
		}
	}

	seen := make(map[asyncLaunchKey]bool)
	for _, owner := range owners {
		key := owner.asyncLaunchKey
		sites := launches[key]
		location := key.file
		if len(sites) > 0 {
			location = sites[0].String()
		}
		if seen[key] {
			issues = append(issues, fmt.Sprintf("%s: duplicate goroutine owner record for %s: %s", location, key.scope, key.statement))
		}
		if strings.TrimSpace(owner.reason) == "" {
			issues = append(issues, fmt.Sprintf("%s: empty goroutine owner reason for %s: %s", location, key.scope, key.statement))
		}
		if !seen[key] && len(sites) == 0 {
			issues = append(issues, fmt.Sprintf("%s: stale goroutine owner record for %s: %s", location, key.scope, key.statement))
		}
		seen[key] = true
	}
	for key, sites := range launches {
		for _, site := range sites {
			switch {
			case !seen[key]:
				issues = append(issues, fmt.Sprintf("%s: goroutine launch has no owner: %s", site, key.statement))
			case len(sites) > 1:
				issues = append(issues, fmt.Sprintf("%s: goroutine owner record matches multiple launches: %s", site, key.statement))
			}
		}
	}
	slices.Sort(issues)
	return issues, nil
}

func asyncIgnoredName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func asyncCollectLaunches(tree fs.FS, path string, launches map[asyncLaunchKey][]token.Position) error {
	src, err := fs.ReadFile(tree, path)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		scope := "package scope"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			scope = fn.Name.Name
			if fn.Recv != nil {
				receiver, err := asyncPrintNode(fn.Recv.List[0].Type)
				if err != nil {
					return err
				}
				scope = "(" + receiver + ")." + scope
			}
		}
		for node := range ast.Preorder(decl) {
			launch, ok := node.(*ast.GoStmt)
			if !ok {
				continue
			}
			statement, err := asyncPrintNode(launch)
			if err != nil {
				return err
			}
			key := asyncLaunchKey{path, scope, statement}
			site := fset.PositionFor(launch.Pos(), false)
			launches[key] = append(launches[key], site)
		}
	}
	return nil
}

func asyncPrintNode(node ast.Node) (string, error) {
	var out strings.Builder
	// Ignore source line positions so unrelated edits do not stale the record.
	err := printer.Fprint(&out, token.NewFileSet(), node)
	return out.String(), err
}

func asyncOwnerFixtures(t *testing.T) {
	const path = "internal/newpkg/worker_plan9.go"
	const header = "//go:build plan9\n\npackage newpkg\n\nfunc work(int) {}\n\nfunc run() {\n"
	owner := asyncLaunchOwner{asyncLaunchKey{path, "run", "go work(1)"}, "work has no fallible operations"}
	blankOwner := owner
	blankOwner.reason = " \t"
	for _, tc := range []struct {
		name, body string
		owners     []asyncLaunchOwner
		want       []string
	}{
		{"owned", "go work( 1 ) // intentional\n", []asyncLaunchOwner{owner}, nil},
		{"unowned named", "go work(1)\n", nil, []string{path + ":8:1: goroutine launch has no owner: go work(1)"}},
		{"unowned inline and nested", "go func() {\n\tgo work(1)\n}()\n", nil, []string{
			path + ":8:1: goroutine launch has no owner: go func() {\n\tgo work(1)\n}()",
			path + ":9:2: goroutine launch has no owner: go work(1)",
		}},
		{"different sibling", "go work(1)\ngo work(2)\n", []asyncLaunchOwner{owner}, []string{path + ":9:1: goroutine launch has no owner: go work(2)"}},
		{"identical sibling", "go work(1)\ngo work(1)\n", []asyncLaunchOwner{owner}, []string{
			path + ":8:1: goroutine owner record matches multiple launches: go work(1)",
			path + ":9:1: goroutine owner record matches multiple launches: go work(1)",
		}},
		{"duplicate record", "go work(1)\n", []asyncLaunchOwner{owner, owner}, []string{path + ":8:1: duplicate goroutine owner record for run: go work(1)"}},
		{"blank reason", "go work(1)\n", []asyncLaunchOwner{blankOwner}, []string{path + ":8:1: empty goroutine owner reason for run: go work(1)"}},
		{"stale in empty inventory", "", []asyncLaunchOwner{owner}, []string{path + ": stale goroutine owner record for run: go work(1)"}},
		{"out of scope", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const excluded = "package fixture\nfunc run() { go func() {}() }\n"
			tree := fstest.MapFS{
				"cmd":                            {Mode: fs.ModeDir},
				"web":                            {Mode: fs.ModeDir},
				"internal/db/worker.go":          {Data: []byte(excluded)},
				"internal/newpkg/worker_test.go": {Data: []byte(excluded)},
			}
			if tc.body != "" {
				tree[path] = &fstest.MapFile{Data: []byte(header + tc.body + "}\n")}
			}
			got, err := asyncCheckOwners(tree, tc.owners)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("diagnostics = %q; want %q", got, tc.want)
			}
		})
	}
	t.Run("invalid production source", func(t *testing.T) {
		tree := fstest.MapFS{"cmd/main.go": {Data: []byte("package main\nfunc {")}}
		if _, err := asyncCheckOwners(tree, nil); err == nil || !strings.Contains(err.Error(), "cmd/main.go:2:") {
			t.Fatalf("expected parse error at cmd/main.go:2; got %v", err)
		}
	})
	t.Run("missing source root", func(t *testing.T) {
		if _, err := asyncCheckOwners(fstest.MapFS{}, nil); err == nil {
			t.Fatal("missing production roots accepted")
		}
	})
}
