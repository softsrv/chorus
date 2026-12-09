package archtest

import (
	"bytes"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The PR-reachable workflow guard. A check that runs on a pull request must be
// runnable before the pull request, in QB's environment, so every step a pull
// request or merge-group run can reach may use only the actions listed here
// and local composite actions under .github/actions/. Everything else (a
// remote reusable workflow, a docker/* action, a docker:// image, a local path
// outside .github/actions/) fails: the list says what is accepted, and the
// rest is refused, so a new form is refused without being named.
//
// The guard reads workflow and action YAML only. The commands a step runs, and
// the make recipes and scripts it calls, are not read here.

// prAllowedActions are the remote actions a PR-reachable step may use, by
// owner/name. Any ref is accepted, so dependabot bumps pass.
var prAllowedActions = []string{"actions/checkout", "actions/setup-go", "actions/setup-node"}

const (
	prWorkflowDir = ".github/workflows/"
	prActionDir   = ".github/actions/"
)

// prTriggers are the events that make a workflow run on a pull request, as a
// check: pull_request_target runs from the base branch on every pull request.
var prTriggers = []string{"pull_request", "pull_request_target", "merge_group"}

// prWalk walks the workflows a pull request can reach. files maps a slash
// path relative to the repository root to its text: every workflow under
// .github/workflows/ and every action file under .github/actions/.
type prWalk struct {
	files    map[string]string
	seen     map[string]bool // workflows already walked
	active   map[string]bool // composite actions being walked: a cycle guard
	problems []string
	// hook, when set, is called for every `run:` step of a reachable job, in
	// order, and its problems are kept apart from the action problems.
	hook         prStepHook
	hookProblems []string
}

// prJob is what a job has by the time a step runs, for a step hook: the tools
// its earlier steps installed, the default shell it inherits and whether the
// step belongs to a composite action (which inherits no default shell).
type prJob struct {
	tools     map[string]bool
	shell     any // defaults.run.shell of the job, else of the workflow; nil when unset
	composite bool
	container bool // the job sets `container:`: its steps default to sh, not bash
}

// prStepHook judges one `run:` step.
type prStepHook func(where string, step map[string]any, job *prJob) []string

// prSetupTools maps the actions that put a tool on PATH to that tool.
var prSetupTools = map[string]string{"actions/setup-go": "go", "actions/setup-node": "node"}

func (w *prWalk) problem(format string, args ...any) {
	w.problems = append(w.problems, fmt.Sprintf(format, args...))
}

// checkPRWorkflows returns every problem found in the jobs a pull_request or
// merge_group run can reach: the workflows those events trigger, the local
// reusable workflows their jobs call and the local composite actions their
// steps use. It returns nothing when all of them pass.
func checkPRWorkflows(files map[string]string) []string {
	return walkPR(files, nil).problems
}

// walkPR walks the reachable jobs of files, calling hook (if any) on every
// run step.
func walkPR(files map[string]string, hook prStepHook) *prWalk {
	w := &prWalk{files: files, seen: map[string]bool{}, active: map[string]bool{}, hook: hook}
	names := make([]string, 0, len(files))
	for name := range files {
		if isWorkflowFile(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		doc, err := prDecode(files[name])
		if err != nil {
			w.problem("%s: %v", name, err)
			continue
		}
		if triggersOnPR(doc["on"]) {
			w.workflow(name)
		}
	}
	return w
}

// isWorkflowFile reports whether a path is a workflow GitHub reads: a .yml or
// .yaml file directly under .github/workflows/.
func isWorkflowFile(name string) bool {
	rest, ok := strings.CutPrefix(name, prWorkflowDir)
	return ok && !strings.Contains(rest, "/") && (strings.HasSuffix(rest, ".yml") || strings.HasSuffix(rest, ".yaml"))
}

func prDecode(src string) (map[string]any, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("empty document")
	}
	return doc, nil
}

// triggersOnPR reports whether an `on:` value (a string, a list or a mapping)
// names pull_request, pull_request_target or merge_group.
func triggersOnPR(on any) bool {
	var events []string
	switch v := on.(type) {
	case string:
		events = []string{v}
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				events = append(events, s)
			}
		}
	case map[string]any:
		for e := range v {
			events = append(events, e)
		}
	}
	for _, e := range events {
		for _, t := range prTriggers {
			if e == t {
				return true
			}
		}
	}
	return false
}

// jobPushOnly reports whether a job's `if:` scopes it to a push: only when
// `github.event_name == 'push'` is a whole `&&` conjunct, and the expression
// has no `||`, no `!` and no parenthesis. Anything else, including an absent
// condition, keeps the job in scope.
func jobPushOnly(cond any) bool {
	expr, ok := cond.(string)
	if !ok {
		return false
	}
	expr = strings.TrimSpace(expr)
	if inner, ok := strings.CutPrefix(expr, "${{"); ok {
		inner, ok = strings.CutSuffix(inner, "}}")
		if !ok {
			return false
		}
		expr = inner
	}
	if strings.ContainsAny(expr, "!()") || strings.Contains(expr, "||") || strings.Contains(expr, "${{") {
		return false
	}
	found := false
	for _, part := range strings.Split(expr, "&&") {
		part = strings.Join(strings.Fields(part), " ")
		if strings.Count(part, "'")%2 != 0 {
			return false // a quoted string held `&&`: not a plain conjunction
		}
		if part == "github.event_name == 'push'" {
			found = true
		}
	}
	return found
}

// workflow checks every job of one reachable workflow file.
func (w *prWalk) workflow(name string) {
	if w.seen[name] {
		return
	}
	w.seen[name] = true
	doc, err := prDecode(w.files[name])
	if err != nil {
		w.problem("%s: %v", name, err)
		return
	}
	jobs, ok := doc["jobs"].(map[string]any)
	if !ok {
		w.problem("%s: jobs is not a mapping", name)
		return
	}
	ids := make([]string, 0, len(jobs))
	for id := range jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	wfShell := defaultShell(doc)
	for _, id := range ids {
		job, ok := jobs[id].(map[string]any)
		if !ok {
			w.problem("%s job %s: not a mapping", name, id)
			continue
		}
		if jobPushOnly(job["if"]) {
			continue
		}
		where := fmt.Sprintf("%s job %s", name, id)
		if uses, has := job["uses"]; has {
			w.reusable(where, uses)
			continue
		}
		pj := &prJob{tools: map[string]bool{}, shell: wfShell}
		if _, has := job["container"]; has {
			pj.container = true
		}
		if s := defaultShell(job); s != nil {
			pj.shell = s
		}
		w.steps(where, job["steps"], pj)
	}
}

// defaultShell returns defaults.run.shell of a workflow or job mapping, nil
// when it sets none.
func defaultShell(m map[string]any) any {
	defaults, ok := m["defaults"].(map[string]any)
	if !ok {
		return nil
	}
	run, ok := defaults["run"].(map[string]any)
	if !ok {
		return nil
	}
	return run["shell"]
}

// reusable follows a job-level `uses:`; only a local workflow file directly
// under .github/workflows/ is accepted.
func (w *prWalk) reusable(where string, uses any) {
	ref, ok := uses.(string)
	if !ok {
		w.problem("%s: uses is not a string", where)
		return
	}
	target, ok := localPath(ref, prWorkflowDir)
	if !ok || !isWorkflowFile(target) {
		w.problem("%s: reusable workflow %q is not a local file under %s", where, ref, prWorkflowDir)
		return
	}
	if _, has := w.files[target]; !has {
		w.problem("%s: reusable workflow %q does not exist", where, ref)
		return
	}
	w.workflow(target)
}

// localPath returns the repository-relative path of a `./...` reference when
// it is already clean (no `..`, `.`, doubled or trailing slash) and sits under
// dir.
func localPath(ref, dir string) (string, bool) {
	rel, ok := strings.CutPrefix(ref, "./")
	if !ok || rel != path.Clean(rel) || !strings.HasPrefix(rel, dir) || rel == dir {
		return "", false
	}
	return rel, true
}

// steps checks the steps of a job or a composite action, in order: job is the
// job they belong to, shared by the steps of the composite actions they use.
func (w *prWalk) steps(where string, raw any, job *prJob) {
	steps, ok := raw.([]any)
	if !ok {
		w.problem("%s: steps is not a list", where)
		return
	}
	for i, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			w.problem("%s step %d: not a mapping", where, i+1)
			continue
		}
		here := fmt.Sprintf("%s step %d", where, i+1)
		// A step whose `if:` names failure(), always() or cancelled() can run
		// after an earlier step failed, when a setup step before it was
		// skipped: it is judged with no tools credited (fail closed).
		eff := job
		if stepRunsAfterFailure(step) {
			eff = job.withNoTools()
		}
		if _, has := step["run"]; has && w.hook != nil {
			w.hookProblems = append(w.hookProblems, w.hook(here, step, eff)...)
		}
		uses, has := step["uses"]
		if !has {
			continue
		}
		ref, ok := uses.(string)
		if !ok {
			w.problem("%s step %d: uses is not a string", where, i+1)
			continue
		}
		// A step that may not run (an `if:`), or whose failure is ignored
		// (`continue-on-error`), installs nothing the job can count on: its
		// own steps are still checked, but against a copy of the job's tools,
		// so a setup inside it does not flow out to the steps after it.
		inJob := eff
		if stepMayNotRun(step) {
			inJob = eff.withPrivateTools()
		}
		w.step(here, ref, inJob)
		if !stepMayNotRun(step) {
			name, _, _ := strings.Cut(ref, "@")
			if tool, ok := prSetupTools[name]; ok {
				job.tools[tool] = true
			}
		}
	}
}

// stepMayNotRun reports whether a step can be skipped or fail without
// stopping the job: it has an `if:` (any value; it is not evaluated), or a
// `continue-on-error` that is not literally false.
func stepMayNotRun(step map[string]any) bool {
	if _, conditional := step["if"]; conditional {
		return true
	}
	coe, has := step["continue-on-error"]
	return has && coe != false
}

// stepRunsAfterFailure reports whether a step's `if:` names a status function
// that lets it run after an earlier step failed or the run was cancelled
// (failure(), always(), cancelled(); GitHub reads function names without
// regard to case). The expression is not evaluated: any mention counts.
func stepRunsAfterFailure(step map[string]any) bool {
	cond, ok := step["if"].(string)
	return ok && prStatusFunc.MatchString(cond)
}

var prStatusFunc = regexp.MustCompile(`(?i)\b(failure|always|cancelled)\s*\(`)

// withNoTools returns a copy of job that has no tool installed.
func (j *prJob) withNoTools() *prJob {
	out := *j
	out.tools = map[string]bool{}
	return &out
}

// withPrivateTools returns a copy of job whose tool map is its own: what the
// copy's steps install is not seen by the job.
func (j *prJob) withPrivateTools() *prJob {
	out := *j
	out.tools = make(map[string]bool, len(j.tools))
	for k, v := range j.tools {
		out.tools[k] = v
	}
	return &out
}

// step checks one `uses:` reference of a step.
func (w *prWalk) step(where, ref string, job *prJob) {
	if strings.HasPrefix(ref, "./") {
		dir, ok := localPath(ref, prActionDir)
		if !ok {
			w.problem("%s: local action %q is not a clean path under %s", where, ref, prActionDir)
			return
		}
		w.action(where, ref, dir, job)
		return
	}
	name, version, ok := strings.Cut(ref, "@")
	if ok && version != "" {
		for _, allowed := range prAllowedActions {
			if name == allowed {
				return
			}
		}
	}
	w.problem("%s: uses %q is not in the allow-list %v or a local action under %s", where, ref, prAllowedActions, prActionDir)
}

// action checks a local composite action: its file must exist, be composite
// and have allow-listed steps.
func (w *prWalk) action(where, ref, dir string, job *prJob) {
	file := dir + "/action.yml"
	src, has := w.files[file]
	if !has {
		file = dir + "/action.yaml"
		src, has = w.files[file]
	}
	if !has {
		w.problem("%s: local action %q has no action.yml or action.yaml", where, ref)
		return
	}
	if w.active[file] {
		w.problem("%s: local action %q uses itself", where, ref)
		return
	}
	w.active[file] = true
	defer delete(w.active, file)
	doc, err := prDecode(src)
	if err != nil {
		w.problem("%s: %v", file, err)
		return
	}
	runs, ok := doc["runs"].(map[string]any)
	if !ok || runs["using"] != "composite" {
		w.problem("%s: a local action must be composite (runs.using: composite)", file)
		return
	}
	inner := *job // shares the tools map: the action's steps count for the job's later steps
	inner.shell, inner.composite = nil, true
	w.steps(file, runs["steps"], &inner)
}

// trackedWorkflowFiles reads every tracked file the guard needs: workflows
// under .github/workflows/ and action files under .github/actions/.
func trackedWorkflowFiles(t *testing.T, repoRoot string) map[string]string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", "-C", repoRoot, "ls-files", "-z", "--", ".github/workflows", ".github/actions")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files in %s: %v: %s", repoRoot, err, strings.TrimSpace(stderr.String()))
	}
	files := map[string]string{}
	for _, f := range strings.Split(string(out), "\x00") {
		base := path.Base(f)
		switch {
		case f == "":
		case isWorkflowFile(f):
			files[f] = readRepoFile(t, repoRoot, f)
		case strings.HasPrefix(f, prActionDir) && (base == "action.yml" || base == "action.yaml"):
			files[f] = readRepoFile(t, repoRoot, f)
		}
	}
	return files
}

// prFixture builds a one-job workflow file text with the given triggers, job
// `if:` line (empty for none) and step lines.
func prFixture(on, ifLine, steps string) string {
	var b strings.Builder
	b.WriteString("name: fixture\non: " + on + "\njobs:\n  j:\n    runs-on: ubuntu-latest\n")
	if ifLine != "" {
		b.WriteString("    if: " + ifLine + "\n")
	}
	b.WriteString("    steps:\n" + steps)
	return b.String()
}

func prUsesStep(ref string) string { return "      - uses: " + ref + "\n" }

const prCompositeAction = "runs:\n  using: composite\n  steps:\n    - run: echo hi\n      shell: bash\n"

func TestPRWorkflowActionsAllowListed(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real tree", func(t *testing.T) {
		files := trackedWorkflowFiles(t, root)
		if _, has := files[".github/workflows/ci.yml"]; !has {
			t.Fatalf("ci.yml not read; files: %v", files)
		}
		if problems := checkPRWorkflows(files); len(problems) > 0 {
			t.Fatalf("PR-reachable jobs use actions QB cannot run:\n%s", strings.Join(problems, "\n"))
		}
	})

	const wfPath = ".github/workflows/pr.yml"
	pr := func(steps string) map[string]string {
		return map[string]string{wfPath: prFixture("pull_request", "", steps)}
	}
	fails := map[string]struct {
		files map[string]string
		want  string
	}{
		"local action outside .github/actions": {pr(prUsesStep("./.qb")), `"./.qb"`},
		"local tools path":                     {pr(prUsesStep("./tools/x")), `"./tools/x"`},
		"docker action":                        {pr(prUsesStep("docker/build-push-action@x")), "docker/build-push-action@x"},
		"unknown owner":                        {pr(prUsesStep("someone/else@v1")), "someone/else@v1"},
		"docker image":                         {pr(prUsesStep("docker://alpine")), "docker://alpine"},
		"allowed name with a subpath":          {pr(prUsesStep("actions/checkout/sub@v1")), "actions/checkout/sub@v1"},
		"allowed name without a ref":           {pr(prUsesStep("actions/checkout")), `"actions/checkout"`},
		"allowed name in other case":           {pr(prUsesStep("Actions/Checkout@v1")), "Actions/Checkout@v1"},
		"escaping local action": {pr(prUsesStep("./.github/actions/../../.qb")),
			"not a clean path under .github/actions/"},
		"local action path with a dot segment": {pr(prUsesStep("./.github/actions/./x")), "not a clean path"},
		"local action directory itself":        {pr(prUsesStep("./.github/actions/")), "not a clean path"},
		"missing local action":                 {pr(prUsesStep("./.github/actions/nope")), "has no action.yml"},
		"local action with a bad nested step": {
			map[string]string{
				wfPath:                                 prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
				".github/actions/x/action.yml":         "runs:\n  using: composite\n  steps:\n    - uses: docker/login-action@x\n",
				".github/actions/unrelated/action.yml": prCompositeAction,
			}, "docker/login-action@x"},
		"local action that is not composite": {
			map[string]string{
				wfPath:                         prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
				".github/actions/x/action.yml": "runs:\n  using: node20\n  main: index.js\n",
			}, "must be composite"},
		"local action that is a docker image": {
			map[string]string{
				wfPath:                         prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
				".github/actions/x/action.yml": "runs:\n  using: docker\n  image: docker://alpine\n",
			}, "must be composite"},
		"nested action file of an action": {
			map[string]string{
				wfPath:                         prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
				".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: ./.github/actions/y\n",
			}, "has no action.yml"},
		"remote reusable workflow": {
			map[string]string{wfPath: "on: pull_request\njobs:\n  j:\n    uses: octo/repo/.github/workflows/w.yml@main\n"},
			"not a local file"},
		"reusable workflow outside the workflow dir": {
			map[string]string{wfPath: "on: pull_request\njobs:\n  j:\n    uses: ./tools/w.yml\n"},
			"not a local file"},
		"missing local reusable workflow": {
			map[string]string{wfPath: "on: pull_request\njobs:\n  j:\n    uses: ./.github/workflows/nope.yml\n"},
			"does not exist"},
		"reusable workflow that uses a bad action": {
			map[string]string{
				wfPath:                         "on: pull_request\njobs:\n  j:\n    uses: ./.github/workflows/lib.yml\n",
				".github/workflows/lib.yml":    "on: workflow_call\njobs:\n  b:\n    steps:\n" + prUsesStep("docker/setup-buildx-action@x"),
				".github/workflows/other.yaml": "on: push\njobs: {}\n",
			}, "lib.yml job b step 1"},
		"merge_group trigger": {
			map[string]string{wfPath: prFixture("[merge_group]", "", prUsesStep("./.qb"))}, `"./.qb"`},
		"pull_request_target trigger": {
			map[string]string{wfPath: prFixture("pull_request_target", "", prUsesStep("./.qb"))}, `"./.qb"`},
		"map trigger with a filter": {
			map[string]string{wfPath: prFixture("\n  push:\n  pull_request:\n    branches: [main]", "", prUsesStep("./.qb"))}, `"./.qb"`},
		"yaml extension": {
			map[string]string{".github/workflows/pr.yaml": prFixture("pull_request", "", prUsesStep("./.qb"))}, `"./.qb"`},
		"yaml action file": {
			map[string]string{
				wfPath:                          prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
				".github/actions/x/action.yaml": "runs:\n  using: composite\n  steps:\n    - uses: ./.qb\n",
			}, `"./.qb"`},
		"workflow that is not a mapping": {map[string]string{wfPath: "- a\n- b\n"}, "not valid YAML"},
		"job steps that are not a list": {
			map[string]string{wfPath: "on: pull_request\njobs:\n  j:\n    steps: nope\n"}, "steps is not a list"},
		"uses that is not a string": {
			map[string]string{wfPath: "on: pull_request\njobs:\n  j:\n    steps:\n      - uses: [a]\n"}, "uses is not a string"},
	}
	names := make([]string, 0, len(fails))
	for name := range fails {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		tc := fails[name]
		t.Run("fails: "+name, func(t *testing.T) {
			problems := checkPRWorkflows(tc.files)
			if len(problems) == 0 {
				t.Fatalf("no problem reported for %v", tc.files)
			}
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("problems %v do not mention %q", problems, tc.want)
			}
		})
	}

	passes := map[string]map[string]string{
		"allow-listed actions with any ref": pr(prUsesStep("actions/checkout@v7") + prUsesStep("actions/setup-go@abc # v6") +
			prUsesStep("actions/setup-node@3d3c42e5aac5ba805825da76410c181273ba90b1")),
		"a run step only": pr("      - run: make test\n"),
		"local composite action": {
			wfPath:                         prFixture("pull_request", "", prUsesStep("./.github/actions/x")),
			".github/actions/x/action.yml": "runs:\n  using: composite\n  steps:\n    - uses: actions/checkout@v7\n    - uses: ./.github/actions/y\n",
			".github/actions/y/action.yml": prCompositeAction,
		},
		"local reusable workflow": {
			wfPath:                      "on: pull_request\njobs:\n  j:\n    uses: ./.github/workflows/lib.yml\n    with:\n      push: false\n",
			".github/workflows/lib.yml": "on: workflow_call\njobs:\n  b:\n    steps:\n" + prUsesStep("actions/setup-go@v6"),
		},
		"a bad action in a workflow no pull request reaches": {
			".github/workflows/push.yml": prFixture("push", "", prUsesStep("docker/build-push-action@x")),
			".github/workflows/lib.yml":  "on: workflow_call\njobs:\n  b:\n    steps:\n" + prUsesStep("./.qb"),
		},
	}
	names = names[:0]
	for name := range passes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		files := passes[name]
		t.Run("passes: "+name, func(t *testing.T) {
			if problems := checkPRWorkflows(files); len(problems) > 0 {
				t.Fatalf("unexpected problems: %v", problems)
			}
		})
	}
}

func TestPRWorkflowJobScope(t *testing.T) {
	const bad = "docker/build-push-action@x"
	conds := []struct {
		name   string
		cond   string
		scoped bool
	}{
		{"push and main ref", "github.event_name == 'push' && github.ref == 'refs/heads/main'", true},
		{"main ref and push", "github.ref == 'refs/heads/main' && github.event_name == 'push'", true},
		{"push alone", "github.event_name == 'push'", true},
		{"expression wrapper", "${{ github.event_name == 'push' && github.ref == 'refs/heads/main' }}", true},
		{"extra spacing", "github.event_name   ==  'push'  &&  github.ref == 'x'", true},
		{"three conjuncts", "github.sha == 'y' && github.event_name == 'push' && github.ref == 'refs/heads/main'", true},
		{"absent if", "", false},
		{"or with pull_request", "github.event_name == 'push' || github.event_name == 'pull_request'", false},
		{"or after and", "github.event_name == 'push' && github.ref == 'refs/heads/main' || always()", false},
		{"negated group", "!(github.event_name == 'push')", false},
		{"negated group with and", "github.ref == 'x' && !(github.event_name == 'push')", false},
		{"not equal", "github.event_name != 'push'", false},
		{"parenthesised", "(github.event_name == 'push')", false},
		{"parenthesised and", "(github.event_name == 'push') && github.ref == 'refs/heads/main'", false},
		{"other event", "github.event_name == 'pull_request'", false},
		{"push in another case", "github.event_name == 'Push'", false},
		{"push is only a substring", "github.event_name == 'push-ish'", false},
		{"push inside a quoted string", "github.ref == 'a && github.event_name == ' && github.sha == 'push'", false},
		{"always", "always()", false},
		{"unterminated wrapper", "${{ github.event_name == 'push'", false},
		{"nested wrapper", "${{ github.event_name == 'push' && ${{ x }} }}", false},
	}
	for _, tc := range conds {
		t.Run("jobPushOnly: "+tc.name, func(t *testing.T) {
			if got := jobPushOnly(tc.cond); got != tc.scoped {
				t.Fatalf("jobPushOnly(%q) = %v, want %v", tc.cond, got, tc.scoped)
			}
		})
		t.Run("walk: "+tc.name, func(t *testing.T) {
			// The same condition through the walk: a scoped-out job's bad
			// step is not reported, and any other job's is.
			ifLine := ""
			if tc.cond != "" {
				ifLine = "'" + strings.ReplaceAll(tc.cond, "'", "''") + "'"
			}
			files := map[string]string{".github/workflows/pr.yml": prFixture("pull_request", ifLine, prUsesStep(bad))}
			problems := checkPRWorkflows(files)
			if tc.scoped && len(problems) != 0 {
				t.Fatalf("scoped-out job was checked: %v", problems)
			}
			if !tc.scoped && len(problems) == 0 {
				t.Fatal("in-scope job with a bad step reported no problem")
			}
		})
	}

	t.Run("an if that is not a string stays in scope", func(t *testing.T) {
		for _, cond := range []any{true, 1, nil, []any{"github.event_name == 'push'"}} {
			if jobPushOnly(cond) {
				t.Fatalf("jobPushOnly(%v) = true", cond)
			}
		}
	})

	t.Run("a workflow no pull request reaches", func(t *testing.T) {
		files := map[string]string{
			".github/workflows/push.yml":     prFixture("push", "", prUsesStep(bad)),
			".github/workflows/schedule.yml": prFixture("[schedule, workflow_dispatch]", "", prUsesStep(bad)),
			".github/workflows/call.yml":     prFixture("workflow_call", "", prUsesStep(bad)),
		}
		if problems := checkPRWorkflows(files); len(problems) != 0 {
			t.Fatalf("unreachable workflows were checked: %v", problems)
		}
	})

	t.Run("a workflow called only by a scoped-out job is not reached", func(t *testing.T) {
		files := map[string]string{
			".github/workflows/pr.yml":  "on: pull_request\njobs:\n  j:\n    if: github.event_name == 'push'\n    uses: ./.github/workflows/lib.yml\n",
			".github/workflows/lib.yml": prFixture("workflow_call", "", prUsesStep(bad)),
		}
		if problems := checkPRWorkflows(files); len(problems) != 0 {
			t.Fatalf("workflow reached only through a push-only job was checked: %v", problems)
		}
		files[".github/workflows/pr.yml"] = "on: pull_request\njobs:\n  j:\n    if: github.event_name != 'push'\n    uses: ./.github/workflows/lib.yml\n"
		if problems := checkPRWorkflows(files); len(problems) == 0 {
			t.Fatal("workflow called by an in-scope job was not checked")
		}
	})

	t.Run("the real push-only jobs are scoped out, and checked once their if changes", func(t *testing.T) {
		root, _ := moduleRoot(t)
		files := trackedWorkflowFiles(t, root)
		ci := files[".github/workflows/ci.yml"]
		const pushOnly = "if: github.event_name == 'push' && github.ref == 'refs/heads/main'"
		if n := strings.Count(ci, pushOnly); n != 2 {
			t.Fatalf("ci.yml has %d jobs with %q, want 2 (docker-build-push, deploy)", n, pushOnly)
		}
		if problems := checkPRWorkflows(files); len(problems) != 0 {
			t.Fatalf("real tree: %v", problems)
		}
		files[".github/workflows/ci.yml"] = strings.ReplaceAll(ci, pushOnly, "if: github.ref == 'refs/heads/main'")
		problems := strings.Join(checkPRWorkflows(files), "\n")
		for _, want := range []string{"ci.yml job deploy step", "google-github-actions/auth"} {
			if !strings.Contains(problems, want) {
				t.Fatalf("deploy was not checked once its if lost the push conjunct; problems:\n%s", problems)
			}
		}
	})
}
