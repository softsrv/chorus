package web

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func readStatic(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(Static(false), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// clientJS is every js/*.js file the page can load, by name.
func clientJS(t *testing.T) map[string]string {
	t.Helper()
	names, err := fs.Glob(Static(false), "js/*.js")
	if err != nil || len(names) == 0 {
		t.Fatalf("list js/*.js: %v (%d files)", err, len(names))
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[name] = readStatic(t, name)
	}
	if _, ok := out["js/app.js"]; !ok {
		t.Fatal("js/app.js missing from the client files")
	}
	return out
}

// allClientJS is all client JS concatenated in name order, for checks that
// look for a string wherever in the client it now lives.
func allClientJS(t *testing.T) string {
	t.Helper()
	files := clientJS(t)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(files[name])
		b.WriteString("\n")
	}
	return b.String()
}

// removedClientFeatures are the login-member, invite and chore surfaces the
// single-login, quests-replace-chores change retires from the web client.
var removedClientFeatures = []string{
	"/invites", "/members", "/chores", "Create invite code", "Make admin",
	"Make member", "membersTab", "membersFor", "choresTab", "Add chore",
	"'Chores'", "Join with invite code", "XXXX-XXXX-XXXX", "/completion", "Reopen",
}

func findRemoved(src string) []string {
	var hits []string
	for _, tok := range removedClientFeatures {
		if strings.Contains(src, tok) {
			hits = append(hits, tok)
		}
	}
	return hits
}

func TestClientJS_NoLoginMembersInvitesOrChores(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		if len(findRemoved("await api('GET', `/households/${h.id}/members`);")) == 0 {
			t.Fatal("expected the detector to flag a /members call")
		}
	})
	for name, src := range clientJS(t) {
		if hits := findRemoved(src); len(hits) > 0 {
			t.Errorf("%s still contains retired client features: %v", name, hits)
		}
	}
	app := allClientJS(t)
	if !strings.Contains(readStatic(t, "js/state.js"), "tab: 'quests',") {
		t.Error("expected the default household tab to be 'quests'")
	}
	if !strings.Contains(app, "['quests', 'Quests']") || !strings.Contains(app, "['family', 'Family']") {
		t.Error("expected the Quests and Family tabs")
	}
}

// inlineMarkup matches the shapes the strict CSP forbids or that would insert
// API data as markup: innerHTML/outerHTML/insertAdjacentHTML assignments,
// style= attributes and setAttribute('style', ...).
var inlineMarkup = regexp.MustCompile(`\.(innerHTML|outerHTML)\s*=|insertAdjacentHTML|style=|setAttribute\(\s*['"]style['"]`)

// inlineScript matches a <script> element without a src attribute.
var inlineScript = regexp.MustCompile(`<script(?:\s+(?:type|nonce)="[^"]*")*\s*>`)

// scriptSrc matches <script> tags with a src attribute.
var scriptSrc = regexp.MustCompile(`<script\b[^>]*\s+src="([^"]+)"`)

const gisScriptURL = "https://accounts.google.com/gsi/client"

func isAllowedScriptSrc(src string) bool {
	if src == gisScriptURL {
		return true
	}
	if strings.HasPrefix(src, "//") || strings.Contains(src, "://") {
		return false
	}
	return true
}

func TestClient_NoInlineMarkupStylesOrScripts(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		for _, bad := range []string{"$x.innerHTML = res.name;", `el('div', { style: 'x' }); '<div style="color:red">'`, "n.setAttribute('style', 'x')"} {
			if !inlineMarkup.MatchString(bad) {
				t.Errorf("expected detector to match %q", bad)
			}
		}
		if !inlineScript.MatchString("<script>alert(1)</script>") {
			t.Error("expected detector to match an inline <script>")
		}
		if isAllowedScriptSrc("https://malicious.example.com/evil.js") {
			t.Error("expected detector to reject third-party script")
		}
		if isAllowedScriptSrc("https://accounts.google.com/gsi/client/extra") {
			t.Error("expected detector to reject non-exact GIS URL")
		}
		if !isAllowedScriptSrc("/static/js/app.js") {
			t.Error("expected detector to allow same-origin script")
		}
		if !isAllowedScriptSrc(gisScriptURL) {
			t.Error("expected detector to allow exact GIS URL")
		}
	})
	for name, src := range clientJS(t) {
		if m := inlineMarkup.FindString(src); m != "" {
			t.Errorf("%s contains forbidden markup insertion %q", name, m)
		}
	}
	html := readStatic(t, "index.html")
	if m := inlineMarkup.FindString(html); m != "" {
		t.Errorf("index.html contains forbidden inline style %q", m)
	}
	if m := inlineScript.FindString(html); m != "" {
		t.Errorf("index.html contains an inline script %q", m)
	}

	matches := scriptSrc.FindAllStringSubmatch(html, -1)
	if len(matches) == 0 {
		t.Error("index.html contains no script tags with src")
	}
	var foundGIS bool
	for _, m := range matches {
		src := m[1]
		if !isAllowedScriptSrc(src) {
			t.Errorf("index.html contains disallowed script src %q (want same-origin or %s)", src, gisScriptURL)
		}
		if src == gisScriptURL {
			foundGIS = true
		}
	}
	if !foundGIS {
		t.Errorf("index.html missing script src %q", gisScriptURL)
	}

	gisScript := regexp.MustCompile(`<script\b[^>]*src="https://accounts\.google\.com/gsi/client"[^>]*>`)
	gisMatch := gisScript.FindString(html)
	if gisMatch == "" {
		t.Error("index.html missing script tag for GIS library")
	} else if !strings.Contains(gisMatch, "async") {
		t.Errorf("GIS script tag %q missing async attribute", gisMatch)
	}
}

// removedGoogleRedirectFlow are the strings only the retired Google redirect
// sign-in and calendar-connect flows used: the /google-sign-in landing page,
// the hand-off code redeem, the start route and the Account page's
// ?google_calendar= return parsing. The SDK flows need none of them.
var removedGoogleRedirectFlow = []string{
	"/api/v1/auth/google/start", "/auth/google/redeem", "/google-sign-in",
	"google_calendar=", "googleRedeem",
}

func findGoogleRedirectFlow(src string) []string {
	var hits []string
	for _, tok := range removedGoogleRedirectFlow {
		if strings.Contains(src, tok) {
			hits = append(hits, tok)
		}
	}
	return hits
}

func TestClientJS_NoGoogleRedirectFlow(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		for _, bad := range []string{
			"window.location = '/api/v1/auth/google/start';",
			"await publicApi('POST', '/auth/google/redeem', { code });",
			"if (location.pathname === '/google-sign-in') {",
			"location.search = '?google_calendar=connected';",
			"export async function googleRedeem(code) {",
		} {
			if len(findGoogleRedirectFlow(bad)) == 0 {
				t.Errorf("expected detector to flag %q", bad)
			}
		}
		if hits := findGoogleRedirectFlow("await publicApi('POST', '/auth/google', { id_token: idToken });"); len(hits) != 0 {
			t.Errorf("detector flagged the SDK sign-in route: %v", hits)
		}
	})
	for name, src := range clientJS(t) {
		if hits := findGoogleRedirectFlow(src); len(hits) != 0 {
			t.Errorf("%s still references the Google redirect flow: %v", name, hits)
		}
	}
}

// pinToStorage matches a statement that hands something PIN-named to browser
// storage, a cookie or the URL.
var pinToStorage = regexp.MustCompile(`(?i)(localStorage|sessionStorage|document\.cookie|history\.(push|replace)State|location\.(href|search|hash))[^;\n]*pin`)

func TestClientJS_PinsNeverPersisted(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		if !pinToStorage.MatchString("sessionStorage.setItem('chorus.pin', activeMember.pin);") {
			t.Fatal("expected detector to flag a PIN written to sessionStorage")
		}
		if !pinToStorage.MatchString("document.cookie = `adminPin=${adminPin}`;") {
			t.Fatal("expected detector to flag a PIN written to a cookie")
		}
	})
	for name, src := range clientJS(t) {
		if m := pinToStorage.FindString(src); m != "" {
			t.Errorf("%s persists a PIN: %q", name, m)
		}
	}
	app := allClientJS(t)
	// Switching household must clear the active member and admin unlock.
	sel := regexp.MustCompile(`(?s)function selectHousehold\(h\) \{\s*clearMemberState\(\);`)
	if !sel.MatchString(app) {
		t.Error("expected selectHousehold to start with clearMemberState()")
	}
}

func TestAppJS_TagPickerNamesFamilyMembers(t *testing.T) {
	app := allClientJS(t)
	for _, want := range []string{"'Tag family members'", "tagSet.has(m.member_id)", "id: m.member_id", "let labelText = m.name;"} {
		if !strings.Contains(app, want) {
			t.Errorf("expected client JS to contain %q", want)
		}
	}
	if strings.Contains(app, "Tag household members") {
		t.Error("client JS still says 'Tag household members'")
	}
}

// The admin PIN travels only in the X-Admin-PIN header, and api() passes extra
// headers to both the first request and the token_expired retry.
func TestClientJS_AdminPinHeader(t *testing.T) {
	api := readStatic(t, "js/api.js")
	if n := strings.Count(api, "{ auth: true, headers }"); n != 2 {
		t.Errorf("expected api() to pass headers on the first attempt and the retry, found %d", n)
	}
	app := allClientJS(t)
	if !strings.Contains(app, "{ headers: { 'X-Admin-PIN': state.adminPin } }") {
		t.Error("expected admin-gated requests to send X-Admin-PIN")
	}
	if strings.Contains(app, "admin_pin:") {
		t.Error("the admin PIN must never travel in a request body")
	}
}

func TestClientJS_QuestsTab(t *testing.T) {
	app := allClientJS(t)

	t.Run("questsTab defined and routed", func(t *testing.T) {
		if !strings.Contains(app, "async function questsTab(") {
			t.Error("expected async function questsTab(")
		}
		if !strings.Contains(app, "quests: questsTab") {
			t.Error("expected loaders to map quests to questsTab")
		}
	})

	t.Run("empty state message", func(t *testing.T) {
		want := "No quests yet. Add one below or browse the library."
		if !strings.Contains(app, want) {
			t.Errorf("expected empty state %q", want)
		}
		if strings.Contains(app, "Nothing here.") {
			t.Error("found retired string 'Nothing here.'")
		}
	})

	t.Run("quest fields and labels", func(t *testing.T) {
		for _, field := range []string{"name: 'name'", "name: 'points'", "name: 'repeat_days'", "name: 'notes'"} {
			if !strings.Contains(app, field) {
				t.Errorf("expected quest field %s", field)
			}
		}
		if !strings.Contains(app, "label: 'Repeats after (days, back at midnight)'") {
			t.Error("expected repeat_days labelled 'Repeats after (days, back at midnight)'")
		}
		if strings.Contains(app, "until available again") {
			t.Error("expected 'until available again' to be absent")
		}
	})

	t.Run("API routes and methods", func(t *testing.T) {
		checks := []struct {
			name string
			want string
		}{
			{"list quests", "api('GET', `/households/${h.id}/quests?limit=100`)"},
			{"list library", "api('GET', '/quest-library')"},
			{"create quest", "adminRequest('POST', `/households/${h.id}/quests`, toBody(v))"},
			{"update quest", "adminRequest('PUT', `/households/${h.id}/quests/${q.id}`, toBody(v))"},
			{"delete quest", "adminRequest('DELETE', `/households/${h.id}/quests/${q.id}`)"},
			{"from library", "adminRequest('POST', `/households/${h.id}/quests/from-library`, { library_id: item.id })"},
		}
		for _, c := range checks {
			if !strings.Contains(app, c.want) {
				t.Errorf("%s: expected client JS to contain %q", c.name, c.want)
			}
		}
	})

	t.Run("library is read-only", func(t *testing.T) {
		if strings.Contains(app, "POST', '/quest-library") ||
			strings.Contains(app, "PUT', '/quest-library") ||
			strings.Contains(app, "DELETE', '/quest-library") {
			t.Error("quest-library must not be modified by client")
		}
	})

	t.Run("managementUnlocked gating", func(t *testing.T) {
		if !strings.Contains(app, "const unlocked = managementUnlocked();") {
			t.Error("expected questsTab to check managementUnlocked()")
		}
	})
}

// maxClientFileLines is the bar a hand-written client or jstest file stays
// under, so each one can be read whole.
const maxClientFileLines = 1000

func lineCount(src string) int {
	return strings.Count(strings.TrimSuffix(src, "\n"), "\n") + 1
}

// TestClientFiles_UnderSizeBar: no hand-written file under web/static/js or
// web/jstest reaches maxClientFileLines.
func TestClientFiles_UnderSizeBar(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		if lineCount(strings.Repeat("x\n", maxClientFileLines)) < maxClientFileLines {
			t.Fatal("expected a file of maxClientFileLines lines to be at the bar")
		}
		if lineCount("a\nb\n") != 2 {
			t.Fatal("expected two lines")
		}
	})
	files := map[string]string{}
	for name, src := range clientJS(t) {
		files[path.Join("static", name)] = src
	}
	tests, err := filepath.Glob(filepath.Join("jstest", "*.mjs"))
	if err != nil || len(tests) == 0 {
		t.Fatalf("list jstest/*.mjs: %v (%d files)", err, len(tests))
	}
	for _, name := range tests {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files[filepath.ToSlash(name)] = string(data)
	}
	for name, src := range files {
		if n := lineCount(src); n >= maxClientFileLines {
			t.Errorf("web/%s has %d lines; keep each client file under %d", name, n, maxClientFileLines)
		}
	}
}

// importFrom matches a static import of a sibling module: from './x.js'.
var importFrom = regexp.MustCompile(`(?m)^\s*import\b[^;]*?\bfrom\s+['"]\./([\w-]+\.js)['"]`)

// exportLet matches a module exporting a mutable binding.
var exportLet = regexp.MustCompile(`(?m)^\s*export\s+(let|var)\b`)

// importGraph is each module's sibling imports, by file name.
func importGraph(files map[string]string) map[string][]string {
	g := map[string][]string{}
	for name, src := range files {
		base := path.Base(name)
		g[base] = nil
		for _, m := range importFrom.FindAllStringSubmatch(src, -1) {
			g[base] = append(g[base], m[1])
		}
	}
	return g
}

// importCycle returns one import cycle in g as a path, or nil.
func importCycle(g map[string][]string) []string {
	const (
		unseen = iota
		open
		done
	)
	mark := map[string]int{}
	var stack []string
	var visit func(string) []string
	visit = func(n string) []string {
		mark[n] = open
		stack = append(stack, n)
		for _, d := range g[n] {
			if mark[d] == open {
				i := slices.Index(stack, d)
				return append(slices.Clone(stack[i:]), d)
			}
			if mark[d] == unseen {
				if c := visit(d); c != nil {
					return c
				}
			}
		}
		stack = stack[:len(stack)-1]
		mark[n] = done
		return nil
	}
	names := make([]string, 0, len(g))
	for n := range g {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if mark[n] == unseen {
			if c := visit(n); c != nil {
				return c
			}
		}
	}
	return nil
}

// importRuleViolations checks the client's module layering: nothing imports
// app.js (the entry); household.js imports only api.js, dom.js and state.js;
// dom.js and state.js import no section module; every import names a file
// that exists; and the graph has no cycle.
func importRuleViolations(g map[string][]string) []string {
	var out []string
	allowed := map[string][]string{
		"household.js": {"api.js", "dom.js", "state.js"},
		"dom.js":       {"api.js"},
		"state.js":     {},
		"api.js":       {},
	}
	for from, deps := range g {
		for _, d := range deps {
			if _, ok := g[d]; !ok {
				out = append(out, fmt.Sprintf("%s imports missing %s", from, d))
			}
			if d == "app.js" {
				out = append(out, fmt.Sprintf("%s imports app.js", from))
			}
			if ok, limited := allowed[from]; limited && !slices.Contains(ok, d) {
				out = append(out, fmt.Sprintf("%s may not import %s", from, d))
			}
		}
	}
	if c := importCycle(g); c != nil {
		out = append(out, "import cycle: "+strings.Join(c, " -> "))
	}
	sort.Strings(out)
	return out
}

// TestClientJS_ImportGraph: the split client modules never import app.js,
// keep the household/dom/state layering, form no import cycle, and hold
// their mutable state only in state.js's state object (no exported let).
func TestClientJS_ImportGraph(t *testing.T) {
	t.Run("detector fires", func(t *testing.T) {
		bad := map[string]string{
			"js/app.js":       "import { questsTab } from './quests.js';",
			"js/quests.js":    "import { x } from './family.js';\nimport { boot } from './app.js';",
			"js/family.js":    "import {\n  y,\n} from './quests.js';",
			"js/household.js": "import { questsTab } from './quests.js';",
			"js/dom.js":       "import { state } from './state.js';",
			"js/state.js":     "",
			"js/api.js":       "",
		}
		got := strings.Join(importRuleViolations(importGraph(bad)), "\n")
		for _, want := range []string{"quests.js imports app.js", "household.js may not import quests.js", "dom.js may not import state.js", "import cycle"} {
			if !strings.Contains(got, want) {
				t.Errorf("expected violation %q, got:\n%s", want, got)
			}
		}
		if !exportLet.MatchString("export let activeMember = null;") {
			t.Error("expected detector to flag an exported let")
		}
	})
	files := clientJS(t)
	g := importGraph(files)
	for _, mod := range []string{"app.js", "state.js", "dom.js", "household.js", "auth.js", "quests.js", "rewards.js", "family.js", "events.js", "account.js"} {
		if _, ok := g[mod]; !ok {
			t.Errorf("expected client module js/%s", mod)
		}
	}
	if len(g["app.js"]) == 0 {
		t.Error("expected app.js to import the section modules")
	}
	for _, v := range importRuleViolations(g) {
		t.Error(v)
	}
	for name, src := range files {
		if m := exportLet.FindString(src); m != "" {
			t.Errorf("%s exports a mutable binding %q; client state belongs in state.js's state object", name, strings.TrimSpace(m))
		}
	}
}

// A browser catch exception is tied to one file, line, byte column, and exact
// handler text. An exception must be revisited when the site moves or changes.
type browserCatchSite struct {
	file         string
	line, column int
	text         string
}

type browserCatchException struct {
	site   browserCatchSite
	reason string
}

var browserCatchExceptions = []browserCatchException{}

func browserCatchProblems(files map[string]string, exceptions []browserCatchException) []string {
	var problems []string
	report := func(site browserCatchSite, problem string) {
		problems = append(problems, fmt.Sprintf("%s:%d:%d: %s", site.file, site.line, site.column, problem))
	}
	allowed := make(map[browserCatchSite]string)
	for _, e := range exceptions {
		if _, exists := allowed[e.site]; exists {
			report(e.site, "duplicate silent catch exception")
			allowed[e.site] = ""
			continue
		}
		allowed[e.site] = strings.TrimSpace(e.reason)
		if allowed[e.site] == "" {
			report(e.site, "silent catch exception needs a reason")
		}
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		for _, site := range silentBrowserCatches(file, files[file]) {
			if reason := allowed[site]; reason == "" {
				report(site, "catch drops the error")
			}
			delete(allowed, site)
		}
	}
	for site := range allowed {
		report(site, "stale silent catch exception")
	}
	sort.Strings(problems)
	return problems
}

// This is a token check for the covered no-op forms, not a JS parser or a
// proof that a non-empty handler handles errors correctly. Comments and
// literal text must not introduce tokens, but template substitutions can.
type catchToken struct {
	kind       string
	start, end int
}

func browserCatchLineBreak(ch rune) bool {
	return strings.ContainsRune("\r\n\u2028\u2029", ch)
}

func browserCatchLocation(prefix string) (line, column int) {
	line, column = 1, 1
	for i, ch := range prefix {
		if browserCatchLineBreak(ch) {
			if ch != '\n' || i == 0 || prefix[i-1] != '\r' {
				line++
			}
			column = 1
		} else {
			column += utf8.RuneLen(ch)
		}
	}
	return line, column
}

func browserCatchTokens(src string) []catchToken {
	var tokens []catchToken
	i := 0
	emit := func(kind string, start int) {
		tokens = append(tokens, catchToken{kind, start, i})
	}
	space := func(ch rune) bool {
		return unicode.Is(unicode.Zs, ch) || ch == '\ufeff' || browserCatchLineBreak(ch) || strings.ContainsRune("\t\v\f", ch)
	}
	ident := func(ch rune) bool {
		return unicode.IsLetter(ch) || unicode.IsDigit(ch) || unicode.IsMark(ch) || ch == '_' || ch == '$' || ch == '\u200c' || ch == '\u200d'
	}
	var code func(inTemplate bool)
	code = func(inTemplate bool) {
		depth := 0
		for i < len(src) {
			start := i
			ch, width := utf8.DecodeRuneInString(src[i:])
			if space(ch) {
				i += width
				continue
			}
			i++
			switch c := src[start]; {
			case strings.HasPrefix(src[start:], "//"):
				for i < len(src) {
					ch, width := utf8.DecodeRuneInString(src[i:])
					if browserCatchLineBreak(ch) {
						break
					}
					i += width
				}
			case strings.HasPrefix(src[start:], "/*"):
				i++
				if end := strings.Index(src[i:], "*/"); end >= 0 {
					i += end + 2
				} else {
					i = len(src)
				}
			case c == '\'' || c == '"' || c == '/' && regexMayStart(tokens):
				inClass := false
				for i < len(src) {
					ch := src[i]
					i++
					if ch == '\\' && i < len(src) {
						i++
					} else if ch == c && !inClass {
						break
					} else if c == '/' && ch == '[' {
						inClass = true
					} else if c == '/' && ch == ']' {
						inClass = false
					}
				}
				emit("literal", start)
			case c == '`':
				emit("literal", start)
				for i < len(src) {
					ch := src[i]
					i++
					if ch == '\\' && i < len(src) {
						i++
					} else if ch == '`' {
						emit("literal", i-1)
						break
					} else if ch == '$' && i < len(src) && src[i] == '{' {
						i++
						emit("{", i-1)
						code(true)
					}
				}
			case ident(ch):
				i = start + width
				for i < len(src) {
					ch, width := utf8.DecodeRuneInString(src[i:])
					if !ident(ch) {
						break
					}
					i += width
				}
				emit(src[start:i], start)
			case strings.HasPrefix(src[start:], "=>"):
				i++
				emit("=>", start)
			default:
				emit(src[start:i], start)
				switch c {
				case '{':
					depth++
				case '}':
					if inTemplate && depth == 0 {
						return
					}
					depth--
				}
			}
		}
	}
	code(false)
	return tokens
}

// Slash is ambiguous in JS. These are the expression starts used by the
// client for regex literals; elsewhere slash is treated as punctuation.
func regexMayStart(tokens []catchToken) bool {
	if len(tokens) == 0 {
		return true
	}
	switch tokens[len(tokens)-1].kind {
	case "=", "(", "[", "{", ",", ":", ";", "!", "?", "return", "=>", "|", "&":
		return true
	default:
		return false
	}
}

// catchGroupEnd returns the closing index of a balanced group, or -1.
func catchGroupEnd(tokens []catchToken, i int) int {
	closer := map[string]string{"(": ")", "[": "]", "{": "}"}
	var stack []string
	for ; i < len(tokens); i++ {
		kind := tokens[i].kind
		if end, ok := closer[kind]; ok {
			stack = append(stack, end)
		} else if kind == ")" || kind == "]" || kind == "}" {
			if len(stack) == 0 || stack[len(stack)-1] != kind {
				return -1
			}
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			return i
		}
	}
	return -1
}

func unwrapCatchParens(tokens []catchToken) []catchToken {
	for len(tokens) >= 2 && tokens[0].kind == "(" && catchGroupEnd(tokens, 0) == len(tokens)-1 {
		tokens = tokens[1 : len(tokens)-1]
	}
	return tokens
}

func isNullCatchValue(tokens []catchToken) bool {
	tokens = unwrapCatchParens(tokens)
	return len(tokens) == 1 && (tokens[0].kind == "null" || tokens[0].kind == "undefined")
}

func isSilentCatchBlock(tokens []catchToken) bool {
	if len(tokens) < 2 || tokens[0].kind != "{" || tokens[len(tokens)-1].kind != "}" {
		return false
	}
	tokens = tokens[1 : len(tokens)-1]
	for len(tokens) > 0 && tokens[0].kind == ";" {
		tokens = tokens[1:]
	}
	for len(tokens) > 0 && tokens[len(tokens)-1].kind == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	return len(tokens) == 0 || tokens[0].kind == "return" && (len(tokens) == 1 || isNullCatchValue(tokens[1:]))
}

func isSilentCatchArrow(tokens []catchToken) bool {
	tokens = unwrapCatchParens(tokens)
	if len(tokens) > 1 && tokens[0].kind == "async" && tokens[1].kind != "=>" {
		tokens = tokens[1:]
	}
	if len(tokens) < 3 {
		return false
	}
	arrow := 1 // Single unparenthesized parameter.
	if tokens[0].kind == "(" {
		end := catchGroupEnd(tokens, 0)
		if end < 0 {
			return false
		}
		arrow = end + 1
	}
	if arrow >= len(tokens) || tokens[arrow].kind != "=>" {
		return false
	}
	body := tokens[arrow+1:]
	return isNullCatchValue(body) || isSilentCatchBlock(body)
}

func silentBrowserCatches(file, src string) []browserCatchSite {
	tokens := browserCatchTokens(src)
	var sites []browserCatchSite
	var braces []int
	tryBlockEnded := false
	for i, tok := range tokens {
		afterTry := tryBlockEnded
		tryBlockEnded = false
		switch tok.kind {
		case "{":
			braces = append(braces, i)
		case "}":
			if n := len(braces); n > 0 {
				open := braces[n-1]
				braces = braces[:n-1]
				tryBlockEnded = open > 0 && tokens[open-1].kind == "try"
			}
		}
		if tok.kind != "catch" || i == 0 || i+1 == len(tokens) {
			continue
		}
		start := i + 1
		end := -1
		switch {
		case afterTry: // Try-block, then catch with an optional binding.
			if tokens[start].kind == "(" {
				bindingEnd := catchGroupEnd(tokens, start)
				if bindingEnd < 0 {
					continue
				}
				start = bindingEnd + 1
			}
			if start < len(tokens) && tokens[start].kind == "{" {
				if close := catchGroupEnd(tokens, start); close >= 0 && isSilentCatchBlock(tokens[start:close+1]) {
					end = close
				}
			}
		case tokens[i-1].kind == ".": // Promise .catch with an inline first argument.
			if start+1 < len(tokens) && tokens[start].kind == "?" && tokens[start+1].kind == "." {
				start += 2
			}
			if start < len(tokens) && tokens[start].kind == "(" {
				if close := catchGroupEnd(tokens, start); close >= 0 {
					first := tokens[start+1 : close]
					for j := 0; j < len(first); j++ {
						switch first[j].kind {
						case ",":
							first = first[:j]
						case "(", "[", "{":
							if group := catchGroupEnd(first, j); group >= 0 {
								j = group
							}
						}
					}
					if isSilentCatchArrow(first) {
						end = close
					}
				}
			}
		}
		if end >= 0 {
			line, column := browserCatchLocation(src[:tok.start])
			sites = append(sites, browserCatchSite{file, line, column, src[tok.start:tokens[end].end]})
		}
	}
	return sites
}

func TestClientJS_NoSwallowedErrors(t *testing.T) {
	t.Run("detector fires at the keyword", func(t *testing.T) {
		for _, source := range []string{
			"try { work(); } catch {}",
			"try { work(); }\ncatch /* comment */ (err) /* another */ { /* ignored */ }",
			"try { work(); }\ncatch\n{\nreturn /* nothing */;\n}",
			"try { work(); } catch ({message}) { return /* fallback */ (null) }",
			"try { work(); } catch { return undefined; }",
			"promise\n. /* leading comment */ catch /* callback */ ( /* first */ () => null )",
			"promise.catch(async err => (undefined),)",
			"promise.catch?.((err => { /* ignored */ }))",
			"promise.catch(err => { return; })",
			"promise.catch(() => { return /* fallback */ null; })",
			"promise.catch(() => { return undefined })",
			"`text ${ promise.catch(() => {}) }`",
		} {
			const file = "js/sample.js"
			keyword := strings.Index(source, "catch")
			prefix := source[:keyword]
			want := fmt.Sprintf("%s:%d:%d: catch drops the error", file, strings.Count(prefix, "\n")+1, keyword-strings.LastIndexByte(prefix, '\n'))
			if got := browserCatchProblems(map[string]string{file: source}, nil); !slices.Equal(got, []string{want}) {
				t.Errorf("%q: got %v, want %q", source, got, want)
			}
		}
	})
	t.Run("JavaScript line separators", func(t *testing.T) {
		files := map[string]string{"js/sample.js": "try {} // comment\r\n// next comment\u2028catch\u00a0{ return; }"}
		if got := browserCatchProblems(files, nil); !slices.Equal(got, []string{"js/sample.js:3:1: catch drops the error"}) {
			t.Fatalf("wrong location or missed catch: %v", got)
		}
	})
	t.Run("handled catches and literal text pass", func(t *testing.T) {
		const source = "// try {} catch {}\n" +
			"/* promise.catch(() => null) */\n" +
			`const a = 'it\'s text: try {} catch {}'; const b = "promise.catch(() => {})";` + "\n" +
			"const c = `try {} catch { /* text */ } ${`promise.catch(() => null)`}`;\n" +
			"const d = /promise.catch[(][)]/;\n" +
			"class Handler { run() {} catch() {} }\n" +
			"try { work(); } catch (err) { note(err); return null; }\n" +
			"promise.catch(err => note(err)); promise.catch(() => ({ disabled: true }));"
		if got := browserCatchProblems(map[string]string{"js/sample.js": source}, nil); len(got) != 0 {
			t.Fatalf("reported non-silent or non-code catch: %v", got)
		}
	})
	t.Run("exceptions cover exactly one current site", func(t *testing.T) {
		const file = "js/sample.js"
		const one = "p.catch(() => null);"
		files := map[string]string{file: one}
		site := browserCatchSite{file, 1, 3, "catch(() => null)"}
		valid := browserCatchException{site, "the caller handles this expected absence"}
		blank := browserCatchException{site, " \t"}
		for _, tc := range []struct {
			name       string
			files      map[string]string
			exceptions []browserCatchException
			want       []string
		}{
			{"current", files, []browserCatchException{valid}, nil},
			{"blank", files, []browserCatchException{blank}, []string{file + ":1:3: catch drops the error", file + ":1:3: silent catch exception needs a reason"}},
			{"stale", map[string]string{file: "p.catch(report);"}, []browserCatchException{valid}, []string{file + ":1:3: stale silent catch exception"}},
			{"duplicate", files, []browserCatchException{valid, valid}, []string{file + ":1:3: catch drops the error", file + ":1:3: duplicate silent catch exception"}},
			{"second site on the same line", map[string]string{file: one + " " + one}, []browserCatchException{valid}, []string{file + ":1:24: catch drops the error"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := browserCatchProblems(tc.files, tc.exceptions); !slices.Equal(got, tc.want) {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}
	})
	t.Run("shipped files", func(t *testing.T) {
		for _, problem := range browserCatchProblems(clientJS(t), browserCatchExceptions) {
			t.Error(problem)
		}
	})
}
