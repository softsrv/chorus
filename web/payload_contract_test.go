package web

import (
	"fmt"
	"io/fs"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// One request-body guard covers both browser clients: the family app
// (web/app/js) and the dev client (web/static/js). It reads every call of the
// API helpers with the route guard's call reader (browserRouteSource.calls)
// and checks the body against the route's request type in the generated
// contract (API_ROUTES, API_TYPES, API_REQUIRED, read by loadAPIContract):
//   - every top-level key must be a field of that type, and a literal value
//     must be of that field's kind;
//   - on every conditional branch, the body must carry all of the type's
//     required keys (an absent or undefined body is an empty one). Each shape
//     is composed from its writes in source order, spreads included: the last
//     write of a key wins, and a key whose final value is a literal undefined
//     is not sent (JSON omits it), whatever it held before;
//   - a route with no request type takes no body (absent, undefined or {});
//   - a body sent to a route missing from API_ROUTES, or by a call whose route
//     cannot be resolved, fails.
// A body is read when it is an object literal, a conditional of them, or a
// local toBody(...) call; spreads of those are read too. It is a source check,
// not dataflow: a call whose body has any part it cannot read passes only
// through browserPayloadUnresolvedBodies, one entry per call site.

var browserBodyKey = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// browserBodyField is one `key: value` write of a body, value empty for
// shorthand; undef marks a value that is literally undefined.
type browserBodyField struct {
	tok   catchToken
	name  string
	value []catchToken
	undef bool
}

func wholeGroup(ts []catchToken, open string) bool {
	return len(ts) >= 2 && ts[0].kind == open && catchGroupEnd(ts, 0) == len(ts)-1
}

// bodyGap is one part of a body the reader cannot resolve.
type bodyGap struct {
	kind string // "body", "spread" or "member"
	ts   []catchToken
}

// maxBodyAlternatives bounds the shapes one body may expand into (each
// conditional spread doubles them); past it the body counts as unreadable.
const maxBodyAlternatives = 64

// bodyAlternatives reads a body argument as the shapes it can take, each the
// top-level fields of one object. gaps lists what cannot be read; a literal
// that is not an object is returned as literal.
func (js browserRouteSource) bodyAlternatives(site int, ts []catchToken) (alts [][]browserBodyField, gaps []bodyGap, literal string) {
	ts = unwrapCatchParens(ts)
	if obj, ok := js.bodyObject(site, ts); ok {
		alts, gaps = js.objectAlternatives(obj)
		for i := range alts {
			alts[i] = composeWrites(alts[i])
		}
		return alts, gaps, ""
	}
	if question, colon := js.ternary(ts); question >= 0 {
		yes, yesGaps, yesLit := js.bodyAlternatives(site, ts[question+1:colon])
		no, noGaps, noLit := js.bodyAlternatives(site, ts[colon+1:])
		if yesLit != "" || noLit != "" {
			return nil, []bodyGap{{"body", ts}}, ""
		}
		return append(yes, no...), append(yesGaps, noGaps...), ""
	}
	if kind, ok := js.literalKind(ts); ok {
		return nil, nil, kind
	}
	return nil, []bodyGap{{"body", ts}}, ""
}

// objectAlternatives reads an object literal's `{...}` tokens. A spread of an
// object, or of a conditional of objects, adds its keys to every shape (one
// shape per branch); any other spread, a computed key or a method is a gap.
// Only the object's own top-level keys count: a nested object is a value.
func (js browserRouteSource) objectAlternatives(obj []catchToken) (alts [][]browserBodyField, gaps []bodyGap) {
	alts = [][]browserBodyField{{}}
	for _, piece := range splitTopLevel(obj[1 : len(obj)-1]) {
		switch {
		case len(piece) == 0:
		case len(piece) >= 3 && piece[0].kind == "." && piece[1].kind == "." && piece[2].kind == ".":
			sub, subGaps, ok := js.spreadAlternatives(piece[3:])
			gaps = append(gaps, subGaps...)
			if !ok {
				gaps = append(gaps, bodyGap{"spread", piece})
			}
			if len(sub) == 0 {
				continue
			}
			if len(alts)*len(sub) > maxBodyAlternatives {
				return nil, append(gaps, bodyGap{"spread", piece})
			}
			var next [][]browserBodyField
			for _, a := range alts {
				for _, b := range sub {
					next = append(next, append(slices.Clone(a), b...))
				}
			}
			alts = next
		case len(piece) == 1 && browserBodyKey.MatchString(piece[0].kind):
			// { undefined } writes the key "undefined" with an undefined value.
			alts = withField(alts, browserBodyField{tok: piece[0], name: piece[0].kind, undef: piece[0].kind == "undefined"})
		case len(piece) >= 3 && piece[1].kind == ":":
			name := piece[0].kind
			if literal, ok := routeQuoted(js.text(piece[:1])); ok && piece[0].kind == "literal" {
				name = literal
			} else if !browserBodyKey.MatchString(name) {
				gaps = append(gaps, bodyGap{"member", piece})
				continue
			}
			alts = withField(alts, browserBodyField{tok: piece[0], name: name, value: piece[2:], undef: undefinedValue(piece[2:])})
		default:
			gaps = append(gaps, bodyGap{"member", piece})
		}
	}
	return alts, gaps
}

// undefinedValue reports whether a property value is literally undefined:
// `undefined` or `void x` of one operand, parenthesised or not.
func undefinedValue(v []catchToken) bool {
	v = unwrapCatchParens(v)
	return len(v) == 1 && v[0].kind == "undefined" || len(v) == 2 && v[0].kind == "void"
}

// composeWrites turns one shape's ordered writes (its own properties and
// those of the spreads it reads, in source order) into the keys the object
// holds: the last write of a key wins, and only then is a key whose final
// value is undefined dropped, as JSON.stringify (api.js) omits it. Keys keep
// the order of their first write, as a JS object does.
func composeWrites(writes []browserBodyField) []browserBodyField {
	at := map[string]int{}
	out := []browserBodyField{}
	for _, w := range writes {
		if i, ok := at[w.name]; ok {
			out[i] = w
			continue
		}
		at[w.name] = len(out)
		out = append(out, w)
	}
	return slices.DeleteFunc(out, func(f browserBodyField) bool { return f.undef })
}

func withField(alts [][]browserBodyField, field browserBodyField) [][]browserBodyField {
	for i := range alts {
		alts[i] = append(alts[i], field)
	}
	return alts
}

// spreadAlternatives reads what follows a spread: an object or a conditional
// of objects. ok is false when any branch cannot be read; the readable
// branches are still returned so their keys are checked.
func (js browserRouteSource) spreadAlternatives(ts []catchToken) (alts [][]browserBodyField, gaps []bodyGap, ok bool) {
	ts = unwrapCatchParens(ts)
	if wholeGroup(ts, "{") {
		alts, gaps = js.objectAlternatives(ts)
		return alts, gaps, true
	}
	question, colon := js.ternary(ts)
	if question < 0 {
		return nil, nil, false
	}
	yes, yesGaps, yesOK := js.spreadAlternatives(ts[question+1 : colon])
	no, noGaps, noOK := js.spreadAlternatives(ts[colon+1:])
	return append(yes, no...), append(yesGaps, noGaps...), yesOK && noOK
}

// ternary finds the top-level ? and its matching : in a conditional, skipping
// ?. and ??; it returns -1, -1 when the tokens are not one.
func (js browserRouteSource) ternary(ts []catchToken) (question, colon int) {
	question = -1
	nested := 0
	for i := 0; i < len(ts); i++ {
		switch ts[i].kind {
		case "(", "[", "{":
			end := catchGroupEnd(ts, i)
			if end < 0 {
				return -1, -1
			}
			i = end
		case "?":
			if i+1 < len(ts) && (ts[i+1].kind == "." || ts[i+1].kind == "?") || i > 0 && ts[i-1].kind == "?" {
				continue
			}
			if question < 0 {
				question = i
			} else {
				nested++
			}
		case ":":
			if question < 0 {
				return -1, -1
			}
			if nested == 0 {
				return question, i
			}
			nested--
		}
	}
	return -1, -1
}

// singleTemplate reports whether ts is exactly one template literal.
func (js browserRouteSource) singleTemplate(ts []catchToken) bool {
	if len(ts) < 2 || js.text(ts[:1]) != "`" || js.text(ts[len(ts)-1:]) != "`" {
		return false
	}
	for i := 1; i < len(ts)-1; i++ {
		switch {
		case ts[i].kind == "{":
			i = catchGroupEnd(ts, i)
			if i < 0 {
				return false
			}
		case js.text(ts[i:i+1]) == "`":
			return false
		}
	}
	return true
}

// literalKind classifies a value written as one literal: string, integer,
// number (not whole), bool, null, array or object. Anything computed is not
// a literal.
func (js browserRouteSource) literalKind(v []catchToken) (string, bool) {
	isNumber := func(tok catchToken) bool {
		return browserNumberToken.FindString(tok.kind) == tok.kind && tok.kind != ""
	}
	switch {
	case len(v) == 1 && v[0].kind == "null":
		return "null", true
	case len(v) == 1 && (v[0].kind == "true" || v[0].kind == "false"):
		return "bool", true
	case len(v) == 1 && v[0].kind == "literal":
		text := js.text(v)
		return "string", strings.HasPrefix(text, "'") || strings.HasPrefix(text, `"`)
	case len(v) == 1 && isNumber(v[0]) || len(v) == 2 && (v[0].kind == "-" || v[0].kind == "+") && isNumber(v[1]):
		digits := strings.ReplaceAll(v[len(v)-1].kind, "_", "")
		if _, err := strconv.ParseInt(digits, 0, 64); err == nil {
			return "integer", true
		}
		if f, err := strconv.ParseFloat(digits, 64); err == nil && f == math.Trunc(f) {
			return "integer", true
		}
		return "number", true
	case js.singleTemplate(v):
		return "string", true
	case wholeGroup(v, "["):
		return "array", true
	case wholeGroup(v, "{"):
		return "object", true
	}
	return "", false
}

// browserLiteralFits reports whether a literal of kind may be sent for a
// field declared typ (the generated vocabulary: string, integer, bool, uuid,
// datetime, date, [x], @x, each optionally |null).
func browserLiteralFits(kind, typ string) bool {
	base, nullable := strings.CutSuffix(typ, "|null")
	switch kind {
	case "null":
		return nullable
	case "string":
		return slices.Contains([]string{"string", "uuid", "datetime", "date"}, base)
	case "integer":
		return base == "integer" || base == "number"
	case "number":
		return base == "number"
	case "bool":
		return base == "bool"
	case "array":
		return strings.HasPrefix(base, "[")
	case "object":
		return strings.HasPrefix(base, "@")
	}
	return false
}

// localToBody finds the `const toBody = (v) => ({ ... })` that a use at site
// sees: the latest one declared in the use's own or an enclosing block.
func (js browserRouteSource) localToBody(site int) ([]catchToken, bool) {
	for i := site - 1; i >= 0; i-- {
		if js.tokens[i].kind != "toBody" || i == 0 || js.tokens[i-1].kind != "const" || i+2 >= len(js.tokens) || js.tokens[i+1].kind != "=" {
			continue
		}
		if scope := js.scopes[i]; !slices.Equal(scope, js.scopes[site][:min(len(scope), len(js.scopes[site]))]) {
			continue
		}
		arrow := i + 2
		if js.tokens[arrow].kind == "(" {
			arrow = catchGroupEnd(js.tokens, arrow) + 1
		} else {
			arrow++
		}
		if arrow <= 0 || arrow+1 >= len(js.tokens) || js.tokens[arrow].kind != "=>" || js.tokens[arrow+1].kind != "(" {
			return nil, false
		}
		end := catchGroupEnd(js.tokens, arrow+1)
		if end < 0 {
			return nil, false
		}
		body := js.tokens[arrow+2 : end]
		return body, wholeGroup(body, "{")
	}
	return nil, false
}

// bodyObject returns the object literal a body argument stands for: itself,
// or the one a local toBody(...) call builds.
func (js browserRouteSource) bodyObject(site int, body []catchToken) ([]catchToken, bool) {
	if wholeGroup(body, "{") {
		return body, true
	}
	if len(body) >= 3 && body[0].kind == "toBody" && body[1].kind == "(" && catchGroupEnd(body, 1) == len(body)-1 {
		return js.localToBody(site)
	}
	return nil, false
}

func (js browserRouteSource) at(tok catchToken) string {
	line, col := browserCatchLocation(js.src[:tok.start])
	return fmt.Sprintf("%s:%d:%d", js.file, line, col)
}

// unresolvedSite is one live call whose body has a part the reader cannot
// resolve; reason says which.
type unresolvedSite struct{ file, text, where, reason string }

// payloadProblems checks every body this file sends and returns the problems
// and the calls whose body cannot be fully read.
func (js browserRouteSource) payloadProblems(c apiContract, prefix, household string) (problems []string, sites []unresolvedSite) {
	for _, call := range js.calls(household) {
		if call.indirect {
			problems = append(problems, call.where+": cannot read the arguments of an indirect call for body check")
			continue
		}
		var body []catchToken
		if len(call.args) >= 3 {
			body = unwrapCatchParens(call.args[2])
			if undefinedValue(body) {
				body = nil // only undefined omits the body; null is one
			}
		}
		if !call.resolved {
			if len(body) > 0 {
				problems = append(problems, call.where+": cannot resolve API method/path for body check")
			}
			continue
		}
		route := call.method + " " + call.pathname
		entry, known := c.routes[call.method+" "+prefix+call.pathname]
		if !known {
			if len(body) > 0 {
				problems = append(problems, call.where+": sends a body, but API_ROUTES has no "+route)
			}
			continue
		}
		alts := [][]browserBodyField{{}} // no body is an empty one
		var gaps []bodyGap
		literal := ""
		if len(body) > 0 {
			alts, gaps, literal = js.bodyAlternatives(call.site, body)
		}
		if entry.request == "" {
			empty := literal == "" && len(gaps) == 0
			for _, alt := range alts {
				empty = empty && len(alt) == 0
			}
			if !empty {
				problems = append(problems, call.where+": "+route+" takes no body, but one is sent")
			}
			continue
		}
		if literal != "" {
			problems = append(problems, fmt.Sprintf("%s: %s expects a %s object, not a %s literal", call.where, route, entry.request, literal))
			continue
		}
		// Each written key is checked once, however many shapes carry it.
		seen := map[int]bool{}
		for _, alt := range alts {
			for _, field := range alt {
				if seen[field.tok.start] {
					continue
				}
				seen[field.tok.start] = true
				typ, declared := c.kinds[entry.request][field.name]
				if !declared {
					problems = append(problems, fmt.Sprintf("%s: body key %q is not a field of %s (%s)", js.at(field.tok), field.name, entry.request, route))
					continue
				}
				if kind, ok := js.literalKind(unwrapCatchParens(field.value)); ok && !browserLiteralFits(kind, typ) {
					problems = append(problems, fmt.Sprintf("%s: body key %q is a %s literal (%s), but %s.%s is %s", js.at(field.tok), field.name, kind, js.text(field.value), entry.request, field.name, typ))
				}
			}
		}
		if len(gaps) > 0 {
			// An unreadable part may carry the required keys: the exception
			// entry vouches for the call; its readable keys are still checked.
			var reasons []string
			for _, gap := range gaps {
				switch gap.kind {
				case "member":
					reasons = append(reasons, "a member of the "+route+" body")
				default:
					reasons = append(reasons, gap.kind+" "+js.text(gap.ts)+" of "+route)
				}
			}
			sites = append(sites, unresolvedSite{js.file, call.text, call.where, strings.Join(slices.Compact(reasons), "; ")})
			continue
		}
		for _, alt := range alts {
			for _, key := range c.required[entry.request] {
				if !slices.ContainsFunc(alt, func(f browserBodyField) bool { return f.name == key }) {
					problems = append(problems, fmt.Sprintf("%s: %s body is missing required %q of %s on one branch", call.where, route, key, entry.request))
				}
			}
		}
	}
	return problems, sites
}

// browserPayloadException lists one call whose body cannot be read: the file
// and the exact call text it matches, an ordinal when the same text appears
// more than once in the file (1-based; 0 means the text is unique), and why.
type browserPayloadException struct {
	file, call string
	nth        int
	reason     string
}

// browserPayloadUnresolvedCount pins, per client tree, the number of call
// sites the list covers: one per entry.
var browserPayloadUnresolvedCount = map[string]int{"app": 13, "static": 19}

const (
	bodyFromForm   = "the body is a local built from form fields, not a literal at the call"
	bodyFromHelper = "the body is built by memberBody (store.js), the acting member's id and PIN"
	bodyFormValues = "the body is the form's values; its keys are the form's field names"
	bodyFromAct    = "the act wrapper passes the active member's { member_id, pin } (household.js activeMemberAction)"
	bodyFromDecide = "the act/actReward wrapper (quests.js) passes {}; the route takes an empty body"
)

// browserPayloadUnresolvedBodies is the one closed list of unreadable bodies
// for both clients.
var browserPayloadUnresolvedBodies = []browserPayloadException{
	// Family app.
	{"app/js/grownups.js", "admin('PUT', hpath(`/combos/${c.id}`), body)", 0, "combo " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/combos'), body)", 0, "combo " + bodyFromForm},
	{"app/js/grownups.js", "admin('PUT', hpath(`/quests/${q.id}`), body)", 0, "quest " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/quests'), body)", 0, "quest " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/quests'), { ...body, for_member_id: id })", 0, "the quest form's local body spread with the target member"},
	{"app/js/grownups.js", "admin('PUT', hpath(`/rewards/${r.id}`), body)", 0, "reward " + bodyFromForm},
	{"app/js/grownups.js", "admin('POST', hpath('/rewards'), body)", 0, "reward " + bodyFromForm},
	{"app/js/tools.js", "ctx.admin('PUT', ctx.hpath('/word-of-the-day'), body)", 0, "word of the day " + bodyFromForm},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/accept`, memberBody(member.id))", 0, "accept " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/done`, { ...memberBody(member.id), word: q.word?.word ?? null })", 0, "done spreads " + bodyFromHelper + ", plus the word Examine showed"},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/abandon`, memberBody(member.id))", 0, "abandon " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/share`, { ...memberBody(member.id), target_member_id: target.id, target_pin: targetPin })", 0, "share spreads " + bodyFromHelper},
	{"app/js/member.js", "api('POST', `/households/${hid}/rewards/${r.id}/redeem`, memberBody(member.id))", 0, "redeem " + bodyFromHelper},
	// Dev client.
	{"static/js/account.js", "api('PUT', '/me', v)", 0, "profile " + bodyFormValues},
	{"static/js/account.js", "api('POST', '/me/password', v)", 0, "password change " + bodyFormValues},
	{"static/js/account.js", "api('DELETE', '/me', v)", 1, "delete account (password) " + bodyFormValues},
	{"static/js/account.js", "api('DELETE', '/me', v)", 2, "delete account (email, passwordless) " + bodyFormValues},
	{"static/js/app.js", "api('POST', '/households', v)", 0, "new household " + bodyFormValues},
	{"static/js/auth.js", "publicApi('POST', '/auth/login', { ...v, device_name: DEVICE_NAME })", 0, "login spreads " + bodyFormValues},
	{"static/js/auth.js", "publicApi('POST', '/auth/register', { ...v, timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || '' })", 0, "register spreads " + bodyFormValues},
	{"static/js/auth.js", "publicApi('POST', '/auth/forgot-password', v)", 0, "forgot password " + bodyFormValues},
	{"static/js/family.js", "adminRequest('POST', `${base}/${m.id}/points-adjustments`, body)", 0, "points adjustment " + bodyFromForm},
	{"static/js/family.js", "adminRequest('POST', base, body)", 0, "new member " + bodyFromForm},
	{"static/js/quests.js", "api('POST', `/households/${h.id}/quests/${q.id}/accept`, body)", 0, "accept: " + bodyFromAct},
	{"static/js/quests.js", "api('POST', `/households/${h.id}/quests/${q.id}/share`, { ...body, target_member_id: m.id, target_pin: targetPin })", 0, "share spreads " + bodyFromAct},
	{"static/js/quests.js", "api('POST', `/households/${h.id}/quests/${q.id}/done`, body)", 0, "done: " + bodyFromAct},
	{"static/js/quests.js", "api('POST', `/households/${h.id}/quests/${q.id}/abandon`, body)", 0, "abandon: " + bodyFromAct},
	{"static/js/quests.js", "adminRequest('POST', `/households/${h.id}/quest-completions/${q.completion_id}/approve`, body)", 0, "completion approve: " + bodyFromDecide},
	{"static/js/quests.js", "adminRequest('POST', `/households/${h.id}/quest-completions/${q.completion_id}/reject`, body)", 0, "completion reject: " + bodyFromDecide},
	{"static/js/quests.js", "adminRequest('POST', `/households/${h.id}/reward-redemptions/${r.id}/approve`, body)", 0, "redemption approve: " + bodyFromDecide},
	{"static/js/quests.js", "adminRequest('POST', `/households/${h.id}/reward-redemptions/${r.id}/reject`, body)", 0, "redemption reject: " + bodyFromDecide},
	{"static/js/rewards.js", "api('POST', `${base}/${r.id}/redeem`, body)", 0, "redeem: " + bodyFromAct},
}

// unresolvedBodyListProblems checks the exceptions against the live unresolved
// sites, one to one: an entry with no site is stale, an entry matching several
// sites is ambiguous, a site no entry matches is unlisted, a blank reason or a
// wrong matched count fails.
func unresolvedBodyListProblems(entries []browserPayloadException, sites []unresolvedSite, wantMatched int) []string {
	var problems []string
	type textKey struct{ file, text string }
	byText := map[textKey][]int{}
	for i, site := range sites {
		k := textKey{site.file, site.text}
		byText[k] = append(byText[k], i)
	}
	claimed := map[int]bool{}
	seen := map[browserPayloadException]bool{}
	matched := 0
	for _, e := range entries {
		label := fmt.Sprintf("exception %s %s", e.file, e.call)
		if strings.TrimSpace(e.reason) == "" {
			problems = append(problems, label+": the reason is blank")
		}
		key := e
		key.reason = ""
		if seen[key] {
			problems = append(problems, label+": listed twice")
			continue
		}
		seen[key] = true
		candidates := byText[textKey{e.file, e.call}]
		switch {
		case e.nth < 0:
			problems = append(problems, label+": nth is negative")
		case len(candidates) == 0 || e.nth > len(candidates):
			problems = append(problems, label+": stale, no unresolved call site matches")
		case e.nth == 0 && len(candidates) > 1:
			problems = append(problems, fmt.Sprintf("%s: ambiguous, it matches %d call sites (set nth)", label, len(candidates)))
			for _, i := range candidates {
				claimed[i] = true // reported once, here
			}
		default:
			site := candidates[0]
			if e.nth > 0 {
				site = candidates[e.nth-1]
			}
			if claimed[site] {
				problems = append(problems, label+": matches a site another entry already covers")
				continue
			}
			claimed[site] = true
			matched++
		}
	}
	for i, site := range sites {
		if !claimed[i] {
			problems = append(problems, fmt.Sprintf("%s: %s cannot be read; no exception lists the call %s", site.where, site.reason, site.text))
		}
	}
	if matched != wantMatched {
		problems = append(problems, fmt.Sprintf("exceptions match %d call sites, want %d", matched, wantMatched))
	}
	return problems
}

// browserPayloadProblems checks every file (name -> source) against the
// contract and the exceptions list, one to one, and returns the problems
// sorted.
func browserPayloadProblems(files map[string]string, c apiContract, prefix, household string, entries []browserPayloadException, wantMatched int) []string {
	var problems []string
	var sites []unresolvedSite
	for _, name := range slices.Sorted(maps.Keys(files)) {
		got, unresolved := newBrowserRouteSource(name, files[name]).payloadProblems(c, prefix, household)
		problems = append(problems, got...)
		sites = append(sites, unresolved...)
	}
	problems = append(problems, unresolvedBodyListProblems(entries, sites, wantMatched)...)
	slices.Sort(problems)
	return slices.Compact(problems)
}

func readAPIContract(t *testing.T) apiContract {
	t.Helper()
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := loadAPIContract(string(src))
	if err != nil {
		t.Fatalf("app/%s: %v", apiFieldModule, err)
	}
	if len(contract.routes) == 0 || len(contract.types) == 0 {
		t.Fatalf("app/%s: no routes or types read", apiFieldModule)
	}
	return contract
}

// payloadSources reads a client's served JavaScript under js/ through the
// shared servedJSFiles walk, keyed by tree/js/... (the reader recognizes the
// forwarding wrappers by that web-relative path).
func payloadSources(assets fs.FS, tree string) (map[string]string, error) {
	files, err := servedJSFiles(assets, "js")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(files))
	for name, src := range files {
		out[path.Join(tree, name)] = src
	}
	return out, nil
}
