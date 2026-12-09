package archtest

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// The PR-reachable run-step guard. Every `run:` step of a job a pull request
// can reach (the same jobs, and the same push-only scope, as
// TestPRWorkflowActionsAllowListed: the walk is shared) may start only the
// commands listed here. The script is parsed as bash, so a command is found
// wherever the shell would run one (inside `$(...)`, a function body, a loop,
// a pipeline or an `||` group), and a comment, a continuation or a quoted `|`
// is read as the shell reads it. Anything not on the list fails: the list says
// what is accepted, and a new form is refused without being named.
//
// Limits: only the run text of the step is read, not the make recipes or
// scripts it calls, and a `${{ ... }}` expression is read as one opaque word
// (what it expands to is not known until the run).

// prShellBuiltins are the shell builtins a run step may use.
var prShellBuiltins = []string{
	"set", "cd", "echo", "exit", "return", "break", "continue", "local", "export",
	"test", "[", ":", "true", "false", "printf", "read", "shift",
}

// prBaseTools are the tools the runner image has before any step runs.
var prBaseTools = []string{"git", "make", "curl", "tar", "sha256sum", "chmod", "cp", "docker"}

// prSetupShells are the `shell:` values that run a step as bash.
var prSetupShells = []string{"bash", "bash -e {0}", "bash --noprofile --norc -eo pipefail {0}"}

// prExpr matches a `${{ ... }}` expression, which bash cannot parse: it is
// replaced by an opaque literal before parsing.
var prExpr = regexp.MustCompile(`(?s)\$\{\{.*?\}\}`)

const prExprWord = "GHAEXPR"

// runStepProblems judges one `run:` step: its shell must be bash, its script
// must parse, and every command it starts must be allow-listed.
func runStepProblems(where string, step map[string]any, job *prJob) []string {
	shell := step["shell"]
	if shell == nil && !job.composite {
		shell = job.shell
	}
	switch s := shell.(type) {
	case nil:
		if job.composite {
			return []string{where + ": a composite run step has no shell"}
		}
	case string:
		if !contains(prSetupShells, s) {
			return []string{fmt.Sprintf("%s: shell %q is not bash, so its commands cannot be read", where, s)}
		}
	default:
		return []string{where + ": shell is not a string"}
	}
	script, ok := step["run"].(string)
	if !ok {
		return []string{where + ": run is not a string"}
	}
	var out []string
	for _, p := range scriptCommandProblems(script, job.tools) {
		out = append(out, where+": "+p)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// prShellFunctions is the closed list of shell functions a run step may
// define: the diff-base twin of .github/workflows/qb-starting-eleven.yml. Any
// other function definition fails, so a definition can never stand in for a
// tool. Every command is still checked wherever the parser finds it, function
// bodies included.
//
// Bash knows a function only once its definition has run, so a listed
// function is held to one fixed layout rather than a model of run order (see
// listedLayout): it is defined as a top-level statement of a block (the
// script, or the { } or ( ) body of a listed function defined that way), and
// called only in a statement of a block after that block's last listed
// definition, or inside a listed function's body, by a name a block on the
// way out defines. Anything else fails.
var prShellFunctions = []string{
	"qb_diff_base", "qb_err", "qb_shallow", "qb_commit", "qb_anc",
	"qb_parents", "qb_deepen_to", "qb_have", "qb_default",
}

// listedScope is one block of the layout: the listed functions it defines,
// and the block it sits in.
type listedScope struct {
	parent *listedScope
	defs   map[string]bool
}

func (s *listedScope) defines(name string) bool {
	for ; s != nil; s = s.parent {
		if s.defs[name] {
			return true
		}
	}
	return false
}

// listedLayout reads one block of statements against the layout rule. It
// records in decls each listed definition that is a top-level statement of
// the block, and in calls each call of a listed name the layout makes safe:
// one in a statement after the block's last listed definition whose name this
// block, or one it sits in, defines. A listed function's body is read as a
// block of its own, inside this one.
func listedLayout(stmts []*syntax.Stmt, parent *listedScope, decls map[*syntax.FuncDecl]bool, calls map[*syntax.CallExpr]bool) {
	scope := &listedScope{parent: parent, defs: map[string]bool{}}
	last := -1
	for i, st := range stmts {
		if fd, ok := listedDecl(st); ok {
			scope.defs[fd.Name.Value] = true
			last = i
		}
	}
	for i, st := range stmts {
		if fd, ok := listedDecl(st); ok {
			decls[fd] = true
			switch body := fd.Body.Cmd.(type) {
			case *syntax.Block:
				listedLayout(body.Stmts, scope, decls, calls)
			case *syntax.Subshell:
				listedLayout(body.Stmts, scope, decls, calls)
			}
			continue
		}
		if i <= last {
			continue
		}
		syntax.Walk(st, func(n syntax.Node) bool {
			if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 {
				if name := c.Args[0].Lit(); contains(prShellFunctions, name) && scope.defines(name) {
					calls[c] = true
				}
			}
			return true
		})
	}
}

// listedDecl reports whether a statement is, by itself, a definition of a
// listed function whose body is a { } or ( ) group: not negated, backgrounded
// or a coprocess, which would run it apart from the block.
func listedDecl(st *syntax.Stmt) (*syntax.FuncDecl, bool) {
	fd, ok := st.Cmd.(*syntax.FuncDecl)
	if !ok || st.Negated || st.Background || st.Coprocess || !contains(prShellFunctions, fd.Name.Value) || fd.Body == nil {
		return nil, false
	}
	switch fd.Body.Cmd.(type) {
	case *syntax.Block, *syntax.Subshell:
		return fd, true
	}
	return nil, false
}

// scriptCommandProblems parses a run script as bash and returns a problem for
// each command that is not allow-listed and each function definition not on
// prShellFunctions. tools holds the tools (go, node) the job's earlier steps
// installed.
func scriptCommandProblems(script string, tools map[string]bool) []string {
	src := prExpr.ReplaceAllString(script, prExprWord)
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "run")
	if err != nil {
		return []string{fmt.Sprintf("the script does not parse as bash: %v", err)}
	}
	defined := map[string]bool{}
	syntax.Walk(file, func(n syntax.Node) bool {
		if fn, ok := n.(*syntax.FuncDecl); ok && contains(prShellFunctions, fn.Name.Value) {
			defined[fn.Name.Value] = true
		}
		return true
	})
	layoutDecls := map[*syntax.FuncDecl]bool{}
	layoutCalls := map[*syntax.CallExpr]bool{}
	listedLayout(file.Stmts, nil, layoutDecls, layoutCalls)
	found := map[string]bool{}
	problem := func(format string, args ...any) { found[fmt.Sprintf(format, args...)] = true }
	call := func(pos syntax.Pos, name string, safe bool) {
		switch {
		case name == "":
			problem("line %d: a command whose name is not a plain word", pos.Line())
		case defined[name] && safe:
		case defined[name]:
			problem("line %d: %q is called where it may not be defined yet: a listed function is called only after the last listed definition of its block, or inside a listed function's body", pos.Line(), name)
		case contains(prShellBuiltins, name), contains(prBaseTools, name):
		case (name == "go" || name == "node") && tools[name]:
		case name == "go" || name == "node":
			problem("line %d: %s runs before a setup-%s step", pos.Line(), name, name)
		default:
			problem("line %d: command %q is not in the allow-list", pos.Line(), name)
		}
	}
	syntax.Walk(file, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.FuncDecl:
			switch {
			case !contains(prShellFunctions, x.Name.Value):
				problem("line %d: function %q is defined, but only the listed functions may be", x.Pos().Line(), x.Name.Value)
			case !layoutDecls[x]:
				problem("line %d: listed function %q is not defined as a top-level { } or ( ) statement of the script or of a listed function's body", x.Pos().Line(), x.Name.Value)
			}
		case *syntax.CallExpr:
			if len(x.Args) > 0 {
				call(x.Pos(), x.Args[0].Lit(), layoutCalls[x])
			}
		case *syntax.DeclClause:
			// local, export and the like parse apart from a call; the walk
			// still reaches any $(...) in their arguments.
			call(x.Pos(), x.Variant.Value, false)
		}
		return true
	})
	problems := make([]string, 0, len(found))
	for p := range found {
		problems = append(problems, p)
	}
	sort.Strings(problems)
	return problems
}

// prRunStep is a fixture step: the script, indented as a YAML block, and an
// optional extra step line such as `shell: bash`.
func prRunStep(script, extra string) string {
	var b strings.Builder
	b.WriteString("      - run: |\n")
	for _, l := range strings.Split(script, "\n") {
		if l == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString("          " + l + "\n")
	}
	if extra != "" {
		b.WriteString("        " + extra + "\n")
	}
	return b.String()
}

// runGuardProblems runs the run guard over a fixture set and returns its
// problems, with the number of run steps it saw.
func runGuardProblems(files map[string]string) ([]string, int) {
	n := 0
	w := walkPR(files, func(where string, step map[string]any, job *prJob) []string {
		n++
		return runStepProblems(where, step, job)
	})
	return append(w.problems, w.hookProblems...), n
}

func TestPRWorkflowRunCommandsAllowListed(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real tree", func(t *testing.T) {
		files := trackedWorkflowFiles(t, root)
		problems, n := runGuardProblems(files)
		if n < 20 {
			t.Fatalf("only %d run steps reached: the walk is not reading the real workflows", n)
		}
		if len(problems) > 0 {
			t.Fatalf("PR-reachable run steps start commands QB cannot rely on:\n%s", strings.Join(problems, "\n"))
		}
	})

	const wfPath = ".github/workflows/pr.yml"
	setupGo := prUsesStep("actions/setup-go@v6")
	setupNode := prUsesStep("actions/setup-node@v7")
	pr := func(steps string) map[string]string {
		return map[string]string{wfPath: prFixture("pull_request", "", steps)}
	}
	run := func(script string) map[string]string { return pr(prRunStep(script, "")) }
	withDefaults := func(workflow, job string) map[string]string {
		src := prFixture("pull_request", "", prRunStep("echo hi", ""))
		if job != "" {
			src = strings.Replace(src, "    steps:\n", "    defaults:\n      run:\n        shell: "+job+"\n    steps:\n", 1)
		}
		if workflow != "" {
			src = strings.Replace(src, "jobs:\n", "defaults:\n  run:\n    shell: "+workflow+"\njobs:\n", 1)
		}
		return map[string]string{wfPath: src}
	}
	action := func(steps string) map[string]string {
		return map[string]string{
			wfPath:                         prFixture("pull_request", "", setupGo+prUsesStep("./.github/actions/x")+prRunStep("go version", "")),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n" + steps,
		}
	}

	fails := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"yq", run("yq --version"), `"yq" is not in the allow-list`},
		{"yq after a pipe", run("git log | yq ."), `"yq"`},
		{"yq in a substitution", run("echo \"$(yq .)\""), `"yq"`},
		{"yq in a backtick substitution", run("echo `yq .`"), `"yq"`},
		{"yq in an assignment", run("x=$(yq .)"), `"yq"`},
		{"yq in a parameter default", run("echo ${x:-$(yq .)}"), `"yq"`},
		{"yq in a function body", run("f() { yq .; }\nf"), `"yq"`},
		{"yq in a for body", run("for a in 1 2; do yq .; done"), `"yq"`},
		{"yq in an if condition", run("if yq .; then :; fi"), `"yq"`},
		{"yq in an or group", run("git x || { yq .; }"), `"yq"`},
		{"yq in a subshell", run("(yq .)"), `"yq"`},
		{"yq in a case arm", run("case a in a) yq . ;; esac"), `"yq"`},
		{"yq in a process substitution", run("cat <(yq .)"), `"cat"`},
		{"yq in a heredoc substitution", run("cat <<EOF\n$(yq .)\nEOF"), `"yq"`},
		{"yq in a redirect target", run("echo > $(yq .)"), `"yq"`},
		{"docker-adjacent tool", run("docker-compose up"), `"docker-compose"`},
		{"env yq", run("env yq ."), `"env"`},
		{"xargs yq", run("echo | xargs yq"), `"xargs"`},
		{"bash -c", run("bash -c 'yq .'"), `"bash"`},
		{"sh -c", run("sh -c 'yq .'"), `"sh"`},
		{"eval", run("eval 'yq .'"), `"eval"`},
		{"source", run("source ./x.sh"), `"source"`},
		{"dot", run(". ./x.sh"), `"."`},
		{"exec", run("exec yq ."), `"exec"`},
		{"command", run("command yq ."), `"command"`},
		{"time", run("time yq ."), `"yq"`},
		{"declare", run("declare x=$(yq .)"), `"declare"`},
		{"variable command", run("c=yq\n$c ."), "not a plain word"},
		{"quoted command", run(`"yq" .`), "not a plain word"},
		{"brace command", run("{git,yq} ."), `"{git,yq}"`},
		{"expression command", run("${{ inputs.cmd }} x"), `"GHAEXPR"`},
		{"escaped command", run(`g\it status`), `"g\\it"`},
		{"path command", run("./tools/x"), `"./tools/x"`},
		{"command behind a continuation", run("true && \\\n  yq ."), `"yq"`},
		{"command after a comment line", run("echo hi # yq in a comment\nyq ."), `"yq"`},
		{"line number", run("echo a\necho b\nyq ."), "line 3"},
		{"go with no setup-go", run("go test ./..."), "go runs before a setup-go step"},
		{"node with no setup-node", run("node a.js"), "node runs before a setup-node step"},
		{"go with only setup-node", pr(setupNode + prRunStep("go test", "")), "go runs before a setup-go step"},
		{"node before setup-node", pr(prRunStep("node a.js", "") + setupNode), "node runs before a setup-node step"},
		{"go after a conditional setup-go", pr(strings.Replace(setupGo, "- uses", "- if: github.ref == 'x'\n        uses", 1) + prRunStep("go test", "")), "go runs before a setup-go step"},
		{"go in a later job", map[string]string{wfPath: prFixture("pull_request", "", setupGo) +
			"  k:\n    runs-on: ubuntu-latest\n    steps:\n" + prRunStep("go test", "")}, "go runs before a setup-go step"},
		{"unparseable script", run("if then fi ("), "does not parse as bash"},
		{"unterminated quote", run("echo 'x"), "does not parse as bash"},
		{"unterminated substitution", run("echo $(git x"), "does not parse as bash"},
		{"shell python", pr(prRunStep("print(1)", "shell: python")), `shell "python" is not bash`},
		{"shell pwsh", pr(prRunStep("echo hi", "shell: pwsh")), `shell "pwsh"`},
		{"shell sh", pr(prRunStep("echo hi", "shell: sh")), `shell "sh"`},
		{"shell with a custom template", pr(prRunStep("echo hi", "shell: bash {0} yq")), "is not bash"},
		{"shell that is not a string", pr(prRunStep("echo hi", "shell: [bash]")), "shell is not a string"},
		{"workflow default shell python", withDefaults("python", ""), `shell "python"`},
		{"job default shell python", withDefaults("bash", "python"), `shell "python"`},
		{"job default shell over a bash workflow default", withDefaults("", "pwsh"), `shell "pwsh"`},
		{"run that is not a string", pr("      - run: [a]\n"), "run is not a string"},
		{"composite step with no shell", action("    - run: echo hi\n"), "composite run step has no shell"},
		{"composite step with no default shell inherited", map[string]string{
			wfPath:                         strings.Replace(prFixture("pull_request", "", prUsesStep("./.github/actions/x")), "jobs:\n", "defaults:\n  run:\n    shell: bash\njobs:\n", 1),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - run: echo hi\n",
		}, "composite run step has no shell"},
		{"yq in a composite action", action("    - run: yq .\n      shell: bash\n"), `"yq"`},
		{"yq in a reusable workflow", map[string]string{
			wfPath:                      "on: pull_request\njobs:\n  j:\n    uses: ./.github/workflows/lib.yml\n",
			".github/workflows/lib.yml": prFixture("workflow_call", "", prRunStep("yq .", "")),
		}, "lib.yml job j step 1"},
		{"yq in a merge_group workflow", map[string]string{wfPath: prFixture("merge_group", "", prRunStep("yq .", ""))}, `"yq"`},
		{"yq in a pull_request_target workflow", map[string]string{wfPath: prFixture("pull_request_target", "", prRunStep("yq .", ""))}, `"yq"`},
		{"yq in a job whose if is not push only", map[string]string{
			wfPath: prFixture("pull_request", "github.event_name != 'push'", prRunStep("yq .", ""))}, `"yq"`},
		{"unknown command among known ones", run("git x\nmake y\nnotatool z\necho done"), `"notatool"`},
		{"function not on the list", run("f() { git x; }\nf"), `function "f" is defined`},
		{"uncalled function not on the list", run("f() { :; }"), `function "f" is defined`},
		{"function named after a tool", run("yq() { :; }\nyq ."), `function "yq" is defined`},
		{"call of a function named after a tool", run("yq() { :; }\nyq ."), `command "yq" is not in the allow-list`},
		{"function in a subshell body", run("f() ( yq . )\nf"), `"yq"`},
		{"function nested in a listed one", run("qb_err() { f() { :; }; }"), `function "f" is defined`},
		{"tool in a function redirect", run("f() { yq() { :; }; } > \"$(yq --version)\"; f"), `command "yq" is not in the allow-list`},
		{"tool defined in a function redirect body", run("f() { yq() { :; }; } > \"$(yq --version)\"; f"), `function "yq" is defined`},
		{"listed name the script does not define", run("qb_err x"), `command "qb_err" is not in the allow-list`},
		{"listed function called before its definition", run("qb_have x\nqb_have() { git x; }"), `"qb_have" is called where it may not be defined yet`},
		{"listed function called before its definition in a substitution", run("b=$(qb_have x)\nqb_have() { git x; }"), `"qb_have" is called where it may not be defined yet`},
		{"call between two top-level definitions", run("qb_err() { echo x; }\nqb_err a\nqb_anc() { git x; }\nqb_anc"), `"qb_err" is called where it may not be defined yet`},
		{"call on the same line as a later definition", run("qb_err() { echo x; }; qb_err a; qb_anc() { git x; }"), `"qb_err" is called where it may not be defined yet`},
		{"call before a nested definition in a listed body", run("qb_diff_base() {\n  qb_err a\n  qb_err() { echo x; }\n}\nqb_diff_base"), `"qb_err" is called where it may not be defined yet`},
		{"call of a nested helper from top level", run("qb_diff_base() {\n  qb_err() { echo x; }\n}\nqb_diff_base\nqb_err a"), `"qb_err" is called where it may not be defined yet`},
		{"call of a helper nested in a sibling", run("qb_diff_base() {\n  qb_err() { echo x; }\n}\nqb_default() { qb_err a; }\nqb_diff_base\nqb_default"), `"qb_err" is called where it may not be defined yet`},
		{"listed definition in an if", run("if true; then qb_err() { echo x; }; fi\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"call of a listed definition in an if", run("if true; then qb_err() { echo x; }; fi\nqb_err a"), `"qb_err" is called where it may not be defined yet`},
		{"listed definition in a subshell", run("( qb_err() { echo x; } )\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition in a loop", run("for i in 1; do qb_err() { echo x; }; done\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition in an and list", run("true && qb_err() { echo x; }\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition in a substitution", run("x=$(qb_err() { echo x; })\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition backgrounded", run("qb_err() { echo x; } &\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition in an unlisted function", run("f() { qb_err() { echo x; }; }\nf\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition nested in a branch of a listed body", run("qb_diff_base() {\n  if true; then qb_err() { echo x; }; fi\n  qb_err a\n}\nqb_diff_base"), `listed function "qb_err" is not defined as a top-level`},
		{"listed definition whose body is not a group", run("qb_err() if true; then echo x; fi\nqb_err a"), `listed function "qb_err" is not defined as a top-level`},
		{"tool in a listed function", run("qb_err() { yq .; }\nqb_err"), `"yq"`},
		{"uncalled function calling an undefined name", run("qb_err() { notatool; }"), `"notatool"`},
		{"go after setup-go in a composite whose step has if: false", map[string]string{
			wfPath:                         prFixture("pull_request", "", "      - if: false\n        uses: ./.github/actions/x\n"+prRunStep("go test ./...", "")),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: actions/setup-go@v6\n",
		}, "go runs before a setup-go step"},
		{"go after setup-go in a composite whose step may fail", map[string]string{
			wfPath:                         prFixture("pull_request", "", "      - continue-on-error: true\n        uses: ./.github/actions/x\n"+prRunStep("go test ./...", "")),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: actions/setup-go@v6\n",
		}, "go runs before a setup-go step"},
		{"go after setup-go in a composite nested under a conditional composite", map[string]string{
			wfPath:                         prFixture("pull_request", "", "      - if: false\n        uses: ./.github/actions/x\n"+prRunStep("go test ./...", "")),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: ./.github/actions/y\n",
			".github/actions/y/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: actions/setup-go@v6\n",
		}, "go runs before a setup-go step"},
		{"node after a conditional setup-node inside a composite", action("    - if: false\n      uses: actions/setup-node@v7\n    - run: node a.js\n      shell: bash\n"), "node runs before a setup-node step"},
		{"go after a setup-go that may fail", pr(strings.Replace(setupGo, "- uses", "- continue-on-error: true\n        uses", 1) + prRunStep("go test", "")), "go runs before a setup-go step"},
		{"yq inside a conditional composite is still read", map[string]string{
			wfPath:                         prFixture("pull_request", "", "      - if: false\n        uses: ./.github/actions/x\n"),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - run: yq .\n      shell: bash\n",
		}, `"yq"`},
	}
	for _, tc := range fails {
		t.Run("fails: "+tc.name, func(t *testing.T) {
			problems, n := runGuardProblems(tc.files)
			if len(problems) == 0 {
				t.Fatalf("no problem reported for %v", tc.files)
			}
			if n == 0 {
				t.Fatalf("no run step was reached for %v", tc.files)
			}
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("problems %v do not mention %q", problems, tc.want)
			}
		})
	}

	passes := []struct {
		name  string
		files map[string]string
	}{
		{"quoted pipe in an argument", run("git log --format='%h|%s' | git x\necho 'a | yq .'\nmake x A=\"b|c\"")},
		{"for loop", run("for r in $RESULTS; do\n  [ \"$r\" = success ] || { echo \"bad $r\"; exit 1; }\ndone")},
		{"while loop", run("while read -r l; do echo \"$l\"; done < list.txt")},
		{"assignment from a command", run("x=$(git rev-parse HEAD)\necho \"$x\"")},
		{"assignment only", run("x=1 y=2")},
		{"expression", run("echo ${{ github.sha }} \"${{ secrets.X }}\"\nmake t TAG=x:${{ github.sha }}")},
		{"expression across lines", run("echo ${{ format('{0}',\n  github.sha) }}")},
		{"heredoc", run("sha256sum -c <<'SUMS'\nabc  file.tgz\nSUMS\ncat_not_run=1")},
		{"heredoc with a quoted command word", run("echo <<'EOF'\nyq .\nEOF")},
		{"prefix assignment", run("VAR=x make test")},
		{"path prefix assignment", run("PATH=\"$RUNNER_TEMP:$PATH\" make tailwind")},
		{"builtins", run("set -euo pipefail\ncd \"$RUNNER_TEMP\"\nexport A=1\nlocal_x=1\nprintf '%s' x\ntest -f a\n[ -f a ]\n:\ntrue\nfalse")},
		{"listed function and local", run("qb_diff_base() {\n  local a=$(git rev-parse HEAD) b\n  read -r b <<<\"$a\"\n  shift || true\n  return 0\n}\nqb_diff_base")},
		{"listed functions defined in a listed body", run("qb_diff_base() {\n  qb_err() { echo \"$1\" >&2; }\n  qb_anc() { git merge-base --is-ancestor \"$1\" \"$2\"; }\n  qb_anc a b || qb_err no\n}\nqb_diff_base")},
		{"nested helper layout of the diff-base twin", run("set -euo pipefail\nqb_diff_base() {\n  local head sha=\"\"\n  head=$(git rev-parse HEAD) || return 1\n  qb_err() { echo \"$1\" >&2; }\n  qb_commit() { git rev-parse --verify -q \"$1\"; }\n  qb_anc() { git merge-base --is-ancestor \"$1\" \"$2\"; }\n  qb_have() {\n    qb_commit \"$1\" >/dev/null \\\n      || { git fetch -q origin \"$1\" && qb_commit \"$1\" >/dev/null; }\n  }\n  qb_default() { git merge-base x \"$head\" || { qb_err no; return 1; }; }\n  case \"$E\" in\n    push) if ! qb_have a; then qb_err x; return 1; fi; sha=$(qb_default) ;;\n    *) sha=$(qb_default) || return 1 ;;\n  esac\n  if ! qb_anc \"$sha\" \"$head\"; then qb_err y; return 1; fi\n  qb_commit \"$sha\"\n}\nBASE=$(qb_diff_base)\nif [ -n \"$BASE\" ] && qb_diff_base >/dev/null | git x; then echo \"sha=$BASE\"; fi")},
		{"top-level definitions block then calls", run("qb_err() { echo x; }\nqb_anc() ( git x; qb_err y )\nqb_anc a || qb_err b")},
		{"helper calling a sibling defined after it", run("qb_have() { qb_commit a; }\nqb_commit() { git x; }\nqb_have")},
		{"setup-go whose failure stops the job", pr(strings.Replace(setupGo, "- uses", "- continue-on-error: false\n        uses", 1) + prRunStep("go test", ""))},
		{"runner tools", run("git x\nmake y\ncurl -fsSL u\ntar xzf a\nsha256sum -c s\nchmod +x a\ncp a b\ndocker login")},
		{"pipeline and groups", run("git a | make b && { cp a b; } || (git c)")},
		{"comment only", run("# yq .\n")},
		{"comment after a command", run("echo hi # yq .")},
		{"continuation inside arguments", run("echo a \\\n  yq")},
		{"empty run", run("")},
		{"go after setup-go", pr(setupGo + prRunStep("go test ./...\ngo vet ./...", ""))},
		{"node after setup-node", pr(setupNode + prRunStep("node a.js", ""))},
		{"go and node after both", pr(setupGo + setupNode + prRunStep("go build && node a.js", ""))},
		{"go in a later step than setup-go", pr(setupGo + prRunStep("echo x", "") + prRunStep("go test", ""))},
		{"go in a substitution after setup-go", pr(setupGo + prRunStep("v=$(go version)", ""))},
		{"setup in a composite action", action("    - uses: actions/setup-node@v7\n    - run: node a.js\n      shell: bash\n")},
		{"setup-go before a composite action's step", pr(setupGo + prUsesStep("./.github/actions/x") + prRunStep("go test", ""))},
		{"explicit bash shell", pr(prRunStep("echo hi", "shell: bash"))},
		{"bash with the default template", pr(prRunStep("echo hi", "shell: bash -e {0}"))},
		{"bash with pipefail", pr(prRunStep("echo hi", "shell: bash --noprofile --norc -eo pipefail {0}"))},
		{"workflow default shell bash", withDefaults("bash", "")},
		{"job default shell bash", withDefaults("", "bash")},
		{"step shell over a python default", map[string]string{wfPath: strings.Replace(withDefaults("python", "")[wfPath], "- run: |", "- shell: bash\n        run: |", 1)}},
		{"composite step with a shell", action("    - run: echo hi\n      shell: bash\n")},
		{"yq in a job no pull request reaches", map[string]string{wfPath: prFixture("push", "", prRunStep("yq .", ""))}},
		{"yq in a push-only job", map[string]string{
			wfPath: prFixture("pull_request", "github.event_name == 'push' && github.ref == 'refs/heads/main'", prRunStep("yq .", ""))}},
		{"uses step with no run", pr(prUsesStep("actions/checkout@v7"))},
	}
	for _, tc := range passes {
		t.Run("passes: "+tc.name, func(t *testing.T) {
			if tc.name == "setup-go before a composite action's step" {
				tc.files[".github/actions/x/action.yml"] = prCompositeAction
			}
			problems, _ := runGuardProblems(tc.files)
			if len(problems) > 0 {
				t.Fatalf("unexpected problems: %v", problems)
			}
		})
	}

	t.Run("a run step with its own uses is judged for both", func(t *testing.T) {
		files := pr("      - uses: docker/login-action@x\n        run: yq .\n        shell: bash\n")
		problems, _ := runGuardProblems(files)
		joined := strings.Join(problems, "\n")
		if !strings.Contains(joined, "docker/login-action@x") || !strings.Contains(joined, `"yq"`) {
			t.Fatalf("want both the action and the command refused, got %v", problems)
		}
	})
}
