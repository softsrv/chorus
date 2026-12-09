package archtest

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// ciGuardJob is the report-only job that checks the documented main review
// policy. It must run unconditionally and sit outside the required CI and
// shipping graph.
const ciGuardJob = "main-review-policy"

// assertCIShape checks the shape of the decoded .github/workflows/ci.yml that
// keeps the review-policy guard from being skipped, masked or made required.
// It returns the first violation, with a diagnostic naming what broke.
func assertCIShape(workflow map[string]any) error {
	if !reflect.DeepEqual(workflow["on"], map[string]any{
		"push":         map[string]any{"branches": []any{"main"}},
		"pull_request": nil,
	}) {
		return errors.New("CI triggers: want push to main and pull_request")
	}
	if !reflect.DeepEqual(workflow["permissions"], map[string]any{"contents": "read"}) {
		return errors.New("CI token permissions: want contents read only")
	}
	if _, has := workflow["env"]; has {
		return errors.New("no inherited workflow credentials or shell environment: workflow-level env is set")
	}
	if !reflect.DeepEqual(workflow["defaults"], map[string]any{"run": map[string]any{"shell": "bash"}}) {
		return errors.New("CI shell defaults: want run shell bash")
	}

	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok {
		return errors.New("CI jobs: not a mapping")
	}

	// Pin the small guard job whole: an additional key or step can change when
	// or how it runs (shell, condition, error handling, credentials).
	wantGuard := map[string]any{
		"runs-on": "ubuntu-26.04",
		"steps": []any{
			map[string]any{"uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "with": map[string]any{"persist-credentials": false}},
			map[string]any{"uses": "actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce", "with": map[string]any{"node-version-file": ".nvmrc"}},
			map[string]any{
				"name": "Verify documented main review policy",
				"run":  "node .github/scripts/main-review-policy.mjs",
				"env":  map[string]any{"GITHUB_TOKEN": "${{ github.token }}"},
			},
		},
	}
	if !reflect.DeepEqual(jobs[ciGuardJob], wantGuard) {
		return errors.New("guard must run directly and unconditionally with only the built-in token")
	}

	names := make([]string, 0, len(jobs))
	for name := range jobs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		deps, err := jobNeeds(jobs[name])
		if err != nil {
			return fmt.Errorf("%s needs: %w", name, err)
		}
		if slices.Contains(deps, ciGuardJob) {
			return fmt.Errorf("%s must not need %s", name, ciGuardJob)
		}
	}
	for _, want := range []struct {
		job   string
		needs []string
	}{
		{"ci", []string{"lint", "go-lint", "unit", "integration", "systest"}},
		{"docker-build-push", []string{"ci"}},
		{"deploy", []string{"docker-build-push"}},
	} {
		got, err := jobNeeds(jobs[want.job])
		if err != nil {
			return fmt.Errorf("%s dependencies: %w", want.job, err)
		}
		sort.Strings(got)
		wantNeeds := slices.Clone(want.needs)
		sort.Strings(wantNeeds)
		if !slices.Equal(got, wantNeeds) {
			return fmt.Errorf("%s dependencies: got %v, want %v", want.job, got, wantNeeds)
		}
	}

	if !unitRunsScriptTests(jobs["unit"]) {
		return errors.New("unit runs the offline script tests: no unconditional `make test-ci-scripts` step")
	}
	return nil
}

// jobNeeds returns a job's `needs` as a list; the key may be a string, a list
// or absent.
func jobNeeds(job any) ([]string, error) {
	m, ok := job.(map[string]any)
	if !ok {
		return nil, nil
	}
	switch n := m["needs"].(type) {
	case nil:
		return nil, nil
	case string:
		return []string{n}, nil
	case []any:
		out := make([]string, 0, len(n))
		for _, item := range n {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("entry %v is not a string", item)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unexpected type %T", n)
	}
}

func unitRunsScriptTests(job any) bool {
	m, ok := job.(map[string]any)
	if !ok {
		return false
	}
	// Job-level keys that can skip, mask or misplace the suite: an `if` or
	// `continue-on-error` on the job, and job `defaults` (a run
	// working-directory runs make away from the root Makefile).
	for _, key := range []string{"if", "continue-on-error", "defaults"} {
		if _, has := m[key]; has {
			return false
		}
	}
	steps, ok := m["steps"].([]any)
	if !ok {
		return false
	}
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok || step["run"] != "make test-ci-scripts" {
			continue
		}
		_, hasIf := step["if"]
		_, hasCOE := step["continue-on-error"]
		_, hasDir := step["working-directory"]
		if !hasIf && !hasCOE && !hasDir {
			return true
		}
	}
	return false
}

// cloneYAML deep-copies a value decoded by yaml.v3 into any.
func cloneYAML(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneYAML(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cloneYAML(val)
		}
		return out
	default:
		return v
	}
}

// yamlAs asserts v has type T, failing the test otherwise.
func yamlAs[T any](t *testing.T, v any, what string) T {
	t.Helper()
	x, ok := v.(T)
	if !ok {
		t.Fatalf("%s: unexpected type %T", what, v)
	}
	return x
}

func loadCIWorkflow(t *testing.T) map[string]any {
	t.Helper()
	root, _ := moduleRoot(t)
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(readRepoFile(t, root, ".github/workflows/ci.yml")), &workflow); err != nil {
		t.Fatalf("decoding ci.yml: %v", err)
	}
	return workflow
}

func TestCIWorkflowShape(t *testing.T) {
	workflow := loadCIWorkflow(t)

	t.Run("real ci.yml", func(t *testing.T) {
		if err := assertCIShape(workflow); err != nil {
			t.Fatal(err)
		}
	})

	jobsOf := func(t *testing.T, w map[string]any) map[string]any {
		return yamlAs[map[string]any](t, w["jobs"], "jobs")
	}
	jobOf := func(t *testing.T, w map[string]any, name string) map[string]any {
		return yamlAs[map[string]any](t, jobsOf(t, w)[name], "job "+name)
	}
	guard := func(t *testing.T, w map[string]any) map[string]any { return jobOf(t, w, ciGuardJob) }
	verifier := func(t *testing.T, w map[string]any) map[string]any {
		steps := yamlAs[[]any](t, guard(t, w)["steps"], "guard steps")
		return yamlAs[map[string]any](t, steps[2], "verifier step")
	}

	for _, tc := range []struct {
		label      string
		change     func(t *testing.T, w map[string]any)
		diagnostic string
	}{
		{"missing guard", func(t *testing.T, w map[string]any) { delete(jobsOf(t, w), ciGuardJob) }, "guard must run directly"},
		{"wrong trigger", func(t *testing.T, w map[string]any) {
			delete(yamlAs[map[string]any](t, w["on"], "on"), "pull_request")
		}, "CI triggers"},
		{"write token", func(t *testing.T, w map[string]any) {
			yamlAs[map[string]any](t, w["permissions"], "permissions")["contents"] = "write"
		}, "CI token permissions"},
		{"workflow credentials", func(t *testing.T, w map[string]any) {
			w["env"] = map[string]any{"GITHUB_TOKEN": "${{ secrets.CUSTOM_TOKEN }}"}
		}, "inherited workflow credentials"},
		{"job condition", func(t *testing.T, w map[string]any) { guard(t, w)["if"] = "false" }, "guard must run directly"},
		{"step condition", func(t *testing.T, w map[string]any) { verifier(t, w)["if"] = "false" }, "guard must run directly"},
		{"job error masking", func(t *testing.T, w map[string]any) { guard(t, w)["continue-on-error"] = true }, "guard must run directly"},
		{"step error masking", func(t *testing.T, w map[string]any) { verifier(t, w)["continue-on-error"] = true }, "guard must run directly"},
		{"shell error masking", func(t *testing.T, w map[string]any) {
			v := verifier(t, w)
			v["run"] = yamlAs[string](t, v["run"], "verifier run") + " || true"
		}, "guard must run directly"},
		{"stored token", func(t *testing.T, w map[string]any) {
			yamlAs[map[string]any](t, verifier(t, w)["env"], "verifier env")["GITHUB_TOKEN"] = "${{ secrets.CUSTOM_TOKEN }}"
		}, "guard must run directly"},
		{"checkout credential", func(t *testing.T, w map[string]any) {
			checkout := yamlAs[map[string]any](t, yamlAs[[]any](t, guard(t, w)["steps"], "guard steps")[0], "checkout step")
			yamlAs[map[string]any](t, checkout["with"], "checkout with")["token"] = "${{ secrets.CUSTOM_TOKEN }}"
		}, "guard must run directly"},
		{"guard needs lint", func(t *testing.T, w map[string]any) { guard(t, w)["needs"] = "lint" }, "guard must run directly"},
		{"ci needs guard", func(t *testing.T, w map[string]any) {
			ci := jobOf(t, w, "ci")
			ci["needs"] = append(yamlAs[[]any](t, ci["needs"], "ci needs"), ciGuardJob)
		}, "ci must not need"},
		{"unrelated job needs guard", func(t *testing.T, w map[string]any) {
			jobOf(t, w, "docker-build-only")["needs"] = ciGuardJob
		}, "docker-build-only must not need"},
		{"ci loses a check", func(t *testing.T, w map[string]any) {
			ci := jobOf(t, w, "ci")
			needs := yamlAs[[]any](t, ci["needs"], "ci needs")
			ci["needs"] = needs[:len(needs)-1]
		}, "ci dependencies"},
		{"Docker push gains a dependency", func(t *testing.T, w map[string]any) {
			jobOf(t, w, "docker-build-push")["needs"] = []any{"ci", "unit"}
		}, "docker-build-push dependencies"},
		{"deploy changes dependency", func(t *testing.T, w map[string]any) { jobOf(t, w, "deploy")["needs"] = "ci" }, "deploy dependencies"},
		{"missing CI test invocation", func(t *testing.T, w map[string]any) { jobOf(t, w, "unit")["steps"] = []any{} }, "unit runs the offline script tests"},
		{"unit job error masking", func(t *testing.T, w map[string]any) { jobOf(t, w, "unit")["continue-on-error"] = true }, "unit runs the offline script tests"},
		{"unit job condition", func(t *testing.T, w map[string]any) { jobOf(t, w, "unit")["if"] = "false" }, "unit runs the offline script tests"},
		{"unit step working directory", func(t *testing.T, w map[string]any) {
			steps := yamlAs[[]any](t, jobOf(t, w, "unit")["steps"], "unit steps")
			for _, s := range steps {
				if step, ok := s.(map[string]any); ok && step["run"] == "make test-ci-scripts" {
					step["working-directory"] = "web"
				}
			}
		}, "unit runs the offline script tests"},
		{"unit job default working directory", func(t *testing.T, w map[string]any) {
			jobOf(t, w, "unit")["defaults"] = map[string]any{"run": map[string]any{"working-directory": "web"}}
		}, "unit runs the offline script tests"},
		{"workflow default working directory", func(t *testing.T, w map[string]any) {
			yamlAs[map[string]any](t, yamlAs[map[string]any](t, w["defaults"], "defaults")["run"], "defaults run")["working-directory"] = "web"
		}, "CI shell defaults"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			variant := yamlAs[map[string]any](t, cloneYAML(workflow), "clone")
			tc.change(t, variant)
			err := assertCIShape(variant)
			if err == nil {
				t.Fatalf("variant %q was accepted", tc.label)
			}
			if !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("variant %q: error %q does not carry %q", tc.label, err, tc.diagnostic)
			}
		})
	}
}
