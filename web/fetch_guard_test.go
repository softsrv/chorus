package web

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// Only each client's own js/api.js may reach the network. Every other file a
// client serves as JavaScript (any depth, .mjs included, picked by the shared
// servedJSFiles walk) is checked for three source forms of the network
// primitives: an identifier token (a bare call, a window/globalThis/self
// property, a reference), a quoted string whose whole content is the name
// (globalThis['fetch']) and a backtick template with no substitution whose
// whole content is the name (globalThis[`fetch`]). It is a token check, not a
// JS parser: escaped spellings, keys built at run time, eval, new Function and
// dynamic import() are outside it, and a regex the tokenizer mistakes for
// division can hide a later token.

const browserAPIFile = "js/api.js"

var browserNetworkNames = []string{"fetch", "XMLHttpRequest", "sendBeacon"}

// browserFetchProblems reports each network-primitive form in one file's
// source as "line:column: message".
func browserFetchProblems(src string) []string {
	var problems []string
	tokens := browserCatchTokens(src)
	report := func(start int, form, name string) {
		line, col := browserCatchLocation(src[:start])
		problems = append(problems, fmt.Sprintf("%d:%d: %s %s", line, col, form, name))
	}
	for i, tok := range tokens {
		text := src[tok.start:tok.end]
		switch {
		case tok.kind == text && slices.Contains(browserNetworkNames, text):
			report(tok.start, "identifier", text)
		case tok.kind == "literal" && len(text) >= 2 && (text[0] == '\'' || text[0] == '"'):
			if name := text[1 : len(text)-1]; slices.Contains(browserNetworkNames, name) {
				report(tok.start, "string", name)
			}
		case tok.kind == "literal" && text == "`" && i+1 < len(tokens):
			next := tokens[i+1]
			if next.kind != "literal" || src[next.start:next.end] != "`" {
				continue
			}
			if name := src[tok.end:next.start]; slices.Contains(browserNetworkNames, name) {
				report(tok.start, "template", name)
			}
		}
	}
	return problems
}

// fetchProblemsInFS scans every file the tree serves as JavaScript, except
// the tree's own js/api.js. A nested api.js is not exempt.
func fetchProblemsInFS(fsys fs.FS, tree string) ([]string, error) {
	files, err := servedJSFiles(fsys, ".")
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range files {
			if !yield(n) {
				return
			}
		}
	}) {
		if name == browserAPIFile {
			continue
		}
		for _, p := range browserFetchProblems(files[name]) {
			problems = append(problems, tree+"/"+name+":"+p)
		}
	}
	return problems, nil
}

// apiFileProblem says why a tree's exempt js/api.js is not a live exemption:
// it is missing, or does not hold exactly one fetch call.
func apiFileProblem(fsys fs.FS, tree string) string {
	data, err := fs.ReadFile(fsys, browserAPIFile)
	if err != nil {
		return fmt.Sprintf("%s/%s: exempt file unreadable: %v", tree, browserAPIFile, err)
	}
	src := string(data)
	calls := 0
	tokens := browserCatchTokens(src)
	for i, tok := range tokens {
		if tok.kind == "fetch" && i+1 < len(tokens) && tokens[i+1].kind == "(" {
			calls++
		}
	}
	if calls != 1 {
		return fmt.Sprintf("%s/%s: holds %d fetch calls, want exactly 1", tree, browserAPIFile, calls)
	}
	return ""
}

func TestBrowserFetchOnlyInAPI(t *testing.T) {
	for tree, fsys := range map[string]fs.FS{"app": App(false), "static": Static(false)} {
		problems, err := fetchProblemsInFS(fsys, tree)
		if err != nil {
			t.Fatalf("%s: %v", tree, err)
		}
		for _, p := range problems {
			t.Errorf("only %s/%s may use the network: %s", tree, browserAPIFile, p)
		}
		if p := apiFileProblem(fsys, tree); p != "" {
			t.Error(p)
		}
	}
}

func TestBrowserFetchDetector(t *testing.T) {
	fires := map[string]string{
		"bare call":           "fetch(url);",
		"window property":     "window.fetch(url);",
		"globalThis property": "globalThis.fetch(url);",
		"self property":       "self.fetch(url);",
		"reference":           "const f = fetch;",
		"single-quoted key":   "globalThis['fetch'](url);",
		"double-quoted key":   `window?.["fetch"](url);`,
		"template key":        "globalThis[`fetch`](url);",
		"xhr":                 "const x = new XMLHttpRequest();",
		"xhr key":             "window['XMLHttpRequest'];",
		"beacon":              "navigator.sendBeacon(u, d);",
		"beacon template":     "navigator[`sendBeacon`](u);",
		"in substitution":     "const s = `got ${fetch(u)}`;",
		"after a comment":     "// fetch\nfetch(u);",
	}
	for name, src := range fires {
		if got := browserFetchProblems(src); len(got) != 1 {
			t.Errorf("%s: %q gave %v, want one problem", name, src, got)
		}
	}
	passes := map[string]string{
		"line comment":         "// fetch(u)\n",
		"block comment":        "/* XMLHttpRequest sendBeacon */",
		"string sentence":      "const s = 'we fetch it';",
		"double-quoted prose":  `const t = "fetch me";`,
		"template prose":       "const s = `we fetch it`;",
		"template then subst":  "const s = `fetch ${x}`;",
		"longer name":          "fetchMembers(); const sendBeaconLater = 1;",
		"longer string":        "const s = 'fetchMembers';",
		"empty template":       "const s = ``;",
		"template with spaces": "const s = ` fetch `;",
	}
	for name, src := range passes {
		if got := browserFetchProblems(src); len(got) != 0 {
			t.Errorf("%s: %q gave %v, want none", name, src, got)
		}
	}
	t.Run("location", func(t *testing.T) {
		got := browserFetchProblems("a();\n  globalThis['fetch'](u);\n")
		want := []string{"2:14: string fetch"}
		if !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})
}

func TestBrowserFetchScan(t *testing.T) {
	src := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	fsys := fstest.MapFS{
		"js/api.js":              src("export const x = await fetch(u);"),
		"js/grownups.js":         src("fetch(u);"),
		"js/q/api.js":            src("fetch(u);"),
		"js/deep/er/mod.mjs":     src("globalThis[`fetch`](u);"),
		"css/vendor.mjs":         src("new XMLHttpRequest();"),
		"js/clean.js":            src("const fetchMembers = 1;"),
		"js/data.json":           src("fetch"),
		"js/notes.txt":           src("fetch(u)"),
		"js/contract.gen.js":     src("export const A = {};"),
		"index.html":             src("<script>fetch(u)</script>"),
		"js/deep/er/comment.mjs": src("// fetch(u)\n"),
	}
	got, err := fetchProblemsInFS(fsys, "t")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"t/css/vendor.mjs:1:5: identifier XMLHttpRequest",
		"t/js/deep/er/mod.mjs:1:12: template fetch",
		"t/js/grownups.js:1:1: identifier fetch",
		"t/js/q/api.js:1:1: identifier fetch",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestBrowserFetchExemptionIsLive(t *testing.T) {
	src := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	cases := []struct {
		name string
		fsys fs.FS
		want string // substring of the problem; "" means none
	}{
		{"one call", fstest.MapFS{"js/api.js": src("res = await fetch(u, {});")}, ""},
		{"renamed", fstest.MapFS{"js/client.js": src("fetch(u);")}, "exempt file unreadable"},
		{"call removed", fstest.MapFS{"js/api.js": src("export const x = 1; // fetch")}, "holds 0 fetch calls"},
		{"reference only", fstest.MapFS{"js/api.js": src("const f = fetch;")}, "holds 0 fetch calls"},
		{"two calls", fstest.MapFS{"js/api.js": src("fetch(a); fetch(b);")}, "holds 2 fetch calls"},
		{"nested copy does not count", fstest.MapFS{"js/q/api.js": src("fetch(u);")}, "exempt file unreadable"},
	}
	for _, tc := range cases {
		got := apiFileProblem(tc.fsys, "t")
		if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
