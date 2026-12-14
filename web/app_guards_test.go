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
	"testing/fstest"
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

// servedJSFiles reads every file under root in fsys that the file server
// would serve as JavaScript (by MIME type, so .mjs counts and .json, .css and
// .txt do not), at any depth, keyed by its full path from the fs root. It is
// the walk the migrated guards share (API fields, form limits, routes, hash
// routes and the client-JS map); starViolationsInFS still walks separately,
// with the same MIME predicate and its own exact-path exclusions (CL-127).
func servedJSFiles(fsys fs.FS, root string) (map[string]string, error) {
	out := map[string]string{}
	err := fs.WalkDir(fsys, root, func(name string, d fs.DirEntry, err error) error {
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
	out, err := servedJSFiles(App(false), "js")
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

func lineCount(src string) int {
	return strings.Count(strings.TrimSuffix(src, "\n"), "\n") + 1
}

func TestApp_FilesUnderSizeBar(t *testing.T) {
	const maxAppMarkupStyleLines = 1000
	for _, name := range []string{"css/app.css", "index.html"} {
		if n := lineCount(readApp(t, name)); n >= maxAppMarkupStyleLines {
			t.Errorf("web/app/%s has %d lines; keep each app file under %d", name, n, maxAppMarkupStyleLines)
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
		files, err := servedJSFiles(os.DirFS(dir), "js")
		if err != nil {
			t.Fatalf("servedJSFiles: %v", err)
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

// Star values are scaled by the server (member_stars on each quest) and the
// browser only displays them. These patterns find a shipped JS file working a
// scaled value out itself: any use of a percent other than comparing
// points_percent with exactly 0 (does this member earn stars at all), or a
// division by 100 (the percent-then-round step). The comparison's whole
// operand is captured, with any arithmetic after it, so 0.5, 0x1 or 0 + 1 is
// not the allowed zero.
var (
	jsLineComment   = regexp.MustCompile(`(?m)(^|\s)//.*$`)
	jsBlockComment  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	percentUse      = regexp.MustCompile(`(?i)\w*percent\w*(\s*[!=]==\s*[\w.]+(\s*[-+*/%])?)?`)
	percentCompare0 = regexp.MustCompile(`^points_percent\s*[!=]==\s*0$`)
	divideByHundred = regexp.MustCompile(`/\s*100\b`)
)

// starFormulaViolations lists each place src does star arithmetic.
func starFormulaViolations(src string) []string {
	src = jsBlockComment.ReplaceAllString(src, " ")
	src = jsLineComment.ReplaceAllString(src, " ")
	var out []string
	for _, m := range percentUse.FindAllString(src, -1) {
		if !percentCompare0.MatchString(m) {
			out = append(out, m)
		}
	}
	out = append(out, divideByHundred.FindAllString(src, -1)...)
	return out
}

// servedAsJS reports whether the file server would serve name as JavaScript.
// http.FileServerFS picks the Content-Type with mime.TypeByExtension, so this
// asks the same lookup instead of keeping its own extension list (.js, .mjs,
// and whatever else the lookup maps to JavaScript all count).
func servedAsJS(name string) bool {
	mediaType, _, err := mime.ParseMediaType(mime.TypeByExtension(path.Ext(name)))
	if err != nil {
		return false
	}
	switch mediaType {
	case "text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript":
		return true
	}
	return false
}

// starScanSkips are the served JavaScript files the star guard does not read,
// by exact path within their served filesystem, each with why. Nothing else is
// skipped: a new file of the same name elsewhere is still scanned.
var starScanSkips = map[string]string{
	// Generated from Go: API_FIELDS names points_percent as a wire key.
	"js/contract.gen.js": "generated contract",
	// Vendored DaisyUI Tailwind plugins (make daisyui-install), read by the
	// CSS build; their CSS strings hold "<percentage>" and calc(... / 100).
	"css/daisyui.mjs":       "vendored DaisyUI plugin",
	"css/daisyui-theme.mjs": "vendored DaisyUI plugin",
}

// starViolationsInFS scans every file fsys serves as JavaScript, at any depth
// (the routes serve nested assets, so a module under js/quests/ ships too),
// except starScanSkips, and returns each file's violations.
func starViolationsInFS(fsys fs.FS) (scanned int, found map[string][]string, err error) {
	found = map[string][]string{}
	err = fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, skip := starScanSkips[name]; d.IsDir() || skip || !servedAsJS(name) {
			return nil
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		scanned++
		if v := starFormulaViolations(string(data)); len(v) != 0 {
			found[name] = v
		}
		return nil
	})
	return scanned, found, err
}

// TestShippedJS_NoStarArithmetic: no JS file the site ships (the family app
// and the test client) scales stars; Go owns the rule.
func TestShippedJS_NoStarArithmetic(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		planted := []string{
			"export const ageStars = (points, member) => Math.floor((points * member.points_percent + 50) / 100);",
			"const p = member.points_percent;",
			"const stars = Math.round(points * percent / 100);",
			"const s = Math.floor((points + 50) / 100);",
			"member.points_percent > 0",
			"member.points_percent !== 0 && member.points_percent * 2",
			"const n = points_percent ?? 100;",
			"if (member.points_percent === 0.5) return;",
			"if (member.points_percent !== 0x1) return;",
			"if (member.points_percent === 00) return;",
			"if (member.points_percent === 0 + 1) return;",
			"if (member.points_percent === 1) return;",
		}
		for _, src := range planted {
			if len(starFormulaViolations(src)) == 0 {
				t.Errorf("detector missed %q", src)
			}
		}
	})
	t.Run("detector passes the allowed forms", func(t *testing.T) {
		allowed := []string{
			"return member?.points_percent !== 0;",
			"if (m.points_percent === 0) return;",
			"if (m.points_percent===0&&x) return;",
			"// points_percent / 100 explained in a comment\nconst x = 1;",
			"/* percent: points * percent / 100 */ const y = 2;",
			"bar.style.width = `${Math.round((pts / r.cost) * 100)}%`;",
		}
		for _, src := range allowed {
			if v := starFormulaViolations(src); len(v) != 0 {
				t.Errorf("detector flagged %q: %v", src, v)
			}
		}
	})
	t.Run("scan reaches nested modules", func(t *testing.T) {
		fsys := fstest.MapFS{
			"js/app.js":           {Data: []byte("import { ageStars } from './quests/stars.js';\n")},
			"js/quests/stars.js":  {Data: []byte("export const ageStars = (points, member) => Math.floor((points * member.points_percent + 50) / 100);\n")},
			"deep/a/b/c.js":       {Data: []byte("const p = member.points_percent;\n")},
			"js/contract.gen.js":  {Data: []byte("export const F = { points_percent: 'points_percent' };\n")},
			"js/quests/rank.mjs":  {Data: []byte("export const scaled = (p, m) => Math.round(p * m.points_percent / 100);\n")},
			"js/notes.txt":        {Data: []byte("points * percent / 100")},
			"js/quests/data.json": {Data: []byte(`{"f": "points * member.points_percent / 100"}`)},
			"css/site.css":        {Data: []byte(".bar { width: calc(100% / 100); }")},
			"css/daisyui.mjs":     {Data: []byte(`var o = { syntax: '"<percentage>"', w: "calc(var(--v) / 100)" };`)},
			"js/daisyui.mjs":      {Data: []byte("const s = points * member.points_percent / 100;\n")},
		}
		scanned, found, err := starViolationsInFS(fsys)
		if err != nil {
			t.Fatalf("scan: %v", err)
		}
		if scanned != 5 {
			t.Errorf("scanned %d files, want 5 (every file served as JavaScript but the exact-path skips)", scanned)
		}
		for _, name := range []string{"js/quests/stars.js", "deep/a/b/c.js", "js/quests/rank.mjs", "js/daisyui.mjs"} {
			if len(found[name]) == 0 {
				t.Errorf("scan missed %s", name)
			}
		}
		for _, name := range []string{"js/app.js", "js/contract.gen.js", "js/notes.txt", "js/quests/data.json", "css/site.css", "css/daisyui.mjs"} {
			if v, ok := found[name]; ok {
				t.Errorf("scan flagged %s: %v", name, v)
			}
		}
	})
	t.Run("served-as-JavaScript follows the server's MIME lookup", func(t *testing.T) {
		for name, want := range map[string]bool{
			"js/a.js": true, "js/q/b.mjs": true, "js/C.JS": true,
			"js/d.json": false, "css/e.css": false, "f.html": false, "js/g.txt": false, "js/noext": false,
		} {
			if got := servedAsJS(name); got != want {
				t.Errorf("servedAsJS(%q) = %v, want %v (mime %q)", name, got, want, mime.TypeByExtension(path.Ext(name)))
			}
		}
	})
	for site, fsys := range map[string]fs.FS{"app": App(false), "static": Static(false)} {
		scanned, found, err := starViolationsInFS(fsys)
		if err != nil || scanned == 0 {
			t.Fatalf("scan %s for files served as JavaScript: %v (%d files)", site, err, scanned)
		}
		names := make([]string, 0, len(found))
		for name := range found {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			t.Errorf("%s/%s does star arithmetic %q; stars come from the quest's member_stars", site, name, found[name])
		}
	}
}

// TestServedJSFiles: the shared walk returns every file the server would serve
// as JavaScript under the given root, at any depth, keyed by its full path.
func TestServedJSFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"js/app.js":           {Data: []byte("a")},
		"js/deep/er/x.mjs":    {Data: []byte("b")},
		"js/data.json":        {Data: []byte("{}")},
		"js/notes.txt":        {Data: []byte("n")},
		"js/noext":            {Data: []byte("n")},
		"js/style.css":        {Data: []byte("c")},
		"css/theme.mjs":       {Data: []byte("t")},
		"css/nested/more.js":  {Data: []byte("m")},
		"css/nested/skip.css": {Data: []byte("s")},
	}
	for _, tc := range []struct {
		root string
		want map[string]string
	}{
		{"js", map[string]string{"js/app.js": "a", "js/deep/er/x.mjs": "b"}},
		{"css", map[string]string{"css/theme.mjs": "t", "css/nested/more.js": "m"}},
	} {
		got, err := servedJSFiles(fsys, tc.root)
		if err != nil {
			t.Fatalf("servedJSFiles(%q): %v", tc.root, err)
		}
		if len(got) != len(tc.want) {
			t.Errorf("servedJSFiles(%q) = %v, want %v", tc.root, got, tc.want)
		}
		for name, src := range tc.want {
			if got[name] != src {
				t.Errorf("servedJSFiles(%q)[%q] = %q, want %q", tc.root, name, got[name], src)
			}
		}
	}
}
