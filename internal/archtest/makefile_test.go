package archtest

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// The Make recipe guard. The run-step guard (workflows_shell_test.go) reads
// only a step's run text, so `make test-ci-scripts` passes it whatever the
// recipe runs. This guard closes that gap by pinning, not by a deny-list:
// every Makefile target a PR-reachable run step invokes, and every target in
// its prerequisite chain, must have exactly the prerequisites and recipe lines
// written in makePinned, and every variable those recipes expand must have
// exactly the assignment written in makeVarPinned. Any drift (a `yq --version`
// preflight, an extra prerequisite, a recipe line moved into a new
// prerequisite target, a redefinition) fails until a person edits the pin here,
// where review sees it and can check the new command runs in QB's environment.
//
// The Makefile is read as text, and the reader fails closed: it accepts only
// the line forms it models (makeLineForms below) and reports every other line,
// so an include, a conditional or any directive Make would act on fails the
// test instead of passing unread. The scripts a pinned recipe calls are read
// by their own guards (scripts_exec_test.go for .github/scripts) or not at all
// (scripts/test-go-error-lint.sh).

// makeRule is one target's prerequisites and recipe lines, verbatim.
type makeRule struct {
	prereqs []string
	recipe  []string
}

// makePinned is the exact allowed form of each Makefile target a PR-reachable
// run step invokes, and of each target those depend on.
var makePinned = map[string]makeRule{
	"test-ci-scripts": {recipe: []string{"node --test .github/scripts/*.test.mjs"}},
	"test-js":         {recipe: []string{"node --test web/jstest/*.test.mjs"}},
	"test-system-image": {prereqs: []string{"migrate-test"}, recipe: []string{
		"docker build -t $(SYSTEST_IMAGE_TAG) .",
		"SYSTEST_IMAGE=$(SYSTEST_IMAGE_TAG) go test -tags systest -p 1 ./systest/...",
	}},
	"migrate-test": {prereqs: []string{"require-test-db"}, recipe: []string{
		`go run -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.20.1 -path db/migrations -database "$(TEST_DATABASE_URL)" up`,
	}},
	"require-test-db": {recipe: []string{
		`@test -n "$(TEST_DATABASE_URL)" || { echo "TEST_DATABASE_URL is empty: unset it to use the local compose default, or set it in the environment" >&2; exit 1; }`,
	}},
	"mod-verify":  {recipe: []string{"go mod download && go mod verify"}},
	"secret-scan": {recipe: []string{"$(GITLEAKS) git --redact --config .gitleaks.toml"}},
	"sqlc-check":  {recipe: []string{"$(SQLC) generate -f db/sqlc.yaml", "git diff --exit-code internal/db"}},
	"fmt-check":   {recipe: []string{`@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "$$out" >&2; exit 1; fi`}},
	"vulncheck":   {recipe: []string{"go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./..."}},
	"lint": {recipe: []string{
		"go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --config .golangci.yml",
		`@output=$$(go test -count=1 -v -run '^TestNoUncheckedTypeAssertions$$' ./internal/archtest/) || { printf '%s\n' "$$output"; exit 1; }; \`,
		`case "$$output" in \`,
		`  *'--- PASS: TestNoUncheckedTypeAssertions ('*) ;; \`,
		`  *) printf 'assertion guard did not run\n%s\n' "$$output"; exit 1 ;; \`,
		"esac",
	}},
	"lint-fixtures": {recipe: []string{"bash scripts/test-go-error-lint.sh"}},
	"tailwind":      {recipe: []string{"tailwindcss -i ./web/static/css/app.css -o ./web/static/css/dist/app.css --minify"}},
}

// makeVarPinned is the exact assignment line of each variable a pinned recipe
// expands.
var makeVarPinned = map[string]string{
	"SYSTEST_IMAGE_TAG": "SYSTEST_IMAGE_TAG ?= chorus:systest",
	"TEST_DATABASE_URL": "TEST_DATABASE_URL ?= postgres://chorus:chorus@localhost:5433/chorus_test?sslmode=disable",
	"GITLEAKS":          "GITLEAKS ?= go run github.com/zricethezav/gitleaks/v8@v$(GITLEAKS_VERSION)",
	"GITLEAKS_VERSION":  "GITLEAKS_VERSION ?= 8.24.0",
	"SQLC":              "SQLC ?= go run github.com/sqlc-dev/sqlc/cmd/sqlc@v$(SQLC_VERSION)",
	"SQLC_VERSION":      "SQLC_VERSION ?= 1.31.1",
}

var (
	makeAssign = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*(\?|:|::|\+|!)?=`)
	makeVarRef = regexp.MustCompile(`\$[({]([A-Za-z_][A-Za-z0-9_]*)[)}]`)
	// makeTarget is the only target or prerequisite form the reader models:
	// a plain file or phony name. Pattern (`%`), expanded (`$`), order-only
	// (`|`), archive and special (leading `.`) forms are not.
	makeTarget = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
	makeExport = regexp.MustCompile(`^export\s+[A-Za-z_][A-Za-z0-9_]*$`)
	// makeValueRef is what an assignment's value may expand: `$$` and plain
	// variable references. A function call such as $(shell ...) or
	// $(eval ...) can run a command or define a rule while Make reads the
	// file, so it is not modelled.
	makeValueRef = regexp.MustCompile(`\$\$|\$\([A-Za-z_][A-Za-z0-9_]*\)|\$\{[A-Za-z_][A-Za-z0-9_]*\}`)
)

// makeDirectives is GNU Make's set of directive keywords: a line whose first
// word is one of them is a directive, not a rule or an assignment. Only the
// form `export NAME` is modelled; every other directive line fails.
var makeDirectives = map[string]bool{
	"include": true, "-include": true, "sinclude": true,
	"ifeq": true, "ifneq": true, "ifdef": true, "ifndef": true, "else": true, "endif": true,
	"define": true, "endef": true, "undefine": true,
	"override": true, "export": true, "unexport": true, "private": true,
	"vpath": true, "load": true, "-load": true,
}

// makeSpecialVar reports whether assigning name changes how Make reads the
// Makefile or runs every recipe (SHELL, VPATH, MAKEFLAGS, MAKEFILES, ...);
// such an assignment is not modelled.
func makeSpecialVar(name string) bool {
	switch name {
	case "SHELL", "VPATH", "GPATH", "SUFFIXES", "CURDIR":
		return true
	}
	return strings.HasPrefix(name, "MAKE") || strings.HasPrefix(name, "GNUMAKE") || strings.HasPrefix(name, "MFLAGS")
}

// The line forms parseMakefile models, a closed list: blank lines, comment
// lines, `export NAME`, variable assignments (not to a special variable, not
// `!=`, expanding only `$$` and plain variable references), rule lines whose
// targets and prerequisites are plain names (`.PHONY` the one special target),
// with an optional `;` recipe, and tab-indented recipe lines (with their
// single-`\` continuations) inside a rule. A comment ending in any `\` and
// any line ending in more than one `\` are reported (Make's continuation
// by backslash parity is not modelled). Every other line is reported as
// unmodelled.

// parseMakefile returns every rule line's targets with its prerequisites and
// recipe (a target named on two rule lines is reported, not merged), every
// variable's assignment lines, and a problem for every line whose form it
// does not model.
func parseMakefile(src string) (rules map[string][]makeRule, assigns map[string][]string, unmodelled []string) {
	rules, assigns = map[string][]makeRule{}, map[string][]string{}
	report := func(lineNo int, line, why string) {
		unmodelled = append(unmodelled, fmt.Sprintf("Makefile line %d: %q is %s, a form this guard does not model", lineNo, line, why))
	}
	lines := strings.Split(src, "\n")
	var current []string // targets of the rule whose recipe is being read
	recipeCont := false  // the previous recipe line ended in `\`
	// GNU Make continues a line only on an odd count of trailing
	// backslashes, and continues a comment onto the next line too. The
	// reader models neither: a comment ending in a backslash, and any line
	// ending in more than one, is reported where it stands, and no line
	// after it is consumed on its account.
	reportBackslashes := func(lineNo int, line string) {
		if n := trailingBackslashes(line); n > 1 {
			report(lineNo, line, fmt.Sprintf("a line ending in %d backslashes (continuation by backslash parity)", n))
		}
	}
	for i := 0; i < len(lines); i++ {
		line, lineNo := lines[i], i+1
		if !recipeCont && !strings.HasPrefix(line, "\t") && strings.HasPrefix(strings.TrimSpace(line), "#") {
			if n := trailingBackslashes(line); n > 0 {
				report(lineNo, line, fmt.Sprintf("a comment ending in %d backslash(es) (a comment continued onto the next line)", n))
			}
			continue // comment lines do not end a recipe
		}
		reportBackslashes(lineNo, line)
		if recipeCont || strings.HasPrefix(line, "\t") {
			if len(current) == 0 {
				report(lineNo, line, "a recipe line outside any rule")
				continue
			}
			// Make strips one leading tab from a recipe line and from
			// each of its `\` continuation lines.
			text := strings.TrimPrefix(line, "\t")
			for _, t := range current {
				r := rules[t]
				r[len(r)-1].recipe = append(r[len(r)-1].recipe, text)
			}
			recipeCont = strings.HasSuffix(line, "\\")
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue // blank lines do not end a recipe
		}
		if strings.HasPrefix(line, " ") {
			report(lineNo, line, "a line indented with spaces")
			current = nil
			continue
		}
		for strings.HasSuffix(line, "\\") && i+1 < len(lines) {
			i++
			reportBackslashes(i+1, lines[i])
			line = strings.TrimSuffix(line, "\\") + " " + strings.TrimSpace(lines[i])
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue // a logical line that folded to nothing (a lone `\` and a blank line): Make reads no rule or assignment from it
		}
		if first := fields[0]; makeDirectives[first] {
			if makeExport.MatchString(line) {
				current = nil
				continue
			}
			// A conditional may sit among recipe lines, so the rule
			// context is kept; the line fails either way.
			report(lineNo, line, fmt.Sprintf("a Make directive (%q)", first))
			continue
		}
		current = nil
		if m := makeAssign.FindStringSubmatch(line); m != nil {
			assigns[m[1]] = append(assigns[m[1]], line)
			value := line[len(m[0]):]
			switch {
			case makeSpecialVar(m[1]):
				report(lineNo, line, fmt.Sprintf("an assignment to Make's special variable %q", m[1]))
			case m[2] == "!":
				report(lineNo, line, "a shell assignment (!=)")
			case strings.Contains(makeValueRef.ReplaceAllString(value, ""), "$"):
				report(lineNo, line, "an assignment whose value expands more than plain variable references")
			}
			continue
		}
		head, rest, ok := strings.Cut(line, ":")
		if !ok {
			report(lineNo, line, "neither a rule, an assignment nor `export NAME`")
			continue
		}
		rest = strings.TrimPrefix(rest, ":") // double-colon rule
		var recipe []string
		if pre, cmd, semi := strings.Cut(rest, ";"); semi {
			rest, recipe = pre, []string{strings.TrimSpace(cmd)}
		}
		targets := strings.Fields(head)
		if len(targets) == 0 {
			report(lineNo, line, "a rule with no target")
		}
		for _, t := range targets {
			if t != ".PHONY" && !makeTarget.MatchString(t) {
				report(lineNo, line, fmt.Sprintf("a rule whose target %q is not a plain name (special, pattern and expanded targets)", t))
			}
		}
		prereqs := strings.Fields(rest)
		if strings.Contains(rest, "=") {
			// A target-specific variable: reported, and kept as a rule
			// line so it also reads as drift on a pinned target.
			report(lineNo, line, "a target-specific variable")
			prereqs = []string{strings.TrimSpace(rest)}
		} else {
			for _, p := range prereqs {
				if !makeTarget.MatchString(p) {
					report(lineNo, line, fmt.Sprintf("a rule whose prerequisite %q is not a plain name", p))
				}
			}
		}
		for _, t := range targets {
			rules[t] = append(rules[t], makeRule{prereqs: prereqs, recipe: slices.Clone(recipe)})
			current = append(current, t)
		}
		recipeCont = len(recipe) == 1 && strings.HasSuffix(recipe[0], "\\")
	}
	return rules, assigns, unmodelled
}

// trailingBackslashes counts the backslashes that end line.
func trailingBackslashes(line string) int {
	return len(line) - len(strings.TrimRight(line, "\\"))
}

// makefileProblems checks that each target in targets, and each prerequisite
// it reaches, has exactly its pinned form, and that each variable a pinned
// recipe expands has exactly its pinned assignment.
func makefileProblems(src string, targets []string) []string {
	rules, assigns, unmodelled := parseMakefile(src)
	found := map[string]bool{}
	problem := func(format string, args ...any) { found[fmt.Sprintf(format, args...)] = true }
	// A line the reader does not model could add a rule, a prerequisite or
	// a command Make runs (an included file, a conditional block), so any
	// such line fails the guard whatever the pinned targets read as.
	for _, u := range unmodelled {
		found[u] = true
	}
	vars := map[string]bool{}
	seen := map[string]bool{}
	var visit func(target string)
	visit = func(target string) {
		if seen[target] {
			return
		}
		seen[target] = true
		pin, pinned := makePinned[target]
		if !pinned {
			problem("Makefile target %q is reached from a PR-reachable run step but has no pinned form in makePinned", target)
			return
		}
		got := rules[target]
		switch {
		case len(got) == 0:
			problem("Makefile target %q is pinned but not defined", target)
			return
		case len(got) > 1:
			problem("Makefile target %q is named on %d rule lines; want exactly its pinned rule", target, len(got))
		}
		r := got[0]
		if !slices.Equal(r.prereqs, pin.prereqs) {
			problem("Makefile target %q prerequisites drifted: got %q, want %q", target, r.prereqs, pin.prereqs)
		}
		if !slices.Equal(r.recipe, pin.recipe) {
			problem("Makefile target %q recipe drifted: got %q, want %q", target, r.recipe, pin.recipe)
		}
		for _, line := range pin.recipe {
			for _, m := range makeVarRef.FindAllStringSubmatch(line, -1) {
				vars[m[1]] = true
			}
		}
		for _, p := range r.prereqs {
			visit(p)
		}
	}
	for _, t := range targets {
		visit(t)
	}
	for len(vars) > 0 {
		var name string
		for n := range vars {
			name = n
			break
		}
		delete(vars, name)
		if seen["$"+name] {
			continue
		}
		seen["$"+name] = true
		want, pinned := makeVarPinned[name]
		if !pinned {
			problem("Makefile variable %q is expanded by a pinned recipe but has no pinned assignment in makeVarPinned", name)
			continue
		}
		if got := assigns[name]; !slices.Equal(got, []string{want}) {
			problem("Makefile variable %q assignment drifted: got %q, want exactly %q", name, got, want)
		}
		for _, m := range makeVarRef.FindAllStringSubmatch(want, -1) {
			vars[m[1]] = true
		}
	}
	out := make([]string, 0, len(found))
	for p := range found {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// makeTargetsOfScript returns the targets each `make` command in a run
// script names, with a problem for any make whose target cannot be read.
func makeTargetsOfScript(script string) (targets, problems []string) {
	src := prExpr.ReplaceAllString(script, prExprWord)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "run")
	if err != nil {
		return nil, []string{fmt.Sprintf("the script does not parse as bash: %v", err)}
	}
	syntax.Walk(file, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 || call.Args[0].Lit() != "make" {
			return true
		}
		named := 0
		for _, arg := range call.Args[1:] {
			lit := arg.Lit()
			if lit == "" {
				// A word with quotes or expansions: only a variable
				// assignment (NAME=...) is accepted.
				first, ok := arg.Parts[0].(*syntax.Lit)
				if ok && makeAssign.MatchString(first.Value) {
					continue
				}
				problems = append(problems, fmt.Sprintf("line %d: a make argument is not a plain word", call.Pos().Line()))
				continue
			}
			if strings.HasPrefix(lit, "-") {
				problems = append(problems, fmt.Sprintf("line %d: make option %q is not allowed", call.Pos().Line(), lit))
				continue
			}
			if strings.Contains(lit, "=") {
				continue
			}
			targets = append(targets, lit)
			named++
		}
		if named == 0 {
			problems = append(problems, fmt.Sprintf("line %d: make with no target runs the default goal", call.Pos().Line()))
		}
		return true
	})
	return targets, problems
}

// prMakeTargets walks the PR-reachable run steps and returns every make
// target they name.
func prMakeTargets(files map[string]string) (targets, problems []string) {
	w := walkPR(files, func(where string, step map[string]any, _ *prJob) []string {
		script, ok := step["run"].(string)
		if !ok {
			return []string{where + ": run is not a string"}
		}
		ts, ps := makeTargetsOfScript(script)
		targets = append(targets, ts...)
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, where+": "+p)
		}
		return out
	})
	return targets, append(w.problems, w.hookProblems...)
}

// shadowingMakefiles returns the names in a directory listing that GNU Make
// reads before `Makefile` (GNUmakefile, then makefile): their presence would
// make the same `make` command run a file this guard never read. Names are
// compared exactly, so a case-insensitive filesystem cannot hide one.
func shadowingMakefiles(names []string) []string {
	var out []string
	for _, n := range names {
		if n == "GNUmakefile" || n == "makefile" {
			out = append(out, fmt.Sprintf("%s exists at the repository root: GNU Make reads it instead of the Makefile this guard checks", n))
		}
	}
	sort.Strings(out)
	return out
}

func TestPRMakeTargetsPinned(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("no Makefile shadows the checked one", func(t *testing.T) {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if ps := shadowingMakefiles(names); len(ps) > 0 {
			t.Fatal(strings.Join(ps, "\n"))
		}
	})

	t.Run("fails: GNUmakefile or makefile beside the Makefile", func(t *testing.T) {
		for _, name := range []string{"GNUmakefile", "makefile"} {
			ps := shadowingMakefiles([]string{"Makefile", "README.md", name})
			if len(ps) != 1 || !strings.Contains(ps[0], name+" exists at the repository root") {
				t.Errorf("%s: problems %q", name, ps)
			}
		}
		if ps := shadowingMakefiles([]string{"Makefile", "go.mod"}); len(ps) != 0 {
			t.Errorf("a lone Makefile reported %q", ps)
		}
	})

	t.Run("fails: a comment ending in backslashes is reported with its line, whatever the count", func(t *testing.T) {
		for _, n := range []int{1, 2, 3} {
			bs := strings.Repeat(`\`, n)
			src := "test-ci-scripts:\n# note " + bs + "\n\tnode --test .github/scripts/*.test.mjs\n"
			ps := makefileProblems(src, []string{"test-ci-scripts"})
			want := fmt.Sprintf("Makefile line 2: %q is a comment ending in %d backslash(es)", "# note "+bs, n)
			if !strings.Contains(strings.Join(ps, "\n"), want) {
				t.Errorf("%d backslashes: problems %q do not mention %q", n, ps, want)
			}
		}
	})

	t.Run("fails: an unpinned command after a comment ending in two backslashes", func(t *testing.T) {
		// GNU Make does not continue this comment, so it runs the yq line.
		src := "test-ci-scripts:\n\tnode --test .github/scripts/*.test.mjs\n# note \\\\\n\tyq --version\n"
		got := strings.Join(makefileProblems(src, []string{"test-ci-scripts"}), "\n")
		for _, want := range []string{`Makefile line 3: "# note \\\\" is a comment ending in 2 backslash(es)`, `"test-ci-scripts" recipe drifted`} {
			if !strings.Contains(got, want) {
				t.Errorf("problems %q do not mention %q", got, want)
			}
		}
	})

	t.Run("fails: a recipe or rule line ending in more than one backslash", func(t *testing.T) {
		for _, src := range []string{
			"test-ci-scripts:\n\tnode --test .github/scripts/*.test.mjs \\\\\n\tyq --version\n",
			"X = 1 \\\\\\\n",
			"X = 1 \\\nY \\\\\n",
		} {
			ps := makefileProblems(src, []string{"test-ci-scripts"})
			if !strings.Contains(strings.Join(ps, "\n"), "backslashes (continuation by backslash parity)") {
				t.Errorf("%q: problems %q do not report the backslashes", src, ps)
			}
		}
	})

	t.Run("passes: a plain comment above a recipe line", func(t *testing.T) {
		src := "test-ci-scripts:\n# note\n\tnode --test .github/scripts/*.test.mjs\n"
		if ps := makefileProblems(src, []string{"test-ci-scripts"}); len(ps) != 0 {
			t.Fatalf("problems %q", ps)
		}
	})

	t.Run("a lone backslash line does not panic and is reported when it hides a line", func(t *testing.T) {
		for _, src := range []string{"\\\n\nX = 1\n", "\\\n", "\\\n\tyq --version\n"} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("parseMakefile(%q) panicked: %v", src, r)
					}
				}()
				parseMakefile(src)
			}()
		}
		_, _, un := parseMakefile("\\\n\tyq --version\n")
		if len(un) == 0 {
			t.Fatal("a recipe-looking line folded into a continuation was accepted")
		}
	})

	t.Run("realMk tree", func(t *testing.T) {
		targets, problems := prMakeTargets(trackedWorkflowFiles(t, root))
		if len(problems) > 0 {
			t.Fatalf("reading make targets of PR-reachable run steps:\n%s", strings.Join(problems, "\n"))
		}
		for _, must := range []string{"test-ci-scripts", "test-system-image"} {
			if !slices.Contains(targets, must) {
				t.Fatalf("make %s not found in PR-reachable run steps (got %v): the walk is not reading the realMk workflows", must, targets)
			}
		}
		if ps := makefileProblems(readRepoFile(t, root, "Makefile"), targets); len(ps) > 0 {
			t.Fatalf("Makefile targets run by PR-reachable steps drifted from their pinned form (update the pin in internal/archtest/makefile_test.go only after checking every new command runs in QB's environment):\n%s", strings.Join(ps, "\n"))
		}
	})

	realMk := readRepoFile(t, root, "Makefile")
	const ciRecipe = "test-ci-scripts:\n\tnode --test .github/scripts/*.test.mjs\n"
	if !strings.Contains(realMk, ciRecipe) {
		t.Fatalf("the fixtures edit the realMk test-ci-scripts rule, which is not %q", ciRecipe)
	}
	edit := func(with string) string { return strings.Replace(realMk, ciRecipe, with, 1) }
	const imgRule = "test-system-image: migrate-test\n"
	fails := []struct {
		name, src, target, want string
	}{
		{"yq preflight in the recipe", edit("test-ci-scripts:\n\tyq --version\n\tnode --test .github/scripts/*.test.mjs\n"), "test-ci-scripts", `"test-ci-scripts" recipe drifted`},
		{"yq preflight after a comment line", edit("test-ci-scripts:\n\tnode --test .github/scripts/*.test.mjs\n# x\n\t@yq --version >/dev/null\n"), "test-ci-scripts", `"test-ci-scripts" recipe drifted`},
		{"yq in a semicolon recipe", edit("test-ci-scripts: ; yq --version\n\tnode --test .github/scripts/*.test.mjs\n"), "test-ci-scripts", `"test-ci-scripts" recipe drifted`},
		{"extra prerequisite target", edit("test-ci-scripts: check-yq\n\tnode --test .github/scripts/*.test.mjs\ncheck-yq:\n\tyq --version\n"), "test-ci-scripts", `"test-ci-scripts" prerequisites drifted`},
		{"recipe line moved into a prerequisite", edit("test-ci-scripts: ci-scripts-run\n\nci-scripts-run:\n\tyq --version\n\tnode --test .github/scripts/*.test.mjs\n"), "test-ci-scripts", `"test-ci-scripts" recipe drifted`},
		{"prerequisite added on a second rule line", realMk + "\ntest-ci-scripts: check-yq\n", "test-ci-scripts", "named on 2 rule lines"},
		{"prerequisite added through a multi-target rule", realMk + "\ntest-js test-ci-scripts: check-yq\n", "test-ci-scripts", "named on 2 rule lines"},
		{"target-specific variable", realMk + "\ntest-ci-scripts: SHELL = /usr/bin/yq\n", "test-ci-scripts", "named on 2 rule lines"},
		{"recipe line changed", edit("test-ci-scripts:\n\tnode --test .github/scripts/*.test.mjs && yq .\n"), "test-ci-scripts", `"test-ci-scripts" recipe drifted`},
		{"target removed", edit(""), "test-ci-scripts", `"test-ci-scripts" is pinned but not defined`},
		{"unpinned target reached", realMk, "check", `"check" is reached from a PR-reachable run step but has no pinned form`},
		{"image chain gains a prerequisite", strings.Replace(realMk, imgRule, "test-system-image: migrate-test check-yq\n", 1), "test-system-image", `"test-system-image" prerequisites drifted`},
		{"image chain prerequisite recipe drifts", strings.Replace(realMk, "require-test-db:\n\t@test", "require-test-db:\n\tyq --version\n\t@test", 1), "test-system-image", `"require-test-db" recipe drifted`},
		{"expanded variable redefined", realMk + "\nSYSTEST_IMAGE_TAG = $(shell yq .tag x.yml)\n", "test-system-image", `"SYSTEST_IMAGE_TAG" assignment drifted`},
		{"nested variable redefined", strings.Replace(realMk, "SQLC_VERSION ?= 1.31.1", "SQLC_VERSION ?= 1.31.1$(shell yq --version)", 1), "sqlc-check", `"SQLC_VERSION" assignment drifted`},
		// Lines the reader does not model fail closed, each naming its line.
		{"include of another Makefile", realMk + "\ninclude extra.mk\n", "test-ci-scripts", `"include extra.mk" is a Make directive ("include")`},
		{"-include of another Makefile", realMk + "\n-include local.mk\n", "test-ci-scripts", `"-include local.mk" is a Make directive ("-include")`},
		{"sinclude of another Makefile", realMk + "\nsinclude local.mk\n", "test-ci-scripts", `"sinclude local.mk" is a Make directive ("sinclude")`},
		{"ifeq block wrapping a recipe line", edit("test-ci-scripts:\nifeq ($(CI),true)\n\tyq --version\nendif\n\tnode --test .github/scripts/*.test.mjs\n"), "test-ci-scripts", `"ifeq ($(CI),true)" is a Make directive ("ifeq")`},
		{"endif of a conditional", edit("test-ci-scripts:\nifdef CI\n\tyq --version\nelse\nendif\n\tnode --test .github/scripts/*.test.mjs\n"), "test-ci-scripts", `"endif" is a Make directive ("endif")`},
		{"ifneq conditional", realMk + "\nifneq ($(X),)\nendif\n", "test-ci-scripts", `is a Make directive ("ifneq")`},
		{"ifndef conditional", realMk + "\nifndef X\nendif\n", "test-ci-scripts", `is a Make directive ("ifndef")`},
		{"define block", realMk + "\ndefine RULE\ntest-ci-scripts: check-yq\nendef\n", "test-ci-scripts", `"define RULE" is a Make directive ("define")`},
		{"override assignment", realMk + "\noverride SYSTEST_IMAGE_TAG = x\n", "test-ci-scripts", `is a Make directive ("override")`},
		{"vpath directive", realMk + "\nvpath %.mjs extra\n", "test-ci-scripts", `is a Make directive ("vpath")`},
		{"unexport directive", realMk + "\nunexport PATH\n", "test-ci-scripts", `is a Make directive ("unexport")`},
		{"export with an assignment", realMk + "\nexport PATH = /opt/yq:$(PATH)\n", "test-ci-scripts", `is a Make directive ("export")`},
		{"eval call defining a rule", realMk + "\n$(eval test-ci-scripts: check-yq)\n", "test-ci-scripts", `target "$(eval" is not a plain name`},
		{".SUFFIXES special target", realMk + "\n.SUFFIXES: .mk\n", "test-ci-scripts", `target ".SUFFIXES" is not a plain name`},
		{".DEFAULT special target", realMk + "\n.DEFAULT:\n\tyq --version\n", "test-ci-scripts", `target ".DEFAULT" is not a plain name`},
		{"pattern rule", realMk + "\n%.mjs: check-yq\n", "test-ci-scripts", `target "%.mjs" is not a plain name`},
		{"order-only prerequisite", realMk + "\nother: | check-yq\n", "test-ci-scripts", `prerequisite "|" is not a plain name`},
		{"SHELL assignment", realMk + "\nSHELL = /opt/yq-shell\n", "test-ci-scripts", `special variable "SHELL"`},
		{"MAKEFLAGS assignment", realMk + "\nMAKEFLAGS += -f extra.mk\n", "test-ci-scripts", `special variable "MAKEFLAGS"`},
		{"shell assignment", realMk + "\nX != yq --version\n", "test-ci-scripts", "a shell assignment (!=)"},
		{"function call in a value", realMk + "\nX := $(shell yq --version)\n", "test-ci-scripts", "expands more than plain variable references"},
		{"line indented with spaces", realMk + "\n  include extra.mk\n", "test-ci-scripts", "indented with spaces"},
		{"recipe line outside any rule", realMk + "\nX = 1\n\tyq --version\n", "test-ci-scripts", "a recipe line outside any rule"},
		{"unknown line form", realMk + "\nfrobnicate extra.mk\n", "test-ci-scripts", `"frobnicate extra.mk" is neither a rule, an assignment nor`},
		{"target-specific variable on another target", realMk + "\nother: X = 1\n", "test-ci-scripts", "a target-specific variable"},
	}
	for _, tc := range fails {
		t.Run("fails: "+tc.name, func(t *testing.T) {
			ps := makefileProblems(tc.src, []string{tc.target})
			if !strings.Contains(strings.Join(ps, "\n"), tc.want) {
				t.Fatalf("problems %q do not mention %q", ps, tc.want)
			}
		})
	}

	const wfPath = ".github/workflows/pr.yml"
	run := func(script string) map[string]string {
		return map[string]string{wfPath: prFixture("pull_request", "", prRunStep(script, ""))}
	}
	scriptFails := []struct{ name, script, want string }{
		{"make with no target", "make", "make with no target"},
		{"make with only a variable", "make X=1", "make with no target"},
		{"make with a file option", "make -f other.mk test-ci-scripts", `make option "-f"`},
		{"make with a directory option", "make -C sub test-ci-scripts", `make option "-C"`},
		{"make with an expanded target", "make \"$T\"", "not a plain word"},
	}
	for _, tc := range scriptFails {
		t.Run("fails: "+tc.name, func(t *testing.T) {
			_, ps := prMakeTargets(run(tc.script))
			if !strings.Contains(strings.Join(ps, "\n"), tc.want) {
				t.Fatalf("problems %q do not mention %q", ps, tc.want)
			}
		})
	}
	t.Run("targets read from a run step", func(t *testing.T) {
		got, ps := prMakeTargets(run("make secret-scan GITLEAKS=\"$RUNNER_TEMP/gitleaks\"\nPATH=\"$RUNNER_TEMP:$PATH\" make tailwind\nx=$(make lint-fixtures)\nmake t TAG=a:${{ github.sha }}"))
		want := []string{"secret-scan", "tailwind", "lint-fixtures", "t"}
		if len(ps) > 0 || !slices.Equal(got, want) {
			t.Fatalf("got targets %v problems %v, want %v and none", got, ps, want)
		}
	})
}
