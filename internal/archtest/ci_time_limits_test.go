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
