package archtest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const deadlineGoodCurl = `curl -q -g -fsSLo out --max-time 120 --connect-timeout 10 https://example.test/file`

func deadlineIndexedSource(t *testing.T, path, source string) error {
	t.Helper()
	root := deadlineSourceRepo(t)
	deadlineStageSource(t, root, path, source)
	if strings.HasPrefix(path, ".github/workflows/") {
		paths, docs, err := readCIWorkflows(root)
		if err != nil {
			return err
		}
		return deadlineCheckSources(root, paths, docs)
	}
	return deadlineCheckSources(root, nil, nil)
}

func deadlineSourceRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := pinCommand(root, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	return root
}

func deadlineStageSource(t *testing.T, root, path, source string) {
	t.Helper()
	deadlineFixtureFile(t, root, path, source)
	if _, err := pinCommand(root, "git", "add", "--", path); err != nil {
		t.Fatal(err)
	}
}

func TestCITimeLimitsDeletedSources(t *testing.T) {
	const liveWorkflow = ".github/workflows/ci.yml"
	for _, tc := range []struct {
		path        string
		wantMissing bool
	}{
		{".dockerignore", false},
		{"ops/local.Dockerfile", true},
		{"ops/dev.Containerfile", true},
		{"Makefile", true},
		{"ops/GNUmakefile", true},
		{"ops/makefile", true},
		{"ops/tools.mk", true},
		{".github/workflows/deleted.yml", true},
		{".github/workflows/deleted.yaml", true},
		{"tools/action.yml", true},
		{"tools/action.yaml", true},
		{"tools/release.sh", true},
	} {
		t.Run(tc.path, func(t *testing.T) {
			root := deadlineSourceRepo(t)
			deadlineStageSource(t, root, liveWorkflow, "jobs: {}\n")
			deadlineStageSource(t, root, tc.path, "placeholder\n")
			if err := os.Remove(filepath.Join(root, tc.path)); err != nil {
				t.Fatal(err)
			}
			paths, docs, err := readCIWorkflows(root)
			if err != nil {
				t.Fatal(err)
			}
			err = deadlineCheckSources(root, paths, docs)
			if !tc.wantMissing {
				deadlineWant(t, err, "")
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected missing source error for %s, got %v", tc.path, err)
			}
			deadlineWant(t, err, tc.path)
		})
	}
}

func TestCITimeLimitsDownloads(t *testing.T) {
	const workflow = "jobs:\n  work:\n    steps:\n      - run: |\n          "
	const action = "runs:\n  using: composite\n  steps:\n    - run: |\n        "
	for _, tc := range []struct{ name, path, source, want string }{
		{"valid workflow", ".github/workflows/new.yaml", workflow + `echo "${{ github.sha }}" && ` + deadlineGoodCurl, ""},
		{"curl after and", ".github/workflows/new.yaml", workflow + "true && curl https://example.test/file", "curl requires"},
		{"workflow binding", ".github/workflows/new.yml", "jobs:\n  work:\n    env:\n      TOOL: " + deadlineGoodCurl, "outside a shell command"},
		{"Make override", ".github/workflows/new.yml", workflow + `make scanner GITLEAKS="curl https://example.test/file"`, "unclassified downloader"},
		{"action run", "tools/new/action.yaml", action + "curl https://example.test/file", "curl requires"},
		{"action input", "tools/new/action.yml", "inputs:\n  cmd:\n    default: " + deadlineGoodCurl, "outside a shell command"},
		{"Docker continuation", "ops/local.Dockerfile", "RUN " + strings.Replace(deadlineGoodCurl, " --max-time", " \\\n  --max-time", 1), ""},
		{"Docker RUN mount", "Dockerfile", "RUN --mount=type=cache,target=/tmp/cache " + deadlineGoodCurl, ""},
		{"Docker RUN mount without timeout", "Dockerfile", "RUN --mount=type=cache,target=/tmp/cache " + strings.Replace(deadlineGoodCurl, "--max-time 120 ", "", 1), "curl requires"},
		{"Docker RUN options over continuation", "Dockerfile", "run --network=host --future-flag \\\n  --mount=type=cache,target=\"/tmp/my cache\" " + deadlineGoodCurl, ""},
		{"Docker RUN option containing downloader", "Dockerfile", "RUN --mount=type=cache,target=/tmp/curl " + deadlineGoodCurl, "outside a shell command"},
		{"Docker RUN mount with exec form", "Dockerfile", `RUN --mount=type=cache,target=/tmp/cache ["curl", "https://example.test/file"]`, "outside a shell command"},
		{"Docker binding", "ops/dev.Containerfile", "ENV TOOL=\"" + deadlineGoodCurl + "\"", "outside a shell command"},
		{"Docker exec form", "ops/dev.Dockerfile", `RUN ["curl", "https://example.test/file"]`, "outside a shell command"},
		{"apk package", "Dockerfile", "RUN apk add --no-cache curl libstdc++", ""},
		{"shell shebang", "tools/release", "#!/usr/bin/env -S bash -e\nwget https://example.test/file", "unclassified downloader"},
		{"shell suffix", "tools/new.sh", "curl https://example.test/file", "curl requires"},
		{"shell binding", "tools/new.sh", "TOOL=$(" + deadlineGoodCurl + ")", "outside a shell command"},
		{"quoted executable", "tools/new.sh", strings.Replace(deadlineGoodCurl, "curl", `"curl"`, 1), "unclassified downloader"},
		{"uppercase executable", "tools/new.sh", strings.Replace(deadlineGoodCurl, "curl", "CURL", 1), "unclassified downloader"},
		{"unknown flag", "tools/new.sh", deadlineGoodCurl + " --future-flag", "approved flags"},
		{"comment flag", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--max-time 120 ", "", 1) + " # --max-time 120", "literal total/connect"},
		{"other command flag", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--max-time 120 ", "", 1) + " && \\\n  echo --max-time 120", "literal total/connect"},
		{"unrelated argument", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--max-time 120 ", "-o '--max-time 120' ", 1), "literal total/connect"},
		{"expression timeout", ".github/workflows/new.yml", workflow + strings.Replace(deadlineGoodCurl, "120", "${{ inputs.seconds }}", 1), "literal total/connect"},
		{"empty equals timeout", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--max-time 120", "--max-time=", 1), "literal total/connect"},
		{"literal equals timeout", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--max-time 120", "--max-time=120", 1), ""},
		{"over total cap", "tools/new.sh", strings.Replace(deadlineGoodCurl, "120", "121", 1), "literal total/connect"},
		{"over connect cap", "tools/new.sh", strings.Replace(deadlineGoodCurl, "10 ", "11 ", 1), "literal total/connect"},
		{"connect above total", "tools/new.sh", strings.Replace(deadlineGoodCurl, "120", "9", 1), "literal total/connect"},
		{"missing connect", "tools/new.sh", strings.Replace(deadlineGoodCurl, "--connect-timeout 10 ", "", 1), "literal total/connect"},
		{"GNU Make recipe", "ops/GNUmakefile", "tool:\n\t@" + deadlineGoodCurl, ""},
		{"lowercase Make binding", "ops/makefile", "TOOL := " + deadlineGoodCurl, "outside a shell command"},
		{"Make include recipe", "ops/tools.mk", "tool:\n\tcurl https://example.test/file", "curl requires"},
		{"Make yq indirection", "Makefile", "YQ_CURL ?= curl\ninstall:\n\t" + strings.Replace(deadlineGoodCurl, "curl", "$(YQ_CURL)", 1), ""},
		{"Make unbounded yq indirection", "Makefile", "YQ_CURL ?= curl\ninstall:\n\t$(YQ_CURL) https://example.test/file", "curl requires"},
		{"Make shell comment", "ops/tools.mk", "target:\n\t# " + deadlineGoodCurl, "unclassified downloader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadlineWant(t, deadlineIndexedSource(t, tc.path, tc.source+"\n"), tc.want)
		})
	}
}
