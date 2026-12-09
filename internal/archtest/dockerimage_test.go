package archtest

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// dockerImageTestStep is the step every Docker Hub login and push must follow:
// it builds the image and runs the image-mode system tests.
const dockerImageTestStep = "System tests (Docker image)"

// dockerImageGuard is the only `if:` a login or push step may carry. A pull
// request reaches the workflow with push: false and so never runs them.
const dockerImageGuard = "inputs.push"

// dockerImageCommand finds a `docker` command word and the word after it. The
// leading class keeps `./docker`, `x/docker` and `my-docker` from matching.
var dockerImageCommand = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])docker(?:[ \t]+(\S+))?`)

// dockerImagePushAllowed lists the docker subcommands a run step may use; any
// other (build, run, ...) fails, so a new form is refused until it is added.
var dockerImagePushAllowed = map[string]bool{"login": true, "tag": true, "push": true}

// dockerImageGuarded reports whether a subcommand must sit in a guarded step
// after the system-test step.
func dockerImageGuarded(sub string) bool { return sub == "login" || sub == "push" }

// dockerImageRunText joins backslash line continuations so one command is one line.
func dockerImageRunText(run string) []string {
	return strings.Split(strings.ReplaceAll(run, "\\\n", " "), "\n")
}

// dockerImageGuardedIf reports whether the step's `if:` is exactly the push input.
func dockerImageGuardedIf(step map[string]any) bool {
	cond, ok := step["if"].(string)
	if !ok {
		return false
	}
	cond = strings.TrimSpace(cond)
	cond = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(cond, "${{"), "}}"))
	return cond == dockerImageGuard
}

// dockerImageMentionsSecret reports whether any scalar under v reads a secret.
func dockerImageMentionsSecret(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "secrets.")
	case map[string]any:
		for _, val := range x {
			if dockerImageMentionsSecret(val) {
				return true
			}
		}
	case []any:
		for _, val := range x {
			if dockerImageMentionsSecret(val) {
				return true
			}
		}
	}
	return false
}

// dockerImageCheck checks the decoded docker-image.yml: no docker/* action;
// every docker login and push, and every use of a secret, sits in a step guarded
// by exactly `if: inputs.push` that follows the system-test step; the sha tag is
// pushed before latest. It returns the first violation.
func dockerImageCheck(workflow map[string]any) error {
	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok {
		return fmt.Errorf("jobs: not a mapping")
	}
	names := make([]string, 0, len(jobs))
	for name := range jobs {
		names = append(names, name)
	}
	sort.Strings(names)

	var pushes []string
	sawTestStep := false
	for _, name := range names {
		job, ok := jobs[name].(map[string]any)
		if !ok {
			return fmt.Errorf("job %s: not a mapping", name)
		}
		// Credentials set above step level would reach every step, a pull
		// request's included.
		for key, val := range job {
			if key != "steps" && dockerImageMentionsSecret(val) {
				return fmt.Errorf("job %s: %s reads a secret outside a guarded step", name, key)
			}
		}
		steps, ok := job["steps"].([]any)
		if !ok {
			return fmt.Errorf("job %s: steps is not a list", name)
		}
		testIdx := -1
		for i, raw := range steps {
			step, ok := raw.(map[string]any)
			if !ok {
				return fmt.Errorf("job %s step %d: not a mapping", name, i)
			}
			if stepName, _ := step["name"].(string); stepName == dockerImageTestStep {
				if run, _ := step["run"].(string); strings.Contains(run, "make test-system-image") {
					testIdx = i
					sawTestStep = true
				}
			}
		}
		for i, raw := range steps {
			step, _ := raw.(map[string]any)
			label := fmt.Sprintf("job %s step %d", name, i)
			if n, ok := step["name"].(string); ok {
				label = fmt.Sprintf("job %s step %q", name, n)
			}
			if uses, ok := step["uses"].(string); ok {
				owner, _, _ := strings.Cut(uses, "/")
				if strings.EqualFold(owner, "docker") {
					return fmt.Errorf("%s uses %s: build, tag and push with the plain docker CLI", label, uses)
				}
			}
			guarded := dockerImageGuardedIf(step)
			if dockerImageMentionsSecret(step) && !guarded {
				return fmt.Errorf("%s reads a secret without `if: %s`", label, dockerImageGuard)
			}
			run, _ := step["run"].(string)
			for _, line := range dockerImageRunText(run) {
				for _, m := range dockerImageCommand.FindAllStringSubmatch(line, -1) {
					sub := m[1]
					if !dockerImagePushAllowed[sub] {
						return fmt.Errorf("%s runs `docker %s`: only login, tag and push are allowed", label, sub)
					}
					if !dockerImageGuarded(sub) {
						continue
					}
					if !guarded {
						return fmt.Errorf("%s runs `docker %s` without `if: %s`", label, sub, dockerImageGuard)
					}
					if testIdx < 0 || i < testIdx {
						return fmt.Errorf("%s runs `docker %s` before the %q step", label, sub, dockerImageTestStep)
					}
					if sub == "push" {
						fields := strings.Fields(line[strings.Index(line, m[0]):])
						if len(fields) < 3 {
							return fmt.Errorf("%s: `docker push` has no image", label)
						}
						pushes = append(pushes, fields[2])
					}
				}
			}
		}
	}
	if !sawTestStep {
		return fmt.Errorf("no step %q running make test-system-image", dockerImageTestStep)
	}
	sawSha := false
	sawLatest := false
	for _, image := range pushes {
		switch {
		case strings.HasSuffix(image, ":latest"):
			if !sawSha {
				return fmt.Errorf("latest is pushed (%s) before the sha tag", image)
			}
			sawLatest = true
		case strings.Contains(image, ":sha-"):
			if sawLatest {
				return fmt.Errorf("sha tag %s is pushed after latest", image)
			}
			sawSha = true
		default:
			return fmt.Errorf("docker push of %s: only the sha-<commit> and latest tags are pushed", image)
		}
	}
	if !sawSha || !sawLatest {
		return fmt.Errorf("want a push of the sha-<commit> tag then latest, got %v", pushes)
	}
	return nil
}

func dockerImageDecode(t *testing.T, src string) map[string]any {
	t.Helper()
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(src), &workflow); err != nil {
		t.Fatalf("decoding workflow: %v", err)
	}
	return workflow
}

const (
	dockerImageCheckout = "      - uses: actions/checkout@v7\n"
	dockerImageTest     = "      - name: System tests (Docker image)\n        run: make test-system-image SYSTEST_IMAGE_TAG=img:sha-1\n"
	dockerImageLogin    = "      - name: Log in\n        if: inputs.push\n        env:\n          DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n        run: echo \"$DOCKER_PASSWORD\" | docker login --username u --password-stdin\n"
	dockerImagePush     = "      - name: Push\n        if: inputs.push\n        run: |\n          docker tag img:sha-1 img:latest\n          docker push img:sha-1\n          docker push img:latest\n"
)

// dockerImageFixture builds a one-job workflow from step snippets.
func dockerImageFixture(steps ...string) string {
	return "on:\n  workflow_call:\n    inputs:\n      push:\n        type: boolean\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n" + strings.Join(steps, "")
}

func TestDockerImageWorkflow(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real docker-image.yml", func(t *testing.T) {
		src := readRepoFile(t, root, ".github/workflows/docker-image.yml")
		if err := dockerImageCheck(dockerImageDecode(t, src)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("clean fixture", func(t *testing.T) {
		if err := dockerImageCheck(dockerImageDecode(t, dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush))); err != nil {
			t.Fatal(err)
		}
	})

	unguarded := func(step string) string { return strings.Replace(step, "        if: inputs.push\n", "", 1) }
	latestFirst := strings.Replace(dockerImagePush,
		"          docker push img:sha-1\n          docker push img:latest\n",
		"          docker push img:latest\n          docker push img:sha-1\n", 1)

	for _, tc := range []struct {
		label      string
		src        string
		diagnostic string
	}{
		{"unguarded login", dockerImageFixture(dockerImageCheckout, dockerImageTest, unguarded(dockerImageLogin), dockerImagePush), "without `if: inputs.push`"},
		{"unguarded push", dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, unguarded(dockerImagePush)), "without `if: inputs.push`"},
		{"login before the test step", dockerImageFixture(dockerImageCheckout, dockerImageLogin, dockerImageTest, dockerImagePush), "before the \"System tests (Docker image)\" step"},
		{"push before the test step", dockerImageFixture(dockerImageCheckout, dockerImageLogin, dockerImagePush, dockerImageTest), "before the \"System tests (Docker image)\" step"},
		{"latest pushed first", dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, latestFirst), "latest is pushed"},
		{"sha tag never pushed", dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, strings.Replace(dockerImagePush, "          docker push img:sha-1\n", "", 1)), "latest is pushed"},
		{"push of an unknown tag", dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, strings.Replace(dockerImagePush, "docker push img:latest", "docker push img:other", 1)), "only the sha-<commit> and latest tags"},
		{"guard is not exactly inputs.push", dockerImageFixture(dockerImageCheckout, dockerImageTest, strings.Replace(dockerImageLogin, "if: inputs.push", "if: inputs.push || true", 1), dockerImagePush), "without `if: inputs.push`"},
		{"missing system-test step", dockerImageFixture(dockerImageCheckout, strings.Replace(dockerImageTest, "System tests (Docker image)", "Tests", 1), dockerImageLogin, dockerImagePush), "before the \"System tests (Docker image)\" step"},
		{"test step without make", dockerImageFixture(dockerImageCheckout, strings.Replace(dockerImageTest, "make test-system-image", "echo", 1)), "no step \"System tests (Docker image)\""},
		{"docker setup-buildx action", dockerImageFixture(dockerImageCheckout, "      - uses: docker/setup-buildx-action@v4\n", dockerImageTest), "docker/setup-buildx-action"},
		{"docker login action, guarded", dockerImageFixture(dockerImageCheckout, dockerImageTest, "      - uses: docker/login-action@v4\n        if: inputs.push\n"), "docker/login-action"},
		{"docker build-push action", dockerImageFixture(dockerImageCheckout, "      - uses: docker/build-push-action@v7\n", dockerImageTest), "docker/build-push-action"},
		{"docker action with a capitalised owner", dockerImageFixture(dockerImageCheckout, "      - uses: Docker/metadata-action@v5\n", dockerImageTest), "Docker/metadata-action"},
		{"unknown docker subcommand", dockerImageFixture(dockerImageCheckout, strings.Replace(dockerImageTest, "make test-system-image SYSTEST_IMAGE_TAG=img:sha-1", "docker build -t img:sha-1 . && make test-system-image", 1), dockerImageLogin, dockerImagePush), "only login, tag and push"},
		{"credentials on an unguarded step", dockerImageFixture(dockerImageCheckout, strings.Replace(dockerImageTest, "        run:", "        env:\n          P: ${{ secrets.DOCKER_PASSWORD }}\n        run:", 1), dockerImageLogin, dockerImagePush), "reads a secret without"},
		{"credentials in job env", strings.Replace(dockerImageFixture(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    env:\n      P: ${{ secrets.DOCKER_PASSWORD }}\n", 1), "outside a guarded step"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			err := dockerImageCheck(dockerImageDecode(t, tc.src))
			if err == nil {
				t.Fatalf("variant %q was accepted", tc.label)
			}
			if !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("variant %q: error %q does not carry %q", tc.label, err, tc.diagnostic)
			}
		})
	}
}
