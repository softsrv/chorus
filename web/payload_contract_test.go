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
	"testing/fstest"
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
	{"app/js/member.js", "api('POST', `/households/${hid}/quests/${q.id}/done`, memberBody(member.id))", 0, "done " + bodyFromHelper},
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

func TestBrowserPayloadFields(t *testing.T) {
	contract := readAPIContract(t)
	for _, client := range []struct {
		tree      string
		fs        fs.FS
		household bool // the family app's grown-up calls go through hpath
	}{
		{"app", App(false), true},
		{"static", Static(false), false},
	} {
		t.Run(client.tree, func(t *testing.T) {
			files, err := payloadSources(client.fs, client.tree)
			if err != nil || len(files) == 0 {
				t.Fatalf("list %s/js: %v (%d files)", client.tree, err, len(files))
			}
			apiFile := client.tree + "/js/api.js"
			prefix, err := newBrowserRouteSource(apiFile, files[apiFile]).prefix()
			if err != nil {
				t.Fatal(err)
			}
			household := ""
			if client.household {
				const grownups = "app/js/grownups.js"
				if household, err = newBrowserRouteSource(grownups, files[grownups]).householdPrefix(); err != nil {
					t.Fatal(err)
				}
			}
			var entries []browserPayloadException
			for _, e := range browserPayloadUnresolvedBodies {
				if strings.HasPrefix(e.file, client.tree+"/") {
					entries = append(entries, e)
				}
			}
			for _, problem := range browserPayloadProblems(files, contract, prefix, household, entries, browserPayloadUnresolvedCount[client.tree]) {
				t.Error(problem)
			}
		})
	}
	t.Run("every entry names a client", func(t *testing.T) {
		total := 0
		for _, n := range browserPayloadUnresolvedCount {
			total += n
		}
		if len(browserPayloadUnresolvedBodies) != total {
			t.Fatalf("%d entries, want %d", len(browserPayloadUnresolvedBodies), total)
		}
		for _, e := range browserPayloadUnresolvedBodies {
			if !strings.HasPrefix(e.file, "app/") && !strings.HasPrefix(e.file, "static/") {
				t.Errorf("exception %s %s names no client tree", e.file, e.call)
			}
		}
	})
}

const browserPayloadMiniContract = `export const API_FIELDS = ["x"];
export const API_ROUTES = {
  "POST /things": {"request":"@thing","response":null},
  "DELETE /things/{thingID}": {"request":null,"response":null},
  "POST /things/{thingID}/pin": {"request":"@pinBody","response":null},
  "POST /things/{thingID}/empty": {"request":"@emptyBody","response":null},
};
export const API_TYPES = {
  "emptyBody": {},
  "pinBody": {"pin":"string|null"},
  "thing": {"name":"string","points":"integer|null","ok":"bool","ids":"[uuid]","when":"date|null","opt?":"string","owner":"@pinBody|null"},
};
export const API_REQUIRED = {
  "emptyBody": [],
  "pinBody": [],
  "thing": [],
};
`

func TestBrowserPayloadRejectDrift(t *testing.T) {
	contract, err := loadAPIContract(browserPayloadMiniContract)
	if err != nil {
		t.Fatal(err)
	}
	const pin = "api('POST', `/things/${t.id}/pin`, "
	const toBodyOf = "function f() { const toBody = (v) => ({ name: v.name, %s }); return api('POST', '/things', toBody(v)); }"
	const pinCall = "api('POST', `/things/${t.id}/pin`, payload)"
	listed := func(nth int) browserPayloadException {
		return browserPayloadException{"static/js/x.js", pinCall, nth, "built elsewhere"}
	}
	type table = []browserPayloadException
	tests := []struct {
		name, js string
		table    table
		want     []string // substrings, one problem each; none means clean
	}{
		// 1.1: keys.
		{"valid literal", `api('POST', '/things', { name: 'a', points: 3, ok: true, ids: [], when: null, opt: 'x', owner: null })`, nil, nil},
		{"unknown key", `api('POST', '/things', { name: 'a', pionts: 3 })`, nil, []string{`static/js/x.js:1:37: body key "pionts" is not a field of thing`}},
		{"key on another route's type", `api('POST', '/things', { pin: 'a' })`, nil, []string{`"pin" is not a field of thing`}},
		{"quoted unknown key", `api('POST', '/things', { 'nmae': 'a' })`, nil, []string{`"nmae" is not a field`}},
		{"unknown shorthand key", `const pinn = 1; api('POST', '/things', { name: 'a', pinn })`, nil, []string{`"pinn" is not a field`}},
		{"known shorthand key", `api('POST', '/things', { name, ok })`, nil, nil},
		{"unknown key after an allowed spread", `api('POST', '/things', { ...v, nmae: 1 })`, table{{"static/js/x.js", "api('POST', '/things', { ...v, nmae: 1 })", 0, "v is built elsewhere"}}, []string{`"nmae" is not a field`}},
		{"unlisted spread", `api('POST', '/things', { ...v, name: 'a' })`, nil, []string{`spread ...v of POST /things cannot be read`}},
		{"partly unreadable conditional spread", `api('POST', '/things', { ...(v ? payload : { bogus: 1 }) })`, nil, []string{`spread ...(v ? payload : { bogus: 1 })`, `"bogus" is not a field`}},
		{"unknown key in a conditional spread", `api('POST', '/things', { ...(v ? {} : { bogus: 1 }), name: 'a' })`, nil, []string{`"bogus" is not a field`}},
		{"known key in a conditional spread", `api('POST', '/things', { ...(v ? {} : { points: 1 }), name: 'a' })`, nil, nil},
		{"computed key", `api('POST', '/things', { [k]: 1 })`, nil, []string{`a member of the POST /things body cannot be read`}},
		{"unknown key via toBody", fmt.Sprintf(toBodyOf, "bogus: 1"), nil, []string{`"bogus" is not a field of thing`}},
		{"known key via toBody", fmt.Sprintf(toBodyOf, "points: toNum(v.points)"), nil, nil},
		{"nearest enclosing toBody wins", "function a() { const toBody = (v) => ({ bogus: 1 }); } " + fmt.Sprintf(toBodyOf, "ok: true"), nil, nil},
		{"toBody in a sibling block is not visible", "function a() { const toBody = (v) => ({ name: 1 }); } function b() { return api('POST', '/things', toBody(v)); }", nil, []string{`body toBody(v) of POST /things cannot be read`}},
		{"body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, { force: true })`, nil, []string{`DELETE /things/{id} takes no body`}},
		{"identifier body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, body)`, nil, []string{`takes no body`}},
		{"no body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `)`, nil, nil},
		{"explicit undefined with options", `api('DELETE', ` + "`/things/${t.id}`" + `, (undefined), opts)`, nil, nil},
		{"undefined is only exempt as the whole body", `api('DELETE', ` + "`/things/${t.id}`" + `, undefined ?? body)`, nil, []string{`takes no body`}},
		{"null is a body", `api('DELETE', ` + "`/things/${t.id}`" + `, null)`, nil, []string{`takes no body`}},
		{"unknown route", `api('PUT', '/things', { name: 'a' })`, nil, []string{`API_ROUTES has no PUT /things`}},
		{"unresolved route with body", `api('POST', route, { name: 'a' })`, nil, []string{`cannot resolve API method/path for body check`}},
		{"literal null is not an object", `api('POST', '/things', null)`, nil, []string{`expects a thing object, not a null literal`}},
		{"empty body type takes no keys", `api('POST', ` + "`/things/${t.id}/empty`" + `, { a: 1 })`, nil, []string{`"a" is not a field of emptyBody`}},
		{"empty body type takes {}", `api('POST', ` + "`/things/${t.id}/empty`" + `, {})`, nil, nil},
		// 1.2: literal kinds.
		{"string on integer", `api('POST', '/things', { points: 'x' })`, nil, []string{`"points" is a string literal ('x'), but thing.points is integer|null`}},
		{"number on string", pin + `{ pin: 5 })`, nil, []string{`"pin" is a integer literal (5), but pinBody.pin is string|null`}},
		{"negative number on string", pin + `{ pin: -5 })`, nil, []string{`pinBody.pin is string|null`}},
		{"fraction on integer", `api('POST', '/things', { points: 1.5 })`, nil, []string{`is a number literal (1.5)`}},
		{"whole float on integer", `api('POST', '/things', { points: 2.0, name: 'a' })`, nil, nil},
		{"null on non-nullable", `api('POST', '/things', { name: null })`, nil, []string{`is a null literal (null), but thing.name is string`}},
		{"null on nullable", pin + `{ pin: null })`, nil, nil},
		{"bool on string", `api('POST', '/things', { name: true })`, nil, []string{`is a bool literal`}},
		{"string on bool", `api('POST', '/things', { ok: 'yes' })`, nil, []string{`thing.ok is bool`}},
		{"template on integer", "api('POST', '/things', { points: `${n}` })", nil, []string{`is a string literal`}},
		{"string on a date", `api('POST', '/things', { when: '2026-01-02' })`, nil, nil},
		{"number on a date", `api('POST', '/things', { when: 20260102 })`, nil, []string{`thing.when is date|null`}},
		{"object on array", `api('POST', '/things', { ids: {} })`, nil, []string{`is a object literal`}},
		{"string on array", `api('POST', '/things', { ids: 'a' })`, nil, []string{`thing.ids is [uuid]`}},
		{"array on string", `api('POST', '/things', { name: [] })`, nil, []string{`is a array literal`}},
		{"object on object", `api('POST', '/things', { owner: { pin: 'a' } })`, nil, nil},
		{"string on an object field", `api('POST', '/things', { owner: 'a' })`, nil, []string{`thing.owner is @pinBody|null`}},
		{"kind via toBody", fmt.Sprintf(toBodyOf, "points: 'x'"), nil, []string{`is a string literal ('x')`}},
		{"computed values are not literals", `api('POST', '/things', { points: v ? 'x' : 1, name: a + 'b', ok: !!v, ids: [].concat(a) })`, nil, nil},
		{"concatenated templates are not one literal", "api('POST', '/things', { points: `a` + `b` })", nil, nil},
		// 1.3: unreadable bodies, one exception entry per call site.
		{"unnamed identifier body", pin + `payload)`, nil, []string{`static/js/x.js:1:1: api: body payload of POST /things/{id}/pin cannot be read`}},
		{"named identifier body", pin + `payload)`, table{listed(0)}, nil},
		{"unnamed call body", pin + `build())`, nil, []string{`body build() of POST`}},
		{"a second identical site is ambiguous", pin + `payload); ` + pin + `payload)`, table{listed(0)}, []string{`ambiguous, it matches 2 call sites`, `exceptions match 0 call sites, want 1`}},
		{"ordinals cover their sites", pin + `payload); ` + pin + `payload)`, table{listed(1), listed(2)}, nil},
		{"an ordinal past the sites is stale", pin + `payload)`, table{listed(1), listed(2)}, []string{"exception static/js/x.js " + pinCall + ": stale", `exceptions match 1 call sites, want 2`}},
		{"entry for another body text", pin + `payload)`, table{{"static/js/x.js", "api('POST', `/things/${t.id}/pin`, other)", 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"entry for another route", pin + `payload)`, table{{"static/js/x.js", "api('POST', '/things', payload)", 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"entry for another file", pin + `payload)`, table{{"static/js/y.js", pinCall, 0, "r"}}, []string{`body payload of POST`, `stale, no unresolved call site matches`, `want 1`}},
		{"stale entry with no site", `api('POST', '/things', { name: 'a' })`, table{listed(0)}, []string{"exception static/js/x.js " + pinCall + ": stale", `want 1`}},
		{"entry on a route with no request type is stale", `api('DELETE', ` + "`/things/${t.id}`" + `, payload)`, table{{"static/js/x.js", "api('DELETE', `/things/${t.id}`, payload)", 0, "r"}}, []string{`takes no body`, `stale, no unresolved call site matches`, `want 1`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := browserPayloadProblems(map[string]string{"static/js/x.js": tc.js}, contract, "", "", tc.table, len(tc.table))
			if len(got) != len(tc.want) {
				t.Fatalf("problems = %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
					t.Fatalf("problems = %q, want one containing %q", got, want)
				}
			}
		})
	}
}

// Exercise the live guard's walk and generated schema without executing a JS call.
func TestBrowserPayloadRejectsGeneratedSchemaDrift(t *testing.T) {
	contract := readAPIContract(t)
	for _, tc := range []struct{ name, body, want string }{
		{"valid", `{ email: 'a@example.test', password: 'example', device_name: 'browser' }`, ""},
		{"field from register", `{ email: 'a@example.test', password: 'example', device_name: 'browser', display_name: 'Example' }`, `"display_name" is not a field of loginRequest`},
		{"wrong literal kind", `{ email: 'a@example.test', password: (8), device_name: 'browser' }`, `loginRequest.password is string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const bad = `publicApi('POST', '/auth/login', { display_name: true });`
			files, err := payloadSources(fstest.MapFS{
				"js/nested/unexercised.mjs": {Data: []byte(`publicApi('POST', '/auth/login', ` + tc.body + `);`)},
				"js/nested/styles.css":      {Data: []byte(bad)},
			}, "static")
			if err != nil {
				t.Fatal(err)
			}
			if got := browserPayloadProblems(files, contract, "/api/v1", "", nil, 0); tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("valid body rejected: %v", got)
				}
			} else if len(got) != 1 || !strings.HasPrefix(got[0], "static/js/nested/unexercised.mjs:") || !strings.Contains(got[0], tc.want) {
				t.Fatalf("got %q, want a diagnostic at unexercised.mjs containing %q", got, tc.want)
			}
		})
	}
}

// The body guard reads the contract through loadAPIContract; the live module
// parses, and a malformed one is refused (more readers' refusals are in
// TestBrowserContractReadersRejectMalformedExports).
func TestBrowserPayloadContractParse(t *testing.T) {
	contract := readAPIContract(t)
	for route, r := range contract.routes {
		if r.request != "" && contract.kinds[r.request] == nil {
			t.Errorf("%s: request type %s is not in API_TYPES", route, r.request)
		}
	}
	const (
		types = "export const API_TYPES = {\n  \"thing\": {},\n};\n"
		reqd  = "export const API_REQUIRED = {\n  \"thing\": [],\n};\n"
	)
	for _, tc := range []struct{ name, src, want string }{
		{"no routes", types + reqd, "no API_ROUTES export"},
		{"unclosed", "export const API_ROUTES = {\n" + types + reqd, "API_ROUTES line"},
		{"unknown request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"@nope\",\"response\":null},\n};\n" + types + reqd, "not in API_TYPES"},
		{"unnamed request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"thing\",\"response\":null},\n};\n" + types + reqd, "not null or @Name"},
		{"same shape twice", "export const API_ROUTES = {\n  \"POST /a/{x}\": {\"request\":null,\"response\":null},\n  \"POST /a/{y}\": {\"request\":null,\"response\":null},\n};\n" + types + reqd, "same shape"},
		{"bad line", "export const API_ROUTES = {\n  nonsense\n};\n" + types + reqd, "not one entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := loadAPIContract(tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

const payloadFixtureModule = `export const API_ROUTES = {
  "POST /api/v1/households/{householdID}/things": {"request":"@thingRequest","response":null},
  "PUT /api/v1/households/{householdID}/things/{thingID}": {"request":"@optionalRequest","response":null},
  "POST /api/v1/households/{householdID}/things/{thingID}/ping": {"request":"@emptyBody","response":null},
  "POST /api/v1/households/{householdID}/bare": {"request":null,"response":null},
};
export const API_TYPES = {
  "emptyBody": {},
  "optionalRequest": {"note":"string","tag?":"string"},
  "tagBody": {"label":"string"},
  "thingRequest": {"name":"string","size":"integer","tag?":"@tagBody"},
};
export const API_REQUIRED = {
  "emptyBody": [],
  "optionalRequest": [],
  "thingRequest": ["name","size"],
};
`

func TestBrowserPayloadRejectsDrift(t *testing.T) {
	contract, err := loadAPIContract(payloadFixtureModule)
	if err != nil {
		t.Fatal(err)
	}
	const post = "admin('POST', hpath('/things'), "
	for _, tc := range []struct{ name, js, want string }{
		{"clean literal", post + "{ name: n, size: 1 })", ""},
		{"clean optional key", post + "{ name: n, size: 1, tag: t })", ""},
		{"clean quoted keys", post + "{ 'name': n, \"size\": 1 })", ""},
		{"clean ternary", post + "p ? { name: n, size: 1, tag: p } : { name: n, size: 1 })", ""},
		{"clean parenthesised ternary", post + "(p ? { name: n, size: 1 } : { name: n, size: 2 }))", ""},
		{"clean nested object", post + "{ name: n, size: 1, tag: { bogus: [1, { deep: 2 }] } })", ""},
		{"clean nested ternary value", post + "{ name: n, size: a ? 1 : 2, tag: b ?? c })", ""},
		{"clean optional chaining", post + "{ name: a?.b, size: 1 })", ""},
		{"clean trailing comma", post + "{ name: n, size: 1, })", ""},
		{"clean template body path", "api('PUT', hpath(`/things/${t.id}`), { note: n })", ""},
		{"clean empty body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`), {})", ""},
		{"clean undefined body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`), undefined)", ""},
		{"clean absent body to all-optional route", "admin('PUT', hpath(`/things/${t.id}`))", ""},
		{"clean query", "admin('PUT', hpath(`/things/${t.id}?force=1`), { note: n })", ""},
		{"clean empty body to emptyBody route", "admin('POST', hpath(`/things/${t.id}/ping`), {})", ""},
		{"clean empty body to a route with no type", "admin('POST', hpath('/bare'), {})", ""},
		{"clean absent body to a route with no type", "admin('POST', hpath('/bare'))", ""},
		{"extra key", post + "{ name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"extra key in a quoted spelling", post + "{ name: n, size: 1, 'extra': 1 })", `body key "extra" is not a field`},
		{"misspelt key", post + "{ name: n, sise: 1 })", `body key "sise" is not a field|missing required "size"`},
		{"missing required key", post + "{ name: n })", `missing required "size"`},
		{"empty body to a type with a required key", post + "{})", `missing required "name"|missing required "size"`},
		{"absent body to a type with a required key", "admin('POST', hpath('/things'))", `missing required "name"|missing required "size"`},
		{"undefined body to a type with a required key", post + "undefined)", `missing required "name"|missing required "size"`},
		{"required key given as undefined", post + "{ name: n, size: undefined })", `missing required "size"`},
		{"required key given as parenthesised undefined", post + "{ name: (undefined), size: 1 })", `missing required "name"`},
		{"required key given as undefined in a quoted spelling", post + "{ 'name': undefined, size: 1 })", `missing required "name"`},
		{"required key given as undefined on one ternary branch", post + "p ? { name: n, size: 1 } : { name: n, size: undefined })", `missing required "size"`},
		{"required key given as undefined in a spread", post + "{ name: n, ...(p ? { size: 1 } : { size: undefined }) })", `missing required "size"`},
		{"unknown key given as undefined is not sent", post + "{ name: n, size: 1, extra: undefined })", ""},
		{"undefined shorthand is not sent", post + "{ name: n, size: 1, undefined })", ""},
		{"only undefined keys to a route with no request type", "admin('POST', hpath('/bare'), { x: undefined })", ""},
		// Last write wins; only the final undefined write removes a key.
		{"conditional spread overwrites a required key with undefined", post + "{ name: n, size: 1, ...(c ? { size: undefined } : {}) })", `missing required "size"`},
		{"login-shaped conditional spread drops the password", post + "{ name: n, size: s, ...(clearSaved ? { name: undefined } : {}) })", `missing required "name"`},
		{"later explicit undefined overwrites a required key", post + "{ name: n, size: 1, size: undefined })", `missing required "size"`},
		{"later void overwrites a required key", post + "{ name: n, size: 1, name: void 0 })", `missing required "name"`},
		{"later quoted undefined overwrites a required key", post + "{ name: n, size: 1, 'size': (undefined) })", `missing required "size"`},
		{"spread undefined overwrites an earlier spread value", post + "{ ...{ name: n }, size: 1, ...{ name: undefined } })", `missing required "name"`},
		{"undefined shorthand overwrites an earlier undefined key", "admin('POST', hpath('/bare'), { undefined: 1, undefined })", ""},
		{"undefined write then a real value passes", post + "{ name: undefined, size: 1, name: n })", ""},
		{"spread undefined then a real value passes", post + "{ ...(c ? { size: undefined } : {}), name: n, size: 1 })", ""},
		{"real value spread after undefined passes", post + "{ name: n, size: undefined, ...(c ? { size: 1 } : { size: 2 }) })", ""},
		{"undefined on one spread branch only after a real value", post + "{ name: n, size: undefined, ...(c ? { size: 1 } : {}) })", `missing required "size"`},
		{"sole undefined write still fails", post + "{ name: n, size: undefined })", `missing required "size"`},
		{"overwritten extra key is still reported when sent", post + "{ name: n, size: 1, extra: undefined, extra: 1 })", `body key "extra" is not a field`},
		{"required key missing on one ternary branch", post + "p ? { name: n, size: 1 } : { name: n })", `missing required "size"`},
		{"extra key on the else branch", post + "p ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"extra key past a nested ternary", post + "p ? q ? { name: n, size: 1 } : { name: n, size: 1, extra: 1 } : { name: n, size: 1 })", `body key "extra" is not a field`},
		{"key to an emptyBody route", "admin('POST', hpath(`/things/${t.id}/ping`), { x: 1 })", `body key "x" is not a field`},
		{"non-empty body to a route with no request type", "admin('POST', hpath('/bare'), { x: 1 })", "takes no body"},
		{"body to a route not in API_ROUTES", "admin('POST', hpath('/nowhere'), { x: 1 })", "API_ROUTES has no"},
		{"body to a known path with the wrong method", "admin('DELETE', hpath('/things'), { x: 1 })", "API_ROUTES has no"},
		{"body with an unresolvable path", "admin('POST', somePath(), { x: 1 })", "cannot resolve API method/path for body check"},
		{"nested key is not a top-level key", post + "{ name: n, size: 1, tag: { extra: 1 } })", ""},
		{"nested object does not supply a required key", post + "{ name: n, tag: { size: 1 } })", `missing required "size"`},
		{"unresolvable identifier", post + "body)", "no exception lists"},
		{"unresolvable spread", post + "{ ...body, name: n })", "no exception lists"},
		{"unresolvable computed key", post + "{ [k]: 1 })", "no exception lists"},
		{"unresolvable call", post + "build(n))", "no exception lists"},
		{"unresolvable branch", post + "p ? body : { name: n, size: 1 })", "no exception lists"},
		{"unresolvable method", post + "{ get name() { return 1; }, size: 1 })", "no exception lists"},
		// Optional and indirect calls of every guarded helper are read or reported.
		{"optional admin call with an extra key", "admin?.('POST', hpath('/things'), { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"optional api call missing required keys", "api?.('POST', hpath('/things'), {})", `missing required "name"|missing required "size"`},
		{"optional publicApi call missing a required key", "publicApi?.('POST', hpath('/things'), { name: n })", `missing required "size"`},
		{"optional adminRequest call to a route with no type", "adminRequest?.('POST', hpath('/bare'), { x: 1 })", "takes no body"},
		{"optional request call to an unknown route", "request?.('POST', hpath('/nowhere'), { x: 1 })", "API_ROUTES has no"},
		{"optional ctx.admin call with an extra key", "ctx.admin?.('POST', ctx.hpath('/things'), { name: n, size: 1, extra: 1 })", `body key "extra" is not a field`},
		{"optional receiver call missing a required key", "ctx?.admin('POST', ctx.hpath('/things'), { size: 1 })", `missing required "name"`},
		{"clean optional call", "admin?.('POST', hpath('/things'), { name: n, size: 1 })", ""},
		{"call through .call", "admin.call(null, 'POST', hpath('/things'), {})", "indirect call"},
		{"call through .apply", "api.apply(null, ['POST', hpath('/things'), {}])", "indirect call"},
		{"call through .bind", "publicApi.bind(null)('POST', hpath('/things'), {})", "indirect call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"app/js/x.js": tc.js + ";"}
			got := browserPayloadProblems(files, contract, "/api/v1", "/households/{id}", nil, 0)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("problems = %v, want none", got)
				}
				return
			}
			// Each "|"-separated fragment is one expected problem.
			wants := strings.Split(tc.want, "|")
			if len(got) != len(wants) {
				t.Fatalf("problems = %v, want %d matching %q", got, len(wants), wants)
			}
			for _, want := range wants {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
					t.Fatalf("problems = %q, want one containing %q", got, want)
				}
			}
		})
	}
}

func TestBrowserPayloadReadsKeysNotNesting(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want [][]string
	}{
		{"{ a: 1, 'b': { c: 2 }, d }", [][]string{{"a", "b", "d"}}},
		{"c ? { a: 1 } : d ? { b: 1 } : { }", [][]string{{"a"}, {"b"}, {}}},
		{"x?.y ? { a: 1 } : { b: x ?? 1 }", [][]string{{"a"}, {"b"}}},
	} {
		js := newBrowserRouteSource("x.js", tc.src)
		alts, gaps, literal := js.bodyAlternatives(0, js.tokens)
		got := make([][]string, len(alts))
		for i, alt := range alts {
			got[i] = []string{}
			for _, f := range alt {
				got[i] = append(got[i], f.name)
			}
		}
		if len(gaps) != 0 || literal != "" || !slices.EqualFunc(got, tc.want, slices.Equal[[]string]) {
			t.Errorf("bodyAlternatives(%q) = %v, %v, %q, want %v", tc.src, got, gaps, literal, tc.want)
		}
	}
}

func TestBrowserPayloadExceptionsRejectBlankReason(t *testing.T) {
	const call = "admin('POST', hpath('/quests'), body)"
	site := func(where string) unresolvedSite { return unresolvedSite{"app/js/a.js", call, where, "body body"} }
	entry := browserPayloadException{"app/js/a.js", call, 0, "built from the form"}
	for _, tc := range []struct {
		name    string
		entries []browserPayloadException
		sites   []unresolvedSite
		want    int
		problem string // empty: clean
	}{
		{"one entry, one site", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1")}, 1, ""},
		{"blank reason", []browserPayloadException{{"app/js/a.js", call, 0, ""}}, []unresolvedSite{site("a.js:1")}, 1, "reason is blank"},
		{"whitespace-only reason", []browserPayloadException{{"app/js/a.js", call, 0, " \t\n  "}}, []unresolvedSite{site("a.js:1")}, 1, "reason is blank"},
		{"stale entry", []browserPayloadException{entry}, nil, 0, "stale"},
		{"entry for another file", []browserPayloadException{{"app/js/b.js", call, 0, "why"}}, []unresolvedSite{site("a.js:1")}, 0, "stale"},
		{"unlisted site", nil, []unresolvedSite{site("a.js:1")}, 0, "no exception lists"},
		{"two identical calls under one entry", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1"), site("a.js:2")}, 1, "ambiguous"},
		{"a second identical call beside a listed one", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1"), site("a.js:9")}, 1, "ambiguous"},
		{"ordinals cover identical calls", []browserPayloadException{{"app/js/a.js", call, 1, "r"}, {"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1"), site("a.js:2")}, 2, ""},
		{"ordinal leaves a third identical call unlisted", []browserPayloadException{{"app/js/a.js", call, 1, "r"}, {"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1"), site("a.js:2"), site("a.js:3")}, 2, "no exception lists"},
		{"ordinal past the sites", []browserPayloadException{{"app/js/a.js", call, 2, "r"}}, []unresolvedSite{site("a.js:1")}, 0, "stale"},
		{"negative ordinal", []browserPayloadException{{"app/js/a.js", call, -1, "r"}}, []unresolvedSite{site("a.js:1")}, 0, "nth is negative"},
		{"entry listed twice", []browserPayloadException{entry, entry}, []unresolvedSite{site("a.js:1")}, 1, "listed twice"},
		{"two entries for one site", []browserPayloadException{entry, {"app/js/a.js", call, 1, "r"}}, []unresolvedSite{site("a.js:1")}, 1, "already covers"},
		{"wrong count", []browserPayloadException{entry}, []unresolvedSite{site("a.js:1")}, 13, "want 13"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := unresolvedBodyListProblems(tc.entries, tc.sites, tc.want)
			if tc.problem == "" && len(got) != 0 || tc.problem != "" && (len(got) == 0 || !strings.Contains(strings.Join(got, "\n"), tc.problem)) {
				t.Fatalf("problems = %v, want %q", got, tc.problem)
			}
		})
	}
	t.Run("the real list", func(t *testing.T) {
		if browserPayloadUnresolvedCount["app"] != 13 {
			t.Fatalf("the family app's list is pinned at %d sites, want 13", browserPayloadUnresolvedCount["app"])
		}
		for _, e := range browserPayloadUnresolvedBodies {
			if strings.TrimSpace(e.reason) == "" {
				t.Errorf("exception %s %s has a blank reason", e.file, e.call)
			}
		}
	})
}

// A second identical unreadable call beside the listed grownups.js:840 call is
// ambiguous end to end, through the scan and the list check.
func TestBrowserPayloadSecondIdenticalCallFails(t *testing.T) {
	contract, err := loadAPIContract(payloadFixtureModule)
	if err != nil {
		t.Fatal(err)
	}
	const call = "admin('POST', hpath('/things'), body)"
	entries := []browserPayloadException{{"app/js/g.js", call, 0, "built from the form"}}
	one := map[string]string{"app/js/g.js": "if (q) {} else await " + call + ";"}
	if got := browserPayloadProblems(one, contract, "/api/v1", "/households/{id}", entries, 1); len(got) != 0 {
		t.Fatalf("one listed call: %v", got)
	}
	two := map[string]string{"app/js/g.js": "await " + call + "; later(); await " + call + ";"}
	got := strings.Join(browserPayloadProblems(two, contract, "/api/v1", "/households/{id}", entries, 1), "\n")
	if !strings.Contains(got, "ambiguous") {
		t.Fatalf("two identical calls: %q, want an ambiguous problem", got)
	}
}
