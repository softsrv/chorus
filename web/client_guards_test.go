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

// The promise guard checks a small source convention, not JS data flow.
// Index balanced groups so an argument or nested expression is not mistaken
// for a statement just because it spans several lines.
type browserAsyncModule struct {
	source       string
	tokens       []catchToken
	peer, parent []int
}

func browserAsyncParse(source string) browserAsyncModule {
	tokens := browserCatchTokens(source)
	m := browserAsyncModule{source, tokens, make([]int, len(tokens)), make([]int, len(tokens))}
	top := -1
	for i, tok := range tokens {
		m.peer[i], m.parent[i] = -1, top
		switch tok.kind {
		case "(", "[", "{":
			top = i
		case ")", "]", "}":
			if top >= 0 {
				m.peer[i], m.peer[top] = top, i
				top = m.parent[top]
			}
		}
	}
	return m
}

func (m browserAsyncModule) at(i int) string {
	if i < 0 || i >= len(m.tokens) {
		return ""
	}
	return m.tokens[i].kind
}

// splitArgs returns the non-trailing-comma argument slices at one group level.
func (m browserAsyncModule) splitArgs(open int) [][]catchToken {
	var args [][]catchToken
	start, end := open+1, m.peer[open]
	for i := start; i < end; i++ {
		switch {
		case m.at(i) == ",":
			args = append(args, m.tokens[start:i])
			start = i + 1
		case m.peer[i] > i:
			i = m.peer[i]
		}
	}
	if start < end {
		args = append(args, m.tokens[start:end])
	}
	return args
}

func browserAsyncNames(file string, m browserAsyncModule, exports map[string]map[string]bool) map[string]bool {
	names := make(map[string]bool)
	for i := range m.tokens {
		switch {
		case m.at(i) == "async" && m.at(i+1) == "function" && m.at(i+3) == "(":
			names[m.at(i+2)] = true
		case m.at(i) == "import" && m.at(i+1) == "{":
			end := m.peer[i+1]
			if end < 0 || m.at(end+1) != "from" || m.at(end+2) != "literal" {
				continue
			}
			tok := m.tokens[end+2]
			spec := m.source[tok.start:tok.end]
			if len(spec) < 5 || (spec[0] != '\'' && spec[0] != '"') || !strings.HasPrefix(spec[1:], "./") {
				continue
			}
			from := exports[path.Join(path.Dir(file), spec[1:len(spec)-1])]
			for _, item := range m.splitArgs(i + 1) {
				if len(item) == 1 && from[item[0].kind] {
					names[item[0].kind] = true
				} else if len(item) == 3 && item[1].kind == "as" && from[item[0].kind] {
					names[item[2].kind] = true
				}
			}
		}
	}
	return names
}

// A rejection observer has to be the last link: a later continuation may
// reject independently. Callback bodies are reviewed, not interpreted here.
func browserAsyncHandler(arg []catchToken) bool {
	arg = unwrapCatchParens(arg)
	if len(arg) == 1 {
		switch arg[0].kind {
		case "undefined", "null", "true", "false", "literal", "this":
			return false
		}
		ch, _ := utf8.DecodeRuneInString(arg[0].kind)
		return unicode.IsLetter(ch) || ch == '_' || ch == '$'
	}
	// Only dotted handler references and inline functions/arrows are recognized.
	if len(arg) > 1 && (arg[0].kind == "function" || arg[0].kind == "async" && arg[1].kind == "function") {
		return true
	}
	for i := 0; i < len(arg); i++ {
		if arg[i].kind == "=>" {
			return true
		}
		if arg[i].kind == "(" || arg[i].kind == "[" || arg[i].kind == "{" {
			if end := catchGroupEnd(arg, i); end >= 0 {
				i = end
			}
		}
	}
	for i, tok := range arg {
		if i%2 == 0 && !browserAsyncHandler([]catchToken{tok}) || i%2 == 1 && tok.kind != "." {
			return false
		}
	}
	return len(arg)%2 == 1
}

// Follow only direct promise chains and grouping around the entire expression.
func (m browserAsyncModule) callExpression(start, end int) (int, int, bool) {
	observed := false
	for {
		switch {
		case m.at(start-1) == "(" && m.peer[start-1] == end+1:
			// Parentheses belonging to a call/condition are not grouping.
			before := m.at(start - 2)
			switch before {
			case "", "{", ";", "=", "=>", ",", ":", "return", "await", "void", "(", "[", "}":
				start--
				end++
				continue
			}
		case m.at(end+1) == "." && m.at(end+3) == "(" && m.peer[end+3] > end+3:
			method := m.at(end + 2)
			if method != "catch" && method != "then" && method != "finally" {
				return start, end, observed
			}
			args := m.splitArgs(end + 3)
			observed = method == "catch" && len(args) > 0 && browserAsyncHandler(args[0]) ||
				method == "then" && len(args) > 1 && browserAsyncHandler(args[1])
			end = m.peer[end+3]
			continue
		}
		return start, end, observed
	}
}

func (m browserAsyncModule) lineBreak(left, right int) bool {
	return left >= 0 && right < len(m.tokens) && strings.ContainsFunc(m.source[m.tokens[left].end:m.tokens[right].start], browserCatchLineBreak)
}

// isDOMArrow recognizes an inline arrow passed as an onclick property value,
// assigned to .onclick, or passed as the second argument of .addEventListener.
func (m browserAsyncModule) isDOMArrow(arrow int) bool {
	if m.at(arrow) != "=>" {
		return false
	}
	start := arrow - 1
	if m.at(start) == ")" {
		start = m.peer[start]
	}
	if m.at(start-1) == "async" {
		start--
	}
	for m.at(start-1) == "(" && m.at(start-2) != "addEventListener" {
		start--
	}
	switch m.at(start - 1) {
	case ":":
		return m.at(start-2) == "onclick"
	case "=":
		return m.at(start-2) == "onclick" && m.at(start-3) == "."
	case ",":
		open := m.parent[start]
		if m.at(open-1) != "addEventListener" || m.at(open-2) != "." {
			return false
		}
		args := m.splitArgs(open)
		return len(args) > 1 && len(args[1]) > 0 && args[1][0].start == m.tokens[start].start
	}
	return false
}

func (m browserAsyncModule) discarded(start, end int) bool {
	before, after := m.at(start-1), m.at(end+1)
	if before == "await" {
		return false
	}
	if before == "=>" {
		if !m.isDOMArrow(start - 1) {
			return false
		}
		switch after {
		case "", ";", ",", ")", "}", "]":
			return true
		}
		return m.endsStatement(end)
	}
	if before == "return" && !m.lineBreak(start-1, start) {
		return false // ordinary forwarding return
	}
	if parent := m.parent[start]; parent >= 0 && m.at(parent) != "{" {
		return false // arguments, array elements and other value uses
	}
	if !m.endsStatement(end) {
		return false
	}
	switch before {
	case "", ";", "{", "}", "else", "do":
		return true
	case ")":
		switch m.at(m.peer[start-1] - 1) {
		case "if", "for", "while", "with":
			return true
		}
	}
	// In the client's semicolonless forms, a line break after a completed
	// value (or return) starts a new statement, not after an operator.
	if !m.lineBreak(start-1, start) {
		return false
	}
	switch before {
	case ")", "]", "return", "literal":
		return true
	case "yield", "throw", "new", "delete", "typeof", "in", "instanceof", "of":
		return false
	}
	ch, _ := utf8.DecodeRuneInString(before)
	return unicode.IsLetter(ch) || unicode.IsDigit(ch) || ch == '_' || ch == '$'
}

func (m browserAsyncModule) endsStatement(end int) bool {
	switch m.at(end + 1) {
	case "", ";", "}":
		return true
	case ".", "(", "[", "?", ":", ",", "+", "-", "/", "*", "%", "&", "|", "^", "<", ">", "=", "!", "in", "instanceof":
		return false // expression continuation, even across a line break
	}
	return m.lineBreak(end, end+1)
}

// Like the catch guard, key exceptions to one exact live occurrence, never a
// filename or callee alone. No browser call currently needs an exception.
type browserAsyncSite struct {
	file         string
	line, column int
	text         string
}

type browserAsyncOwner struct {
	site   browserAsyncSite
	reason string
}

func browserAsyncProblems(files map[string]string, owners []browserAsyncOwner) []string {
	modules := make(map[string]browserAsyncModule)
	exports := make(map[string]map[string]bool)
	for file, source := range files {
		m := browserAsyncParse(source)
		modules[file] = m
		exports[file] = make(map[string]bool)
		for i := range m.tokens {
			if m.at(i) == "export" && m.at(i+1) == "async" && m.at(i+2) == "function" && m.at(i+4) == "(" {
				exports[file][m.at(i+3)] = true
			}
		}
	}
	var problems []string
	report := func(s browserAsyncSite, msg string) {
		problems = append(problems, fmt.Sprintf("%s:%d:%d: %s", s.file, s.line, s.column, msg))
	}
	entries, valid, used := map[browserAsyncSite]int{}, map[browserAsyncSite]bool{}, map[browserAsyncSite]bool{}
	for _, owner := range owners {
		entries[owner.site]++
		if entries[owner.site] == 2 {
			report(owner.site, "duplicate async owner")
		}
		valid[owner.site] = strings.TrimSpace(owner.reason) != ""
		if !valid[owner.site] {
			report(owner.site, "async owner needs a reason")
		}
	}
	for file, m := range modules {
		names := browserAsyncNames(file, m, exports)
		for i, tok := range m.tokens {
			if !names[tok.kind] || m.at(i+1) != "(" || m.peer[i+1] < 0 || m.at(i-1) == "." || m.at(i-1) == "function" {
				continue
			}
			start, end, observed := m.callExpression(i, m.peer[i+1])
			if observed {
				continue
			}
			explicitDiscard := m.at(start-1) == "void"
			if explicitDiscard {
				start--
			} else if !m.discarded(start, end) {
				continue
			}
			line, column := browserCatchLocation(m.source[:tok.start])
			site := browserAsyncSite{file, line, column, m.source[m.tokens[start].start:m.tokens[end].end]}
			used[site] = true
			if entries[site] != 1 || !valid[site] {
				report(site, "floating promise from "+tok.kind+" needs a rejection owner")
			}
		}
	}
	for site := range entries {
		if !used[site] {
			report(site, "stale async owner")
		}
	}
	sort.Strings(problems)
	return problems
}

func TestClientJS_NoFloatingPromises(t *testing.T) {
	const file = "js/sample.js"
	const imports = `import { load as reload, sync } from './loader.js';` + "\n"
	const local = "async function work() {}\n"
	modules := func(source string) map[string]string {
		return map[string]string{
			file:           imports + local + source,
			"js/loader.js": `export async function load() {} export function sync() {}`,
		}
	}
	t.Run("discarded calls report the callee location", func(t *testing.T) {
		for _, tc := range []struct {
			source, callee string
			line, column   int
		}{
			{`work();`, "work", 3, 1},
			{`reload();`, "reload", 3, 1},
			{"const click = () => {\n  work /* next */ (\n    1\n  );\n};", "work", 4, 3},
			{`action(async () => { work(); });`, "work", 3, 22},
			{`void work();`, "work", 3, 6},
			{`function f() { return void (work()); }`, "work", 3, 29},
			{"work()\n  .then(ok);", "work", 3, 1},
			{`work().then(ok, undefined);`, "work", 3, 1},
			{`work().catch(report).then(ok);`, "work", 3, 1},
			{`work().catch(null);`, "work", 3, 1},
			{`el('button', { onclick: () => work() });`, "work", 3, 31},
			{`button.onclick = () => (reload());`, "reload", 3, 25},
			{"button.onclick = () => reload()\nsync()", "reload", 3, 24},
			{"button.addEventListener('click',\n  async () => reload(), { once: true });", "reload", 4, 15},
			{"const x = 1\nwork()\nsync()", "work", 4, 1},
			{`if (ready) work();`, "work", 3, 12},
		} {
			want := fmt.Sprintf("%s:%d:%d: floating promise from %s needs a rejection owner", file, tc.line, tc.column, tc.callee)
			if got := browserAsyncProblems(modules(tc.source), nil); !slices.Equal(got, []string{want}) {
				t.Errorf("%q: got %v, want %q", tc.source, got, want)
			}
		}
	})
	t.Run("owners, forwarding, and out-of-scope uses pass", func(t *testing.T) {
		source := `
			action(async () => { await work(); });
			form({ onSubmit: async () => { await reload(); } });
			function forward() { return work(); }
			const promise = () => reload();
			const result = work();
			work().then(ok).catch(report);
			work().then(ok, err => report(err));
			void work().catch(err => showError(target, err));
			el('button', { onclick: () => work().catch(report) });
			button.addEventListener('click', () => reload().catch(report));
			button.addEventListener('click', action(() => reload()));
			views.work(); sync();
			// async function bogus() {} work();
			/* reload(); */
			const text = "async function bogus() {}; work();";
			const re = /work[(][)]/; bogus();
		`
		if got := browserAsyncProblems(modules(source), nil); len(got) > 0 {
			t.Fatalf("reported owned or out-of-scope calls: %v", got)
		}
	})
	t.Run("exceptions require a reason and exactly one live occurrence", func(t *testing.T) {
		owner := browserAsyncOwner{browserAsyncSite{file, 3, 1, "work()"}, "work reports failures to its status panel"}
		blank := browserAsyncOwner{owner.site, " \t"}
		const prefix = file + ":3:1: "
		const floating = "floating promise from work needs a rejection owner"
		for _, tc := range []struct {
			name, source string
			owners       []browserAsyncOwner
			want         []string
		}{
			{"current", "work();", []browserAsyncOwner{owner}, nil},
			{"blank", "work();", []browserAsyncOwner{blank}, []string{prefix + "async owner needs a reason", prefix + floating}},
			{"stale", "work().catch(report);", []browserAsyncOwner{owner}, []string{prefix + "stale async owner"}},
			{"changed", "work(1);", []browserAsyncOwner{owner}, []string{prefix + floating, prefix + "stale async owner"}},
			{"duplicate", "work();", []browserAsyncOwner{owner, owner}, []string{prefix + "duplicate async owner", prefix + floating}},
			{"second site", "work(); work();", []browserAsyncOwner{owner}, []string{file + ":3:9: " + floating}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := browserAsyncProblems(modules(tc.source), tc.owners); !slices.Equal(got, tc.want) {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}
	})
	t.Run("shipped files", func(t *testing.T) {
		for _, problem := range browserAsyncProblems(clientJS(t), nil) {
			t.Error(problem)
		}
	})
}

const browserConsoleSinkFile = "js/dom.js"

func browserConsoleMatches(tokens []catchToken, pattern ...string) bool {
	return len(tokens) >= len(pattern) && slices.EqualFunc(tokens[:len(pattern)], pattern, func(tok catchToken, want string) bool {
		return tok.kind == want
	})
}

// The permit is the bare final statement in the named, exported sink, not
// access to console anywhere inside dom.js or even elsewhere in the sink.
func browserConsoleSinkAt(tokens []catchToken, i int) bool {
	for j := 0; j < i; j++ {
		if !browserConsoleMatches(tokens[j:], "export", "function", "logClientError", "(", "operation", ",", "err", ")", "{") {
			continue
		}
		body := j + 8
		return i > body && catchGroupEnd(tokens, body) == i+7 &&
			slices.Contains([]string{"{", "}", ";"}, tokens[i-1].kind) &&
			browserConsoleMatches(tokens[i:], "console", ".", "error", "(", "record", ")", ";", "}")
	}
	return false
}

func browserConsoleGlobal(kind string) bool {
	return kind == "globalThis" || kind == "window" || kind == "self"
}

// Detect the direct computed forms globalThis['console'] and
// globalThis?.['console'] (also window/self), without interpreting other text.
func browserConsoleComputed(src string, tokens []catchToken, i int) bool {
	if tokens[i].kind != "[" || i == 0 || i+2 >= len(tokens) {
		return false
	}
	j := i - 1
	if j >= 2 && browserConsoleMatches(tokens[j-1:], "?", ".") {
		j -= 2
	}
	if !browserConsoleGlobal(tokens[j].kind) {
		return false
	}
	key := src[tokens[i+1].start:tokens[i+1].end]
	if key == "`" && i+3 < len(tokens) && tokens[i+2].kind == "literal" {
		key = src[tokens[i+1].start:tokens[i+2].end]
		return key == "`console`" && tokens[i+3].kind == "]"
	}
	return (key == `'console'` || key == `"console"`) && tokens[i+2].kind == "]"
}

func browserConsoleProblems(modules map[string]string) []string {
	var problems []string
	approved := 0
	for file, src := range modules {
		tokens := browserCatchTokens(src)
		for i, tok := range tokens {
			// Reserve the console identifier even as a value; alias tracking is
			// unnecessary when the initial direct reference itself is refused.
			if tok.kind != "console" && !browserConsoleComputed(src, tokens, i) {
				continue
			}
			line, column := browserCatchLocation(src[:tok.start])
			if file == browserConsoleSinkFile && browserConsoleSinkAt(tokens, i) {
				approved++
				if approved == 1 {
					continue
				}
			}
			problems = append(problems, fmt.Sprintf("%s:%d:%d: direct console access; use logClientError", file, line, column))
		}
	}
	if approved == 0 {
		problems = append(problems, browserConsoleSinkFile+":1:1: missing approved console.error(record) in logClientError")
	}
	sort.Strings(problems)
	return problems
}

func TestClientJS_NoConsole(t *testing.T) {
	const sink = "export function logClientError(operation, err) {\n  const record = { operation, cause: 'Error' };\n  console.error(record);\n}\n"
	const file = "js/sample.js"
	const violation = "direct console access; use logClientError"
	t.Run("direct access reports its location", func(t *testing.T) {
		for _, tc := range []struct {
			source string
			loc    string
		}{
			{`console.log(value);`, "2:3"},
			{`console /* note */ [method](value);`, "2:3"},
			{`console?.error?.(value);`, "2:3"},
			{`console?.['error'](value);`, "2:3"},
			{`window /* note */ .console.error(value);`, "2:22"},
			{`globalThis?.['console'].error(value);`, "2:15"},
			{`self["console"]?.error(value);`, "2:7"},
			{"window[`console`].error(value);", "2:9"},
			{"`literal ${console.error(value)}`;", "2:14"},
			{"console\n  /* note */ . error(value);", "2:3"},
		} {
			got := browserConsoleProblems(map[string]string{browserConsoleSinkFile: sink, file: "\n  " + tc.source})
			if want := []string{file + ":" + tc.loc + ": " + violation}; !slices.Equal(got, want) {
				t.Errorf("%q: got %v, want %v", tc.source, got, want)
			}
		}
	})
	t.Run("the exception matches only the one live call", func(t *testing.T) {
		missing := browserConsoleSinkFile + ":1:1: missing approved console.error(record) in logClientError"
		for _, tc := range []struct {
			name, source string
			want         []string
		}{
			{"exact", sink, nil},
			{"whitespace and comment", strings.Replace(sink, "console.error", "console /* sink */ . error", 1), nil},
			{"missing", "", []string{missing}},
			{"misplaced", "console.error(record);", []string{browserConsoleSinkFile + ":1:1: " + violation, missing}},
			{"altered", strings.Replace(sink, "error(record)", "error(record, err)", 1), []string{missing, browserConsoleSinkFile + ":3:3: " + violation}},
			{"second call in sink", strings.Replace(sink, "  console.error(record);", "  console.error(record);\n  console.error(record);", 1), []string{browserConsoleSinkFile + ":3:3: " + violation}},
			{"second call in file", sink + "console.error(record);", []string{browserConsoleSinkFile + ":5:1: " + violation}},
			{"second sink declaration", sink + sink, []string{browserConsoleSinkFile + ":7:3: " + violation}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := browserConsoleProblems(map[string]string{browserConsoleSinkFile: tc.source}); !slices.Equal(got, tc.want) {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}
	})
	t.Run("non-code text and unrelated identifiers pass", func(t *testing.T) {
		source := "// console.error(record)\n/* window.console */\n" +
			"const consoleCount = 'console.error(record)'; const template = `self.console`; const re = /console[.]error/;"
		if got := browserConsoleProblems(map[string]string{browserConsoleSinkFile: sink, file: source}); len(got) != 0 {
			t.Fatal(got)
		}
	})
	t.Run("shipped files", func(t *testing.T) {
		for _, problem := range browserConsoleProblems(clientJS(t)) {
			t.Error(problem)
		}
	})
}
