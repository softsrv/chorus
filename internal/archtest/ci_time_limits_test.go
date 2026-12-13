package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	deadlineJobCap = 25
	deadlineCIPath = ".github/workflows/ci.yml"
)

type deadlineJobID struct{ path, name string }

type deadlineJob struct {
	node    *yaml.Node
	minutes int
	callee  string
}

type deadlineGraph struct {
	jobs      map[deadlineJobID]deadlineJob
	workflows map[string][]deadlineJobID
}

func deadlinePositive(text string, cap int) (int, bool) {
	if text == "" || strings.ContainsFunc(text, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, false
	}
	n, err := strconv.Atoi(text)
	return n, err == nil && n > 0 && n <= cap
}

func deadlineCallable(doc *yaml.Node) bool {
	on := pinField(doc, "on")
	if pinString(on) == "workflow_call" || pinField(on, "workflow_call") != nil {
		return true
	}
	if on != nil && on.Kind == yaml.SequenceNode {
		for _, event := range on.Content {
			if pinString(event) == "workflow_call" {
				return true
			}
		}
	}
	return false
}

func deadlineParseJob(id deadlineJobID, node *yaml.Node, docs map[string]*yaml.Node) (deadlineJob, error) {
	job := deadlineJob{node: node}
	runner, uses := pinField(node, "runs-on"), pinField(node, "uses")
	timeout := pinField(node, "timeout-minutes")
	if (runner == nil) == (uses == nil) {
		return job, pinError(id.path, node, id.name+": expected exactly one of runs-on or uses")
	}
	if uses != nil {
		if timeout != nil {
			return job, pinError(id.path, timeout, id.name+": reusable caller cannot set timeout-minutes")
		}
		ref := pinString(uses)
		callee, local := strings.CutPrefix(ref, "./")
		if !local || !deadlineCallable(docs[callee]) {
			return job, pinError(id.path, uses, id.name+": expected a local callable workflow, got "+ref)
		}
		job.callee = callee
		return job, nil
	}
	if timeout != nil && timeout.Tag == "!!int" {
		if n, ok := deadlinePositive(timeout.Value, deadlineJobCap); ok {
			job.minutes = n
			return job, nil
		}
	}
	return job, pinError(id.path, node, fmt.Sprintf("%s: timeout-minutes must be a literal integer in 1–%d", id.name, deadlineJobCap))
}

func deadlineParseGraph(paths []string, docs map[string]*yaml.Node) (deadlineGraph, error) {
	graph := deadlineGraph{jobs: map[deadlineJobID]deadlineJob{}, workflows: map[string][]deadlineJobID{}}
	for _, path := range paths {
		jobs := pinField(docs[path], "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
			return graph, pinError(path, jobs, "expected a nonempty jobs mapping")
		}
		for i := 0; i < len(jobs.Content); i += 2 {
			id := deadlineJobID{path, jobs.Content[i].Value}
			job, err := deadlineParseJob(id, jobs.Content[i+1], docs)
			if err != nil {
				return graph, err
			}
			graph.jobs[id] = job
			graph.workflows[path] = append(graph.workflows[path], id)
		}
	}
	return graph, nil
}

const deadlineADR = "docs/adr/0004-ci-and-image-pipeline.md"

func deadlineReadBudget(data string) (int, error) {
	const label = "   - Required `ci` gate budget: "
	budget := 0
	for line := range strings.Lines(data) {
		rest, found := strings.CutPrefix(strings.TrimRight(line, "\r\n"), label)
		if !found {
			continue
		}
		value, hasUnit := strings.CutSuffix(rest, " minutes.")
		n, ok := deadlinePositive(value, int(^uint(0)>>1))
		if budget != 0 || !hasUnit || !ok {
			return 0, fmt.Errorf("%s: expected one positive gate budget in minutes", deadlineADR)
		}
		budget = n
	}
	if budget == 0 {
		return 0, fmt.Errorf("%s: missing required ci gate budget", deadlineADR)
	}
	return budget, nil
}

func deadlineNeeds(path string, node *yaml.Node) ([]string, error) {
	if node == nil {
		return nil, nil
	}
	if name := pinString(node); name != "" {
		return []string{name}, nil
	}
	if node.Kind == yaml.SequenceNode {
		names := make([]string, 0, len(node.Content))
		for _, child := range node.Content {
			name := pinString(child)
			if name == "" {
				return nil, pinError(path, child, "expected a literal needs target")
			}
			names = append(names, name)
		}
		return names, nil
	}
	return nil, pinError(path, node, "expected needs job name or list")
}

func (graph deadlineGraph) checkBudget(budget int) error {
	costs := map[deadlineJobID]int{}
	active := map[deadlineJobID]bool{}
	var cost func(deadlineJobID) (int, error)
	cost = func(id deadlineJobID) (int, error) {
		if n, ok := costs[id]; ok {
			return n, nil
		}
		job, ok := graph.jobs[id]
		if !ok {
			return 0, pinError(id.path, nil, "unknown job "+id.name)
		}
		if active[id] {
			return 0, pinError(id.path, job.node, "dependency cycle at "+id.name)
		}
		active[id] = true
		defer delete(active, id)
		own := job.minutes
		for _, callee := range graph.workflows[job.callee] {
			n, err := cost(callee)
			if err != nil {
				return 0, err
			}
			own = max(own, n)
		}
		needs, err := deadlineNeeds(id.path, pinField(job.node, "needs"))
		if err != nil {
			return 0, err
		}
		longest := 0
		for _, name := range needs {
			n, err := cost(deadlineJobID{id.path, name})
			if err != nil {
				return 0, err
			}
			longest = max(longest, n)
		}
		costs[id] = longest + own
		return costs[id], nil
	}
	gate := deadlineJobID{deadlineCIPath, "ci"}
	// Resolve all jobs, including callees not on the gate's critical path.
	for id := range graph.jobs {
		if _, err := cost(id); err != nil {
			return err
		}
	}
	minutes, err := cost(gate)
	if err != nil {
		return err
	}
	if minutes > budget {
		return fmt.Errorf("%s: ci dependency chain is %d minutes; %s budget is %d", gate.path, minutes, deadlineADR, budget)
	}
	return nil
}

func deadlineCheckWorkflows(root string) ([]string, map[string]*yaml.Node, error) {
	paths, docs, err := readCIWorkflows(root)
	if err != nil {
		return nil, nil, err
	}
	graph, err := deadlineParseGraph(paths, docs)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(filepath.Join(root, deadlineADR))
	if err != nil {
		return nil, nil, err
	}
	budget, err := deadlineReadBudget(string(data))
	if err != nil {
		return nil, nil, err
	}
	return paths, docs, graph.checkBudget(budget)
}

func TestCITimeLimits(t *testing.T) {
	root := filepath.Join("..", "..")
	paths, docs, err := deadlineCheckWorkflows(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := deadlineCheckSources(root, paths, docs); err != nil {
		t.Fatal(err)
	}
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	if err := deadlineServicesUp("Makefile", string(makefile)); err != nil {
		t.Fatal(err)
	}
}

func TestCITimeLimitsBudget(t *testing.T) {
	const callee = `on: workflow_call
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 15
  test:
    needs: build
    runs-on: ubuntu-latest
    timeout-minutes: 13
`
	for _, tc := range []struct{ name, needs, budget, gate, want string }{
		{"at budget", "[image, lint]", "30", "2", ""},
		{"one over", "[image, lint]", "30", "3", "chain is 31 minutes"},
		{"ADR-only change", "[image, lint]", "31", "3", ""},
		{"unknown job", "missing", "30", "2", "unknown job missing"},
		{"cycle", "[image, ci]", "30", "2", "dependency cycle"},
		{"invalid needs", "42", "30", "2", "expected needs job name"},
		{"invalid budget", "image", "0", "2", "positive gate budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			deadlineFixtureFile(t, root, deadlineADR, "   - Required `ci` gate budget: "+tc.budget+" minutes.\n")
			deadlineFixtureFile(t, root, ".github/workflows/image.yaml", callee)
			deadlineFixtureFile(t, root, deadlineCIPath, fmt.Sprintf(`jobs:
  ci:
    runs-on: ubuntu-latest
    needs: %s
    timeout-minutes: %s
  image:
    uses: ./.github/workflows/image.yaml
  lint:
    runs-on: ubuntu-latest
    timeout-minutes: 25
`, tc.needs, tc.gate))
			_, _, err := deadlineCheckWorkflows(root)
			deadlineWant(t, err, tc.want)
		})
	}
}

func deadlineFixtureFile(t *testing.T, root, path, data string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCITimeLimitsJobs(t *testing.T) {
	const runner = "    runs-on: ubuntu-latest\n"
	const caller = "    uses: ./.github/workflows/callee.yml\n"
	const valid = "    timeout-minutes: 25\n"
	for _, tc := range []struct{ name, job, callee, want string }{
		{"valid runner", runner + valid, "", ""},
		{"missing", runner, "", "timeout-minutes"},
		{"expression", runner + "    timeout-minutes: ${{ 10 }}\n", "", "timeout-minutes"},
		{"string", runner + "    timeout-minutes: '10'\n", "", "timeout-minutes"},
		{"zero", runner + "    timeout-minutes: 0\n", "", "timeout-minutes"},
		{"negative", runner + "    timeout-minutes: -1\n", "", "timeout-minutes"},
		{"over cap", runner + "    timeout-minutes: 26\n", "", "timeout-minutes"},
		{"valid caller", caller, "on: [workflow_call]\njobs:\n  build:\n" + runner + valid, ""},
		{"caller timeout", caller + valid, "", "caller cannot set"},
		{"unknown callee", caller, "", "local callable workflow"},
		{"noncallable callee", caller, "on: push\njobs:\n  build:\n" + runner + valid, "local callable workflow"},
		{"unbounded callee", caller, "on: {workflow_call: {}}\njobs:\n  build:\n" + runner, "build: timeout-minutes"},
		{"runner and caller", runner + valid + caller, "", "exactly one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			deadlineFixtureFile(t, root, ".github/workflows/new.yaml", "jobs:\n  check:\n"+tc.job)
			if tc.callee != "" {
				deadlineFixtureFile(t, root, ".github/workflows/callee.yml", tc.callee)
			}
			paths, docs, err := readCIWorkflows(root)
			if err != nil {
				t.Fatal(err)
			}
			_, err = deadlineParseGraph(paths, docs)
			deadlineWant(t, err, tc.want)
		})
	}
}

func deadlineWant(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected an error containing %q, got %v", want, err)
	}
}
