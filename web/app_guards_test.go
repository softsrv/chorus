package web

import (
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The family app (web/app) runs under the same strict CSP as the test client,
// so it keeps the same rules: no inline script or style, API data inserted as
// text only, flat acyclic ES modules, and every file readable whole.

func readApp(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(App(false), name)
	if err != nil {
		t.Fatalf("read app/%s: %v", name, err)
	}
	return string(data)
}

// servedAsJS reports whether the router's file server (http.FileServerFS
// under /js/) would serve name as JavaScript: it sets Content-Type from
// mime.TypeByExtension of the extension, so this asks the same table rather
// than keeping its own extension list (.js and .mjs today). A name with no
// known type is sniffed, and sniffing never yields JavaScript.
func servedAsJS(name string) bool {
	mt, _, err := mime.ParseMediaType(mime.TypeByExtension(path.Ext(name)))
	return err == nil && (mt == "text/javascript" || mt == "application/javascript")
}

// appJSFiles reads every file under js/ in fsys that the app serves as
// JavaScript, nested directories included (the router serves all of /js/),
// keyed by its path from the root.
func appJSFiles(fsys fs.FS) (map[string]string, error) {
	out := map[string]string{}
	err := fs.WalkDir(fsys, "js", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !servedAsJS(name) {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		out[name] = string(data)
		return nil
	})
	return out, err
}

// appJS is every family-app module under web/app/js, nested ones included.
func appJS(t *testing.T) map[string]string {
	t.Helper()
	out, err := appJSFiles(App(false))
	if err != nil || len(out) == 0 {
		t.Fatalf("list app/js/** served as JavaScript: %v (%d files)", err, len(out))
	}
	if _, ok := out["js/app.js"]; !ok {
		t.Fatal("app/js/app.js missing")
	}
	return out
}

// inlineHandler matches an inline event handler attribute in markup.
var inlineHandler = regexp.MustCompile(`(?i)<[^>]+\son[a-z]+\s*=`)

func TestApp_NoInlineMarkupStylesOrScripts(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		if !inlineHandler.MatchString(`<button onclick="go()">`) {
			t.Error("expected detector to match an inline handler")
		}
		if inlineHandler.MatchString(`<button class="btn">`) {
			t.Error("expected detector to pass a plain element")
		}
	})
	for name, src := range appJS(t) {
		if m := inlineMarkup.FindString(src); m != "" {
			t.Errorf("app/%s contains forbidden markup insertion %q", name, m)
		}
		if strings.Contains(src, "document.write") {
			t.Errorf("app/%s uses document.write", name)
		}
	}
	html := readApp(t, "index.html")
	for _, re := range []*regexp.Regexp{inlineMarkup, inlineScript, inlineHandler} {
		if m := re.FindString(html); m != "" {
			t.Errorf("app/index.html contains forbidden inline markup %q", m)
		}
	}
	for _, m := range scriptSrc.FindAllStringSubmatch(html, -1) {
		if !strings.HasPrefix(m[1], "/js/") {
			t.Errorf("app/index.html loads script %q; the app loads only its own /js/ scripts", m[1])
		}
	}
}

// assetRef matches every same-origin, root-relative reference in index.html.
var assetRef = regexp.MustCompile(`(?:href|src)="/([^/"#?][^"#?]*)"`)

func TestApp_ReferencedAssetsExist(t *testing.T) {
	html := readApp(t, "index.html")
	refs := assetRef.FindAllStringSubmatch(html, -1)
	if len(refs) < 3 {
		t.Fatalf("expected index.html to reference its stylesheet, script and fonts; found %d refs", len(refs))
	}
	for _, m := range refs {
		if _, err := fs.Stat(App(false), m[1]); err != nil {
			t.Errorf("index.html references /%s, which is not in web/app: %v", m[1], err)
		}
		if !servedAtRoot(m[1]) {
			t.Errorf("index.html references /%s, which no web.AppAssetPaths pattern serves", m[1])
		}
	}
	css := readApp(t, "css/app.css")
	for _, m := range regexp.MustCompile(`url\("\.\./([^"]+)"\)`).FindAllStringSubmatch(css, -1) {
		if _, err := fs.Stat(App(false), m[1]); err != nil {
			t.Errorf("app.css references ../%s, which is not in web/app: %v", m[1], err)
		}
	}
}

// servedAtRoot reports whether a web/app file is under one of the router's
// AppAssetPaths patterns.
func servedAtRoot(name string) bool {
	for _, p := range AppAssetPaths {
		if p == "/"+name || (strings.HasSuffix(p, "/") && strings.HasPrefix("/"+name, p)) {
			return true
		}
	}
	return false
}

// TestApp_AssetPathsCoverApp: the router serves every top-level file and
// directory of web/app (index.html has its own routes), and nothing else.
func TestApp_AssetPathsCoverApp(t *testing.T) {
	entries, err := fs.ReadDir(App(false), ".")
	if err != nil {
		t.Fatalf("read web/app: %v", err)
	}
	want := map[string]bool{}
	for _, e := range entries {
		switch {
		case e.Name() == "index.html":
		case e.IsDir():
			want["/"+e.Name()+"/"] = true
		default:
			want["/"+e.Name()] = true
		}
	}
	got := map[string]bool{}
	for _, p := range AppAssetPaths {
		got[p] = true
		if !want[p] {
			t.Errorf("web.AppAssetPaths has %q, which is not a top-level entry of web/app", p)
		}
	}
	for p := range want {
		if !got[p] {
			t.Errorf("web/app has %q, which web.AppAssetPaths does not serve", p)
		}
	}
}

// storageWrite matches a localStorage or sessionStorage write and its key.
var storageWrite = regexp.MustCompile(`(localStorage|sessionStorage)\.setItem\(\s*([A-Za-z_]+|'[^']*')`)

// TestApp_PinsNeverPersisted: the only things the app writes to browser
// storage is the refresh token; PINs stay in memory and avatars come from the
// member's profile.
func TestApp_PinsNeverPersisted(t *testing.T) {
	allowed := map[string]bool{"REFRESH_KEY": true}
	for name, src := range appJS(t) {
		for _, m := range storageWrite.FindAllStringSubmatch(src, -1) {
			if !allowed[m[2]] {
				t.Errorf("app/%s writes %s key %s; only REFRESH_KEY may be stored", name, m[1], m[2])
			}
		}
		if strings.Contains(src, "document.cookie") {
			t.Errorf("app/%s touches document.cookie", name)
		}
	}
}

func TestApp_FilesUnderSizeBar(t *testing.T) {
	files := appJS(t)
	files["css/app.css"] = readApp(t, "css/app.css")
	files["index.html"] = readApp(t, "index.html")
	for name, src := range files {
		if n := lineCount(src); n >= maxClientFileLines {
			t.Errorf("web/app/%s has %d lines; keep each app file under %d", name, n, maxClientFileLines)
		}
	}
}

// hashRouteLiterals returns the string and template-opening literals in src
// whose text starts with "#/": a hash route written by hand. Comments and
// regexes never match. Known gap: browserCatchTokens emits no token for
// template text after a ${...}, so `${x}#/y` is not seen.
func hashRouteLiterals(src string) []string {
	var found []string
	for _, tok := range browserCatchTokens(src) {
		if tok.kind != "literal" {
			continue
		}
		// A template's opening token spans only its backtick, so read on from
		// the token's start rather than to its end.
		text := src[tok.start:]
		if strings.ContainsRune("'\"`", rune(text[0])) {
			text = text[1:]
		}
		if strings.HasPrefix(text, "#/") {
			found = append(found, strings.SplitN(src[tok.start:], "\n", 2)[0])
		}
	}
	return found
}

// hashRouteViolations lists the files other than js/nav.js, which owns the
// hash routes, that write one as a literal.
func hashRouteViolations(files map[string]string) []string {
	var problems []string
	for name, src := range files {
		if name == "js/nav.js" {
			continue
		}
		for _, lit := range hashRouteLiterals(src) {
			problems = append(problems, "app/"+name+" writes the hash route literal "+lit+"; build it from js/nav.js (ROUTES, memberRoute, grownupsRoute)")
		}
	}
	sort.Strings(problems)
	return problems
}

// TestApp_HashRoutesOwnedByNav: js/nav.js is the one owner of the family app's
// hash routes; every other module builds its links and redirects from it.
func TestApp_HashRoutesOwnedByNav(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		for name, src := range map[string]string{
			"single-quoted": "go('#/x');",
			"double-quoted": `go("#/x");`,
			"template":      "go(`#/m/${id}`);",
		} {
			if got := hashRouteLiterals(src); len(got) != 1 {
				t.Errorf("%s: expected 1 hit in %q, got %v", name, src, got)
			}
		}
		for name, src := range map[string]string{
			"line comment":  "// go('#/x')\nconst a = 1;",
			"block comment": "/* go(\"#/x\") */ const a = 1;",
			"plain string":  "const a = 'home';",
			"route regex":   "const p = h.replace(/^#\\/?/, '');",
		} {
			if got := hashRouteLiterals(src); len(got) != 0 {
				t.Errorf("%s: expected no hit in %q, got %v", name, src, got)
			}
		}
		const lit = "go('#/x');"
		if got := hashRouteViolations(map[string]string{"js/nav.js": lit}); len(got) != 0 {
			t.Errorf("js/nav.js must be exempt, got %v", got)
		}
		if got := hashRouteViolations(map[string]string{"js/nav.js": lit, "js/other.js": lit}); len(got) != 1 {
			t.Errorf("expected exactly js/other.js to fail, got %v", got)
		}
	})
	t.Run("discovery reaches nested modules", func(t *testing.T) {
		dir := t.TempDir()
		for name, src := range map[string]string{
			"js/app.js":            "import { ROUTES } from './nav.js';",
			"js/nav.js":            "export const ROUTES = { home: '#/home' };",
			"js/views/picker.js":   "go('#/home');",
			"js/views/nav.js":      "go('#/home');",
			"js/views/deep/x.js":   "go(`#/m/${id}`);",
			"js/views/deep/y.mjs":  "go('#/home');",
			"js/top.mjs":           "go(\"#/home\");",
			"js/views/notes.txt":   "go('#/home');",
			"js/views/data.json":   `{"to": "#/home"}`,
			"js/views/comment.js":  "// go('#/home')",
			"jsx/outside/other.js": "go('#/home');",
		} {
			p := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		files, err := appJSFiles(os.DirFS(dir))
		if err != nil {
			t.Fatalf("appJSFiles: %v", err)
		}
		got := hashRouteViolations(files)
		want := []string{"app/js/top.mjs ", "app/js/views/deep/x.js ", "app/js/views/deep/y.mjs ", "app/js/views/nav.js ", "app/js/views/picker.js "}
		if len(got) != len(want) {
			t.Fatalf("expected %d violations, got %v", len(want), got)
		}
		for i, prefix := range want {
			if !strings.HasPrefix(got[i], prefix) {
				t.Errorf("violation %d = %q; want it to name %s", i, got[i], strings.TrimSpace(prefix))
			}
		}
	})
	for _, p := range hashRouteViolations(appJS(t)) {
		t.Error(p)
	}
}

// TestApp_ImportGraph: modules import only siblings that exist, the graph has
// no cycle, nothing imports the entry module app.js, and no module exports a
// mutable binding (state lives in store.js's object).
func TestApp_ImportGraph(t *testing.T) {
	// The graph is keyed by base name and importFrom matches only './x.js'
	// siblings, so it reads the flat top-level modules; nested files would
	// collide by base name. The mutable-export rule reads every module.
	all := appJS(t)
	files := map[string]string{}
	for name, src := range all {
		if path.Dir(name) == "js" {
			files[name] = src
		}
	}
	g := importGraph(files)
	names := make([]string, 0, len(g))
	for name := range g {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, dep := range g[name] {
			if _, ok := g[dep]; !ok {
				t.Errorf("app/js/%s imports ./%s, which does not exist", name, dep)
			}
			if dep == "app.js" {
				t.Errorf("app/js/%s imports app.js; only the page loads the entry module", name)
			}
		}
	}
	if cycle := importCycle(g); cycle != nil {
		t.Errorf("app/js import cycle: %s", strings.Join(cycle, " → "))
	}
	for name, src := range all {
		if m := exportLet.FindString(src); m != "" {
			t.Errorf("app/%s exports a mutable binding %q", name, strings.TrimSpace(m))
		}
	}
}
