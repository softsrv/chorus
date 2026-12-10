package archtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func startingElevenYAML(t *testing.T, path string) *yaml.Node {
	t.Helper()
	repoRoot, _ := moduleRoot(t)
	data, err := os.ReadFile(filepath.Join(repoRoot, path))
	if err != nil {
		t.Fatal(err)
	}
	root, err := pinYAML(path, data)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func assertStartingElevenField(t *testing.T, node *yaml.Node, key, want string) {
	t.Helper()
	if got := pinField(node, key); got == nil || got.Value != want {
		t.Errorf("%s must be %q; got %v", key, want, got)
	}
}

func assertStartingElevenEnv(t *testing.T, step *yaml.Node) {
	t.Helper()
	env := pinField(step, "env")
	for key, want := range map[string]string{
		"EVENT_NAME":     "${{ github.event_name }}",
		"PR_HEAD":        "${{ github.event.pull_request.head.sha }}",
		"MG_BASE":        "${{ github.event.merge_group.base_sha }}",
		"BEFORE":         "${{ github.event.before }}",
		"DEFAULT_BRANCH": "${{ github.event.repository.default_branch }}",
	} {
		assertStartingElevenField(t, env, key, want)
	}
}

func TestStartingElevenWorkflowCommand(t *testing.T) {
	workflow := startingElevenYAML(t, ".github/workflows/qb-starting-eleven.yml")
	job := pinField(pinField(workflow, "jobs"), "check")
	assertStartingElevenField(t, job, "name", "QB · Starting Eleven")
	steps := pinField(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode || len(steps.Content) != 3 {
		t.Fatal("Starting Eleven must have checkout, Node setup, and a plain check command")
	}
	checkout, setup, check := steps.Content[0], steps.Content[1], steps.Content[2]
	if !strings.HasPrefix(pinString(pinField(checkout, "uses")), "actions/checkout@") {
		t.Fatal("the first step must check out the repository")
	}
	assertStartingElevenField(t, pinField(checkout, "with"), "fetch-depth", "0")
	if !strings.HasPrefix(pinString(pinField(setup, "uses")), "actions/setup-node@") {
		t.Fatal("the second step must set up Node")
	}
	assertStartingElevenField(t, pinField(setup, "with"), "node-version-file", ".nvmrc")
	assertStartingElevenField(t, check, "run", "bash .qb/starting-eleven.sh")
	if pinField(check, "uses") != nil || pinField(check, "if") != nil || pinField(check, "continue-on-error") != nil {
		t.Fatal("the check command must run directly and must not be skipped or allowed to fail")
	}
	assertStartingElevenEnv(t, check)
}

func TestStartingElevenActionWrapper(t *testing.T) {
	action := startingElevenYAML(t, ".qb/action.yml")
	assertStartingElevenField(t, action, "name", "QB · Starting Eleven")
	runs := pinField(action, "runs")
	assertStartingElevenField(t, runs, "using", "composite")
	steps := pinField(runs, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode || len(steps.Content) != 2 {
		t.Fatal("Starting Eleven action must have only Node setup and a script delegation step")
	}
	setup, judge := steps.Content[0], steps.Content[1]
	assertStartingElevenField(t, setup, "uses", "actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1")
	assertStartingElevenField(t, pinField(setup, "with"), "node-version", "22")
	assertStartingElevenField(t, judge, "shell", "bash")
	assertStartingElevenField(t, judge, "run", `bash "$GITHUB_ACTION_PATH/starting-eleven.sh"`)
	assertStartingElevenEnv(t, judge)
}
