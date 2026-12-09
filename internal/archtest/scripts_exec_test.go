package archtest

import (
	"bytes"
	"fmt"
	"os/exec"
	"path"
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
// The guard reads the script's tokens (comments dropped, strings, templates
// and regex literals kept whole) and allows only these shapes:
//   - every import is static and names an allow-listed module
//     (scriptsAllowedImports) or a sibling `./x.mjs`;
//   - node:child_process is imported only as `import { a, b } from ...`: no
//     namespace, default, side-effect, `as` alias, re-export, require or
//     dynamic import;
//   - every other mention of an imported name is a direct call whose first
//     argument is exactly process.execPath. A re-binding (`const run =
//     execFile`), `.call`, `.apply`, optional call or a bare reference is not
//     a call and fails;
//   - only the launch APIs that do not use a shell by default may be imported
//     (scriptsLaunchAPIs), and every argument after the program must be read
//     statically: an array literal, an options object whose keys are all in
//     scriptsLaunchOptions (so `shell` fails), or an inline callback.
//
// It is textual, not a JS evaluator. The loaders that could reach
// child_process around an import (require, createRequire, eval, Function,
// process.binding, process.getBuiltinModule, process.mainModule, and any
// `process[...]`) are rejected by name, and a new import must be added to the
// allow-list here, where review sees it.

// scriptsAllowedImports are the modules .github/scripts may import besides
// node:child_process (named imports only) and siblings.
var scriptsAllowedImports = map[string]bool{
	"node:assert/strict": true,
	"node:fs/promises":   true,
	"node:http":          true,
	"node:test":          true,
	"node:url":           true,
}

// scriptsEscapeHatches are identifiers that load a module or run code around
// the import allow-list.
var scriptsEscapeHatches = map[string]bool{
	"require": true, "createRequire": true, "eval": true, "Function": true,
	"binding": true, "dlopen": true, "getBuiltinModule": true, "mainModule": true,
}

func scriptsIsChildProcess(spec string) bool {
	return spec == "child_process" || spec == "node:child_process"
}

type scriptTok struct {
	kind byte // 'i' identifier or number, 's' string, 't' template chunk, 'r' regex, 'p' punctuation
	text string
}

func scriptsIdentChar(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// scriptsRegexAfterKeyword are the keywords after which a `/` starts a regex.
var scriptsRegexAfterKeyword = map[string]bool{
	"return": true, "typeof": true, "case": true, "in": true, "of": true, "delete": true,
	"void": true, "throw": true, "new": true, "else": true, "do": true, "yield": true,
	"await": true, "instanceof": true,
}

func scriptsRegexAllowed(prev *scriptTok) bool {
	if prev == nil {
		return true
	}
	switch prev.kind {
	case 'p':
		return prev.text != ")" && prev.text != "]" && prev.text != "}"
	case 'i':
		return scriptsRegexAfterKeyword[prev.text]
	}
	return false
}

// scriptsTokens splits JavaScript source into tokens. Template literals are
// split into chunks with their `${ }` expressions tokenized as code, so a call
// inside a template is seen.
func scriptsTokens(src string) ([]scriptTok, error) {
	var toks []scriptTok
	var braces []int // one counter per open `${`
	i := 0
	if strings.HasPrefix(src, "#!") {
		for i < len(src) && src[i] != '\n' {
			i++
		}
	}
	// template scans a template chunk from i up to its closing backtick or the
	// next `${`, and reports whether it stopped at `${`.
	template := func() (bool, error) {
		start := i
		for i < len(src) {
			switch {
			case src[i] == '\\':
				i += 2
			case src[i] == '`':
				toks = append(toks, scriptTok{'t', src[start:i]})
				i++
				return false, nil
			case src[i] == '$' && i+1 < len(src) && src[i+1] == '{':
				toks = append(toks, scriptTok{'t', src[start:i]})
				i += 2
				braces = append(braces, 0)
				return true, nil
			default:
				i++
			}
		}
		return false, fmt.Errorf("unterminated template literal")
	}
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return nil, fmt.Errorf("unterminated block comment")
			}
			i += end + 4
		case c == '\'' || c == '"':
			start := i + 1
			i++
			for i < len(src) && src[i] != c {
				if src[i] == '\n' {
					return nil, fmt.Errorf("unterminated string literal")
				}
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(src) {
				return nil, fmt.Errorf("unterminated string literal")
			}
			toks = append(toks, scriptTok{'s', src[start:i]})
			i++
		case c == '`':
			i++
			if _, err := template(); err != nil {
				return nil, err
			}
		case c == '/' && func() bool {
			var prev *scriptTok
			if len(toks) > 0 {
				prev = &toks[len(toks)-1]
			}
			return scriptsRegexAllowed(prev)
		}():
			start := i
			i++
			inClass := false
			for i < len(src) && (src[i] != '/' || inClass) {
				switch src[i] {
				case '\n':
					return nil, fmt.Errorf("unterminated regex literal")
				case '\\':
					i++
				case '[':
					inClass = true
				case ']':
					inClass = false
				}
				i++
			}
			if i >= len(src) {
				return nil, fmt.Errorf("unterminated regex literal")
			}
			i++
			for i < len(src) && scriptsIdentChar(src[i]) {
				i++
			}
			toks = append(toks, scriptTok{'r', src[start:i]})
		case scriptsIdentChar(c):
			start := i
			for i < len(src) && scriptsIdentChar(src[i]) {
				i++
			}
			toks = append(toks, scriptTok{'i', src[start:i]})
		default:
			i++
			switch {
			case c == '{' && len(braces) > 0:
				braces[len(braces)-1]++
			case c == '}' && len(braces) > 0:
				if braces[len(braces)-1] == 0 {
					braces = braces[:len(braces)-1]
					if _, err := template(); err != nil {
						return nil, err
					}
					continue
				}
				braces[len(braces)-1]--
			}
			toks = append(toks, scriptTok{'p', string(c)})
		}
	}
	if len(braces) > 0 {
		return nil, fmt.Errorf("unterminated template expression")
	}
	return toks, nil
}

// scriptsImportClause checks the clause of an import of child_process and
// returns the names it binds.
func scriptsImportClause(clause []scriptTok) (names []string, problem string) {
	if len(clause) < 2 || clause[0].text != "{" || clause[len(clause)-1].text != "}" {
		return nil, "child_process must be imported as `import { name } from`, not a namespace, default or side-effect import"
	}
	body := clause[1 : len(clause)-1]
	for k := 0; k < len(body); k++ {
		t := body[k]
		if t.kind != 'i' || t.text == "as" || t.text == "default" {
			return nil, "child_process names may not be aliased or renamed"
		}
		names = append(names, t.text)
		if k+1 < len(body) {
			k++
			if body[k].text != "," {
				return nil, "child_process names may not be aliased or renamed"
			}
		}
	}
	return names, ""
}

// scriptsExecProblems returns every way the script at name starts, or could
// start, a process other than node itself. Empty means it does not.
func scriptsExecProblems(name, src string) []string {
	toks, err := scriptsTokens(src)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot read the script: %v", name, err)}
	}
	var problems []string
	bad := func(format string, args ...any) {
		problems = append(problems, name+": "+fmt.Sprintf(format, args...))
	}
	imported := map[string]bool{}
	consumed := map[int]bool{}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.kind == 'i' && t.text == "import":
			if i+1 >= len(toks) {
				bad("dangling import")
				continue
			}
			next := toks[i+1]
			switch {
			case next.text == "(" && next.kind == 'p':
				bad("dynamic import() is not allowed")
			case next.text == "." && next.kind == 'p':
				if i+2 >= len(toks) || toks[i+2].text != "meta" {
					bad("only import.meta may follow `import .`")
				}
			case next.kind == 's':
				consumed[i], consumed[i+1] = true, true
				if scriptsIsChildProcess(next.text) {
					bad("child_process must be imported as `import { name } from`, not a side-effect import")
				} else if !scriptsImportAllowed(next.text) {
					bad("import of %q is not in the allow-list", next.text)
				}
			default:
				j := i + 1
				for j+1 < len(toks) && (toks[j].kind != 'i' || toks[j].text != "from" || toks[j+1].kind != 's') && toks[j].text != ";" {
					j++
				}
				if j+1 >= len(toks) || toks[j].text != "from" {
					bad("import statement without a `from` specifier")
					continue
				}
				spec := toks[j+1].text
				for k := i; k <= j+1; k++ {
					consumed[k] = true
				}
				if scriptsIsChildProcess(spec) {
					names, problem := scriptsImportClause(toks[i+1 : j])
					if problem != "" {
						bad("%s", problem)
					}
					for _, n := range names {
						if !scriptsLaunchAPIs[n] {
							bad("child_process.%s is not in the launch allow-list %v: only APIs that start their program without a shell by default may be imported", n, scriptsLaunchAPIList())
						}
						imported[n] = true
					}
				} else if !scriptsImportAllowed(spec) {
					bad("import of %q is not in the allow-list", spec)
				}
				i = j + 1
			}
		case t.kind == 'i' && t.text == "export":
			if i+1 < len(toks) && (toks[i+1].text == "*" || toks[i+1].text == "{") {
				bad("`export { }` and `export *` are not allowed: a re-export hides its module")
			}
		case t.kind == 'i' && scriptsEscapeHatches[t.text]:
			bad("%s can load a module around the import allow-list", t.text)
		case t.kind == 'i' && t.text == "process" && i+1 < len(toks) && toks[i+1].text == "[":
			bad("process[...] can reach a loader around the import allow-list")
		case (t.kind == 's' || t.kind == 't') && strings.Contains(t.text, "child_process") && !consumed[i]:
			bad("a literal mentions child_process outside a named import")
		}
	}
	for i, t := range toks {
		if t.kind == 'i' && t.text == "from" && i+1 < len(toks) && toks[i+1].kind == 's' && !consumed[i] {
			bad("`from %q` outside an import statement", toks[i+1].text)
		}
	}
	for i, t := range toks {
		if t.kind != 'i' || !imported[t.text] || consumed[i] {
			continue
		}
		if i > 0 && toks[i-1].text == "." && toks[i-1].kind == 'p' {
			continue // a property of something else, not the imported name
		}
		if i > 0 && toks[i-1].kind == 'i' {
			switch toks[i-1].text {
			case "function", "const", "let", "var", "class":
				bad("%s redeclares the imported %s", toks[i-1].text, t.text)
				continue
			}
		}
		want := []string{"(", "process", ".", "execPath"}
		ok := i+len(want) < len(toks)
		for k := 0; ok && k < len(want); k++ {
			ok = toks[i+1+k].text == want[k]
		}
		if ok {
			end := toks[i+1+len(want)]
			ok = end.kind == 'p' && (end.text == "," || end.text == ")")
		}
		if !ok {
			bad("%s must be called directly with process.execPath as its first argument", t.text)
			continue
		}
		args, closed := scriptsCallArgs(toks, i+1)
		if !closed {
			bad("%s: the call's arguments are not closed", t.text)
			continue
		}
		for _, p := range scriptsLaunchArgProblems(t.text, args) {
			bad("%s", p)
		}
	}
	return problems
}

// scriptsLaunchAPIs are the child_process functions a script may import: each
// takes the program as its first argument and starts it without a shell
// unless an option asks for one. exec and execSync always use a shell, and
// fork's first argument is a module, not the program, so they are not here.
var scriptsLaunchAPIs = map[string]bool{"execFile": true, "execFileSync": true, "spawn": true, "spawnSync": true}

// scriptsCallbackAPIs are the launch APIs whose last argument may be a
// callback.
var scriptsCallbackAPIs = map[string]bool{"execFile": true}

// scriptsLaunchOptions are the option keys a launch call may set: none of them
// changes which program starts or makes a shell start it. Any other key
// (shell, argv0, detached, uid, windowsVerbatimArguments, ...) fails.
var scriptsLaunchOptions = map[string]bool{
	"cwd": true, "env": true, "timeout": true, "encoding": true, "input": true,
	"stdio": true, "maxBuffer": true, "killSignal": true, "signal": true,
}

func scriptsLaunchAPIList() []string {
	out := make([]string, 0, len(scriptsLaunchAPIs))
	for n := range scriptsLaunchAPIs {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// scriptsCallArgs splits the arguments of the call whose `(` is toks[open] at
// its top-level commas. closed is false when the parenthesis is not closed.
func scriptsCallArgs(toks []scriptTok, open int) (args [][]scriptTok, closed bool) {
	depth := 0
	var cur []scriptTok
	for k := open; k < len(toks); k++ {
		t := toks[k]
		if t.kind == 'p' {
			switch t.text {
			case "(", "[", "{":
				depth++
				if depth == 1 {
					continue
				}
			case ")", "]", "}":
				depth--
				if depth == 0 {
					if len(cur) > 0 {
						args = append(args, cur)
					}
					return args, true
				}
			case ",":
				if depth == 1 {
					args = append(args, cur)
					cur = nil
					continue
				}
			}
		}
		cur = append(cur, t)
	}
	return nil, false
}

// scriptsLaunchArgProblems checks the arguments after the program of a launch
// call. Each must be read statically: an array literal (the arguments), an
// object literal (the options, whose top-level keys must all be in
// scriptsLaunchOptions) or, last for a callback API, an inline function.
// Anything else (a variable, a call, a spread) could carry `shell` and fails.
func scriptsLaunchArgProblems(api string, args [][]scriptTok) []string {
	var problems []string
	for n, arg := range args[1:] {
		last := n == len(args)-2
		switch {
		case len(arg) == 0:
			problems = append(problems, fmt.Sprintf("%s: an empty argument", api))
		case arg[0].kind == 'p' && arg[0].text == "[" && arg[len(arg)-1].text == "]":
		case arg[0].kind == 'p' && arg[0].text == "{" && arg[len(arg)-1].text == "}":
			problems = append(problems, scriptsOptionProblems(api, arg[1:len(arg)-1])...)
		case last && scriptsCallbackAPIs[api] && scriptsInlineFunction(arg):
		default:
			problems = append(problems, fmt.Sprintf("%s: argument %d cannot be read statically (only an array literal, an options object literal or an inline callback): it could set shell", api, n+2))
		}
	}
	return problems
}

// scriptsOptionProblems checks the top-level keys of an options object
// literal's body.
func scriptsOptionProblems(api string, body []scriptTok) []string {
	var problems []string
	depth := 0
	expectKey := true
	for k := 0; k < len(body); k++ {
		t := body[k]
		if t.kind == 'p' {
			switch t.text {
			case "(", "[", "{":
				if depth == 0 && expectKey {
					problems = append(problems, fmt.Sprintf("%s: an options key that is not a plain name (computed or spread) cannot be read statically", api))
					expectKey = false
				}
				depth++
				continue
			case ")", "]", "}":
				depth--
				continue
			case ",":
				if depth == 0 {
					expectKey = true
				}
				continue
			}
		}
		if depth != 0 || !expectKey {
			continue
		}
		expectKey = false
		key := t.text
		next := ""
		if k+1 < len(body) {
			next = body[k+1].text
		}
		switch {
		case (t.kind != 'i' && t.kind != 's') || next != ":":
			problems = append(problems, fmt.Sprintf("%s: options entry %q is not `name: value` (a spread or shorthand cannot be read statically)", api, key))
		case !scriptsLaunchOptions[key]:
			problems = append(problems, fmt.Sprintf("%s: option %q is not in the launch options allow-list (it may start a shell or another program)", api, key))
		}
	}
	return problems
}

// scriptsInlineFunction reports whether an argument is an inline function:
// `function ...`, `async ...`, `(...) => ...` or `name => ...`.
func scriptsInlineFunction(arg []scriptTok) bool {
	switch {
	case arg[0].kind == 'i' && (arg[0].text == "function" || arg[0].text == "async"):
		return true
	case arg[0].kind == 'i' && len(arg) > 2 && arg[1].text == "=" && arg[2].text == ">":
		return true
	case arg[0].text == "(":
		depth := 0
		for k, t := range arg {
			if t.kind != 'p' {
				continue
			}
			switch t.text {
			case "(":
				depth++
			case ")":
				depth--
				if depth == 0 {
					return k+2 < len(arg) && arg[k+1].text == "=" && arg[k+2].text == ">"
				}
			}
		}
	}
	return false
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

const scriptsCleanFixture = "#!/usr/bin/env node\n" +
	"import assert from 'node:assert/strict';\n" +
	"import { execFile, spawnSync } from 'node:child_process';\n" +
	"import { createServer } from 'node:http';\n" +
	"import { run } from './main-review-policy.mjs';\n" +
	"// yq and child_process in a comment start nothing: execFileSync('yq')\n" +
	"/* require('child_process') */\n" +
	"const re = /^a `b`: (\\d+)\\/[/`]$/;\n" +
	"const half = total / 2 / 3;\n" +
	"const text = `${execFile(process.execPath, ['-v'])} and ${ {a: `x${1}`}.a }`;\n" +
	"export async function go() {\n" +
	"  const here = import.meta.url;\n" +
	"  execFile(\n    process.execPath, [here], { timeout: 1 }, () => {});\n" +
	"  spawnSync(process.execPath);\n" +
	"  return obj.execFile('yq') + 'a child process';\n" +
	"}\n"

func TestCIScriptsStartOnlyNode(t *testing.T) {
	repoRoot, _ := moduleRoot(t)
	files := scriptsTracked(t, repoRoot)
	if problems := scriptsFileProblems(files); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	const policyTest = ".github/scripts/main-review-policy.test.mjs"
	seen := false
	for _, f := range files {
		seen = seen || f == policyTest
		if problems := scriptsExecProblems(f, readRepoFile(t, repoRoot, f)); len(problems) > 0 {
			t.Errorf("%s", strings.Join(problems, "\n"))
		}
	}
	if !seen {
		t.Fatalf("%s is not tracked: the guard would read nothing it protects", policyTest)
	}
}

func TestCIScriptsExecGuardFixtures(t *testing.T) {
	if problems := scriptsExecProblems("clean.mjs", scriptsCleanFixture); len(problems) > 0 {
		t.Fatalf("the clean fixture must pass: %v", problems)
	}
	const imp = "import { execFile, execFileSync } from 'node:child_process';\n"
	tests := []struct {
		name, src, want string
	}{
		{"yq through execFileSync", imp + "execFileSync('yq', ['--version']);", "execFileSync must be called directly with process.execPath"},
		{"command variable", imp + "execFile(cmd, [a]);", "execFile must be called directly with process.execPath"},
		{"process.execPath not first", imp + "execFile('yq', [process.execPath]);", "execFile must be called directly"},
		{"process.execPath extended", imp + "execFile(process.execPath + 'x');", "execFile must be called directly"},
		{"no arguments", imp + "execFile();", "execFile must be called directly"},
		{"call in a template", imp + "const s = `${execFileSync('yq')}`;", "execFileSync must be called directly"},
		{"re-bound name", imp + "const run = execFileSync; run('yq');", "execFileSync must be called directly"},
		{"call", imp + "execFile.call(null, 'yq');", "execFile must be called directly"},
		{"apply", imp + "execFileSync.apply(null, ['yq']);", "execFileSync must be called directly"},
		{"optional call", imp + "execFile?.('yq');", "execFile must be called directly"},
		{"passed along", imp + "[1].map(execFile);", "execFile must be called directly"},
		{"redeclared", imp + "function execFile(process.execPath) {}", "redeclares"},
		{"execSync with node", "import { execSync } from 'node:child_process';\nexecSync(process.execPath);", "child_process.execSync is not in the launch allow-list"},
		{"exec with node", "import { exec } from 'node:child_process';\nexec(process.execPath, () => {});", "child_process.exec is not in the launch allow-list"},
		{"fork", "import { fork } from 'node:child_process';\nfork(process.execPath);", "child_process.fork is not in the launch allow-list"},
		{"unknown child_process export", "import { execFile, spawnX } from 'node:child_process';\nspawnX(process.execPath);", "child_process.spawnX is not in the launch allow-list"},
		{"spawnSync with shell true", "import { spawnSync } from 'node:child_process';\nspawnSync(process.execPath, ['-v'], { shell: true });", `option "shell"`},
		{"spawnSync with shell and no args", "import { spawnSync } from 'node:child_process';\nspawnSync(process.execPath, { shell: true });", `option "shell"`},
		{"spawn with quoted shell key", "import { spawn } from 'node:child_process';\nspawn(process.execPath, [], { 'shell': '/bin/sh' });", `option "shell"`},
		{"execFile with shell after other keys", imp + "execFile(process.execPath, [a], { timeout: 1, env: { A: 1 }, shell: true }, () => {});", `option "shell"`},
		{"execFileSync with argv0", imp + "execFileSync(process.execPath, [], { argv0: 'yq' });", `option "argv0"`},
		{"execFile with an unknown option", imp + "execFile(process.execPath, [], { notAnOption: 1 });", `option "notAnOption"`},
		{"options in a variable", imp + "execFileSync(process.execPath, [a], opts);", "cannot be read statically"},
		{"options from a call", imp + "execFileSync(process.execPath, [a], make());", "cannot be read statically"},
		{"options spread", imp + "execFileSync(process.execPath, [a], { ...opts });", "cannot be read statically"},
		{"options computed key", imp + "execFileSync(process.execPath, [a], { ['sh' + 'ell']: true });", "computed or spread"},
		{"options shorthand", imp + "const shell = true; execFileSync(process.execPath, [a], { shell });", "not `name: value`"},
		{"args spread", imp + "execFileSync(process.execPath, ...rest);", "cannot be read statically"},
		{"callback on a sync API", imp + "execFileSync(process.execPath, [], () => {});", "cannot be read statically"},
		{"unclosed call", imp + "execFile(process.execPath, [", "not closed"},
		{"namespace import", "import * as cp from 'node:child_process';\ncp.execFileSync('yq');", "not a namespace, default"},
		{"default import", "import cp from 'node:child_process';\ncp.execFileSync('yq');", "not a namespace, default"},
		{"default and named import", "import cp, { execFile } from 'child_process';", "not a namespace, default"},
		{"side-effect import", "import 'node:child_process';", "side-effect import"},
		{"aliased import", "import { execFileSync as run } from 'node:child_process';\nrun('yq');", "aliased or renamed"},
		{"require", "const { execFileSync } = require('child_process');", "require can load"},
		{"createRequire", "import { createRequire } from 'node:module';\ncreateRequire(import.meta.url)('child_process');", "not in the allow-list"},
		{"dynamic import", "const cp = await import('node:child_process');", "dynamic import()"},
		{"dynamic import of a computed name", "await import(name);", "dynamic import()"},
		{"re-export", "export { execFile } from 'node:child_process';", "re-export"},
		{"export star", "export * from 'node:child_process';", "re-export"},
		{"re-export without export keyword", "x\nfrom 'node:child_process';", "outside an import statement"},
		{"concatenated specifier", "process.getBuiltinModule('child_' + 'process').execFileSync('yq');", "getBuiltinModule"},
		{"process indexed", "process['getBuiltin' + 'Module']('child_' + 'process');", "process[...]"},
		{"binding", "process.binding('spawn_sync');", "binding"},
		{"eval", "eval(\"require('child_process')\");", "eval"},
		{"Function", "new Function('return 1')();", "Function"},
		{"literal naming the module", "const m = 'node:child_process';", "mentions child_process"},
		{"template naming the module", "const m = `child_process`;", "mentions child_process"},
		{"module outside the allow-list", "import { Worker } from 'node:worker_threads';", "not in the allow-list"},
		{"vm", "import vm from 'node:vm';", "not in the allow-list"},
		{"import from a package", "import yaml from 'yaml';", "not in the allow-list"},
		{"import from a nested path", "import x from './sub/x.mjs';", "not in the allow-list"},
		{"import of a non-script sibling", "import x from './x.sh';", "not in the allow-list"},
		{"unterminated string", "const a = 'x", "cannot read the script"},
		{"unterminated template", "const a = `x", "cannot read the script"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			problems := scriptsExecProblems("fixture.mjs", tc.src)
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
