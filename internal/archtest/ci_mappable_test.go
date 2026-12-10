package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const ciImageWorkflow = ".github/workflows/docker-image.yml"

type ciReleaseAction struct {
	path, job, action, name, condition string
}

// These are step exceptions, not job exemptions. The deploy actions handle
// Cloud Run credentials and SDK setup; Docker login is only for publication.
var ciStepPolicy = struct {
	setup   []string
	release []ciReleaseAction
}{
	setup: []string{"actions/checkout", "actions/setup-go", "actions/setup-node"},
	release: []ciReleaseAction{
		{".github/workflows/ci.yml", "deploy", "google-github-actions/auth", "GCloud Auth", ""},
		{".github/workflows/ci.yml", "deploy", "google-github-actions/setup-gcloud", "Set up gcloud SDK", ""},
		{ciImageWorkflow, "build", "docker/login-action", "Log in to Docker Hub", "inputs.push"},
	},
}

type ciStepMatches struct {
	setup   map[string]int
	release map[ciReleaseAction]int
}

func (m ciStepMatches) check(path, job string, step *yaml.Node) error {
	if step.Kind != yaml.MappingNode {
		return pinError(path, step, job+": expected a step mapping")
	}
	run, uses := pinField(step, "run"), pinField(step, "uses")
	if (run == nil) == (uses == nil) {
		return pinError(path, step, job+": step must have exactly one of run or uses")
	}
	if run != nil {
		if strings.TrimSpace(pinString(run)) == "" {
			return pinError(path, run, job+": run must be a nonempty command string")
		}
		return nil
	}
	ref := pinString(uses)
	if pinRemoteAction.MatchString(ref) {
		action, _, _ := strings.Cut(ref, "@")
		if _, allowed := m.setup[action]; allowed {
			m.setup[action]++
			return nil
		}
		for _, exception := range ciStepPolicy.release {
			condition := pinField(step, "if")
			if exception.path == path && exception.job == job && exception.action == action &&
				pinString(pinField(step, "name")) == exception.name &&
				pinString(condition) == exception.condition && (condition == nil) == (exception.condition == "") {
				m.release[exception]++
				return nil
			}
		}
	}
	return pinError(path, uses, fmt.Sprintf("%s: action %q is not an approved SHA-pinned step; use a plain run command", job, ref))
}

func readCIWorkflows(root string) ([]string, map[string]*yaml.Node, error) {
	paths, err := pinWorkflowPaths(root)
	if err != nil {
		return nil, nil, err
	}
	docs := make(map[string]*yaml.Node, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nil, nil, err
		}
		doc, err := pinYAML(path, data)
		if err != nil {
			return nil, nil, err
		}
		docs[path] = doc
	}
	return paths, docs, nil
}

func checkCIMappable(root string) error {
	paths, docs, err := readCIWorkflows(root)
	if err != nil {
		return err
	}
	if err := checkCIWorkflowGraph(paths, docs); err != nil {
		return err
	}
	return checkCIImageJob(docs[ciImageWorkflow])
}

const (
	ciImageMake = `make test-system-image SYSTEST_IMAGE=trriplejay/chorus:sha-${{ github.sha }} DOCKER_BUILD="docker buildx build" DOCKER_BUILD_FLAGS="--platform linux/amd64 --load" IMAGE_TAGS=trriplejay/chorus:latest`
	ciImagePush = `docker push trriplejay/chorus:sha-${{ github.sha }}
docker push trriplejay/chorus:latest`
)

// The image job is intentionally stricter than the general command policy.
// A closed sequence catches additional commands without parsing shell text.
func checkCIImageJob(doc *yaml.Node) error {
	job := pinField(pinField(doc, "jobs"), "build")
	for _, key := range []string{"defaults", "env"} {
		if n := pinField(doc, key); n != nil {
			return pinError(ciImageWorkflow, n, "image workflow has unexpected "+key)
		}
	}
	if err := pinKeys(ciImageWorkflow, job, "name runs-on services env steps timeout-minutes permissions"); err != nil {
		return err
	}
	if err := pinKeys(ciImageWorkflow, pinField(job, "env"), "TEST_DATABASE_URL"); err != nil {
		return err
	}
	steps := pinField(job, "steps")
	if steps == nil || steps.Kind != yaml.SequenceNode || len(steps.Content) != 5 {
		return pinError(ciImageWorkflow, steps, "build must run checkout, Go setup, shared Make build/test, gated login and gated push in order")
	}
	for _, setup := range []struct {
		index int
		uses  string
	}{{0, "actions/checkout"}, {1, "actions/setup-go"}, {3, "docker/login-action"}} {
		step := steps.Content[setup.index]
		ref, _, _ := strings.Cut(pinString(pinField(step, "uses")), "@")
		if ref != setup.uses {
			return pinError(ciImageWorkflow, step, "build step must use "+setup.uses)
		}
		keys := "name uses with"
		if setup.index == 3 {
			keys += " if" // checked by the release exception
		}
		if err := pinKeys(ciImageWorkflow, step, keys); err != nil {
			return err
		}
	}
	build, push := steps.Content[2], steps.Content[4]
	if err := pinKeys(ciImageWorkflow, build, "name run"); err != nil {
		return err
	}
	if strings.TrimSpace(pinString(pinField(build, "run"))) != ciImageMake {
		return pinError(ciImageWorkflow, build, "build must invoke the shared cache-free make test-system-image command")
	}
	if err := pinKeys(ciImageWorkflow, push, "name run if"); err != nil {
		return err
	}
	if pinString(pinField(push, "if")) != "inputs.push" || strings.TrimSpace(pinString(pinField(push, "run"))) != ciImagePush {
		return pinError(ciImageWorkflow, push, "build must push the SHA tag then latest only when inputs.push is true")
	}
	return nil
}

func ciCallable(doc *yaml.Node) bool {
	on := pinField(doc, "on")
	if on == nil {
		return false
	}
	switch on.Kind {
	case yaml.MappingNode:
		call := pinField(on, "workflow_call")
		return call != nil && (call.Kind == yaml.MappingNode || call.Tag == "!!null")
	case yaml.SequenceNode:
		for _, trigger := range on.Content {
			if pinString(trigger) == "workflow_call" {
				return true
			}
		}
	default:
		return pinString(on) == "workflow_call"
	}
	return false
}

func checkCIWorkflowGraph(paths []string, docs map[string]*yaml.Node) error {
	matches := ciStepMatches{setup: make(map[string]int), release: make(map[ciReleaseAction]int)}
	for _, action := range ciStepPolicy.setup {
		matches.setup[action] = 0
	}
	// Each file is checked once, even when it has multiple callers. Track the
	// active stack separately so a back edge is not mistaken for a shared callee.
	active, done := make(map[string]bool), make(map[string]bool)
	var visit func(string) error
	visit = func(path string) error {
		if done[path] {
			return nil
		}
		active[path] = true
		jobs := pinField(docs[path], "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
			return pinError(path, jobs, "expected nonempty jobs mapping")
		}
		for i := 0; i < len(jobs.Content); i += 2 {
			name, job := jobs.Content[i].Value, jobs.Content[i+1]
			steps, call := pinField(job, "steps"), pinField(job, "uses")
			if call == nil {
				if pinString(pinField(job, "runs-on")) == "" || steps == nil || steps.Kind != yaml.SequenceNode || len(steps.Content) == 0 {
					return pinError(path, job, name+": expected runner and nonempty steps sequence")
				}
				for _, step := range steps.Content {
					if err := matches.check(path, name, step); err != nil {
						return err
					}
				}
				continue
			}
			if err := pinKeys(path, job, "name needs if permissions strategy concurrency uses with secrets"); err != nil {
				return err
			}
			ref := pinString(call)
			target, local := strings.CutPrefix(ref, "./.github/workflows/")
			if !local || !pinLocalAction.MatchString(ref) || strings.Contains(target, "/") {
				return pinError(path, call, name+": expected local reusable workflow in .github/workflows")
			}
			target = filepath.Join(".github/workflows", target)
			if docs[target] == nil {
				return pinError(path, call, name+": missing reusable workflow "+ref)
			}
			if !ciCallable(docs[target]) {
				return pinError(path, call, name+": target does not declare workflow_call: "+ref)
			}
			if active[target] {
				return pinError(path, call, name+": cyclic reusable workflow call to "+ref)
			}
			if err := visit(target); err != nil {
				return err
			}
		}
		delete(active, path)
		done[path] = true
		return nil
	}
	for _, path := range paths {
		if err := visit(path); err != nil {
			return err
		}
	}
	for _, action := range ciStepPolicy.setup {
		if matches.setup[action] == 0 {
			return fmt.Errorf("CI step policy: unused setup allowance for %s", action)
		}
	}
	for _, exception := range ciStepPolicy.release {
		if n := matches.release[exception]; n != 1 {
			return fmt.Errorf("%s: %s release exception for %s (%q) needs exactly one match, found %d",
				exception.path, exception.job, exception.action, exception.name, n)
		}
	}
	return nil
}

func ciWorkflowFixture(t *testing.T, change func(path, text string) string, extra string) string {
	t.Helper()
	root := t.TempDir()
	checkout, _ := moduleRoot(t)
	paths, err := pinWorkflowPaths(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".github/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(checkout, path))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(change(path, string(data))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if extra != "" {
		if err := os.WriteFile(filepath.Join(root, ".github/workflows/extra.yaml"), []byte(extra), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func ciReplace(t *testing.T, text, before, after string) string {
	t.Helper()
	if strings.Count(text, before) != 1 {
		t.Fatalf("fixture expected one occurrence of %q", before)
	}
	return strings.Replace(text, before, after, 1)
}

func TestCIStepsMappableCalls(t *testing.T) {
	const local = "./.github/workflows/extra.yaml"
	const image = "./.github/workflows/docker-image.yml"
	const goodJob = "  check:\n    runs-on: ubuntu-26.04\n    steps:\n      - run: echo yes\n"
	for _, tc := range []struct{ name, target, callee, want string }{
		{"shared callee", image, "", ""},
		{"mapping trigger", local, "on: {workflow_call: {}}\njobs:\n" + goodJob, ""},
		{"scalar trigger", local, "on: workflow_call\njobs:\n" + goodJob, ""},
		{"sequence trigger", local, "on: [pull_request, workflow_call]\njobs:\n" + goodJob, ""},
		{"unsupported remote", "owner/repo/.github/workflows/test.yml@" + ciFixtureSHA, "", "expected local reusable workflow"},
		{"unsupported local", "./.qb", "", "expected local reusable workflow"},
		{"missing target", local, "", "missing reusable workflow"},
		{"not callable", local, "on: pull_request\njobs:\n" + goodJob, "does not declare workflow_call"},
		{"invalid callable trigger", local, "on: {workflow_call: false}\njobs:\n" + goodJob, "does not declare workflow_call"},
		{"invalid callee step", local, "on: workflow_call\njobs:\n" + strings.Replace(goodJob, "run: echo yes", "uses: ./.qb", 1), "extra.yaml:6: check: action"},
		{"cycle", local, "on: workflow_call\njobs:\n  back:\n    uses: ./.github/workflows/ci.yml\n", "cyclic reusable workflow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciWorkflowFixture(t, func(path, text string) string {
				if path == ".github/workflows/ci.yml" {
					if tc.name == "cycle" {
						text = ciReplace(t, text, "\non:\n", "\non:\n  workflow_call:\n")
					}
					text += "\n  additional-caller:\n    uses: " + tc.target + "\n"
					if tc.target == image {
						text += "    with:\n      push: false\n"
					}
					return text
				}
				return text
			}, tc.callee)
			err := checkCIMappable(root)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected call rejection containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestCIStepsMappableMatches(t *testing.T) {
	for _, action := range ciStepPolicy.setup {
		t.Run(action, func(t *testing.T) {
			// Remove the whole setup step, including its optional with block.
			step := regexp.MustCompile(`(?m)^      - uses: ` + regexp.QuoteMeta(action) + `@[^\n]*\n(?:^ {8,}[^\n]*\n)*`)
			root := ciWorkflowFixture(t, func(_, text string) string {
				return step.ReplaceAllString(text, "      - run: echo removed\n")
			}, "")
			err := checkCIMappable(root)
			if err == nil || !strings.Contains(err.Error(), "unused setup allowance for "+action) {
				t.Fatalf("expected unused setup rejection for %s, got %v", action, err)
			}
		})
	}
	for _, exception := range ciStepPolicy.release {
		for _, tc := range []struct{ change, want string }{
			{"remove", "found 0"},
			{"duplicate", "found 2"},
			{"rename", "not an approved SHA-pinned step"},
			{"unpin", "not an approved SHA-pinned step"},
			{"move to another job", "not an approved SHA-pinned step"},
			{"change gate", "not an approved SHA-pinned step"},
		} {
			t.Run(exception.action+"/"+tc.change, func(t *testing.T) {
				step := regexp.MustCompile(`(?m)^      - name: ` + regexp.QuoteMeta(exception.name) + `\n(?:^ {8,}[^\n]*\n)*`)
				root := ciWorkflowFixture(t, func(path, text string) string {
					if path != exception.path {
						return text
					}
					before := step.FindString(text)
					if before == "" {
						t.Fatalf("fixture missing %s", exception.name)
					}
					var after string
					switch tc.change {
					case "duplicate":
						after = before + before
					case "rename":
						after = ciReplace(t, before, exception.name, "Renamed")
					case "unpin":
						after = regexp.MustCompile(`@[0-9a-f]{40}`).ReplaceAllString(before, "@v1")
					case "move to another job":
						text += "\n  unrelated:\n    runs-on: ubuntu-26.04\n    steps:\n" + before
						return strings.Replace(text, before, "", 1)
					case "change gate":
						if exception.condition == "" {
							after = strings.Replace(before, "\n", "\n        if: 'always()'\n", 1)
						} else {
							after = ciReplace(t, before, "        if: "+exception.condition+"\n", "")
						}
					}
					return ciReplace(t, text, before, after)
				}, "")
				err := checkCIMappable(root)
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), exception.action) {
					t.Fatalf("expected rejection for %s containing %q, got %v", exception.action, tc.want, err)
				}
			})
		}
	}
}

const ciFixtureSHA = "0123456789abcdef0123456789abcdef01234567"

func TestCIStepsMappable(t *testing.T) {
	root, _ := moduleRoot(t)
	if err := checkCIMappable(root); err != nil {
		t.Fatal(err)
	}
}

func TestCIStepsMappableImage(t *testing.T) {
	const build = `      - name: Build and test Docker image
        run: >-
          make test-system-image
          SYSTEST_IMAGE=trriplejay/chorus:sha-${{ github.sha }}
          DOCKER_BUILD="docker buildx build"
          DOCKER_BUILD_FLAGS="--platform linux/amd64 --load"
          IMAGE_TAGS=trriplejay/chorus:latest
`
	for _, tc := range []struct{ name, before, after, want string }{
		{"missing", build, "", "in order"},
		{"direct docker", build, "      - run: docker build -t chorus:systest .\n", "shared cache-free"},
		{"direct tests", build, "      - run: go test -tags systest ./systest/...\n", "shared cache-free"},
		{"extra docker step", build, build + "      - run: docker build .\n", "in order"},
		{"extra test step", build, build + "      - run: go test -tags systest ./systest/...\n", "in order"},
		{"extra command in block", build, "      - run: |\n          " + ciImageMake + "\n          docker build .\n", "shared cache-free"},
		{"step condition", "        run: >-\n", "        if: inputs.push\n        run: >-\n", "unsupported key if"},
		{"step allow failure", "        run: >-\n", "        continue-on-error: true\n        run: >-\n", "unsupported key continue-on-error"},
		{"job condition", "  build:\n", "  build:\n    if: inputs.push\n", "unsupported key if"},
		{"job allow failure", "  build:\n", "  build:\n    continue-on-error: true\n", "unsupported key continue-on-error"},
		{"Actions cache", `--platform linux/amd64 --load`, `--platform linux/amd64 --load --cache-to type=gha,mode=max`, "shared cache-free"},
		{"unknown build option", `--platform linux/amd64 --load`, `--platform linux/amd64 --load --target other`, "shared cache-free"},
		{"missing load", `--platform linux/amd64 --load`, `--platform linux/amd64`, "shared cache-free"},
		{"ungated push", "      - name: Push Docker image\n        if: inputs.push\n", "      - name: Push Docker image\n", "only when inputs.push"},
		{"unexpected push", "docker push trriplejay/chorus:latest", "docker push trriplejay/chorus:other", "must push the SHA tag then latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ciWorkflowFixture(t, func(path, text string) string {
				if path == ciImageWorkflow {
					return ciReplace(t, text, tc.before, tc.after)
				}
				return text
			}, "")
			err := checkCIMappable(root)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), ciImageWorkflow+":") {
				t.Fatalf("expected image job rejection containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestCIStepsMappableStepForms(t *testing.T) {
	for _, tc := range []struct{ name, step, want string }{
		{"local composite", "uses: ./.qb", "not an approved SHA-pinned step"},
		{"container", "uses: docker://alpine:3@sha256:" + strings.Repeat("a", 64), "not an approved SHA-pinned step"},
		{"new owner", "uses: other-owner/checkout@" + ciFixtureSHA, "not an approved SHA-pinned step"},
		{"setup-buildx", "uses: docker/setup-buildx-action@" + ciFixtureSHA, "not an approved SHA-pinned step"},
		{"build-push", "uses: docker/build-push-action@" + ciFixtureSHA, "not an approved SHA-pinned step"},
		{"floating setup", "uses: actions/checkout@v7", "not an approved SHA-pinned step"},
		{"non-string uses", "uses: false", "not an approved SHA-pinned step"},
		{"two forms", "run: echo yes\n        uses: actions/checkout@" + ciFixtureSHA, "exactly one of run or uses"},
		{"neither form", "name: incomplete", "exactly one of run or uses"},
		{"non-string command", "run: false", "nonempty command string"},
		{"blank command", "run: '  '", "nonempty command string"},
		{"release outside scope", "name: GCloud Auth\n        uses: google-github-actions/auth@" + ciFixtureSHA, "not an approved SHA-pinned step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := "on: pull_request\njobs:\n  new-job:\n    runs-on: ubuntu-26.04\n    steps:\n      - " + tc.step + "\n"
			root := ciWorkflowFixture(t, func(_, text string) string { return text }, extra)
			err := checkCIMappable(root)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "extra.yaml:") {
				t.Fatalf("expected extra.yaml rejection containing %q, got %v", tc.want, err)
			}
		})
	}

	t.Run("unlisted action in deploy", func(t *testing.T) {
		root := ciWorkflowFixture(t, func(path, text string) string {
			if path == ".github/workflows/ci.yml" {
				return text + "      - uses: other-owner/deploy@" + ciFixtureSHA + "\n"
			}
			return text
		}, "")
		err := checkCIMappable(root)
		if err == nil || !strings.Contains(err.Error(), "deploy: action") {
			t.Fatalf("expected deploy step rejection, got %v", err)
		}
	})
}
