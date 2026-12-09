package archtest

import (
	"fmt"
	"os"
	"path/filepath"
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
// request reaches the workflow with push: false and so never runs them. GitHub
// adds an implicit success() to it, so a guarded step runs only when every
// earlier step succeeded.
const dockerImageGuard = "inputs.push"

// dockerImageMainOnly is the one caller condition that may enable publishing:
// a push to main. Any other condition (or none) is treated as reachable by a
// pull request.
const dockerImageMainOnly = "github.event_name == 'push' && github.ref == 'refs/heads/main'"

// The accepted shapes. Everything is an allow-list: the system-test step runs
// exactly one command, and every publish line is one of three commands with
// plain arguments. A shell form that can mask or reorder a failure (`|| true`,
// `;`, `&`, `set +e`, a subshell, a pipe into anything but login, an unknown
// flag) matches none of them and fails.
var (
	dockerImageTestRun   = regexp.MustCompile(`^make test-system-image SYSTEST_IMAGE_TAG=([A-Za-z0-9._/:@${}-]+)$`)
	dockerImageLoginLine = regexp.MustCompile(`^echo "\$[A-Za-z_][A-Za-z0-9_]*" \| docker login --username (?:"\$[A-Za-z_][A-Za-z0-9_]*"|[A-Za-z0-9._-]+) --password-stdin$`)
	dockerImageTagLine   = regexp.MustCompile(`^docker tag ([A-Za-z0-9._/:@${}-]+) ([A-Za-z0-9._/:@${}-]+)$`)
	dockerImagePushLine  = regexp.MustCompile(`^docker push ([A-Za-z0-9._/:@${}-]+)$`)
	dockerImageExpr      = regexp.MustCompile(`\$\{\{(.*?)\}\}`)
	dockerImageSecretRef = regexp.MustCompile(`\bsecrets\b`)
)

// dockerImageNormalize strips the spaces inside each ${{ ... }} so an expression
// is one shell word and two spellings of it compare equal.
func dockerImageNormalize(s string) string {
	return dockerImageExpr.ReplaceAllStringFunc(s, func(m string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(m, "${{"), "}}")
		return "${{" + strings.Join(strings.Fields(inner), "") + "}}"
	})
}

// dockerImageCond returns a step's or job's `if:` with any ${{ }} wrapper
// removed and whitespace collapsed, and whether the key is present.
func dockerImageCond(node map[string]any) (string, bool) {
	raw, present := node["if"]
	if !present {
		return "", false
	}
	cond := strings.TrimSpace(fmt.Sprint(raw))
	if strings.HasPrefix(cond, "${{") && strings.HasSuffix(cond, "}}") {
		cond = strings.TrimSuffix(strings.TrimPrefix(cond, "${{"), "}}")
	}
	return strings.Join(strings.Fields(cond), " "), true
}

// dockerImageMentionsSecret reports whether any scalar under v reads the
// secrets context, in any spelling (secrets.X, secrets['X'], toJSON(secrets)).
func dockerImageMentionsSecret(v any) bool {
	switch x := v.(type) {
	case string:
		return dockerImageSecretRef.MatchString(x)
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

// dockerImageShell rejects a run shell other than GitHub's default bash, which
// runs with -e: a shell without it would go on to push latest after a failed
// sha push.
func dockerImageShell(label string, defaults any) error {
	d, ok := defaults.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: defaults is not a mapping", label)
	}
	run, ok := d["run"].(map[string]any)
	if !ok {
		return nil
	}
	if sh, present := run["shell"]; present && sh != "bash" {
		return fmt.Errorf("%s: defaults.run.shell %v: only bash (fail-fast, -e) runs the publish", label, sh)
	}
	return nil
}

func dockerImageSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// dockerImageCheck checks the decoded docker-image.yml. Each job is, in order:
// unconditional action steps (no docker/* owner), exactly one unconditional
// system-test step running `make test-system-image SYSTEST_IMAGE_TAG=<tag>`,
// then publish run steps guarded by exactly `if: inputs.push`. No job or step
// carries continue-on-error, so the publish runs only after the tests passed.
// Secrets are read only in publish steps. The publish lines are an allow-list
// (see dockerImagePublishCheck). It returns the first violation.
func dockerImageCheck(workflow map[string]any) error {
	for _, key := range dockerImageSortedKeys(workflow) {
		switch key {
		case "on", "name", "jobs":
			continue
		case "defaults":
			if err := dockerImageShell("workflow", workflow[key]); err != nil {
				return err
			}
		}
		if dockerImageMentionsSecret(workflow[key]) {
			return fmt.Errorf("workflow %s reads a secret outside a guarded step", key)
		}
	}
	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok || len(jobs) == 0 {
		return fmt.Errorf("jobs: not a non-empty mapping")
	}
	for _, name := range dockerImageSortedKeys(jobs) {
		job, ok := jobs[name].(map[string]any)
		if !ok {
			return fmt.Errorf("job %s: not a mapping", name)
		}
		if err := dockerImageJobCheck(name, job); err != nil {
			return err
		}
	}
	return nil
}

type dockerImageLine struct{ label, text string }

func dockerImageJobCheck(name string, job map[string]any) error {
	for _, key := range dockerImageSortedKeys(job) {
		switch key {
		case "steps":
			continue
		case "if":
			return fmt.Errorf("job %s has an `if:`: the image test job runs on every call", name)
		case "continue-on-error":
			return fmt.Errorf("job %s has continue-on-error: a failed image test must fail the run", name)
		case "defaults":
			if err := dockerImageShell("job "+name, job[key]); err != nil {
				return err
			}
		}
		// Credentials set above step level would reach every step, a pull
		// request's included.
		if dockerImageMentionsSecret(job[key]) {
			return fmt.Errorf("job %s: %s reads a secret outside a guarded step", name, key)
		}
	}
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("job %s: steps is not a list", name)
	}
	testIdx := -1
	testTag := ""
	var publish []dockerImageLine
	for i, raw := range steps {
		step, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("job %s step %d: not a mapping", name, i)
		}
		label := fmt.Sprintf("job %s step %d", name, i)
		if n, ok := step["name"].(string); ok {
			label = fmt.Sprintf("job %s step %q", name, n)
		}
		if _, present := step["continue-on-error"]; present {
			return fmt.Errorf("%s has continue-on-error: a failed step would let the publish run", label)
		}
		uses, isUses := step["uses"].(string)
		if isUses {
			if owner, _, _ := strings.Cut(uses, "/"); strings.EqualFold(owner, "docker") {
				return fmt.Errorf("%s uses %s: build, tag and push with the plain docker CLI", label, uses)
			}
		}
		cond, hasIf := dockerImageCond(step)
		guarded := hasIf && cond == dockerImageGuard
		if dockerImageMentionsSecret(step) && !guarded {
			return fmt.Errorf("%s reads a secret without `if: %s`", label, dockerImageGuard)
		}
		if sh, present := step["shell"]; present && sh != "bash" {
			return fmt.Errorf("%s: shell %v: only bash (fail-fast, -e) runs these steps", label, sh)
		}
		run, isRun := step["run"].(string)
		run = strings.TrimSpace(dockerImageNormalize(run))
		switch {
		case guarded:
			if !isRun {
				return fmt.Errorf("%s: only run steps of the accepted publish shape carry `if: %s`", label, dockerImageGuard)
			}
			if testIdx < 0 {
				return fmt.Errorf("%s publishes before the %q step", label, dockerImageTestStep)
			}
			for _, line := range strings.Split(strings.ReplaceAll(run, "\\\n", " "), "\n") {
				publish = append(publish, dockerImageLine{label, line})
			}
		case hasIf:
			if isRun && strings.Contains(run, "test-system-image") {
				return fmt.Errorf("%s has `if: %s`: the %q step must run unconditionally", label, cond, dockerImageTestStep)
			}
			return fmt.Errorf("%s has `if: %s`, not exactly `if: %s`: only publish steps carry a condition", label, cond, dockerImageGuard)
		case isRun:
			if testIdx >= 0 {
				return fmt.Errorf("%s runs after the %q step without `if: %s`: only publish steps follow the system tests", label, dockerImageTestStep, dockerImageGuard)
			}
			stepName, named := step["name"].(string)
			m := dockerImageTestRun.FindStringSubmatch(run)
			if !named || stepName != dockerImageTestStep || m == nil {
				return fmt.Errorf("%s: the only unguarded run step is the %q step, running exactly `make test-system-image SYSTEST_IMAGE_TAG=<sha tag>`", label, dockerImageTestStep)
			}
			testIdx, testTag = i, m[1]
		default:
			if testIdx >= 0 {
				return fmt.Errorf("%s: an action after the %q step; only publish run steps follow the system tests", label, dockerImageTestStep)
			}
		}
	}
	if testIdx < 0 {
		return fmt.Errorf("job %s: no step %q running make test-system-image", name, dockerImageTestStep)
	}
	return dockerImagePublishCheck(name, testTag, publish)
}

// dockerImagePublishCheck reads the publish lines, in order, against the
// allow-list: a login (before any push), `docker tag SRC DST`, `docker push
// IMAGE`. Under bash -e each line must succeed before the next runs, so the
// order on the page is the order of success. The pushes must be exactly the
// tested sha tag, then latest, tagged from it.
func dockerImagePublishCheck(job, testTag string, lines []dockerImageLine) error {
	shaAt := strings.LastIndex(testTag, ":sha-")
	if shaAt < 0 {
		return fmt.Errorf("job %s: SYSTEST_IMAGE_TAG=%s is not a sha-<commit> tag", job, testTag)
	}
	latest := testTag[:shaAt] + ":latest"
	loggedIn, sawSha, sawLatest := false, false, false
	tagged := map[string]string{}
	for _, l := range lines {
		text := strings.TrimSpace(l.text)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if dockerImageLoginLine.MatchString(text) {
			loggedIn = true
			continue
		}
		if m := dockerImageTagLine.FindStringSubmatch(text); m != nil {
			tagged[m[2]] = m[1]
			continue
		}
		m := dockerImagePushLine.FindStringSubmatch(text)
		if m == nil {
			return fmt.Errorf("%s: %q is not an accepted publish command (`echo \"$PASSWORD\" | docker login --username U --password-stdin`, `docker tag SRC DST`, `docker push IMAGE`, one per line): a shell form that can mask or reorder a failed push", l.label, text)
		}
		image := m[1]
		if !loggedIn {
			return fmt.Errorf("%s pushes %s before docker login", l.label, image)
		}
		switch image {
		case testTag:
			if sawSha || sawLatest {
				return fmt.Errorf("%s: sha tag %s is pushed after latest or twice", l.label, image)
			}
			sawSha = true
		case latest:
			if !sawSha {
				return fmt.Errorf("%s: latest is pushed (%s) before the sha tag", l.label, image)
			}
			if sawLatest {
				return fmt.Errorf("%s: latest is pushed twice", l.label)
			}
			if tagged[latest] != testTag {
				return fmt.Errorf("%s pushes %s without `docker tag %s %s` before it", l.label, latest, testTag, latest)
			}
			sawLatest = true
		default:
			return fmt.Errorf("%s: docker push of %s: only the tested sha-<commit> tag %s and %s are pushed", l.label, image, testTag, latest)
		}
	}
	if !sawSha || !sawLatest {
		return fmt.Errorf("job %s: want a push of the tested sha tag %s then %s", job, testTag, latest)
	}
	return nil
}

// dockerImageCallsImage reports whether a job-level `uses:` calls
// docker-image.yml, by local path or by repository reference.
func dockerImageCallsImage(uses string) bool {
	ref, _, _ := strings.Cut(uses, "@")
	return strings.HasSuffix(ref, ".github/workflows/docker-image.yml") || strings.HasSuffix(ref, ".github/workflows/docker-image.yaml")
}

// dockerImageCallersCheck checks every job of one decoded workflow that calls
// docker-image.yml. A caller whose `if:` is exactly the main-push condition
// may publish and must need exactly the `ci` gate. Every other caller can be
// reached by a pull request (or merge group): it passes push false or omits
// it, and forwards no secrets. It returns how many callers it saw.
func dockerImageCallersCheck(file string, workflow map[string]any) (int, error) {
	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok {
		return 0, fmt.Errorf("%s: jobs is not a mapping", file)
	}
	callers := 0
	for _, name := range dockerImageSortedKeys(jobs) {
		job, ok := jobs[name].(map[string]any)
		if !ok {
			return callers, fmt.Errorf("%s job %s: not a mapping", file, name)
		}
		uses, ok := job["uses"].(string)
		if !ok || !dockerImageCallsImage(uses) {
			continue
		}
		callers++
		label := fmt.Sprintf("%s job %s", file, name)
		if cond, _ := dockerImageCond(job); cond == dockerImageMainOnly {
			if !dockerImageNeedsOnlyCI(job["needs"]) {
				return callers, fmt.Errorf("%s publishes on main and must need exactly the ci gate, needs %v", label, job["needs"])
			}
			if _, ok := jobs["ci"]; !ok {
				return callers, fmt.Errorf("%s needs ci, which %s does not define", label, file)
			}
			continue
		}
		if with, ok := job["with"].(map[string]any); ok {
			if push, present := with["push"]; present && push != false {
				return callers, fmt.Errorf("%s can run on a pull request and passes push: %v; only the caller with `if: %s` publishes", label, push, dockerImageMainOnly)
			}
		}
		if _, present := job["secrets"]; present {
			return callers, fmt.Errorf("%s can run on a pull request and forwards secrets to docker-image.yml", label)
		}
	}
	return callers, nil
}

func dockerImageNeedsOnlyCI(needs any) bool {
	switch n := needs.(type) {
	case string:
		return n == "ci"
	case []any:
		return len(n) == 1 && n[0] == "ci"
	}
	return false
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
	dockerImageTest     = "      - name: System tests (Docker image)\n        run: make test-system-image SYSTEST_IMAGE_TAG=img:sha-${{ github.sha }}\n"
	dockerImageLogin    = "      - name: Log in\n        if: inputs.push\n        env:\n          DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n        run: echo \"$DOCKER_PASSWORD\" | docker login --username u --password-stdin\n"
	dockerImagePush     = "      - name: Push\n        if: inputs.push\n        run: |\n          docker tag img:sha-${{ github.sha }} img:latest\n          docker push img:sha-${{github.sha}}\n          docker push img:latest\n"
)

// dockerImageFixture builds a one-job workflow from step snippets.
func dockerImageFixture(steps ...string) string {
	return "on:\n  workflow_call:\n    inputs:\n      push:\n        type: boolean\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n" + strings.Join(steps, "")
}

const (
	dockerImageMainCaller = "  docker-build-push:\n    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n    needs: ci\n    uses: ./.github/workflows/docker-image.yml\n    with:\n      push: true\n    secrets:\n      DOCKER_USERNAME: ${{ secrets.DOCKER_USERNAME }}\n      DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n"
	dockerImagePRCaller   = "  docker-build-only:\n    if: github.event_name == 'pull_request'\n    uses: ./.github/workflows/docker-image.yml\n    with:\n      push: false\n"
)

// dockerImageCallers builds a caller workflow with a ci gate and the given jobs.
func dockerImageCallers(jobs ...string) string {
	return "on:\n  push:\n    branches: [main]\n  pull_request:\n  merge_group:\njobs:\n  ci:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n" + strings.Join(jobs, "")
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
	withKey := func(step, line string) string {
		return strings.Replace(step, "        run:", line+"        run:", 1)
	}
	pushLines := func(lines string) string {
		return "      - name: Push\n        if: inputs.push\n        run: |\n" + lines
	}
	const (
		tagLatest = "          docker tag img:sha-${{ github.sha }} img:latest\n"
		pushSha   = "          docker push img:sha-${{ github.sha }}\n"
		pushLst   = "          docker push img:latest\n"
	)
	latestFirst := pushLines(tagLatest + pushLst + pushSha)
	full := func(steps ...string) string { return dockerImageFixture(steps...) }

	for _, tc := range []struct {
		label      string
		src        string
		diagnostic string
	}{
		// Guard on the publish steps.
		{"unguarded login", full(dockerImageCheckout, dockerImageTest, unguarded(dockerImageLogin), dockerImagePush), "without `if: inputs.push`"},
		{"unguarded push", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, unguarded(dockerImagePush)), "without `if: inputs.push`"},
		{"guard is not exactly inputs.push", full(dockerImageCheckout, dockerImageTest, strings.Replace(dockerImageLogin, "if: inputs.push", "if: inputs.push || true", 1), dockerImagePush), "without `if: inputs.push`"},
		{"publish guard that ignores failure", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, strings.Replace(dockerImagePush, "if: inputs.push", "if: always() && inputs.push", 1)), "not exactly `if: inputs.push`"},
		{"login before the test step", full(dockerImageCheckout, dockerImageLogin, dockerImageTest, dockerImagePush), "publishes before the \"System tests (Docker image)\" step"},
		{"push before the test step", full(dockerImageCheckout, dockerImageLogin, dockerImagePush, dockerImageTest), "publishes before the \"System tests (Docker image)\" step"},
		// The system-test step must run and must fail the job when it fails.
		{"skipped test step", full(dockerImageCheckout, withKey(dockerImageTest, "        if: false\n"), dockerImageLogin, dockerImagePush), "must run unconditionally"},
		{"test step only on pull requests", full(dockerImageCheckout, withKey(dockerImageTest, "        if: github.event_name == 'pull_request'\n"), dockerImageLogin, dockerImagePush), "must run unconditionally"},
		{"test step guarded by inputs.push", full(dockerImageCheckout, withKey(dockerImageTest, "        if: inputs.push\n"), dockerImageLogin, dockerImagePush), "publishes before the \"System tests (Docker image)\" step"},
		{"continue-on-error test step", full(dockerImageCheckout, withKey(dockerImageTest, "        continue-on-error: true\n"), dockerImageLogin, dockerImagePush), "has continue-on-error"},
		{"continue-on-error expression on the test step", full(dockerImageCheckout, withKey(dockerImageTest, "        continue-on-error: ${{ inputs.push }}\n"), dockerImageLogin, dockerImagePush), "has continue-on-error"},
		{"continue-on-error job", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    continue-on-error: true\n", 1), "has continue-on-error"},
		{"conditional job", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    if: inputs.push\n", 1), "has an `if:`"},
		{"continue-on-error checkout before the tests", full(strings.Replace(dockerImageCheckout, "\n", "\n        continue-on-error: true\n", 1), dockerImageTest, dockerImageLogin, dockerImagePush), "has continue-on-error"},
		{"continue-on-error login", full(dockerImageCheckout, dockerImageTest, withKey(dockerImageLogin, "        continue-on-error: true\n"), dockerImagePush), "has continue-on-error"},
		{"continue-on-error push", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, withKey(dockerImagePush, "        continue-on-error: true\n")), "has continue-on-error"},
		{"login inside the test step", full(dockerImageCheckout, strings.Replace(dockerImageTest, "run: make test-system-image SYSTEST_IMAGE_TAG=img:sha-${{ github.sha }}", "run: make test-system-image SYSTEST_IMAGE_TAG=img:sha-${{ github.sha }} && echo \"$P\" | docker login --username u --password-stdin", 1), dockerImagePush), "running exactly `make test-system-image"},
		{"push inside the test step", full(dockerImageCheckout, "      - name: System tests (Docker image)\n        run: |\n          make test-system-image SYSTEST_IMAGE_TAG=img:sha-${{ github.sha }}\n          docker push img:sha-${{ github.sha }}\n", dockerImageLogin, dockerImagePush), "running exactly `make test-system-image"},
		{"missing system-test step", full(dockerImageCheckout, strings.Replace(dockerImageTest, "System tests (Docker image)", "Tests", 1), dockerImageLogin, dockerImagePush), "the only unguarded run step is the \"System tests (Docker image)\" step"},
		{"test step without make", full(dockerImageCheckout, strings.Replace(dockerImageTest, "make test-system-image", "echo", 1)), "the only unguarded run step"},
		{"no test step at all", full(dockerImageCheckout), "no step \"System tests (Docker image)\""},
		{"test step without the sha tag", full(dockerImageCheckout, strings.Replace(dockerImageTest, "img:sha-${{ github.sha }}", "img:pr", 1), dockerImageLogin, dockerImagePush), "is not a sha-<commit> tag"},
		{"docker build before the tests", full(dockerImageCheckout, strings.Replace(dockerImageTest, "make test-system-image SYSTEST_IMAGE_TAG=img:sha-${{ github.sha }}", "docker build -t img:sha-1 . && make test-system-image SYSTEST_IMAGE_TAG=img:sha-1", 1), dockerImageLogin, dockerImagePush), "running exactly `make test-system-image"},
		{"unguarded step after the tests", full(dockerImageCheckout, dockerImageTest, "      - name: Note\n        run: echo done\n", dockerImageLogin, dockerImagePush), "only publish steps follow"},
		{"action after the tests that always runs", full(dockerImageCheckout, dockerImageTest, "      - uses: actions/upload-artifact@v4\n        if: always()\n", dockerImageLogin, dockerImagePush), "not exactly `if: inputs.push`"},
		{"action after the tests", full(dockerImageCheckout, dockerImageTest, "      - uses: actions/upload-artifact@v4\n", dockerImageLogin, dockerImagePush), "an action after"},
		// The publish lines are fail-fast and in order.
		{"sha push masked by || true", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push img:sha-${{ github.sha }} || true\n"+pushLst)), "not an accepted publish command"},
		{"sha push masked by || echo", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push img:sha-${{ github.sha }} || echo skipped\n"+pushLst)), "not an accepted publish command"},
		{"pushes chained with ;", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push img:sha-${{ github.sha }}; docker push img:latest\n")), "not an accepted publish command"},
		{"sha push in the background", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push img:sha-${{ github.sha }} &\n"+pushLst)), "not an accepted publish command"},
		{"set +e before the pushes", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines("          set +e\n"+tagLatest+pushSha+pushLst)), "not an accepted publish command"},
		{"sha push in a subshell", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          (docker push img:sha-${{ github.sha }})\n"+pushLst)), "not an accepted publish command"},
		{"sha push inside if", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          if docker push img:sha-${{ github.sha }}; then :; fi\n"+pushLst)), "not an accepted publish command"},
		{"push with an unknown flag", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push --quiet img:sha-${{ github.sha }}\n"+pushLst)), "not an accepted publish command"},
		{"push through a variable", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          D=docker\n          $D push img:sha-${{ github.sha }}\n"+pushLst)), "not an accepted publish command"},
		{"login masked by || true", full(dockerImageCheckout, dockerImageTest, strings.Replace(dockerImageLogin, "--password-stdin\n", "--password-stdin || true\n", 1), dockerImagePush), "not an accepted publish command"},
		{"push step without -e", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, withKey(dockerImagePush, "        shell: bash {0}\n")), "only bash (fail-fast, -e)"},
		{"workflow default shell without -e", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "jobs:\n", "defaults:\n  run:\n    shell: bash {0}\njobs:\n", 1), "only bash (fail-fast, -e)"},
		{"job default shell without -e", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    defaults:\n      run:\n        shell: sh {0}\n", 1), "only bash (fail-fast, -e)"},
		{"push before login", full(dockerImageCheckout, dockerImageTest, dockerImagePush, dockerImageLogin), "before docker login"},
		{"latest pushed first", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, latestFirst), "latest is pushed"},
		{"sha tag never pushed", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+pushLst)), "latest is pushed"},
		{"latest never pushed", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+pushSha)), "want a push of the tested sha tag"},
		{"latest pushed without tagging it from the tested image", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(pushSha+pushLst)), "without `docker tag"},
		{"latest tagged from another image", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines("          docker tag img:old img:latest\n"+pushSha+pushLst)), "without `docker tag"},
		{"push of a sha tag that was not tested", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, pushLines(tagLatest+"          docker push img:sha-other\n"+pushLst)), "only the tested sha-<commit> tag"},
		{"push of an unknown tag", full(dockerImageCheckout, dockerImageTest, dockerImageLogin, strings.Replace(dockerImagePush, "docker push img:latest", "docker push img:other", 1)), "only the tested sha-<commit> tag"},
		// No docker/* action; credentials only in publish steps.
		{"docker setup-buildx action", full(dockerImageCheckout, "      - uses: docker/setup-buildx-action@v4\n", dockerImageTest), "docker/setup-buildx-action"},
		{"docker login action, guarded", full(dockerImageCheckout, dockerImageTest, "      - uses: docker/login-action@v4\n        if: inputs.push\n"), "docker/login-action"},
		{"docker build-push action", full(dockerImageCheckout, "      - uses: docker/build-push-action@v7\n", dockerImageTest), "docker/build-push-action"},
		{"docker action with a capitalised owner", full(dockerImageCheckout, "      - uses: Docker/metadata-action@v5\n", dockerImageTest), "Docker/metadata-action"},
		{"credentials on an unguarded step", full(dockerImageCheckout, withKey(dockerImageTest, "        env:\n          P: ${{ secrets.DOCKER_PASSWORD }}\n"), dockerImageLogin, dockerImagePush), "reads a secret without"},
		{"credentials by index on an unguarded step", full(dockerImageCheckout, withKey(dockerImageTest, "        env:\n          P: ${{ secrets['DOCKER_PASSWORD'] }}\n"), dockerImageLogin, dockerImagePush), "reads a secret without"},
		{"credentials in job env", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    env:\n      P: ${{ secrets.DOCKER_PASSWORD }}\n", 1), "outside a guarded step"},
		{"credentials in workflow env", strings.Replace(full(dockerImageCheckout, dockerImageTest, dockerImageLogin, dockerImagePush), "jobs:\n", "env:\n  P: ${{ secrets.DOCKER_PASSWORD }}\njobs:\n", 1), "outside a guarded step"},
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

func TestDockerImageCallers(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real workflows", func(t *testing.T) {
		entries, err := os.ReadDir(filepath.Join(root, ".github", "workflows"))
		if err != nil {
			t.Fatal(err)
		}
		callers := 0
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !(strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")) {
				continue
			}
			n, err := dockerImageCallersCheck(name, dockerImageDecode(t, readRepoFile(t, root, ".github/workflows/"+name)))
			if err != nil {
				t.Fatal(err)
			}
			callers += n
		}
		// ci.yml's docker-build-push and docker-build-only: the check is not vacuous.
		if callers < 2 {
			t.Fatalf("found %d callers of docker-image.yml, want the main-only push caller and the pull request caller", callers)
		}
	})

	for _, tc := range []struct {
		label string
		src   string
	}{
		{"main and pull request callers", dockerImageCallers(dockerImageMainCaller, dockerImagePRCaller)},
		{"pull request caller omits push", dockerImageCallers(dockerImageMainCaller, strings.Replace(dockerImagePRCaller, "    with:\n      push: false\n", "", 1))},
		{"main caller needs ci as a list", dockerImageCallers(strings.Replace(dockerImageMainCaller, "needs: ci", "needs: [ci]", 1), dockerImagePRCaller)},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if _, err := dockerImageCallersCheck("ci.yml", dockerImageDecode(t, tc.src)); err != nil {
				t.Fatal(err)
			}
		})
	}

	for _, tc := range []struct {
		label      string
		src        string
		diagnostic string
	}{
		{"pull request caller with push true and secrets", dockerImageCallers(dockerImageMainCaller, strings.Replace(dockerImagePRCaller, "      push: false\n", "      push: true\n    secrets:\n      DOCKER_USERNAME: ${{ secrets.DOCKER_USERNAME }}\n      DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n", 1)), "can run on a pull request and passes push: true"},
		{"pull request caller forwards secrets", dockerImageCallers(dockerImageMainCaller, dockerImagePRCaller+"    secrets:\n      DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n"), "forwards secrets"},
		{"pull request caller inherits secrets", dockerImageCallers(dockerImageMainCaller, dockerImagePRCaller+"    secrets: inherit\n"), "forwards secrets"},
		{"pull request caller with a push expression", dockerImageCallers(dockerImageMainCaller, strings.Replace(dockerImagePRCaller, "push: false", "push: ${{ github.event_name == 'push' }}", 1)), "passes push:"},
		{"unconditional caller with push true", dockerImageCallers(strings.Replace(dockerImageMainCaller, "    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n", "", 1)), "can run on a pull request"},
		{"push caller on any branch", dockerImageCallers(strings.Replace(dockerImageMainCaller, " && github.ref == 'refs/heads/main'", "", 1)), "can run on a pull request"},
		{"push caller that also runs on merge groups", dockerImageCallers(strings.Replace(dockerImageMainCaller, "github.ref == 'refs/heads/main'", "github.ref == 'refs/heads/main' || github.event_name == 'merge_group'", 1)), "can run on a pull request"},
		{"caller by repository reference", dockerImageCallers(dockerImageMainCaller, strings.Replace(strings.Replace(dockerImagePRCaller, "./.github/workflows/docker-image.yml", "softsrv/chorus/.github/workflows/docker-image.yml@main", 1), "push: false", "push: true", 1)), "can run on a pull request"},
		{"main caller without the ci gate", dockerImageCallers(strings.Replace(dockerImageMainCaller, "    needs: ci\n", "", 1), dockerImagePRCaller), "must need exactly the ci gate"},
		{"main caller needing more than ci", dockerImageCallers(strings.Replace(dockerImageMainCaller, "needs: ci", "needs: [ci, lint]", 1), dockerImagePRCaller), "must need exactly the ci gate"},
		{"main caller needing another job", dockerImageCallers(strings.Replace(dockerImageMainCaller, "needs: ci", "needs: lint", 1), dockerImagePRCaller), "must need exactly the ci gate"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := dockerImageCallersCheck("ci.yml", dockerImageDecode(t, tc.src))
			if err == nil {
				t.Fatalf("variant %q was accepted", tc.label)
			}
			if !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("variant %q: error %q does not carry %q", tc.label, err, tc.diagnostic)
			}
		})
	}

	t.Run("ci gate missing from the workflow", func(t *testing.T) {
		src := strings.Replace(dockerImageCallers(dockerImageMainCaller), "  ci:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n", "", 1)
		_, err := dockerImageCallersCheck("ci.yml", dockerImageDecode(t, src))
		if err == nil || !strings.Contains(err.Error(), "does not define") {
			t.Fatalf("want a missing ci gate refused, got %v", err)
		}
	})
}
