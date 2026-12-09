package archtest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The QB · Starting Eleven workflow is a required check. It holds its own steps (no local action,
// so nothing under .qb has to be mapped as an action), and the tool it runs is read from the base
// branch. These tests read the parsed workflow and run its own bash over constructed git
// repositories, with a stand-in `node` that records what it was handed.

const qbWorkflowPath = ".github/workflows/qb-starting-eleven.yml"

const (
	qbStepBase = "Resolve the base"
	qbStepTool = "New findings under the enforced principles fail"
)

type qbStep struct {
	ID    string            `yaml:"id"`
	Name  string            `yaml:"name"`
	Uses  string            `yaml:"uses"`
	Shell string            `yaml:"shell"`
	Env   map[string]string `yaml:"env"`
	Run   string            `yaml:"run"`
}

type qbJob struct {
	Name           string   `yaml:"name"`
	TimeoutMinutes int      `yaml:"timeout-minutes"`
	Steps          []qbStep `yaml:"steps"`
}

type qbWorkflow struct {
	Name        string            `yaml:"name"`
	On          []string          `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]qbJob  `yaml:"jobs"`
}

func parseQBWorkflow(t *testing.T, text string) qbWorkflow {
	t.Helper()
	var wf qbWorkflow
	if err := yaml.Unmarshal([]byte(text), &wf); err != nil {
		t.Fatalf("decoding the workflow: %v", err)
	}
	return wf
}

// localActionUses returns every step's `uses` that is a path in the repository (starts `./`).
func localActionUses(wf qbWorkflow) []string {
	var out []string
	for _, id := range sortedKeys(wf.Jobs) {
		for _, s := range wf.Jobs[id].Steps {
			if strings.HasPrefix(s.Uses, "./") {
				out = append(out, s.Uses)
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func qbStepNamed(t *testing.T, wf qbWorkflow, name string) qbStep {
	t.Helper()
	job, ok := wf.Jobs["check"]
	if !ok {
		t.Fatal("jobs.check is missing")
	}
	var found []qbStep
	for _, s := range job.Steps {
		if s.Name == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one step named %q in jobs.check, found %d", name, len(found))
	}
	return found[0]
}

func TestQBStartingElevenWorkflowShape(t *testing.T) {
	root, _ := moduleRoot(t)
	wf := parseQBWorkflow(t, readRepoFile(t, root, qbWorkflowPath))

	t.Run("keeps the required check's identity", func(t *testing.T) {
		if wf.Name != "QB · Starting Eleven" {
			t.Errorf("workflow name = %q", wf.Name)
		}
		on := append([]string(nil), wf.On...)
		sort.Strings(on)
		if !reflect.DeepEqual(on, []string{"merge_group", "pull_request"}) {
			t.Errorf("triggers = %v, want exactly pull_request and merge_group", on)
		}
		if !reflect.DeepEqual(wf.Permissions, map[string]string{"contents": "read"}) {
			t.Errorf("permissions = %v, want only contents: read", wf.Permissions)
		}
		job, ok := wf.Jobs["check"]
		if !ok || len(wf.Jobs) != 1 {
			t.Fatalf("want exactly the job `check`, have %v", sortedKeys(wf.Jobs))
		}
		if job.Name != "QB · Starting Eleven" {
			t.Errorf("job name = %q", job.Name)
		}
		if job.TimeoutMinutes != 10 {
			t.Errorf("timeout-minutes = %d, want 10", job.TimeoutMinutes)
		}
	})

	t.Run("uses no local action", func(t *testing.T) {
		if got := localActionUses(wf); len(got) != 0 {
			t.Errorf("the workflow uses local actions %v; its steps belong in the workflow", got)
		}
	})

	t.Run("the checker flags every local form and no remote one", func(t *testing.T) {
		fixture := parseQBWorkflow(t, `
name: x
jobs:
  check:
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
      - uses: ./.qb
      - uses: ./.github/actions/x
      - uses: ./
`)
		want := []string{"./.qb", "./.github/actions/x", "./"}
		if got := localActionUses(fixture); !reflect.DeepEqual(got, want) {
			t.Errorf("flagged %v, want %v", got, want)
		}
	})

	t.Run("the composite action is gone and the tool and list remain", func(t *testing.T) {
		for _, gone := range []string{".qb/action.yml", ".qb/action.yaml"} {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(gone))); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s must not exist (stat error: %v)", gone, err)
			}
		}
		for _, kept := range []string{".qb/ai-readiness.mjs", ".qb/principles.json"} {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(kept))); err != nil {
				t.Errorf("%s must remain: %v", kept, err)
			}
		}
	})
}

// qbRepo is a temporary git repository the workflow's bash runs in.
type qbRepo struct {
	t   *testing.T
	dir string
}

func newQBRepo(t *testing.T) *qbRepo {
	t.Helper()
	for _, bin := range []string{"bash", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s is required to run the workflow's steps: %v", bin, err)
		}
	}
	r := &qbRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *qbRepo) git(args ...string) string {
	r.t.Helper()
	full := append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = r.dir
	cmd.Env = append(gitCleanEnv(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitCleanEnv drops every GIT_* variable (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, ...) from an
// environment, so fixture git commands act on the repository in their own directory and never on
// the caller's checkout.
func gitCleanEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "GIT_") {
			out = append(out, kv)
		}
	}
	return out
}

func (r *qbRepo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *qbRepo) commit(msg string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// qbRun is the outcome of running a step's bash.
type qbRun struct {
	exit    int
	output  string // combined stdout and stderr
	sha     string // the GITHUB_OUTPUT file's content
	args    []string
	tool    string
	nodeRan bool
}

// runStep runs the step's own `run:` text with bash in the repository. Every key the step's env
// declares is set (empty unless env overrides it), as the runner would; a stand-in `node` on PATH
// records its arguments and the content of the file it was handed as its first argument.
func (r *qbRepo) runStep(step qbStep, env map[string]string) qbRun {
	r.t.Helper()
	aux := r.t.TempDir()
	bin := filepath.Join(aux, "bin")
	rec := filepath.Join(aux, "rec")
	for _, d := range []string{bin, rec, filepath.Join(aux, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	node := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"" + rec + "/args\"\ncp \"$1\" \"" + rec + "/tool\"\n"
	if err := os.WriteFile(filepath.Join(bin, "node"), []byte(node), 0o755); err != nil {
		r.t.Fatal(err)
	}
	ghOutput := filepath.Join(aux, "output")
	if err := os.WriteFile(ghOutput, nil, 0o644); err != nil {
		r.t.Fatal(err)
	}

	vars := map[string]string{
		"PATH":                bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME":                aux,
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
		"GITHUB_OUTPUT":       ghOutput,
		"GITHUB_WORKSPACE":    r.dir,
		"RUNNER_TEMP":         filepath.Join(aux, "tmp"),
	}
	for k := range step.Env {
		vars[k] = ""
	}
	for k, v := range env {
		if _, declared := step.Env[k]; !declared {
			r.t.Fatalf("step %q declares no env %s", step.Name, k)
		}
		vars[k] = v
	}
	cmd := exec.Command("bash", "-c", step.Run)
	cmd.Dir = r.dir
	cmd.Env = nil
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	res := qbRun{output: string(out)}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.exit = ee.ExitCode()
	default:
		r.t.Fatalf("running %q: %v", step.Name, err)
	}
	if b, err := os.ReadFile(ghOutput); err == nil {
		res.sha = string(b)
	} else {
		r.t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rec, "args")); err == nil {
		res.nodeRan = true
		res.args = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	} else if !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(rec, "tool")); err == nil {
		res.tool = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	return res
}

// runSteps runs the two steps in order, as the job does: the tool step only when the base step
// passed, with BASE taken from the base step's output file. The result's sha is the base step's
// output file plus the tool step's, and nodeRan is true if either step ran node.
func (r *qbRepo) runSteps(baseStep, toolStep qbStep, env map[string]string) qbRun {
	r.t.Helper()
	b := r.runStep(baseStep, env)
	if b.exit != 0 {
		return b
	}
	base, ok := strings.CutPrefix(strings.TrimSuffix(b.sha, "\n"), "sha=")
	if !ok || strings.Contains(base, "\n") {
		r.t.Fatalf("the base step passed but its output file is %q, want one sha= line", b.sha)
	}
	tl := r.runStep(toolStep, map[string]string{"BASE": base})
	tl.output = b.output + tl.output
	tl.sha = b.sha + tl.sha
	tl.nodeRan = tl.nodeRan || b.nodeRan
	return tl
}

// mergeRepo builds main (A, then C) and a branch off A with B, and checks out their merge M.
// C also holds mainFiles. It returns C (M's first parent, the expected base) and B (M's second
// parent, the pull request head). The pull request's tree holds its own .qb/ai-readiness.mjs.
func mergeRepo(t *testing.T, mainFiles map[string]string) (r *qbRepo, first, second string) {
	t.Helper()
	r = newQBRepo(t)
	r.write("a.txt", "a")
	r.commit("A")
	r.git("checkout", "-q", "-b", "pr")
	r.write("b.txt", "b")
	r.write(".qb/ai-readiness.mjs", "pull-request-tool")
	second = r.commit("B")
	r.git("checkout", "-q", "main")
	r.write("c.txt", "c")
	for rel, content := range mainFiles {
		r.write(rel, content)
	}
	first = r.commit("C")
	r.git("checkout", "-q", "-b", "merge")
	// -X theirs: when main also holds a tool, the merged workspace keeps the pull request's copy,
	// so the base's copy and the workspace's differ.
	r.git("merge", "-q", "--no-ff", "-X", "theirs", "-m", "M", "pr")
	return r, first, second
}

func TestQBStartingElevenBaseAndTool(t *testing.T) {
	root, _ := moduleRoot(t)
	wf := parseQBWorkflow(t, readRepoFile(t, root, qbWorkflowPath))
	baseStep := qbStepNamed(t, wf, qbStepBase)
	toolStep := qbStepNamed(t, wf, qbStepTool)

	t.Run("wiring: the tool step's BASE is the base step's published sha", func(t *testing.T) {
		if baseStep.ID == "" {
			t.Fatal("the base step has no id, so no step can read its output")
		}
		if want := "${{ steps." + baseStep.ID + ".outputs.sha }}"; toolStep.Env["BASE"] != want {
			t.Errorf("tool step BASE = %q, want %q", toolStep.Env["BASE"], want)
		}
	})

	t.Run("gitCleanEnv drops every GIT_ variable and keeps the rest", func(t *testing.T) {
		got := gitCleanEnv([]string{"PATH=/bin", "GIT_DIR=/x", "GIT_WORK_TREE=/y", "GIT_INDEX_FILE=/z", "HOME=/h", "NOTGIT_X=1"})
		if want := []string{"PATH=/bin", "HOME=/h", "NOTGIT_X=1"}; !reflect.DeepEqual(got, want) {
			t.Errorf("gitCleanEnv = %v, want %v", got, want)
		}
	})

	t.Run("base: a pull request resolves to the merge's first parent", func(t *testing.T) {
		r, first, second := mergeRepo(t, nil)
		res := r.runStep(baseStep, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": second})
		if res.exit != 0 {
			t.Fatalf("exit %d, want 0:\n%s", res.exit, res.output)
		}
		if want := "sha=" + first + "\n"; res.sha != want {
			t.Errorf("output file = %q, want %q", res.sha, want)
		}
	})

	// Each failing case changes one input of the passing case above, and must be refused by the
	// guard named in `want` (a message in the output), not by an unset variable.
	baseFailures := []struct {
		name string
		repo func(t *testing.T) (*qbRepo, map[string]string)
		want string
	}{
		{
			name: "pull_request whose HEAD^2 is not the pull request head",
			repo: func(t *testing.T) (*qbRepo, map[string]string) {
				r, first, _ := mergeRepo(t, nil)
				return r, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": first}
			},
			want: "HEAD^2 is",
		},
		{
			name: "pull_request on a HEAD that is not a merge commit",
			repo: func(t *testing.T) (*qbRepo, map[string]string) {
				r, _, second := mergeRepo(t, nil)
				r.git("checkout", "-q", second)
				return r, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": second}
			},
			want: "is not a merge commit",
		},
		{
			name: "no event name in a repository with no origin",
			repo: func(t *testing.T) (*qbRepo, map[string]string) {
				r, _, second := mergeRepo(t, nil)
				return r, map[string]string{"PR_HEAD": second}
			},
			want: "'origin'",
		},
		{
			// Rejected by the base step itself, before it publishes the sha: the tool step would
			// refuse this base, so it must never be an output.
			name: "pull_request whose merge first parent holds principles.json but no tool",
			repo: func(t *testing.T) (*qbRepo, map[string]string) {
				r, _, second := mergeRepo(t, map[string]string{".qb/principles.json": "{}"})
				return r, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": second}
			},
			want: "without .qb/ai-readiness.mjs",
		},
		{
			// A directory at the tool's path is a git tree, not a file: rejected before publishing.
			name: "pull_request whose merge first parent holds a directory where the tool should be",
			repo: func(t *testing.T) (*qbRepo, map[string]string) {
				r := newQBRepo(t)
				r.write("a.txt", "a")
				r.write(".qb/ai-readiness.mjs/index.mjs", "x")
				r.commit("A")
				r.git("checkout", "-q", "-b", "pr")
				r.write("b.txt", "b")
				second := r.commit("B")
				r.git("checkout", "-q", "main")
				r.write("c.txt", "c")
				r.commit("C")
				r.git("checkout", "-q", "-b", "merge")
				r.git("merge", "-q", "--no-ff", "-m", "M", "pr")
				return r, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": second}
			},
			want: "is a git tree, not a file",
		},
	}
	for _, c := range baseFailures {
		t.Run("base: refuses "+c.name, func(t *testing.T) {
			r, env := c.repo(t)
			// Both steps in order, as the job runs them: a refusal by either must leave no sha=.
			res := r.runSteps(baseStep, toolStep, env)
			if res.exit == 0 {
				t.Errorf("exit 0, want non-zero:\n%s", res.output)
			}
			if strings.Contains(res.sha, "sha=") {
				t.Errorf("a base was written: %q", res.sha)
			}
			if !strings.Contains(res.output, c.want) {
				t.Errorf("output does not show the guard %q fired:\n%s", c.want, res.output)
			}
			if res.nodeRan {
				t.Error("node ran")
			}
		})
	}

	// toolRepo: the base commit holds the given files; the pull request's tree then holds a
	// different .qb/ai-readiness.mjs. Returns the base sha.
	toolRepo := func(t *testing.T, baseFiles map[string]string) (*qbRepo, string) {
		r := newQBRepo(t)
		r.write("README.md", "x")
		for rel, content := range baseFiles {
			r.write(rel, content)
		}
		base := r.commit("base")
		// A base may hold a directory at the tool's path; the pull request's tool is a file.
		if err := os.RemoveAll(filepath.Join(r.dir, ".qb", "ai-readiness.mjs")); err != nil {
			t.Fatal(err)
		}
		r.write(".qb/ai-readiness.mjs", "pull-request-tool")
		r.commit("pull request")
		return r, base
	}
	wantArgs := func(base string) []string { return []string{".", "--eval", base, "--block"} }

	t.Run("tool: the base's copy is the one node is given, not the workspace's", func(t *testing.T) {
		r, base := toolRepo(t, map[string]string{".qb/ai-readiness.mjs": "base-tool", ".qb/principles.json": "{}"})
		res := r.runStep(toolStep, map[string]string{"BASE": base})
		if res.exit != 0 || !res.nodeRan {
			t.Fatalf("exit %d, node ran %v, want 0 and true:\n%s", res.exit, res.nodeRan, res.output)
		}
		if res.tool != "base-tool" {
			t.Errorf("node was handed %q, want the base's \"base-tool\"", res.tool)
		}
		if len(res.args) != 5 || !reflect.DeepEqual(res.args[1:], wantArgs(base)) {
			t.Errorf("node args = %v, want <tool> %v", res.args, wantArgs(base))
		}
	})

	t.Run("tool: with nothing on the base, the pull request's own tool from the workspace reports", func(t *testing.T) {
		r, base := toolRepo(t, nil)
		res := r.runStep(toolStep, map[string]string{"BASE": base})
		if res.exit != 0 || !res.nodeRan {
			t.Fatalf("exit %d, node ran %v, want 0 and true:\n%s", res.exit, res.nodeRan, res.output)
		}
		if res.tool != "pull-request-tool" {
			t.Errorf("node was handed %q, want the workspace's \"pull-request-tool\"", res.tool)
		}
		if len(res.args) != 5 || !reflect.DeepEqual(res.args[1:], wantArgs(base)) {
			t.Errorf("node args = %v, want <tool> %v", res.args, wantArgs(base))
		}
	})

	toolFailures := []struct {
		name  string
		files map[string]string
		empty bool
		want  string
	}{
		{name: "an empty base", files: map[string]string{".qb/ai-readiness.mjs": "base-tool"}, empty: true, want: "No base commit was resolved"},
		{name: "a base with principles.json but no tool", files: map[string]string{".qb/principles.json": "{}"}, want: "without .qb/ai-readiness.mjs"},
		{name: "a base with a directory where the tool should be", files: map[string]string{".qb/ai-readiness.mjs/index.mjs": "x", ".qb/principles.json": "{}"}, want: "is a git tree, not a file"},
	}
	for _, c := range toolFailures {
		t.Run("tool: refuses "+c.name, func(t *testing.T) {
			r, base := toolRepo(t, c.files)
			if c.empty {
				base = ""
			}
			res := r.runStep(toolStep, map[string]string{"BASE": base})
			if res.exit == 0 {
				t.Errorf("exit 0, want non-zero:\n%s", res.output)
			}
			if res.nodeRan {
				t.Error("node ran")
			}
			if strings.Contains(res.sha, "sha=") {
				t.Errorf("a base was written: %q", res.sha)
			}
			if !strings.Contains(res.output, c.want) {
				t.Errorf("output does not show the guard %q fired:\n%s", c.want, res.output)
			}
		})
	}

	// The job end to end: the base step publishes only a base the tool step judges with.
	jobPasses := []struct {
		name      string
		mainFiles map[string]string
		wantTool  string
	}{
		{name: "a base holding the tool judges with the base's copy", mainFiles: map[string]string{".qb/ai-readiness.mjs": "base-tool", ".qb/principles.json": "{}"}, wantTool: "base-tool"},
		{name: "a base holding neither reports with the workspace's tool", wantTool: "pull-request-tool"},
	}
	for _, c := range jobPasses {
		t.Run("job: "+c.name, func(t *testing.T) {
			r, first, second := mergeRepo(t, c.mainFiles)
			res := r.runSteps(baseStep, toolStep, map[string]string{"EVENT_NAME": "pull_request", "PR_HEAD": second})
			if res.exit != 0 || !res.nodeRan {
				t.Fatalf("exit %d, node ran %v, want 0 and true:\n%s", res.exit, res.nodeRan, res.output)
			}
			if want := "sha=" + first + "\n"; res.sha != want {
				t.Errorf("output file = %q, want %q", res.sha, want)
			}
			if res.tool != c.wantTool {
				t.Errorf("node was handed %q, want %q", res.tool, c.wantTool)
			}
			if len(res.args) != 5 || !reflect.DeepEqual(res.args[1:], wantArgs(first)) {
				t.Errorf("node args = %v, want <tool> %v", res.args, wantArgs(first))
			}
		})
	}
}
