package web

import (
	"io/fs"
	"mime"
	"path"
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

func appJS(t *testing.T) map[string]string {
	t.Helper()
	names, err := fs.Glob(App(false), "js/*.js")
	if err != nil || len(names) == 0 {
		t.Fatalf("list app/js/*.js: %v (%d files)", err, len(names))
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[name] = readApp(t, name)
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

// TestApp_ImportGraph: modules import only siblings that exist, the graph has
// no cycle, nothing imports the entry module app.js, and no module exports a
// mutable binding (state lives in store.js's object).
func TestApp_ImportGraph(t *testing.T) {
	files := appJS(t)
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
	for name, src := range files {
		if m := exportLet.FindString(src); m != "" {
			t.Errorf("app/%s exports a mutable binding %q", path.Base(name), strings.TrimSpace(m))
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
