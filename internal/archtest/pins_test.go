package archtest

import (
	"context"
	"encoding/json"
	"fmt"
	"go/version"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	pinImageName   = `[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?::[0-9]+)?(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*`
	pinImageTag    = `[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`
	pinImageDigest = `@sha256:[0-9a-f]{64}`
)

var (
	pinRemoteAction = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*@[0-9a-fA-F]{40}$`)
	pinLocalAction  = regexp.MustCompile(`^\./[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)
	pinReusable     = regexp.MustCompile(`^(?:\./|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/)\.github/workflows/[A-Za-z0-9_.-]+\.ya?ml(?:@[0-9a-fA-F]{40})?$`)
	pinImageRef     = regexp.MustCompile(`^(` + pinImageName + `):(` + pinImageTag + `)` + pinImageDigest + `$`)
	pinDockerAction = regexp.MustCompile(`^docker://` + pinImageName + `(?::` + pinImageTag + `)?` + pinImageDigest + `$`)
)

func pinError(path string, n *yaml.Node, message string) error {
	if n != nil && n.Line > 0 {
		return fmt.Errorf("%s:%d: %s", path, n.Line, message)
	}
	return fmt.Errorf("%s: %s", path, message)
}

func pinYAML(path string, data []byte) (*yaml.Node, error) {
	d := yaml.NewDecoder(strings.NewReader(string(data)))
	var doc, extra yaml.Node
	if err := d.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := d.Decode(&extra); err != io.EOF {
		return nil, pinError(path, &extra, "expected one YAML document")
	}
	var check func(*yaml.Node) error
	check = func(n *yaml.Node) error {
		if n.Anchor != "" || n.Kind == yaml.AliasNode {
			return pinError(path, n, "YAML anchors and aliases are unsupported")
		}
		switch n.Tag {
		case "", "!!map", "!!seq", "!!str", "!!bool", "!!null", "!!int", "!!float", "!!timestamp":
		default:
			return pinError(path, n, "unsupported YAML tag "+n.Tag)
		}
		if n.Kind == yaml.MappingNode {
			seen := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.Kind != yaml.ScalarNode || k.Tag != "!!str" || seen[k.Value] {
					return pinError(path, k, "expected unique literal mapping keys")
				}
				seen[k.Value] = true
			}
		}
		for _, child := range n.Content {
			if err := check(child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(&doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, pinError(path, &doc, "expected YAML mapping")
	}
	return doc.Content[0], nil
}

func pinField(n *yaml.Node, key string) *yaml.Node {
	if n != nil && n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i+1]
			}
		}
	}
	return nil
}

func pinString(n *yaml.Node) string {
	if n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		return n.Value
	}
	return ""
}

func pinKeys(path string, n *yaml.Node, allowed string) error {
	if n == nil || n.Kind != yaml.MappingNode {
		return pinError(path, n, "expected mapping")
	}
	keys := strings.Fields(allowed)
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i]
		if !slices.Contains(keys, key.Value) {
			return pinError(path, key, "unsupported key "+key.Value)
		}
	}
	return nil
}

func pinWorkflowPaths(root string) ([]string, error) {
	dir := filepath.Join(root, ".github/workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); ext == ".yml" || ext == ".yaml" {
			paths = append(paths, filepath.Join(".github/workflows", entry.Name()))
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: no workflows found", dir)
	}
	return paths, nil
}

func pinWorkflow(root, path string, data []byte, postgres pinImage) error {
	doc, err := pinYAML(path, data)
	if err != nil {
		return err
	}
	if err := pinKeys(path, doc, "name run-name on permissions env defaults concurrency jobs"); err != nil {
		return err
	}
	if err := pinGoEnv(path, doc); err != nil {
		return err
	}
	jobs := pinField(doc, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
		return pinError(path, doc, "expected nonempty jobs mapping")
	}
	for i := 1; i < len(jobs.Content); i += 2 {
		job := jobs.Content[i]
		if err := pinGoEnv(path, job); err != nil {
			return err
		}
		if err := pinKeys(path, job, "name needs if permissions strategy concurrency runs-on uses with secrets environment outputs env defaults steps timeout-minutes continue-on-error container services"); err != nil {
			return err
		}
		runner, call := pinField(job, "runs-on"), pinField(job, "uses")
		switch {
		case runner != nil && call == nil:
			if pinString(runner) != "ubuntu-26.04" {
				return pinError(path, runner, "runs-on must be ubuntu-26.04")
			}
		case call != nil && runner == nil:
			ref := pinString(call)
			if !pinReusable.MatchString(ref) || (!pinLocalAction.MatchString(ref) && !pinRemoteAction.MatchString(ref)) {
				return pinError(path, call, "expected local or SHA-pinned reusable workflow")
			}
			for _, key := range []string{"steps", "services", "container"} {
				if node := pinField(job, key); node != nil {
					return pinError(path, node, "unsupported reusable-workflow job key "+key)
				}
			}
		default:
			return pinError(path, job, "job needs exactly one of runs-on or uses")
		}
		if steps := pinField(job, "steps"); steps != nil {
			if steps.Kind != yaml.SequenceNode {
				return pinError(path, steps, "expected steps sequence")
			}
			for _, step := range steps.Content {
				if err := pinKeys(path, step, "id if name uses run working-directory shell with env continue-on-error timeout-minutes"); err != nil {
					return err
				}
				if uses := pinField(step, "uses"); uses != nil {
					ref := pinString(uses)
					if !pinLocalAction.MatchString(ref) && !pinRemoteAction.MatchString(ref) && !pinDockerAction.MatchString(ref) {
						return pinError(path, uses, "expected local, SHA-pinned or digest-pinned action")
					}
					if err := pinSetup(root, path, step); err != nil {
						return err
					}
				}
			}
		}
		if err := pinWorkflowImages(path, job, postgres); err != nil {
			return err
		}
	}
	return nil
}

func TestToolchainAndImagesPinned(t *testing.T) {
	t.Run("checkout", func(t *testing.T) {
		root, _ := moduleRoot(t)
		if err := pinCheckTree(root); err != nil {
			t.Fatal(err)
		}
	})

	const (
		workflow      = ".github/workflows/check.yml"
		addedWorkflow = ".github/workflows/new.yaml"
		override      = "docker-compose.override.yaml"
		dev           = "deploy/dev.Dockerfile"
		jobs          = "jobs:\n  check:\n"
		runner        = jobs + "    runs-on: ubuntu-26.04\n"
		steps         = runner + "    steps:\n"
		services      = "services:\n"
		pgService     = services + "  db:\n    image: "
		goMod         = "module example.test/pins\n\ngo 1.27\n"
	)
	sha := strings.Repeat("1", 40)
	digest := "@sha256:" + strings.Repeat("a", 64)
	pg := "postgres:18.7-alpine" + digest
	otherPG := "docker.io/library/postgres:18.7-alpine@sha256:" + strings.Repeat("b", 64)
	goBase := "FROM golang:1.27.5-alpine3.25" + digest
	setup := func(action, inputs string) string {
		return steps + "      - uses: actions/" + action + "@" + sha + "\n        with:\n" + inputs
	}
	baseline := map[string]string{
		workflow:       runner + "    services:\n      database:\n        image: " + pg + "\n",
		"go.mod":       goMod + "\ntoolchain go1.27.5\n",
		".nvmrc":       "22.23.5\n",
		"Dockerfile":   goBase + " AS builder\nFROM scratch\nCOPY --from=builder /app /app\n",
		dev:            goBase + "\n",
		pinComposeRoot: pgService + pg + "\n  app:\n    build:\n      context: deploy\n      dockerfile: dev.Dockerfile\n",
	}
	assert := func(t *testing.T, err error, want ...string) {
		t.Helper()
		if len(want) == 0 {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		for _, piece := range want {
			if err == nil || !strings.Contains(err.Error(), piece) {
				t.Fatalf("expected error containing %q; got %v", piece, err)
			}
		}
	}
	t.Run("inventory command failure", func(t *testing.T) {
		assert(t, pinCheckTree(t.TempDir()), "git ls-files", "not a git repository")
	})
	for _, tc := range []struct {
		name, path, content string
		want                []string
	}{
		{name: "baseline"},
		{"list runner discovered in yaml", addedWorkflow, jobs + "    runs-on: [ubuntu-26.04]\n", []string{addedWorkflow + ":3:", "runs-on"}},
		{"latest runner", workflow, jobs + "    runs-on: ubuntu-latest\n", []string{workflow + ":3:", "ubuntu-26.04"}},
		{"expression runner", workflow, jobs + "    runs-on: ${{ matrix.runner }}\n", []string{workflow + ":3:", "runs-on"}},
		{"runner and call", workflow, runner + "    uses: ./.github/workflows/other.yml\n", []string{workflow + ":3:", "exactly one"}},
		{"tagged call", workflow, jobs + "    uses: owner/repo/.github/workflows/other.yml@main\n", []string{workflow + ":3:", "reusable workflow"}},
		{"local call", workflow, jobs + "    uses: ./.github/workflows/other.yaml\n", nil},
		{"pinned call", workflow, jobs + "    uses: owner/repo/.github/workflows/other.yml@" + sha + "\n", nil},
		{"tagged step", workflow, steps + "      - uses: actions/checkout@v7\n", []string{workflow + ":5:", "pinned action"}},
		{"pinned and local steps", workflow, steps + "      - uses: actions/checkout@" + sha + "\n      - uses: ./.qb\n      - uses: docker://alpine" + digest + "\n", nil},
		{"setup go mod", workflow, setup("setup-go", "          go-version-file: go.mod\n"), nil},
		{"workflow overrides Go toolchain", workflow, "env:\n  GOTOOLCHAIN: local\n" + setup("setup-go", "          go-version-file: go.mod\n"), []string{workflow + ":2:", "GOTOOLCHAIN"}},
		{"setup go alternate selector", workflow, setup("setup-go", "          go-version-file: go.mod\n          go-version: '1.27'\n"), []string{workflow + ":8:", "go-version"}},
		{"setup go unknown input", workflow, setup("setup-go", "          go-version-file: go.mod\n          unknown: true\n"), []string{workflow + ":8:", "unknown"}},
		{"setup node inline patch", workflow, setup("setup-node", "          node-version: 22.23.5\n"), nil},
		{"setup node major", workflow, setup("setup-node", "          node-version: '22'\n"), []string{workflow + ":7:", "exact node-version"}},
		{"setup node version file", workflow, setup("setup-node", "          node-version-file: .nvmrc\n"), nil},
		{"anchor", workflow, jobs + "    runs-on: &runner ubuntu-26.04\n", []string{workflow + ":3:", "anchors and aliases"}},
		{"string container", workflow, runner + "    container: alpine:3.25" + digest + "\n", nil},
		{"floating string container", workflow, runner + "    container: alpine:3.25\n", []string{workflow + ":4:", "literal image"}},
		{"image expression", workflow, runner + "    container:\n      image: ${{ matrix.image }}\n", []string{workflow + ":5:", "literal image"}},
		{"unknown image structure", workflow, runner + "    container:\n      image: " + pg + "\n      layers: []\n", []string{workflow + ":6:", "unsupported key layers"}},
		{"floating override", override, pgService + "postgres:18-alpine\n", []string{override + ":3:", "literal image"}},
		{"compose include", override, "include: [other.yaml]\n", []string{override + ":1:", "include"}},
		{"compose extends", override, services + "  db:\n    extends: some-service\n", []string{override + ":3:", "extends"}},
		{"compose inline Dockerfile", pinComposeRoot, services + "  app:\n    build:\n      dockerfile_inline: FROM alpine\n", []string{pinComposeRoot + ":4:", "dockerfile_inline"}},
		{"compose additional contexts", pinComposeRoot, services + "  app:\n    build:\n      additional_contexts: [base=docker-image://alpine:latest]\n", []string{pinComposeRoot + ":4:", "additional_contexts"}},
		{"compose unguarded Dockerfile", pinComposeRoot, services + "  app:\n    build:\n      dockerfile: build.txt\n", []string{pinComposeRoot + ":4:", "local guarded Dockerfile"}},
		{"compose merged build", override, services + "  app:\n    build:\n      context: .\n", []string{override + ":4:", "secondary Compose build"}},
		{"compose image mount", override, services + "  app:\n    volumes:\n      - type: image\n        source: alpine:latest\n        target: /mnt\n", []string{override + ":4:", "unsupported Compose volume mount"}},
		{"other Containerfile found", "deploy/Containerfile.extra", "FROM alpine:3.25\n", []string{"deploy/Containerfile.extra:1:", "tag-plus-digest"}},
		{"docker supported pull sources", dev, "# syntax=docker/dockerfile:1" + digest + "\nfRoM --platform=$BUILDPLATFORM\\\n  golang:1.27.5" + digest + " aS builder\nFROM builder AS next\nRUN --mount=from=builder,target=/old --mount=from=alpine:3.25" + digest + ",target=/mnt true\nCOPY --from=alpine:3.25" + digest + " /x /x\n", nil},
		{"docker floating frontend", dev, "# syntax=docker/dockerfile:1\n" + goBase + "\n", []string{dev + ":1:", "syntax frontend"}},
		{"docker alternate frontend preamble", dev, "#!/bin/sh\n# syntax=docker/dockerfile:1\n" + goBase + "\n", []string{dev + ":1:", "shebang"}},
		{"docker alternate escape", dev, "# escape=`\n" + goBase + "\n", []string{dev + ":1:", "parser directive escape"}},
		{"docker indirect FROM", dev, "ARG BASE=golang:latest\nFROM $BASE\n", []string{dev + ":2:", "$BASE"}},
		{"docker floating COPY", dev, goBase + "\nCOPY --from=alpine:3.25 /x /x\n", []string{dev + ":2:", "alpine:3.25"}},
		{"docker floating mount", dev, goBase + "\nRUN --mount=type=bind,FROM=alpine:latest,target=/x true\n", []string{dev + ":2:", "alpine:latest"}},
		{"docker unknown mount field", dev, goBase + "\nRUN --mount=unknown=alpine:latest,target=/x true\n", []string{dev + ":2:", "unknown"}},
		{"docker future stage", dev, goBase + "\nCOPY --from=next /x /x\nFROM scratch AS next\n", []string{dev + ":2:", "next"}},
		{"Go patch mismatch", dev, "FROM golang:1.27.4" + digest + "\n", []string{dev + ":1:", "go1.27.5"}},
		{"Go malformed image patch", dev, "FROM golang:1.27" + digest + "\n", []string{dev + ":1:", "go1.27.5"}},
		{"Go missing base", dev, "FROM scratch\n", []string{dev + ":", "missing pinned golang"}},
		{"Go missing toolchain", "go.mod", goMod, []string{"go.mod:", "expected exact toolchain"}},
		{"Go malformed toolchain", "go.mod", goMod + "\ntoolchain go1.27\n", []string{"go.mod", "toolchain"}},
		{"Go toolchain invisible to setup-go", "go.mod", goMod + "\n\ttoolchain go1.27.5\n", []string{"go.mod:5:", "setup-go"}},
		{"Go subprocess failure", "go.mod", goMod + "\nnot-a-go-directive foo\n", []string{"go mod edit -json go.mod", "unknown directive"}},
		{"missing PostgreSQL", pinComposeRoot, services + "  app:\n    build: .\n", []string{pinComposeRoot + ":", "missing PostgreSQL"}},
		{"renamed PostgreSQL service", workflow, runner + "    services:\n      renamed:\n        image: " + otherPG + "\n", []string{workflow + ":6:", "PostgreSQL pin must match"}},
		{"PostgreSQL job container", workflow, runner + "    container: " + otherPG + "\n", []string{workflow + ":4:", "PostgreSQL pin must match"}},
		{"PostgreSQL override", override, pgService + otherPG + "\n", []string{override + ":3:", "PostgreSQL pin must match"}},
		{"PostgreSQL matching override", override, pgService + pg + "\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := pinFixture(t, baseline)
			if tc.path != "" {
				pinWrite(t, root, tc.path, tc.content)
				if tc.path == override || tc.path == "deploy/Containerfile.extra" {
					pinGit(t, root, "add", "--", tc.path)
				}
			}
			assert(t, pinCheckTree(root), tc.want...)
		})
	}
	t.Run("missing required inputs", func(t *testing.T) {
		for _, path := range []string{"Dockerfile", dev, pinComposeRoot, "go.mod", ".nvmrc", workflow} {
			t.Run(path, func(t *testing.T) {
				root := pinFixture(t, baseline)
				pinWrite(t, root, addedWorkflow, setup("setup-node", "          node-version-file: .nvmrc\n"))
				if path == workflow {
					// A directory at a workflow name is selected, but cannot be read as a file.
					full := filepath.Join(root, path)
					if err := os.Remove(full); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(full, 0755); err != nil {
						t.Fatal(err)
					}
				} else if err := os.Remove(filepath.Join(root, path)); err != nil {
					t.Fatal(err)
				}
				assert(t, pinCheckTree(root), path)
			})
		}
	})
	for _, unreadable := range []bool{false, true} {
		name := "invalid selected nvmrc"
		if unreadable {
			name = "unreadable selected nvmrc"
		}
		t.Run(name, func(t *testing.T) {
			root := pinFixture(t, baseline)
			pinWrite(t, root, workflow, setup("setup-node", "          node-version-file: .nvmrc\n"))
			if unreadable {
				// A directory is unreadable as a version file even on a root runner.
				path := filepath.Join(root, ".nvmrc")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				pinWrite(t, root, ".nvmrc", "lts/*\n")
			}
			assert(t, pinCheckTree(root), workflow+":7:", ".nvmrc")
		})
	}
}

func pinFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	pinGit(t, root, "init", "-q")
	for path, text := range files {
		pinWrite(t, root, path, text)
	}
	pinGit(t, root, "add", "--", ".")
	return root
}

func pinGit(t *testing.T, root string, args ...string) {
	t.Helper()
	if _, err := pinCommand(root, "git", args...); err != nil {
		t.Fatal(err)
	}
}

func pinWrite(t *testing.T, root, path, text string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

const pinPatchPart = `(?:0|[1-9][0-9]*)`
const pinPatchPattern = pinPatchPart + `\.` + pinPatchPart + `\.` + pinPatchPart

var pinPatch = regexp.MustCompile(`^` + pinPatchPattern + `$`)

// setup-go skips the toolchain directive when GOTOOLCHAIN=local. Reject
// workflow-controlled overrides rather than trying to evaluate expressions.
func pinGoEnv(path string, scope *yaml.Node) error {
	if env := pinField(scope, "env"); env != nil {
		if env.Kind != yaml.MappingNode {
			return pinError(path, env, "expected literal env mapping")
		}
		if toolchain := pinField(env, "GOTOOLCHAIN"); toolchain != nil && pinString(toolchain) != "auto" {
			return pinError(path, toolchain, "GOTOOLCHAIN must not override go.mod toolchain selection")
		}
	}
	return nil
}

func pinSetup(root, path string, step *yaml.Node) error {
	if err := pinGoEnv(path, step); err != nil {
		return err
	}
	ref, _, _ := strings.Cut(pinString(pinField(step, "uses")), "@")
	with := pinField(step, "with")
	switch strings.ToLower(ref) {
	case "actions/setup-go":
		if err := pinKeys(path, with, "go-version-file"); err != nil {
			return fmt.Errorf("%w (setup-go requires only go-version-file: go.mod)", err)
		}
		if pinString(pinField(with, "go-version-file")) != "go.mod" {
			return pinError(path, with, "setup-go requires go-version-file: go.mod")
		}
	case "actions/setup-node":
		if err := pinKeys(path, with, "node-version node-version-file registry-url scope token cache cache-dependency-path package-manager-cache architecture mirror mirror-token"); err != nil {
			return err
		}
		version, file := pinField(with, "node-version"), pinField(with, "node-version-file")
		switch {
		case file == nil && pinPatch.MatchString(pinString(version)):
			return nil
		case version == nil && pinString(file) == ".nvmrc":
			data, err := os.ReadFile(filepath.Join(root, ".nvmrc"))
			if err != nil {
				return fmt.Errorf("%s:%d: %w", path, file.Line, err)
			}
			if !pinPatch.MatchString(strings.TrimSpace(string(data))) {
				return pinError(path, file, ".nvmrc:1: expected exact X.Y.Z version")
			}
		default:
			return pinError(path, with, "setup-node requires an exact node-version or node-version-file: .nvmrc (not both)")
		}
	}
	return nil
}

func pinReadWorkflow(root, path string, postgres pinImage) error {
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return err
	}
	return pinWorkflow(root, path, data, postgres)
}

type pinImage struct {
	path      string
	node      *yaml.Node
	ref, repo string
}

func pinRepo(name string) string {
	for _, registry := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		if rest, ok := strings.CutPrefix(name, registry); ok {
			name = rest
			break
		}
	}
	if !strings.Contains(name, "/") {
		return "library/" + name
	}
	return name
}

func pinParseImage(path string, n *yaml.Node) (pinImage, error) {
	ref := pinString(n)
	match := pinImageRef.FindStringSubmatch(ref)
	if match == nil {
		return pinImage{}, pinError(path, n, "expected literal image:tag@sha256:<digest>")
	}
	return pinImage{path, n, ref, pinRepo(match[1])}, nil
}

func pinPostgres(images []pinImage) (pinImage, error) {
	var authority pinImage
	for _, image := range images {
		if image.repo != "library/postgres" {
			continue
		}
		if err := pinSamePostgres(authority, image); err != nil {
			return pinImage{}, err
		}
		authority = image
	}
	if authority.node == nil {
		return pinImage{}, pinError(pinComposeRoot, nil, "missing PostgreSQL image")
	}
	return authority, nil
}

func pinSamePostgres(authority, image pinImage) error {
	if authority.node != nil && image.repo == "library/postgres" && image.ref != authority.ref {
		return pinError(image.path, image.node, fmt.Sprintf("PostgreSQL pin must match %s:%d (%s)", authority.path, authority.node.Line, authority.ref))
	}
	return nil
}

func pinWorkflowImages(path string, job *yaml.Node, postgres pinImage) error {
	container := func(n *yaml.Node) error {
		if n.Kind == yaml.MappingNode {
			if err := pinKeys(path, n, "image credentials env ports volumes options"); err != nil {
				return err
			}
			image := pinField(n, "image")
			if image == nil {
				return pinError(path, n, "container needs an image")
			}
			n = image
		}
		image, err := pinParseImage(path, n)
		if err != nil {
			return err
		}
		return pinSamePostgres(postgres, image)
	}
	if n := pinField(job, "container"); n != nil {
		if err := container(n); err != nil {
			return err
		}
	}
	if services := pinField(job, "services"); services != nil {
		if services.Kind != yaml.MappingNode {
			return pinError(path, services, "expected services mapping")
		}
		for i := 1; i < len(services.Content); i += 2 {
			if err := container(services.Content[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

const pinComposeRoot = "docker-compose.yml"

func pinCompose(path string, data []byte, dockerfiles map[string]bool) ([]pinImage, error) {
	doc, err := pinYAML(path, data)
	if err != nil {
		return nil, err
	}
	if err := pinKeys(path, doc, "name version services networks volumes configs secrets"); err != nil {
		return nil, err
	}
	services := pinField(doc, "services")
	if services == nil && path != pinComposeRoot {
		return nil, nil
	}
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, pinError(path, doc, "expected services mapping")
	}
	var images []pinImage
	for i := 1; i < len(services.Content); i += 2 {
		service := services.Content[i]
		if err := pinKeys(path, service, "image build environment ports volumes depends_on networks healthcheck restart command entrypoint env_file profiles working_dir user labels container_name expose pull_policy init platform configs secrets deploy stop_grace_period read_only tmpfs"); err != nil {
			return nil, err
		}
		if n := pinField(service, "image"); n != nil {
			image, err := pinParseImage(path, n)
			if err != nil {
				return nil, err
			}
			images = append(images, image)
		}
		if volumes := pinField(service, "volumes"); volumes != nil {
			if volumes.Kind != yaml.SequenceNode {
				return nil, pinError(path, volumes, "expected volumes sequence")
			}
			for _, mount := range volumes.Content {
				if pinString(mount) != "" {
					continue
				}
				switch pinString(pinField(mount, "type")) {
				case "bind", "volume", "tmpfs", "npipe", "cluster":
				default:
					return nil, pinError(path, mount, "unsupported Compose volume mount type (including image mounts)")
				}
			}
		}
		if build := pinField(service, "build"); build != nil {
			// Compose can deep-merge a secondary build mapping onto the base. Checking
			// the two paths independently would not check their merged Dockerfile.
			if path != pinComposeRoot {
				return nil, pinError(path, build, "secondary Compose build declarations are unsupported (can merge with the root build)")
			}
			context, dockerfile := pinString(build), "Dockerfile"
			if build.Kind == yaml.MappingNode {
				if err := pinKeys(path, build, "context dockerfile target labels platforms"); err != nil {
					return nil, err
				}
				context = "."
				if n := pinField(build, "context"); n != nil {
					context = pinString(n)
				}
				if n := pinField(build, "dockerfile"); n != nil {
					dockerfile = pinString(n)
				}
			}
			// The checked-in Compose entry point is at the repository root. Compose
			// resolves override paths from that base and Dockerfile paths from context.
			local := func(value string) bool {
				return value != "" && !filepath.IsAbs(value) && !strings.ContainsAny(value, "$:~\\")
			}
			target := filepath.Join(context, dockerfile)
			if !local(context) || !filepath.IsLocal(context) || !local(dockerfile) || !filepath.IsLocal(target) || !dockerfiles[target] {
				return nil, pinError(path, build, "build must select a local guarded Dockerfile (resolved: "+target+")")
			}
		}
	}
	return images, nil
}

var (
	pinStage     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]*$`)
	pinDirective = regexp.MustCompile(`^#\s*([a-zA-Z][a-zA-Z0-9_-]*)\s*=\s*(.*)$`)
	pinFlagText  = regexp.MustCompile(`^[a-zA-Z0-9_.,:/@=+${}-]+$`)
)

type pinDockerBase struct {
	line int
	tag  string
}

// pinDocker accepts a deliberately small Dockerfile grammar. In particular,
// nested instructions, alternate escapes, and heredocs require a policy review.
func pinDocker(path string, data []byte) ([]pinDockerBase, error) {
	stages := map[string]bool{}
	var bases []pinDockerBase
	var pending, currentStage string
	start := 0
	syntax, from, preamble := false, false, true
	problem := func(line int, message string) error { return fmt.Errorf("%s:%d: %s", path, line, message) }
	for i, physical := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line := strings.TrimSpace(physical)
		// BuildKit's syntax detection also recognizes a frontend after a shebang.
		if i == 0 && strings.HasPrefix(physical, "#!") {
			return nil, problem(1, "unsupported Dockerfile shebang")
		}
		if strings.HasPrefix(line, "#") {
			if preamble {
				if match := pinDirective.FindStringSubmatch(line); match != nil {
					if !strings.EqualFold(match[1], "syntax") || syntax {
						return nil, problem(i+1, "unsupported or repeated Dockerfile parser directive "+match[1])
					}
					if !pinImageRef.MatchString(match[2]) {
						return nil, problem(i+1, "syntax frontend must be a literal tag-plus-digest pin")
					}
					syntax = true
					continue
				}
				preamble = false
			}
			continue
		}
		preamble = false
		if line == "" {
			continue
		}
		if start == 0 {
			start = i + 1
		}
		if strings.HasSuffix(line, `\`) && !strings.HasSuffix(line, `\\`) {
			// BuildKit preserves indentation on all but the first physical line.
			part := strings.TrimRight(physical, " \t\r")
			if i+1 == start {
				part = strings.TrimLeft(part, " \t")
			}
			pending += strings.TrimSuffix(part, `\`)
			continue
		}
		instruction := physical
		if i+1 != start {
			instruction = pending + physical
		}
		fields := strings.Fields(instruction)
		pending = ""
		number := start
		start = 0
		if len(fields) < 2 || strings.ContainsAny(fields[0], "\\\"'") {
			return nil, problem(number, "unsupported Dockerfile instruction")
		}
		op := strings.ToUpper(fields[0])
		args := fields[1:]
		source := func(ref string) error {
			name := ref
			if op != "FROM" {
				name = strings.ToLower(name)
			}
			earlier := stages[name] && (op == "FROM" || name != currentStage)
			if !earlier && !pinImageRef.MatchString(ref) {
				return problem(number, "expected an earlier stage or literal tag-plus-digest image: "+ref)
			}
			return nil
		}
		flags := map[string]bool{}
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			key, value, assigned := strings.Cut(strings.TrimPrefix(args[0], "--"), "=")
			if (flags[key] && key != "mount") || (assigned && !pinFlagText.MatchString(value)) {
				return nil, problem(number, "unsupported Dockerfile flag "+args[0])
			}
			flags[key] = true
			switch {
			case op == "FROM" && key == "platform" && assigned:
			case op == "COPY" && key == "from" && assigned:
				if err := source(value); err != nil {
					return nil, err
				}
			case op == "RUN" && key == "mount" && assigned:
				if err := pinDockerMount(value, source); err != nil {
					return nil, problem(number, err.Error())
				}
			default:
				return nil, problem(number, "unsupported "+op+" flag "+args[0])
			}
			args = args[1:]
		}
		if len(args) == 0 {
			return nil, problem(number, "missing Dockerfile instruction arguments")
		}
		switch op {
		case "FROM":
			if len(args) != 1 && (len(args) != 3 || !strings.EqualFold(args[1], "AS") || !pinStage.MatchString(args[2])) {
				return nil, problem(number, "expected FROM [--platform=…] image [AS stage]")
			}
			ref := args[0]
			if ref != "scratch" {
				if err := source(ref); err != nil {
					return nil, err
				}
			}
			if match := pinImageRef.FindStringSubmatch(ref); match != nil && pinRepo(match[1]) == "library/golang" {
				bases = append(bases, pinDockerBase{number, match[2]})
			}
			currentStage = ""
			if len(args) == 3 {
				name := strings.ToLower(args[2])
				if stages[name] || name == "scratch" {
					return nil, problem(number, "duplicate or reserved Dockerfile stage "+name)
				}
				stages[name] = true
				currentStage = name
			}
			from = true
		case "COPY", "ADD", "RUN":
			if strings.Contains(instruction, "<<") {
				return nil, problem(number, "unsupported Dockerfile heredoc")
			}
		case "ARG", "CMD", "ENTRYPOINT", "ENV", "EXPOSE", "HEALTHCHECK", "LABEL", "SHELL", "STOPSIGNAL", "USER", "VOLUME", "WORKDIR":
		default:
			return nil, problem(number, "unsupported Dockerfile instruction "+op)
		}
	}
	if start != 0 {
		return nil, problem(start, "unterminated Dockerfile continuation")
	}
	if !from {
		return nil, fmt.Errorf("%s: missing FROM instruction", path)
	}
	return bases, nil
}

func pinCommand(root, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if failure, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("%s: %s %s: %w: %s", root, name, strings.Join(args, " "), err, strings.TrimSpace(string(failure.Stderr)))
		}
		return nil, fmt.Errorf("%s: %s %s: %w", root, name, strings.Join(args, " "), err)
	}
	return out, nil
}

var pinGoToolchain = regexp.MustCompile(`^go(1\.[0-9]+\.[0-9]+)$`)
var pinGoTag = regexp.MustCompile(`^(` + pinPatchPattern + `)(?:-[A-Za-z0-9][A-Za-z0-9_.-]*)?$`)

func pinGoPatch(root string) (string, error) {
	// Pass the filename explicitly so a parent module cannot supply the pin.
	data, err := pinCommand(root, "go", "mod", "edit", "-json", "go.mod")
	if err != nil {
		return "", err
	}
	var mod struct{ Toolchain string }
	if err := json.Unmarshal(data, &mod); err != nil {
		return "", fmt.Errorf("go.mod: decode go mod edit -json: %w", err)
	}
	match := pinGoToolchain.FindStringSubmatch(mod.Toolchain)
	if match == nil || !version.IsValid(mod.Toolchain) {
		return "", fmt.Errorf("go.mod: expected exact toolchain go1.X.Y, got %q", mod.Toolchain)
	}
	// setup-go reads the raw directive at the beginning of a line, unlike
	// go mod edit which accepts indentation and tabs between tokens.
	data, err = os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for i, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "toolchain" {
			if strings.TrimRight(line, " \t\r") == "toolchain "+mod.Toolchain {
				return match[1], nil
			}
			return "", fmt.Errorf("go.mod:%d: expected literal toolchain %s for setup-go", i+1, mod.Toolchain)
		}
	}
	return "", fmt.Errorf("go.mod: expected literal toolchain %s for setup-go", mod.Toolchain)
}

func pinGoBases(path, patch string, bases []pinDockerBase) error {
	if len(bases) == 0 {
		return fmt.Errorf("%s: missing pinned golang FROM for go.mod toolchain go%s", path, patch)
	}
	for _, base := range bases {
		match := pinGoTag.FindStringSubmatch(base.tag)
		if match == nil || match[1] != patch {
			return fmt.Errorf("%s:%d: golang tag %q must match go.mod toolchain go%s", path, base.line, base.tag, patch)
		}
	}
	return nil
}

func pinTrackedPaths(root string) ([]string, error) {
	tracked, err := pinCommand(root, "git", "ls-files", "--cached", "--full-name", "-z")
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(tracked), "\x00"), "\x00"), nil
}

// Guard the tracked Dockerfile/Containerfile and Compose filename families.
// Workflow discovery is independent: GitHub reads top-level files of either
// YAML extension. Test fixtures elsewhere are not read as workflows.
func pinInventory(root string) (map[string]bool, []string, error) {
	tracked, err := pinTrackedPaths(root)
	if err != nil {
		return nil, nil, err
	}
	dockerfiles := map[string]bool{}
	var compose []string
	for _, path := range tracked {
		name := strings.ToLower(filepath.Base(path))
		if strings.Contains(name, "dockerfile") || strings.Contains(name, "containerfile") {
			dockerfiles[path] = true
		}
		stem, ext := strings.TrimSuffix(name, filepath.Ext(name)), filepath.Ext(name)
		if (ext == ".yml" || ext == ".yaml") && (stem == "compose" || stem == "docker-compose" || strings.HasPrefix(stem, "compose.") || strings.HasPrefix(stem, "docker-compose.") || strings.HasPrefix(stem, "compose-") || strings.HasPrefix(stem, "docker-compose-")) && path != pinComposeRoot {
			compose = append(compose, path)
		}
	}
	return dockerfiles, compose, nil
}

func pinCheckTree(root string) error {
	dockerfiles, compose, err := pinInventory(root)
	if err != nil {
		return err
	}
	required := []string{"Dockerfile", "deploy/dev.Dockerfile"}
	for _, path := range required {
		if !dockerfiles[path] {
			return fmt.Errorf("%s: missing from tracked Dockerfiles", path)
		}
	}
	patch, err := pinGoPatch(root)
	if err != nil {
		return err
	}
	for _, path := range slices.Sorted(maps.Keys(dockerfiles)) {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		bases, err := pinDocker(path, data)
		if err != nil {
			return err
		}
		if slices.Contains(required, path) {
			if err := pinGoBases(path, patch, bases); err != nil {
				return err
			}
		}
	}
	readCompose := func(path string) ([]pinImage, error) {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return nil, err
		}
		return pinCompose(path, data, dockerfiles)
	}
	images, err := readCompose(pinComposeRoot)
	if err != nil {
		return err
	}
	postgres, err := pinPostgres(images)
	if err != nil {
		return err
	}
	for _, path := range compose {
		images, err := readCompose(path)
		if err != nil {
			return err
		}
		for _, image := range images {
			if err := pinSamePostgres(postgres, image); err != nil {
				return err
			}
		}
	}
	workflows, err := pinWorkflowPaths(root)
	if err != nil {
		return err
	}
	for _, path := range workflows {
		if err := pinReadWorkflow(root, path, postgres); err != nil {
			return err
		}
	}
	return nil
}

func pinDockerMount(value string, source func(string) error) error {
	seen := map[string]bool{}
	for _, field := range strings.Split(value, ",") {
		key, ref, assigned := strings.Cut(field, "=")
		key = strings.ToLower(key)
		switch key {
		case "src":
			key = "source"
		case "dst", "destination":
			key = "target"
		}
		if seen[key] || (assigned && ref == "") {
			return fmt.Errorf("invalid RUN --mount field %s", field)
		}
		seen[key] = true
		switch key {
		case "from":
			if !assigned {
				return fmt.Errorf("RUN --mount from needs a source")
			}
			if err := source(ref); err != nil {
				return err
			}
		case "type", "source", "target", "id", "sharing", "size", "mode", "uid", "gid", "env":
			if !assigned {
				return fmt.Errorf("RUN --mount %s needs a value", key)
			}
		case "ro", "rw", "readonly", "readwrite", "required":
		default:
			return fmt.Errorf("unsupported RUN --mount field %s", key)
		}
	}
	return nil
}
