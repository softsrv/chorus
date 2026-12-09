package archtest

import (
	"bytes"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The scripts under .github/scripts run in CI's `unit` job (make
// test-ci-scripts) and must run in QB's environment too, so they may start no
// process but node itself (claim 4.3). A script that shelled out to `yq` is
// what broke this once: GitHub's runner image has it, QB's environment does
// not.
//
// This is a text check of reviewed scripts, not a JavaScript evaluator. Its
// guarantee is that no launch exists except pinned text a person adds on
// purpose:
//   - scriptsPinned holds, per file, the exact text of each permitted launch
//     (and of each reviewed line that is not a launch but would trip the
//     words below). Each pin must occur exactly once in its file, else the
//     pin is stale or duplicated; it is then blanked out.
//   - The rest of the file must not hold any word of scriptsBannedWords
//     (comments and strings count, on purpose), any `process` other than
//     process.env, process.argv or process.exitCode, a dynamic `import(`, an
//     `import.` other than import.meta, or a `\u` or `\x` escape (which could
//     spell a banned word); and every `from '...'` or `import '...'`
//     specifier must pass scriptsImportAllowed.
//
// A new or changed launch therefore fails until a person edits a pin here,
// where review sees it. Out of scope: .qb/ai-readiness.mjs (installer-owned)
// and the exec.Command calls of the Go tests (git, go, docker).

// scriptsAllowedImports are the modules .github/scripts may import besides
// siblings. node:child_process is not here: its one permitted import is a pin.
var scriptsAllowedImports = map[string]bool{
	"node:assert/strict": true,
	"node:fs/promises":   true,
	"node:http":          true,
	"node:test":          true,
	"node:url":           true,
}

const (
	scriptsPolicyTest = ".github/scripts/main-review-policy.test.mjs"
	scriptsPolicy     = ".github/scripts/main-review-policy.mjs"

	// The one permitted launch: the CLI test runs the verifier under the node
	// that runs the test, with fixed options and no shell.
	scriptsPinImport = "import { execFile } from 'node:child_process';"
	scriptsPinCall   = "execFile(process.execPath, [script], {\n" +
		"        env: { ...process.env, GITHUB_TOKEN: '', GITHUB_REPOSITORY: 'example/chorus' }, timeout: 5_000,\n" +
		"      }, (error, stdout, stderr) => resolve({ exit: error?.code ?? 0, stdout, stderr }));"

	// Reviewed text that is not a launch: RegExp.prototype.exec on the
	// policy line, and a printable-ASCII character class for the token.
	scriptsPinRegexExec  = "policyLine.exec(declarations[0])"
	scriptsPinASCIIClass = "/^[\\x21-\\x7e]+$/"
)

// scriptsPinned are the exact texts, per repo-relative file, that the word
// rules below do not read. A file with no entry pins nothing.
var scriptsPinned = map[string][]string{
	scriptsPolicyTest: {scriptsPinImport, scriptsPinCall},
	scriptsPolicy:     {scriptsPinRegexExec, scriptsPinASCIIClass},
}

// scriptsBannedWords start a process or load code around the import
// allow-list. Matched as whole JavaScript identifiers.
var scriptsBannedWords = map[string]bool{
	"child_process": true, "exec": true, "execSync": true, "execFile": true,
	"execFileSync": true, "spawn": true, "spawnSync": true, "fork": true,
	"require": true, "createRequire": true, "eval": true, "Function": true,
	"constructor": true, "globalThis": true, "global": true, "binding": true,
	"getBuiltinModule": true, "dlopen": true, "mainModule": true,
}

// scriptsProcessMembers are the only members of process a script may read.
var scriptsProcessMembers = map[string]bool{"env": true, "argv": true, "exitCode": true}

var (
	scriptsIdent     = regexp.MustCompile(`[A-Za-z0-9_$\x{80}-\x{10FFFF}]+`)
	scriptsSpecifier = regexp.MustCompile(`\b(from|import)\s*(['"])`)
)

// scriptsExecProblems returns every way the script at name (repo-relative)
// starts, or could start, a process other than node itself. Empty means it
// does not.
func scriptsExecProblems(name, src string) []string {
	var problems []string
	bad := func(format string, args ...any) {
		problems = append(problems, name+": "+fmt.Sprintf(format, args...))
	}
	for _, pin := range scriptsPinned[name] {
		if n := strings.Count(src, pin); n != 1 {
			bad("pinned text occurs %d times, want exactly once (a stale, edited or duplicated pin):\n%s", n, pin)
			continue
		}
		src = strings.Replace(src, pin, " ", 1)
	}
	if strings.Contains(src, `\u`) || strings.Contains(src, `\x`) {
		bad("a \\u or \\x escape can spell a banned word: write the text plainly")
	}
	for _, loc := range scriptsIdent.FindAllStringIndex(src, -1) {
		word, rest := src[loc[0]:loc[1]], src[loc[1]:]
		switch {
		case scriptsBannedWords[word]:
			bad("%q outside pinned text: it can start a process or load code around the import allow-list", word)
		case word == "process":
			member := ""
			if strings.HasPrefix(rest, ".") {
				member = scriptsIdent.FindString(rest[1:])
				if !strings.HasPrefix(rest[1:], member) {
					member = ""
				}
			}
			if !scriptsProcessMembers[member] {
				bad("process may be used only as process.env, process.argv or process.exitCode")
			}
		case word == "import":
			next := strings.TrimLeft(rest, " \t\r\n")
			switch {
			case strings.HasPrefix(next, "/"):
				bad("a comment after `import` can hide its specifier: write the specifier directly after `import`")
			case strings.HasPrefix(next, "("):
				bad("dynamic import() is not allowed")
			case strings.HasPrefix(next, "."):
				if scriptsIdent.FindString(next[1:]) != "meta" || !strings.HasPrefix(next[1:], "meta") {
					bad("only import.meta may follow `import.`")
				}
			}
		case word == "from":
			if strings.HasPrefix(strings.TrimLeft(rest, " \t\r\n"), "/") {
				bad("a comment after `from` can hide its specifier: write the specifier directly after `from`")
			}
		}
	}
	for _, m := range scriptsSpecifier.FindAllStringSubmatchIndex(src, -1) {
		quote := src[m[4]:m[5]]
		end := strings.Index(src[m[1]:], quote)
		if end < 0 {
			bad("an unterminated import specifier")
			continue
		}
		if spec := src[m[1] : m[1]+end]; !scriptsImportAllowed(spec) {
			bad("import of %q is not in the allow-list", spec)
		}
	}
	return problems
}

func scriptsImportAllowed(spec string) bool {
	if scriptsAllowedImports[spec] {
		return true
	}
	return strings.HasPrefix(spec, "./") && strings.HasSuffix(spec, ".mjs") && !strings.Contains(spec[2:], "/")
}

// scriptsFileProblems reports tracked files under .github/scripts that the
// guard does not read: only .mjs scripts are allowed there.
func scriptsFileProblems(files []string) []string {
	var problems []string
	for _, f := range files {
		if path.Ext(f) != ".mjs" {
			problems = append(problems, f+": only .mjs scripts are allowed under .github/scripts (the exec guard reads nothing else)")
		}
	}
	return problems
}

// scriptsTracked lists the files git tracks under .github/scripts.
func scriptsTracked(t *testing.T, repoRoot string) []string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", "-C", repoRoot, "ls-files", "-z", "--", ".github/scripts")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files in %s: %v: %s", repoRoot, err, strings.TrimSpace(stderr.String()))
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	return files
}

// scriptsCleanFixture uses every shape the guard allows outside a pin.
const scriptsCleanFixture = "#!/usr/bin/env node\n" +
	"import assert from 'node:assert/strict';\n" +
	"import { createServer } from 'node:http';\n" +
	"import { run } from './main-review-policy.mjs';\n" +
	"// a comment that names no launch\n" +
	"const re = /^a `b`: (\\d+)\\/[/`]$/;\n" +
	"const body = Buffer.from('x');\n" +
	"const token = process.env.GITHUB_TOKEN;\n" +
	"if (process.argv[1] && import.meta.url) {\n" +
	"  process.exitCode = await run();\n" +
	"}\n" +
	"const imported = obj.importer + obj.fromage;\n"

func TestCIScriptsStartOnlyNode(t *testing.T) {
	repoRoot, _ := moduleRoot(t)
	files := scriptsTracked(t, repoRoot)
	if problems := scriptsFileProblems(files); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	seen := false
	for _, f := range files {
		seen = seen || f == scriptsPolicyTest
		if problems := scriptsExecProblems(f, readRepoFile(t, repoRoot, f)); len(problems) > 0 {
			t.Errorf("%s", strings.Join(problems, "\n"))
		}
	}
	if !seen {
		t.Fatalf("%s is not tracked: the guard would read nothing it protects", scriptsPolicyTest)
	}
}

func TestCIScriptsExecGuardFixtures(t *testing.T) {
	pinned := scriptsPinImport + "\n" + scriptsPinCall + "\n"
	verifier := "const m = " + scriptsPinRegexExec + ";\nif (!" + scriptsPinASCIIClass + ".test(t)) {}\n"
	passes := []struct{ name, file, src string }{
		{"clean fixture", "clean.mjs", scriptsCleanFixture},
		{"process members", "x.mjs", "process.env.X; process.argv[1]; process.exitCode = 1;"},
		{"pinned launch", scriptsPolicyTest, "import { it } from 'node:test';\n" + pinned},
		{"pinned verifier text", scriptsPolicy, verifier},
	}
	for _, tc := range passes {
		if problems := scriptsExecProblems(tc.file, tc.src); len(problems) > 0 {
			t.Errorf("%s must pass: %v", tc.name, problems)
		}
	}
	const imp = "import { execFile, execFileSync, spawnSync } from 'node:child_process';\n"
	tests := []struct {
		name, file, src, want string
	}{
		{"yq through execFileSync", "x.mjs", imp + "execFileSync('yq', ['--version']);", `"execFileSync" outside pinned text`},
		{"shell through an indexed array", "x.mjs", imp + "spawnSync(process.execPath, [{ shell: true }][0]);", `"spawnSync" outside pinned text`},
		{"shell through a called arrow", "x.mjs", imp + "spawnSync(process.execPath, (() => ({ shell: true }))());", `"spawnSync" outside pinned text`},
		{"options in a variable", "x.mjs", imp + "execFile(process.execPath, [a], opts);", `"execFile" outside pinned text`},
		{"command variable", "x.mjs", imp + "execFile(cmd, [a]);", `"execFile" outside pinned text`},
		{"re-bound name", scriptsPolicyTest, pinned + "const run = execFile; run('yq');", `"execFile" outside pinned text`},
		{"call", scriptsPolicyTest, pinned + "execFile.call(null, 'yq');", `"execFile" outside pinned text`},
		{"apply", scriptsPolicyTest, pinned + "execFile.apply(null, ['yq']);", `"execFile" outside pinned text`},
		{"pinned call edited to add shell", scriptsPolicyTest, scriptsPinImport + "\n" + strings.Replace(scriptsPinCall, "timeout: 5_000,", "timeout: 5_000, shell: true,", 1), "pinned text occurs 0 times"},
		{"pinned call edited leaves its execFile", scriptsPolicyTest, scriptsPinImport + "\n" + strings.Replace(scriptsPinCall, "timeout: 5_000,", "timeout: 5_000, shell: true,", 1), `"execFile" outside pinned text`},
		{"pinned import missing", scriptsPolicyTest, scriptsPinCall, "pinned text occurs 0 times"},
		{"pinned call duplicated", scriptsPolicyTest, pinned + scriptsPinCall, "pinned text occurs 2 times"},
		{"second exec beside the pinned one", scriptsPolicy, verifier + "other.exec(x);", `"exec" outside pinned text`},
		{"second escape beside the pinned class", scriptsPolicy, verifier + "const s = '\\x41';", `\u or \x escape`},
		{"pins of another file do not apply", "x.mjs", pinned, `"execFile" outside pinned text`},
		{"namespace import", "x.mjs", "import * as cp from 'node:child_process';\ncp.x('yq');", `"child_process" outside pinned text`},
		{"default import", "x.mjs", "import cp from 'node:child_process';", `"child_process" outside pinned text`},
		{"aliased import", "x.mjs", "import { execFileSync as run } from 'node:child_process';\nrun('yq');", `"execFileSync" outside pinned text`},
		{"side-effect import", "x.mjs", "import 'node:child_process';", `"child_process" outside pinned text`},
		{"re-export", "x.mjs", "export { execFile } from 'node:child_process';", `"execFile" outside pinned text`},
		{"require", "x.mjs", "const cp = require('child_process');", `"require" outside pinned text`},
		{"createRequire import", "x.mjs", "import { createRequire } from 'node:module';", `"createRequire" outside pinned text`},
		{"dynamic import", "x.mjs", "const cp = await import('node:' + 'child_' + 'process');", "dynamic import()"},
		{"dynamic import after a newline", "x.mjs", "await import\n(name);", "dynamic import()"},
		{"import. other than meta", "x.mjs", "import.metadata;", "only import.meta"},
		{"process indexed", "x.mjs", "process['binding']('spawn_sync');", "process may be used only as"},
		{"process.execPath outside the pin", "x.mjs", "const node = process.execPath;", "process may be used only as"},
		{"process.envx is not process.env", "x.mjs", "process.envx;", "process may be used only as"},
		{"process.getBuiltinModule", "x.mjs", "process.getBuiltinModule('child_' + 'process');", `"getBuiltinModule" outside pinned text`},
		{"bare process", "x.mjs", "const p = process;", "process may be used only as"},
		{"eval", "x.mjs", "eval(code);", `"eval" outside pinned text`},
		{"new Function", "x.mjs", "new Function('return 1')();", `"Function" outside pinned text`},
		{"globalThis.process", "x.mjs", "globalThis.process.env;", `"globalThis" outside pinned text`},
		{"constructor of a function", "x.mjs", "(() => {}).constructor('return 1')();", `"constructor" outside pinned text`},
		{"unicode escape spelling eval", "x.mjs", "globalThis['\\u0065val'];", `\u or \x escape`},
		{"unicode escape in an identifier", "x.mjs", "\\u0065val(code);", `\u or \x escape`},
		{"disallowed import specifier", "x.mjs", "import { Worker } from 'node:worker_threads';", `import of "node:worker_threads" is not in the allow-list`},
		{"disallowed specifier in double quotes", "x.mjs", "import vm from \"node:vm\";", `import of "node:vm" is not in the allow-list`},
		{"disallowed side-effect specifier", "x.mjs", "import './sub/x.mjs';", `import of "./sub/x.mjs" is not in the allow-list`},
		{"export star from a module", "x.mjs", "export * from 'node:os';", `import of "node:os" is not in the allow-list`},
		{"a package", "x.mjs", "import yaml from 'yaml';", `import of "yaml" is not in the allow-list`},
		{"a non-script sibling", "x.mjs", "import x from './x.sh';", `import of "./x.sh" is not in the allow-list`},
		{"literal naming child_process", "x.mjs", "const m = 'node:child_process';", `"child_process" outside pinned text`},
		{"comment naming a launch", "x.mjs", "// spawn yq here\n", `"spawn" outside pinned text`},
		{"unterminated specifier", "x.mjs", "import x from 'node:url", "unterminated import specifier"},
		{"block comment between import and the specifier", "x.mjs", "import /* x */ 'node:net';", "a comment after `import`"},
		{"line comment between import and the specifier", "x.mjs", "import // x\n'node:net';", "a comment after `import`"},
		{"block comment between from and the specifier", "x.mjs", "import { connect } from /* x */ 'node:net';", "a comment after `from`"},
		{"comment between from and the specifier of a re-export", "x.mjs", "export * from // x\n'node:net';", "a comment after `from`"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			problems := scriptsExecProblems(tc.file, tc.src)
			if len(problems) == 0 {
				t.Fatalf("the guard passed a script that can start another process:\n%s", tc.src)
			}
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("problems %v do not mention %q", problems, tc.want)
			}
		})
	}
	t.Run("a script of another kind", func(t *testing.T) {
		got := scriptsFileProblems([]string{".github/scripts/a.mjs", ".github/scripts/b.sh", ".github/scripts/c.cjs"})
		if len(got) != 2 || !strings.Contains(got[0], "b.sh") || !strings.Contains(got[1], "c.cjs") {
			t.Fatalf("want b.sh and c.cjs refused, got %v", got)
		}
	})
}
