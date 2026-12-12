package web

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

func readStatic(t *testing.T, name string) string {
	t.Helper()
	data, err := fs.ReadFile(Static(false), name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// clientJSFiles is every file under fsys's js/ tree that is served as
// JavaScript (nested folders and .mjs included), keyed js/<path>. It is an
// error when there are none or js/app.js is missing.
func clientJSFiles(fsys fs.FS) (map[string]string, error) {
	out, err := servedJSFiles(fsys, "js")
	if err != nil {
		return nil, fmt.Errorf("list js/** served as JavaScript: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no js/** files served as JavaScript")
	}
	if _, ok := out["js/app.js"]; !ok {
		return nil, fmt.Errorf("js/app.js missing from the client files")
	}
	return out, nil
}

// clientJS is every file the page can load from js/, by name.
func clientJS(t *testing.T) map[string]string {
	t.Helper()
	out, err := clientJSFiles(Static(false))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClientJSFiles(t *testing.T) {
	good := fstest.MapFS{
		"js/app.js":      {Data: []byte("a")},
		"js/deep/x.mjs":  {Data: []byte("x")},
		"js/data.json":   {Data: []byte("{}")},
		"css/outside.js": {Data: []byte("o")},
		// The generated contract is in the map like any module (claim 3.6).
		"js/contract.gen.js": {Data: []byte("g")},
	}
	got, err := clientJSFiles(good)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["js/app.js"] != "a" || got["js/deep/x.mjs"] != "x" || got["js/contract.gen.js"] != "g" {
		t.Errorf("clientJSFiles = %v, want js/app.js, js/deep/x.mjs and js/contract.gen.js only", got)
	}
	if _, err := clientJSFiles(fstest.MapFS{"js/data.json": {Data: []byte("{}")}}); err == nil {
		t.Error("expected an error when no file is served as JavaScript")
	}
	if _, err := clientJSFiles(fstest.MapFS{"js/other.js": {Data: []byte("o")}}); err == nil {
		t.Error("expected an error when js/app.js is missing")
	}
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
		if !isAllowedScriptSrc("/dev/js/app.js") {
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
			{"list quests", "api('GET', `/households/${h.id}/quests?limit=${MAX_PAGE_SIZE}`)"},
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

// importFrom matches a static import of a sibling module, including dotted
// basenames such as './contract.gen.js'.
var importFrom = regexp.MustCompile(`(?m)^\s*import\b[^;]*?\bfrom\s+['"]\./([\w-]+(?:\.[\w-]+)*\.js)['"]`)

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
// app.js (the entry); household.js imports only api.js, dom.js, state.js
// and the generated limits;
// dom.js and state.js import no section module; every import names a file
// that exists; and the graph has no cycle.
func importRuleViolations(g map[string][]string) []string {
	var out []string
	allowed := map[string][]string{
		"household.js": {"api.js", "contract.gen.js", "dom.js", "state.js"},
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
			"js/quests.js":    "import { x } from './family.js';\nimport { boot } from './app.js';\nimport { LIMITS } from './contract.gen.js';",
			"js/family.js":    "import {\n  y,\n} from './quests.js';",
			"js/household.js": "import { questsTab } from './quests.js';",
			"js/dom.js":       "import { state } from './state.js';",
			"js/state.js":     "",
			"js/api.js":       "",
		}
		got := strings.Join(importRuleViolations(importGraph(bad)), "\n")
		for _, want := range []string{"quests.js imports app.js", "household.js may not import quests.js", "dom.js may not import state.js", "quests.js imports missing contract.gen.js", "import cycle"} {
			if !strings.Contains(got, want) {
				t.Errorf("expected violation %q, got:\n%s", want, got)
			}
		}
		if !exportLet.MatchString("export let activeMember = null;") {
			t.Error("expected detector to flag an exported let")
		}
	})
	// The graph is keyed by base name, so it reads the flat top-level modules;
	// nested files would collide by base name. The export rule reads every module.
	files := clientJS(t)
	top := map[string]string{}
	for name, src := range files {
		if path.Dir(name) == "js" {
			top[name] = src
		}
	}
	g := importGraph(top)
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
