package archtest

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// dockerImageAccepted is the one accepted shape of docker-image.yml, the
// workflow a pull request reaches through docker-build-only (claims 3.2, 3.3).
// The guard is an allow-list: the decoded workflow must equal this, key for
// key, at every level. Only one freedom exists: an action's ref after `@` may
// change (dependabot bumps it), but must be present. Every other scalar,
// `run:` text included, must equal the accepted one byte for byte: no
// whitespace is collapsed and nothing is trimmed or case-folded, because
// Go's idea of whitespace is wider than Bash's word separators (a
// non-breaking space between `make` and its target is one word to Bash).
// Anything else (an env var such as MAKEFLAGS at
// workflow, job or step level, a default shell, continue-on-error, a changed
// `if:`, an extra or reordered step, a docker/* action, a different publish
// line) is a difference and fails. A change to the workflow is made here too,
// deliberately, where its review sees it.
//
// What the shape holds:
//   - no docker/* action: the image is built, tagged and pushed with the
//     plain docker CLI;
//   - the System tests step runs `make test-system-image` unconditionally,
//     with no env of its own, and nothing above it adds env but the test
//     database URL;
//   - login and the pushes run only under `if: inputs.push`, after the System
//     tests step (GitHub's implicit success() means only once it passed);
//   - the tested sha tag is pushed first, then latest, tagged from it; no
//     other tag is written.
const dockerImageAccepted = `name: Docker image

on:
  workflow_call:
    inputs:
      push:
        type: boolean
        required: true
    secrets:
      DOCKER_USERNAME:
        required: false
      DOCKER_PASSWORD:
        required: false

jobs:
  build:
    runs-on: ubuntu-26.04
    services:
      postgres:
        image: postgres:18.7-alpine@sha256:4239b4eefbca93fc6c8acc998198c6fdccfdf74d1c05f4aebf882998bdc01411
        env:
          POSTGRES_USER: chorus
          POSTGRES_PASSWORD: chorus
          POSTGRES_DB: chorus_test
        ports: ["5432:5432"]
        options: >-
          --health-cmd "pg_isready -h 127.0.0.1 -U chorus"
          --health-interval 2s --health-timeout 3s --health-retries 20
    env:
      TEST_DATABASE_URL: postgres://chorus:chorus@localhost:5432/chorus_test?sslmode=disable
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
      - uses: actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16 # v6.5.0
        with:
          go-version-file: go.mod
      - name: System tests (Docker image)
        run: make test-system-image SYSTEST_IMAGE_TAG=trriplejay/chorus:sha-${{ github.sha }}
      - name: Log in to Docker Hub
        if: inputs.push
        env:
          DOCKER_USERNAME: ${{ secrets.DOCKER_USERNAME }}
          DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}
        run: echo "$DOCKER_PASSWORD" | docker login --username "$DOCKER_USERNAME" --password-stdin
      - name: Push Docker image
        if: inputs.push
        run: |
          docker tag trriplejay/chorus:sha-${{ github.sha }} trriplejay/chorus:latest
          docker push trriplejay/chorus:sha-${{ github.sha }}
          docker push trriplejay/chorus:latest
`

// dockerImageMainOnly is the `if:` of the one caller that may publish: a push
// to main. A caller with any other condition (or none) is held to the pull
// request shape.
const dockerImageMainOnly = "github.event_name == 'push' && github.ref == 'refs/heads/main'"

// dockerImageMainCaller and dockerImagePRCaller are the two accepted shapes of
// a job that calls docker-image.yml. The pull request caller passes exactly
// {push: false} and no secrets: omitting push (which docker-image.yml
// requires) or passing anything else fails, as does forwarding secrets.
const (
	dockerImageMainCaller = `name: Docker image (build and push)
if: github.event_name == 'push' && github.ref == 'refs/heads/main'
needs: ci
permissions:
  contents: read
uses: ./.github/workflows/docker-image.yml
with:
  push: true
secrets:
  DOCKER_USERNAME: ${{ secrets.DOCKER_USERNAME }}
  DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}
`
	dockerImagePRCaller = `name: Docker image (build only, no push)
if: github.event_name == 'pull_request'
permissions:
  contents: read
uses: ./.github/workflows/docker-image.yml
with:
  push: false
`
)

func dockerImageSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dockerImageJoin(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// dockerImageSame reports the first place where got differs from the accepted
// shape want: a mapping must have exactly want's keys, a list exactly want's
// length, a scalar want's value exactly (a `run:` script included). Only under
// a `uses` key holding `owner/repo@ref` may the ref differ, and it must be
// present.
func dockerImageSame(path string, got, want any) error {
	label := path
	if label == "" {
		label = "(top level)"
	}
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: %T, want a mapping", label, got)
		}
		gk, wk := dockerImageSortedKeys(g), dockerImageSortedKeys(w)
		if strings.Join(gk, "\x00") != strings.Join(wk, "\x00") {
			return fmt.Errorf("%s: keys %v, want exactly %v", label, gk, wk)
		}
		for _, k := range wk {
			sub := dockerImageJoin(path, k)
			switch ws, isStr := w[k].(string); {
			case isStr && k == "uses" && strings.Contains(ws, "@"):
				gs, gIsStr := g[k].(string)
				gRef, ver, found := strings.Cut(gs, "@")
				wRef, _, _ := strings.Cut(ws, "@")
				if !gIsStr || gRef != wRef || !found || ver == "" {
					return fmt.Errorf("%s: %q, want %s@<ref>", sub, gs, wRef)
				}
			default:
				if err := dockerImageSame(sub, g[k], w[k]); err != nil {
					return err
				}
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok {
			return fmt.Errorf("%s: %T, want a list", label, got)
		}
		if len(g) != len(w) {
			return fmt.Errorf("%s: %d entries, want exactly %d", label, len(g), len(w))
		}
		for i := range w {
			if err := dockerImageSame(fmt.Sprintf("%s[%d]", path, i), g[i], w[i]); err != nil {
				return err
			}
		}
	default:
		if got != want {
			return fmt.Errorf("%s: %#v, want exactly %#v", label, got, want)
		}
	}
	return nil
}

func dockerImageParse(src string) (any, error) {
	var v any
	if err := yaml.Unmarshal([]byte(src), &v); err != nil {
		return nil, err
	}
	return v, nil
}

// dockerImageCheck checks a docker-image.yml source against the accepted shape.
func dockerImageCheck(src string) error {
	got, err := dockerImageParse(src)
	if err != nil {
		return fmt.Errorf("decoding workflow: %w", err)
	}
	want, err := dockerImageParse(dockerImageAccepted)
	if err != nil {
		return fmt.Errorf("decoding the accepted shape: %w", err)
	}
	return dockerImageSame("", got, want)
}

// dockerImageCallsImage reports whether a job-level `uses:` calls
// docker-image.yml, by local path or by repository reference.
func dockerImageCallsImage(uses string) bool {
	ref, _, _ := strings.Cut(uses, "@")
	return strings.HasSuffix(ref, ".github/workflows/docker-image.yml") || strings.HasSuffix(ref, ".github/workflows/docker-image.yaml")
}

// dockerImageCallersCheck checks every job of one workflow source that calls
// docker-image.yml. A caller whose `if:` is exactly the main-push condition
// must equal the main caller shape (and the workflow must define the ci gate
// it needs); every other caller can be reached by a pull request or merge
// group and must equal the pull request caller shape. It returns how many
// callers of each kind it saw.
func dockerImageCallersCheck(file, src string) (mains, prs int, err error) {
	var workflow map[string]any
	if err := yaml.Unmarshal([]byte(src), &workflow); err != nil {
		return 0, 0, fmt.Errorf("%s: decoding: %w", file, err)
	}
	wantMain, err := dockerImageParse(dockerImageMainCaller)
	if err != nil {
		return 0, 0, err
	}
	wantPR, err := dockerImageParse(dockerImagePRCaller)
	if err != nil {
		return 0, 0, err
	}
	jobs, ok := workflow["jobs"].(map[string]any)
	if !ok {
		return 0, 0, fmt.Errorf("%s: jobs is not a mapping", file)
	}
	for _, name := range dockerImageSortedKeys(jobs) {
		job, ok := jobs[name].(map[string]any)
		if !ok {
			return mains, prs, fmt.Errorf("%s job %s: not a mapping", file, name)
		}
		uses, ok := job["uses"].(string)
		if !ok || !dockerImageCallsImage(uses) {
			continue
		}
		label := fmt.Sprintf("%s job %s", file, name)
		if cond, isStr := job["if"].(string); isStr && cond == dockerImageMainOnly {
			mains++
			if err := dockerImageSame("", job, wantMain); err != nil {
				return mains, prs, fmt.Errorf("%s publishes on main and must match the main caller shape: %w", label, err)
			}
			if _, ok := jobs["ci"]; !ok {
				return mains, prs, fmt.Errorf("%s needs ci, which %s does not define", label, file)
			}
			continue
		}
		prs++
		if err := dockerImageSame("", job, wantPR); err != nil {
			return mains, prs, fmt.Errorf("%s can run on a pull request and must match the pull request caller shape (exactly `with: {push: false}`, no secrets): %w", label, err)
		}
	}
	return mains, prs, nil
}

// dockerImageReplace applies old/new pairs in order; each old must occur
// exactly once, so a fixture can never silently equal the accepted shape.
func dockerImageReplace(t *testing.T, src string, pairs ...string) string {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if n := strings.Count(src, pairs[i]); n != 1 {
			t.Fatalf("fixture: %q occurs %d times, want once", pairs[i], n)
		}
		src = strings.Replace(src, pairs[i], pairs[i+1], 1)
	}
	return src
}

func TestDockerImageWorkflow(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real docker-image.yml", func(t *testing.T) {
		if err := dockerImageCheck(readRepoFile(t, root, ".github/workflows/docker-image.yml")); err != nil {
			t.Fatal(err)
		}
	})

	const (
		testHead   = "      - name: System tests (Docker image)\n"
		testRun    = "        run: make test-system-image SYSTEST_IMAGE_TAG=trriplejay/chorus:sha-${{ github.sha }}\n"
		loginHead  = "      - name: Log in to Docker Hub\n        if: inputs.push\n"
		loginRun   = "        run: echo \"$DOCKER_PASSWORD\" | docker login --username \"$DOCKER_USERNAME\" --password-stdin\n"
		loginBlock = loginHead + "        env:\n          DOCKER_USERNAME: ${{ secrets.DOCKER_USERNAME }}\n          DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n" + loginRun
		pushHead   = "      - name: Push Docker image\n        if: inputs.push\n"
		tagLatest  = "          docker tag trriplejay/chorus:sha-${{ github.sha }} trriplejay/chorus:latest\n"
		pushSha    = "          docker push trriplejay/chorus:sha-${{ github.sha }}\n"
		pushLatest = "          docker push trriplejay/chorus:latest\n"
		pushLines  = tagLatest + pushSha + pushLatest
		pushBlock  = pushHead + "        run: |\n" + pushLines
		runsOn     = "    runs-on: ubuntu-26.04\n"
		jobsKey    = "\njobs:\n"
		checkout   = "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n"
		setupGo    = "      - uses: actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16 # v6.5.0\n"
		dbURL      = "      TEST_DATABASE_URL:"
	)
	acc := dockerImageAccepted

	for _, tc := range []struct {
		label string
		pairs []string
	}{
		{"the accepted shape itself", nil},
		{"action refs bumped by dependabot", []string{"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "actions/checkout@0123456789abcdef0123456789abcdef01234567", "actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16", "actions/setup-go@0123456789abcdef0123456789abcdef01234567"}},
	} {
		t.Run("accepts "+tc.label, func(t *testing.T) {
			if err := dockerImageCheck(dockerImageReplace(t, acc, tc.pairs...)); err != nil {
				t.Fatal(err)
			}
		})
	}

	for _, tc := range []struct {
		label      string
		pairs      []string
		diagnostic string
	}{
		// Failure masking around the system tests (MAKEFLAGS and kin, at every
		// level an env or option can be inherited from).
		{"MAKEFLAGS in the test step env", []string{testHead + testRun, testHead + "        env:\n          MAKEFLAGS: --ignore-errors\n" + testRun}, "jobs.build.steps[2]: keys"},
		{"MAKEFLAGS in the job env", []string{dbURL, "      MAKEFLAGS: --ignore-errors\n" + dbURL}, "jobs.build.env: keys"},
		{"MAKEFLAGS in the workflow env", []string{jobsKey, "\nenv:\n  MAKEFLAGS: --ignore-errors\njobs:\n"}, "(top level): keys"},
		{"make -i in the test command", []string{"run: make test-system-image", "run: make -i test-system-image"}, "jobs.build.steps[2].run"},
		{"MAKEFLAGS assigned in the test command", []string{"run: make test-system-image", "run: MAKEFLAGS=-i make test-system-image"}, "jobs.build.steps[2].run"},
		{"test step masked by || true", []string{"sha-${{ github.sha }}\n      - name: Log in", "sha-${{ github.sha }} || true\n      - name: Log in"}, "jobs.build.steps[2].run"},
		{"continue-on-error test step", []string{testHead, testHead + "        continue-on-error: true\n"}, "jobs.build.steps[2]: keys"},
		{"continue-on-error expression on the test step", []string{testHead, testHead + "        continue-on-error: ${{ inputs.push }}\n"}, "jobs.build.steps[2]: keys"},
		{"continue-on-error job", []string{runsOn, runsOn + "    continue-on-error: true\n"}, "jobs.build: keys"},
		{"continue-on-error checkout", []string{checkout, checkout + "        continue-on-error: true\n"}, "jobs.build.steps[0]: keys"},
		{"skipped test step", []string{testHead, testHead + "        if: false\n"}, "jobs.build.steps[2]: keys"},
		{"test step guarded by inputs.push", []string{testHead, testHead + "        if: inputs.push\n"}, "jobs.build.steps[2]: keys"},
		{"conditional job", []string{runsOn, runsOn + "    if: inputs.push\n"}, "jobs.build: keys"},
		{"renamed system-test step", []string{"name: System tests (Docker image)", "name: Tests"}, "jobs.build.steps[2].name"},
		{"test step without the sha tag", []string{"SYSTEST_IMAGE_TAG=trriplejay/chorus:sha-${{ github.sha }}", "SYSTEST_IMAGE_TAG=trriplejay/chorus:pr"}, "jobs.build.steps[2].run"},
		{"docker build before the tests", []string{"run: make test-system-image", "run: docker build -t x . && make test-system-image"}, "jobs.build.steps[2].run"},
		{"login inside the test step", []string{"sha-${{ github.sha }}\n      - name: Log in", "sha-${{ github.sha }} && echo \"$P\" | docker login --username u --password-stdin\n      - name: Log in"}, "jobs.build.steps[2].run"},
		{"default shell without -e on the workflow", []string{jobsKey, "\ndefaults:\n  run:\n    shell: bash {0}\njobs:\n"}, "(top level): keys"},
		{"default shell without -e on the job", []string{runsOn, runsOn + "    defaults:\n      run:\n        shell: sh {0}\n"}, "jobs.build: keys"},
		{"push step shell without -e", []string{pushHead, pushHead + "        shell: bash {0}\n"}, "jobs.build.steps[4]: keys"},
		// Run text is compared byte for byte: whitespace Bash does not split
		// on (or splits on differently) is a different script.
		{"non-breaking space in the test command", []string{"run: make test-system-image", "run: make\u00a0test-system-image"}, "jobs.build.steps[2].run"},
		{"non-breaking space in a push line", []string{pushLatest, "          docker\u00a0push trriplejay/chorus:latest\n"}, "jobs.build.steps[4].run"},
		{"em space in the login line", []string{"| docker login", "| docker\u2003login"}, "jobs.build.steps[3].run"},
		{"tab in place of a space in the test command", []string{"run: make test-system-image", "run: make\ttest-system-image"}, "jobs.build.steps[2].run"},
		{"run text with other spacing", []string{pushLatest, "          docker   push   trriplejay/chorus:latest   \n"}, "jobs.build.steps[4].run"},
		{"blank line added to the push script", []string{pushSha, "\n" + pushSha}, "jobs.build.steps[4].run"},
		{"test command in another case", []string{"run: make test-system-image", "run: make Test-System-Image"}, "jobs.build.steps[2].run"},
		// Publish only under inputs.push, after the tests.
		{"unguarded login", []string{loginHead, "      - name: Log in to Docker Hub\n"}, "jobs.build.steps[3]: keys"},
		{"unguarded push", []string{pushHead, "      - name: Push Docker image\n"}, "jobs.build.steps[4]: keys"},
		{"guard is not exactly inputs.push", []string{loginHead, "      - name: Log in to Docker Hub\n        if: inputs.push || true\n"}, "jobs.build.steps[3].if"},
		{"publish guard that ignores failure", []string{pushHead, "      - name: Push Docker image\n        if: always() && inputs.push\n"}, "jobs.build.steps[4].if"},
		{"login before the test step", []string{loginBlock, "", testHead, loginBlock + testHead}, "jobs.build.steps[2]"},
		{"push before the test step", []string{pushBlock, "", testHead, pushBlock + testHead}, "jobs.build.steps[2]"},
		{"push before login", []string{pushBlock, "", loginBlock, pushBlock + loginBlock}, "jobs.build.steps[3]"},
		{"unguarded step after the tests", []string{loginHead, "      - name: Note\n        run: echo done\n" + loginHead}, "jobs.build.steps: 6 entries, want exactly 5"},
		{"action after the tests that always runs", []string{loginHead, "      - uses: actions/upload-artifact@v4\n        if: always()\n" + loginHead}, "jobs.build.steps: 6 entries, want exactly 5"},
		{"continue-on-error login", []string{loginHead, loginHead + "        continue-on-error: true\n"}, "jobs.build.steps[3]: keys"},
		{"continue-on-error push", []string{pushHead, pushHead + "        continue-on-error: true\n"}, "jobs.build.steps[4]: keys"},
		// The tested image is what is published: sha first, latest from it,
		// no other tag written.
		{"extra tag onto the sha before the pushes", []string{pushLines, "          docker tag postgres:18-alpine trriplejay/chorus:sha-${{ github.sha }}\n" + pushLines}, "jobs.build.steps[4].run"},
		{"extra retag step before login", []string{loginHead, "      - name: Retag\n        if: inputs.push\n        run: docker tag postgres:18-alpine trriplejay/chorus:sha-${{ github.sha }}\n" + loginHead}, "jobs.build.steps: 6 entries, want exactly 5"},
		{"pull over the tested tag", []string{pushLines, "          docker pull trriplejay/chorus:sha-${{ github.sha }}\n" + pushLines}, "jobs.build.steps[4].run"},
		{"latest pushed first", []string{pushSha + pushLatest, pushLatest + pushSha}, "jobs.build.steps[4].run"},
		{"sha tag never pushed", []string{pushSha, ""}, "jobs.build.steps[4].run"},
		{"latest never pushed", []string{pushLatest, ""}, "jobs.build.steps[4].run"},
		{"latest pushed without tagging it", []string{tagLatest, ""}, "jobs.build.steps[4].run"},
		{"latest tagged from another image", []string{tagLatest, "          docker tag trriplejay/chorus:old trriplejay/chorus:latest\n"}, "jobs.build.steps[4].run"},
		{"push of a tag that was not tested", []string{pushSha, "          docker push trriplejay/chorus:sha-other\n"}, "jobs.build.steps[4].run"},
		{"sha push masked by || true", []string{pushSha, "          docker push trriplejay/chorus:sha-${{ github.sha }} || true\n"}, "jobs.build.steps[4].run"},
		{"pushes chained with ;", []string{pushSha + pushLatest, "          docker push trriplejay/chorus:sha-${{ github.sha }}; docker push trriplejay/chorus:latest\n"}, "jobs.build.steps[4].run"},
		{"sha push in the background", []string{pushSha, "          docker push trriplejay/chorus:sha-${{ github.sha }} &\n"}, "jobs.build.steps[4].run"},
		{"set +e before the pushes", []string{pushLines, "          set +e\n" + pushLines}, "jobs.build.steps[4].run"},
		{"push with an unknown flag", []string{pushSha, "          docker push --quiet trriplejay/chorus:sha-${{ github.sha }}\n"}, "jobs.build.steps[4].run"},
		{"login masked by || true", []string{loginRun, strings.Replace(loginRun, "--password-stdin\n", "--password-stdin || true\n", 1)}, "jobs.build.steps[3].run"},
		// No docker/* action (3.2).
		{"docker setup-buildx action before the tests", []string{testHead, "      - uses: docker/setup-buildx-action@v4\n" + testHead}, "jobs.build.steps: 6 entries, want exactly 5"},
		{"docker action in place of an allowed action", []string{checkout, "      - uses: docker/setup-buildx-action@v4\n"}, "jobs.build.steps[0].uses"},
		{"docker action with a capitalised owner", []string{setupGo, "      - uses: Docker/setup-go@v6\n"}, "jobs.build.steps[1].uses"},
		{"docker login action in place of the login step", []string{loginBlock, "      - uses: docker/login-action@v4\n        if: inputs.push\n"}, "jobs.build.steps[3]: keys"},
		{"action without a ref", []string{checkout, "      - uses: actions/checkout\n"}, "jobs.build.steps[0].uses"},
		// Credentials only in the guarded login step.
		{"credentials on the test step", []string{testHead, testHead + "        env:\n          P: ${{ secrets.DOCKER_PASSWORD }}\n"}, "jobs.build.steps[2]: keys"},
		{"credentials in job env", []string{dbURL, "      P: ${{ secrets['DOCKER_PASSWORD'] }}\n" + dbURL}, "jobs.build.env: keys"},
		{"credentials in workflow env", []string{jobsKey, "\nenv:\n  P: ${{ secrets.DOCKER_PASSWORD }}\njobs:\n"}, "(top level): keys"},
		// Forms not yet thought of: any unknown key fails.
		{"unknown step key", []string{testHead, testHead + "        timeout-minutes: 1\n"}, "jobs.build.steps[2]: keys"},
		{"unknown top-level key", []string{jobsKey, "\nconcurrency: x\njobs:\n"}, "(top level): keys"},
		{"a second job", []string{jobsKey, jobsKey + "  other:\n    runs-on: ubuntu-latest\n    steps:\n      - run: docker push trriplejay/chorus:latest\n"}, "jobs: keys"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			err := dockerImageCheck(dockerImageReplace(t, acc, tc.pairs...))
			if err == nil {
				t.Fatalf("variant %q was accepted", tc.label)
			}
			if !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("variant %q: error %q does not carry %q", tc.label, err, tc.diagnostic)
			}
		})
	}
}

// dockerImageIndent indents a caller job body under its job key.
func dockerImageIndent(key, body string) string {
	var b strings.Builder
	b.WriteString("  " + key + ":\n")
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		b.WriteString("    " + line + "\n")
	}
	return b.String()
}

// dockerImageCallers builds a caller workflow with a ci gate and the given jobs.
func dockerImageCallers(jobs ...string) string {
	return "on:\n  push:\n    branches: [main]\n  pull_request:\n  merge_group:\njobs:\n  ci:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n" + strings.Join(jobs, "")
}

func TestDockerImageCallers(t *testing.T) {
	root, _ := moduleRoot(t)

	t.Run("real workflows", func(t *testing.T) {
		entries, err := os.ReadDir(filepath.Join(root, ".github", "workflows"))
		if err != nil {
			t.Fatal(err)
		}
		mains, prs := 0, 0
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || (!strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml")) {
				continue
			}
			m, p, err := dockerImageCallersCheck(name, readRepoFile(t, root, ".github/workflows/"+name))
			if err != nil {
				t.Fatal(err)
			}
			mains, prs = mains+m, prs+p
		}
		// ci.yml's docker-build-push and docker-build-only: the check is not vacuous.
		if mains != 1 || prs < 1 {
			t.Fatalf("found %d main and %d pull request callers of docker-image.yml, want one main-only push caller and a pull request caller", mains, prs)
		}
	})

	main := dockerImageIndent("docker-build-push", dockerImageMainCaller)
	pr := dockerImageIndent("docker-build-only", dockerImagePRCaller)

	t.Run("accepts the main and pull request callers", func(t *testing.T) {
		if _, _, err := dockerImageCallersCheck("ci.yml", dockerImageCallers(main, pr)); err != nil {
			t.Fatal(err)
		}
	})

	const prWith = "    with:\n      push: false\n"
	for _, tc := range []struct {
		label      string
		src        string
		diagnostic string
	}{
		{"pull request caller omits the with block", dockerImageCallers(main, dockerImageReplace(t, pr, prWith, "")), "docker-build-only can run on a pull request and must match the pull request caller shape (exactly `with: {push: false}`, no secrets): (top level): keys"},
		{"pull request caller passes an empty with", dockerImageCallers(main, dockerImageReplace(t, pr, prWith, "    with: {}\n")), "docker-build-only can run on a pull request and must match the pull request caller shape (exactly `with: {push: false}`, no secrets): with: keys"},
		{"pull request caller passes an extra input", dockerImageCallers(main, dockerImageReplace(t, pr, prWith, prWith+"      extra: x\n")), "with: keys"},
		{"pull request caller with push true and secrets", dockerImageCallers(main, dockerImageReplace(t, pr, "      push: false\n", "      push: true\n    secrets:\n      DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n")), "docker-build-only can run on a pull request"},
		{"pull request caller with push true", dockerImageCallers(main, dockerImageReplace(t, pr, "push: false", "push: true")), "with.push: true, want exactly false"},
		{"pull request caller with a push expression", dockerImageCallers(main, dockerImageReplace(t, pr, "push: false", "push: ${{ github.event_name == 'push' }}")), "with.push"},
		{"pull request caller forwards secrets", dockerImageCallers(main, pr+"    secrets:\n      DOCKER_PASSWORD: ${{ secrets.DOCKER_PASSWORD }}\n"), "docker-build-only can run on a pull request"},
		{"pull request caller inherits secrets", dockerImageCallers(main, pr+"    secrets: inherit\n"), "docker-build-only can run on a pull request"},
		{"unconditional caller with push true", dockerImageCallers(dockerImageReplace(t, main, "    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n", "")), "docker-build-push can run on a pull request"},
		{"push caller on any branch", dockerImageCallers(dockerImageReplace(t, main, " && github.ref == 'refs/heads/main'", "")), "docker-build-push can run on a pull request"},
		{"push caller that also runs on merge groups", dockerImageCallers(dockerImageReplace(t, main, "github.ref == 'refs/heads/main'", "github.ref == 'refs/heads/main' || github.event_name == 'merge_group'")), "docker-build-push can run on a pull request"},
		{"caller by repository reference", dockerImageCallers(main, dockerImageReplace(t, pr, "./.github/workflows/docker-image.yml", "softsrv/chorus/.github/workflows/docker-image.yml@main")), "uses"},
		{"main caller without the ci gate", dockerImageCallers(dockerImageReplace(t, main, "    needs: ci\n", ""), pr), "must match the main caller shape"},
		{"main caller needing more than ci", dockerImageCallers(dockerImageReplace(t, main, "needs: ci", "needs: [ci, lint]"), pr), "must match the main caller shape"},
		{"main caller needing another job", dockerImageCallers(dockerImageReplace(t, main, "needs: ci", "needs: lint"), pr), "must match the main caller shape"},
		{"main caller with an extra secret", dockerImageCallers(main+"      OTHER: ${{ secrets.OTHER }}\n", pr), "secrets: keys"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, _, err := dockerImageCallersCheck("ci.yml", tc.src)
			if err == nil {
				t.Fatalf("variant %q was accepted", tc.label)
			}
			if !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("variant %q: error %q does not carry %q", tc.label, err, tc.diagnostic)
			}
		})
	}

	t.Run("ci gate missing from the workflow", func(t *testing.T) {
		src := dockerImageReplace(t, dockerImageCallers(main), "  ci:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n", "")
		_, _, err := dockerImageCallersCheck("ci.yml", src)
		if err == nil || !strings.Contains(err.Error(), "does not define") {
			t.Fatalf("want a missing ci gate refused, got %v", err)
		}
	})
}
