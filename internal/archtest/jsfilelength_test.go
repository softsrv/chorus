package archtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const maxJSFileLines = 1000

func TestJSFilesStayUnderBar(t *testing.T) {
	root, _ := moduleRoot(t)
	problems, err := jsFileLengthProblems(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func jsFileLengthProblems(root string) ([]string, error) {
	out, err := jsSizeGit(root, "", "ls-files", "--cached", "--deduplicate", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for path := range strings.SplitSeq(out, "\x00") {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".js", ".mjs", ".cjs":
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s: git ls-files returned no tracked JavaScript files (.js, .mjs, .cjs)", root)
	}

	if err := jsSizeCacheInputs(root, paths); err != nil {
		return nil, err
	}
	exempt, err := jsSizeExemptions(root, paths)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, path := range paths {
		if exempt[path] {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return nil, fmt.Errorf("check JavaScript size for %q: %w", path, err)
		}
		if n := goLineCount(src); n >= maxJSFileLines {
			problems = append(problems, fmt.Sprintf("%s: %d lines (must be under %d)", path, n, maxJSFileLines))
		}
	}
	return problems, nil
}

func jsSizeCacheInputs(root string, paths []string) error {
	// Git's subprocess reads are invisible to the Go test cache. The index
	// covers the tracked inventory and staged attributes, including nested
	// .gitattributes newly staged since the last run.
	// Record Git's index location overrides as well as the resolved file.
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_INDEX_FILE"} {
		os.LookupEnv(key)
	}
	index, err := jsSizeGitPath(root, "index")
	if err != nil {
		return err
	}
	if _, err := os.ReadFile(index); err != nil {
		return fmt.Errorf("read Git index for JavaScript size check (ensure the checkout has a readable index): %w", err)
	}

	infoAttrs, err := jsSizeGitPath(root, "info/attributes")
	if err != nil {
		return err
	}
	attrs := map[string]bool{infoAttrs: true}
	for _, path := range paths {
		for dir := filepath.Dir(filepath.FromSlash(path)); ; dir = filepath.Dir(dir) {
			file := filepath.Join(root, dir, ".gitattributes")
			if attrs[file] {
				break // This directory and its ancestors were already visited.
			}
			attrs[file] = true
			if dir == "." {
				break
			}
		}
	}
	for file := range attrs {
		// Absent and staged-only files are valid. Observe the path even
		// when absent, without changing what check-attr --cached reads.
		if _, err := os.Stat(file); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspect Git attributes for JavaScript size check: %w", err)
		}
	}
	return nil
}

func jsSizeGitPath(root, name string) (string, error) {
	out, err := jsSizeGit(root, "", "rev-parse", "--path-format=absolute", "--git-path", name)
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(strings.TrimSuffix(out, "\n"), "\r")
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s: git rev-parse --git-path %s did not return an absolute path: %q", root, name, path)
	}
	return path, nil
}

func jsSizeExemptions(root string, paths []string) (map[string]bool, error) {
	// Use the staged attributes for the same tracked set as ls-files.
	out, err := jsSizeGit(root, strings.Join(paths, "\x00")+"\x00", "check-attr", "--cached", "-z", "--stdin", "linguist-generated", "linguist-vendored")
	if err != nil {
		return nil, err
	}
	// Git emits two path/attribute/value triples per path, in request order.
	fields := strings.Split(out, "\x00")
	if len(fields) != 6*len(paths)+1 || fields[len(fields)-1] != "" {
		return nil, fmt.Errorf("%s: unexpected git check-attr response for JavaScript files", root)
	}
	exempt := make(map[string]bool)
	for i, path := range paths {
		generated, vendored := fields[i*6:i*6+3], fields[i*6+3:i*6+6]
		if generated[0] != path || generated[1] != "linguist-generated" || vendored[0] != path || vendored[1] != "linguist-vendored" {
			return nil, fmt.Errorf("%s: unexpected git check-attr response for %q", root, path)
		}
		exempt[path] = jsSizeAttrSet(generated[2]) || jsSizeAttrSet(vendored[2])
	}
	return exempt, nil
}

func jsSizeAttrSet(value string) bool {
	return value == "set" || value == "true"
}

func jsSizeGit(root, input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if failure, ok := err.(*exec.ExitError); ok {
			return "", fmt.Errorf("%s: git %s: %w: %s", root, strings.Join(args, " "), err, strings.TrimSpace(string(failure.Stderr)))
		}
		return "", fmt.Errorf("%s: git %s: %w", root, strings.Join(args, " "), err)
	}
	return string(out), nil
}

func TestJSFileLengthProblems(t *testing.T) {
	t.Run("boundary and paths", func(t *testing.T) {
		root := t.TempDir()
		pinGit(t, root, "init", "-q")
		for _, tc := range []struct {
			path    string
			lines   int
			newline bool
		}{
			{"at-999.js", 999, true},
			{"at-999-unterminated.mjs", 999, false},
			{".github/scripts/at-1000.mjs", 1000, true},
			{"web/jstest/fixtures/at-1000-unterminated.mjs", 1000, false},
			{".qb/at-1001.cjs", 1001, true},
			{"nested/file with spaces.JS", 1001, false},
		} {
			src := strings.Repeat("// line\n", tc.lines)
			if !tc.newline {
				src = strings.TrimSuffix(src, "\n")
			}
			writeJSSizeFixture(t, root, tc.path, src)
		}
		pinGit(t, root, "add", "--", ".")
		assertJSSizeProblems(t, root, []string{
			".github/scripts/at-1000.mjs: 1000 lines (must be under 1000)",
			".qb/at-1001.cjs: 1001 lines (must be under 1000)",
			"nested/file with spaces.JS: 1001 lines (must be under 1000)",
			"web/jstest/fixtures/at-1000-unterminated.mjs: 1000 lines (must be under 1000)",
		})
	})

	t.Run("tracked and non-exempt only", func(t *testing.T) {
		root := t.TempDir()
		pinGit(t, root, "init", "-q")
		writeJSSizeFixture(t, root, ".gitattributes", `generated.js linguist-generated
vendored.mjs linguist-vendored=true
negative.cjs -linguist-generated linguist-vendored=false
`)
		src := strings.Repeat("// line\n", 1000)
		for _, path := range []string{"generated.js", "vendored.mjs", "negative.cjs", "plain.js", "ignored.txt", "untracked.js"} {
			writeJSSizeFixture(t, root, path, src)
		}
		pinGit(t, root, "add", "--", ".gitattributes", "generated.js", "vendored.mjs", "negative.cjs", "plain.js", "ignored.txt")
		assertJSSizeProblems(t, root, []string{
			"negative.cjs: 1000 lines (must be under 1000)",
			"plain.js: 1000 lines (must be under 1000)",
		})
	})

	t.Run("index cache input", func(t *testing.T) {
		root := t.TempDir()
		pinGit(t, root, "init", "-q")
		for _, tc := range []struct {
			name string
			path string
		}{
			{"missing index", "missing index"},
			{"index is a directory", ".git"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("GIT_INDEX_FILE", tc.path)
				err := jsSizeCacheInputs(root, []string{"nested/check.cjs"})
				if err == nil || !strings.Contains(err.Error(), "read Git index for JavaScript size check") || !strings.Contains(err.Error(), filepath.Join(root, tc.path)) {
					t.Fatalf("cache input error = %v, want a read error naming the resolved index %q", err, filepath.Join(root, tc.path))
				}
			})
		}
	})

	t.Run("missing inputs", func(t *testing.T) {
		root := t.TempDir()
		assertJSSizeError(t, root, "git ls-files")
		pinGit(t, root, "init", "-q")
		assertJSSizeError(t, root, "no tracked JavaScript")
		writeJSSizeFixture(t, root, "notes.txt", "not JavaScript\n")
		pinGit(t, root, "add", "--", "notes.txt")
		assertJSSizeError(t, root, "no tracked JavaScript")
		writeJSSizeFixture(t, root, "nested/missing.cjs", "// line\n")
		pinGit(t, root, "add", "--", "nested/missing.cjs")
		if err := os.Remove(filepath.Join(root, "nested", "missing.cjs")); err != nil {
			t.Fatal(err)
		}
		assertJSSizeError(t, root, `check JavaScript size for "nested/missing.cjs"`)
	})
}

func assertJSSizeError(t *testing.T, root, want string) {
	t.Helper()
	if _, err := jsFileLengthProblems(root); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("JavaScript size error = %v, want an error containing %q", err, want)
	}
}

func writeJSSizeFixture(t *testing.T, root, path, src string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertJSSizeProblems(t *testing.T, root string, want []string) {
	t.Helper()
	got, err := jsFileLengthProblems(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("JavaScript size problems = %q, want %q", got, want)
	}
}
