package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// The dev client (web/static/js) writes its request bodies by hand. This guard
// reads each body, where it is written as an object literal, against the route's
// request type in API_ROUTES/API_TYPES (contract.gen.js, generated from Go):
// every key must be a field of that type, and a literal value must be of that
// field's kind. A dom.js form's values sent as the body, or spread into it,
// are read from the form's field specs. It is a source check, not dataflow: a
// body or spread it cannot read is allowed only where
// browserPayloadUnresolvedBodies names it.

// browserPayloadContract is API_ROUTES' request types and API_TYPES' fields.
type browserPayloadContract struct {
	routes map[string]string            // "METHOD /path/{id}" -> request type name; "" when the route takes no body
	types  map[string]map[string]string // type name -> field -> kind
}

// browserContractEntries reads the `"key": value,` lines of one generated
// export, each line a JSON member.
func browserContractEntries(src, export string) (map[string]json.RawMessage, error) {
	_, rest, ok := strings.Cut(src, "export const "+export+" = {")
	if !ok {
		return nil, fmt.Errorf("missing export %s", export)
	}
	body, _, ok := strings.Cut(rest, "\n};")
	if !ok {
		return nil, fmt.Errorf("export %s is not closed by \"};\"", export)
	}
	entries := make(map[string]json.RawMessage)
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(strings.TrimSpace(line), ",")
		if line == "" {
			continue
		}
		var member map[string]json.RawMessage
		if err := json.Unmarshal([]byte("{"+line+"}"), &member); err != nil || len(member) != 1 {
			return nil, fmt.Errorf("%s: cannot read line %q", export, line)
		}
		for key, value := range member {
			entries[key] = value
		}
	}
	return entries, nil
}

// browserPayloadShape turns a generated route key into the route guard's form:
// every wildcard segment becomes {id}.
func browserPayloadShape(key string) (string, error) {
	method, pathname, ok := strings.Cut(key, " ")
	if !ok || !strings.HasPrefix(pathname, "/") {
		return "", fmt.Errorf("route %q is not \"METHOD /path\"", key)
	}
	segments := strings.Split(pathname[1:], "/")
	for i, segment := range segments {
		if routeWildcard.MatchString(segment) {
			segments[i] = routeID
		}
	}
	return method + " /" + strings.Join(segments, "/"), nil
}

func parseBrowserPayloadContract(src string) (browserPayloadContract, error) {
	contract := browserPayloadContract{routes: map[string]string{}, types: map[string]map[string]string{}}
	routes, err := browserContractEntries(src, "API_ROUTES")
	if err != nil {
		return contract, err
	}
	types, err := browserContractEntries(src, "API_TYPES")
	if err != nil {
		return contract, err
	}
	for name, raw := range types {
		var fields map[string]string
		if err := json.Unmarshal(raw, &fields); err != nil {
			return contract, fmt.Errorf("API_TYPES %s: %w", name, err)
		}
		contract.types[name] = make(map[string]string, len(fields))
		for field, kind := range fields {
			contract.types[name][strings.TrimSuffix(field, "?")] = kind
		}
	}
	for key, raw := range routes {
		var route struct{ Request *string }
		if err := json.Unmarshal(raw, &route); err != nil {
			return contract, fmt.Errorf("API_ROUTES %s: %w", key, err)
		}
		shape, err := browserPayloadShape(key)
		if err != nil {
			return contract, err
		}
		if _, dup := contract.routes[shape]; dup {
			return contract, fmt.Errorf("API_ROUTES: %q and another route share the shape %q", key, shape)
		}
		contract.routes[shape] = ""
		if route.Request != nil {
			name, ok := strings.CutPrefix(*route.Request, "@")
			if !ok || contract.types[name] == nil {
				return contract, fmt.Errorf("API_ROUTES %s: request type %q is not in API_TYPES", key, *route.Request)
			}
			contract.routes[shape] = name
		}
	}
	return contract, nil
}

// browserUnresolvedBody names one body the guard cannot read: the source
// file, the route it is sent to ("METHOD /path/{id}") and the body's text.
type browserUnresolvedBody struct{ file, route, body string }

// browserPayloadUnresolvedBodies is the closed list of bodies that are not an
// object literal (or a local toBody, or a dom.js form's values) and so are
// not checked here, and of spreads inside a body whose keys cannot be read
// (body is then the spread's text, "...x"). count is how
// many sites send exactly that body to that route in that file; an entry that
// matches fewer sites is stale, a site beyond it is unnamed. why says what
// stands behind the body instead.
var browserPayloadUnresolvedBodies = map[browserUnresolvedBody]struct {
	count int
	why   string
}{
	// Bodies built in a local before the call.
	{"static/js/family.js", "POST /households/{id}/family-members/{id}/points-adjustments", "body"}: {1, "a points/reason object built just above the call"},
	{"static/js/family.js", "POST /households/{id}/family-members", "body"}:                         {1, "a name object that gains pin when one is typed"},
	// The act wrappers pass the active member's { member_id, pin } (household.js
	// activeMemberAction) or the approve/reject body ({}) through to the call.
	{"static/js/quests.js", "POST /households/{id}/quests/{id}/accept", "body"}:  {1, "act() passes { member_id, pin }"},
	{"static/js/quests.js", "POST /households/{id}/quests/{id}/done", "body"}:    {1, "act() passes { member_id, pin }"},
	{"static/js/quests.js", "POST /households/{id}/quests/{id}/abandon", "body"}: {1, "act() passes { member_id, pin }"},
	// A spread of a local: its keys are not written at the call.
	{"static/js/quests.js", "POST /households/{id}/quests/{id}/share", "...body"}:            {1, "activeMemberAction() result, { member_id, pin }"},
	{"static/js/quests.js", "POST /households/{id}/quest-completions/{id}/approve", "body"}:  {1, "act() passes the approve body"},
	{"static/js/quests.js", "POST /households/{id}/quest-completions/{id}/reject", "body"}:   {1, "act() passes the reject body"},
	{"static/js/quests.js", "POST /households/{id}/reward-redemptions/{id}/approve", "body"}: {1, "actReward() passes the approve body"},
	{"static/js/quests.js", "POST /households/{id}/reward-redemptions/{id}/reject", "body"}:  {1, "actReward() passes the reject body"},
	{"static/js/rewards.js", "POST /households/{id}/rewards/{id}/redeem", "body"}:            {1, "activeMemberAction() result"},
}

var browserBodyKey = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// browserBodyField is one `key: value` of a body, value empty for shorthand.
// kind is set instead of value for a key a form's values send: the kind of
// value that form field holds.
type browserBodyField struct {
	tok   catchToken
	name  string
	value []catchToken
	kind  string
}

func wholeGroup(ts []catchToken, open string) bool {
	return len(ts) >= 2 && ts[0].kind == open && catchGroupEnd(ts, 0) == len(ts)-1
}

// browserConditional splits `cond ? a : b` at its top-level ? and matching
// :, skipping ?. and ??.
func browserConditional(ts []catchToken) (yes, no []catchToken, ok bool) {
	question, depth := -1, 0
	for i := 0; i < len(ts); i++ {
		switch ts[i].kind {
		case "(", "[", "{":
			if i = catchGroupEnd(ts, i); i < 0 {
				return nil, nil, false
			}
		case "?":
			if i+1 < len(ts) && (ts[i+1].kind == "?" || ts[i+1].kind == ".") {
				i++
				continue
			}
			if question < 0 {
				question = i
			} else {
				depth++
			}
		case ":":
			if question < 0 {
				continue
			}
			if depth > 0 {
				depth--
				continue
			}
			return ts[question+1 : i], ts[i+1:], true
		}
	}
	return nil, nil, false
}

// spreadFields reads the keys a spread operand adds: an object literal's, a
// conditional's whose branches are each readable, or a form's values. Any
// other operand cannot be read.
func (js browserRouteSource) spreadFields(operand []catchToken) (fields []browserBodyField, bad []catchToken, ok bool) {
	operand = unwrapCatchParens(operand)
	if wholeGroup(operand, "{") {
		fields, bad, spreads := js.bodyFields(operand)
		return fields, bad, len(spreads) == 0
	}
	if values, ok := js.formValues(operand); ok {
		return values, nil, true
	}
	yes, no, ok := browserConditional(operand)
	if !ok {
		return nil, nil, false
	}
	yesFields, yesBad, yesOK := js.spreadFields(yes)
	noFields, noBad, noOK := js.spreadFields(no)
	return append(yesFields, noFields...), append(yesBad, noBad...), yesOK && noOK
}

// bodyFields reads the members of an object literal's `{...}` tokens. A
// spread adds the keys spreadFields reads; a spread it cannot read is
// returned in spreads, whole. bad holds the members whose key cannot be read.
func (js browserRouteSource) bodyFields(obj []catchToken) (fields []browserBodyField, bad []catchToken, spreads [][]catchToken) {
	for _, piece := range splitTopLevel(obj[1 : len(obj)-1]) {
		switch {
		case len(piece) == 0:
		case len(piece) >= 3 && piece[0].kind == "." && piece[1].kind == "." && piece[2].kind == ".":
			nested, nestedBad, ok := js.spreadFields(piece[3:])
			if !ok {
				spreads = append(spreads, piece)
				continue
			}
			fields, bad = append(fields, nested...), append(bad, nestedBad...)
		case len(piece) == 1 && browserBodyKey.MatchString(piece[0].kind):
			fields = append(fields, browserBodyField{tok: piece[0], name: piece[0].kind})
		case len(piece) >= 3 && piece[1].kind == ":":
			name := piece[0].kind
			if literal, ok := routeQuoted(js.text(piece[:1])); ok && piece[0].kind == "literal" {
				name = literal
			} else if !browserBodyKey.MatchString(name) {
				bad = append(bad, piece[0])
				continue
			}
			fields = append(fields, browserBodyField{tok: piece[0], name: name, value: piece[2:]})
		default:
			bad = append(bad, piece[0])
		}
	}
	return fields, bad, spreads
}

// index is the position in js.tokens of a token taken from it.
func (js browserRouteSource) index(tok catchToken) int {
	i := sort.Search(len(js.tokens), func(i int) bool { return js.tokens[i].start >= tok.start })
	if i < len(js.tokens) && js.tokens[i] == tok {
		return i
	}
	return -1
}

// formValues reads a body that is the values a dom.js form() hands its
// onSubmit: the single identifier v of `form({ fields: [...], onSubmit:
// async (v) => ... })`, used inside that arrow. Each field spec with a
// literal name is a key; checkbox sends a bool, multiselect an array, note
// nothing, and every other input a string. A form whose fields are not an
// array of object literals with literal names cannot be read.
func (js browserRouteSource) formValues(body []catchToken) ([]browserBodyField, bool) {
	if len(body) != 1 || !browserBodyKey.MatchString(body[0].kind) {
		return nil, false
	}
	site := js.index(body[0])
	if site < 0 {
		return nil, false
	}
	toks := js.tokens
	for i := site - 1; i >= 2; i-- {
		if toks[i].kind != "=>" {
			continue
		}
		// The arrow must bind the body's name among its parameters.
		start := i - 1
		switch toks[start].kind {
		case body[0].kind:
		case ")":
			open := start - 1
			for open >= 0 && toks[open].kind != "(" {
				open--
			}
			if open < 0 || !slices.ContainsFunc(toks[open+1:start], func(t catchToken) bool { return t.kind == body[0].kind }) {
				continue
			}
			start = open
		default:
			continue
		}
		if start > 0 && toks[start-1].kind == "async" {
			start--
		}
		if start < 2 || toks[start-1].kind != ":" || toks[start-2].kind != "onSubmit" {
			return nil, false // a nearer arrow binds the name: not the form's values
		}
		scope := js.scopes[start-2]
		if len(scope) == 0 {
			return nil, false
		}
		open := scope[len(scope)-1]
		end := catchGroupEnd(toks, open)
		if end < site || open < 2 || toks[open-1].kind != "(" || toks[open-2].kind != "form" {
			return nil, false
		}
		if i+1 < len(toks) && toks[i+1].kind == "{" {
			if bodyEnd := catchGroupEnd(toks, i+1); bodyEnd < site {
				return nil, false
			}
		}
		return js.formFields(toks[open : end+1])
	}
	return nil, false
}

// formFields reads the `fields: [...]` member of a form() options object.
func (js browserRouteSource) formFields(options []catchToken) ([]browserBodyField, bool) {
	for _, piece := range splitTopLevel(options[1 : len(options)-1]) {
		if len(piece) < 3 || piece[0].kind != "fields" || piece[1].kind != ":" {
			continue
		}
		list := piece[2:]
		if !wholeGroup(list, "[") {
			return nil, false
		}
		var fields []browserBodyField
		for _, spec := range splitTopLevel(list[1 : len(list)-1]) {
			if len(spec) == 0 {
				continue
			}
			if !wholeGroup(spec, "{") {
				return nil, false
			}
			field := browserBodyField{kind: "string"}
			for _, member := range splitTopLevel(spec[1 : len(spec)-1]) {
				if len(member) != 3 || member[1].kind != ":" || (member[0].kind != "name" && member[0].kind != "type") {
					continue
				}
				text, ok := routeQuoted(js.text(member[2:]))
				if !ok || member[2].kind != "literal" {
					return nil, false
				}
				if member[0].kind == "name" {
					field.tok, field.name = member[2], text
					continue
				}
				switch text {
				case "checkbox":
					field.kind = "bool"
				case "multiselect":
					field.kind = "array"
				case "note":
					field.kind = ""
				}
			}
			if field.kind == "" {
				continue
			}
			if field.name == "" {
				return nil, false
			}
			fields = append(fields, field)
		}
		return fields, true
	}
	return nil, false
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
	v = unwrapCatchParens(v)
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
		return base == "integer"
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

// payloadProblems checks every body this file sends. Bodies it cannot read
// are counted in used, by browserUnresolvedBody.
func (js browserRouteSource) payloadProblems(contract browserPayloadContract, table map[browserUnresolvedBody]int, used map[browserUnresolvedBody]int) []string {
	var problems []string
	for _, call := range js.calls("") {
		if !call.resolved || len(call.args) < 3 || len(call.args[2]) == 0 {
			continue
		}
		body := unwrapCatchParens(call.args[2])
		if browserNoBody(body) {
			continue
		}
		route := call.method + " " + call.pathname
		request, known := contract.routes[route]
		switch {
		case !known:
			problems = append(problems, call.where+": API_ROUTES has no "+route)
			continue
		case request == "":
			problems = append(problems, call.where+": "+route+" takes no body, but one is sent")
			continue
		case len(body) == 1 && body[0].kind == "null":
			// api.js sends JSON.stringify(null): a body, but not the object the route reads.
			problems = append(problems, fmt.Sprintf("%s: body null is sent to %s, which reads a %s object", call.where, route, request))
			continue
		}
		unresolved := func(text, what string) {
			key := browserUnresolvedBody{js.file, route, text}
			used[key]++
			if used[key] > table[key] {
				problems = append(problems, fmt.Sprintf("%s: %s %s of %s cannot be read; name it in browserPayloadUnresolvedBodies", call.where, what, key.body, route))
			}
		}
		var fields []browserBodyField
		var bad []catchToken
		var spreads [][]catchToken
		if obj, ok := js.bodyObject(call.site, body); ok {
			fields, bad, spreads = js.bodyFields(obj)
		} else if values, ok := js.formValues(body); ok {
			fields = values
		} else {
			unresolved(js.text(body), "body")
			continue
		}
		for _, spread := range spreads {
			unresolved(js.text(spread), "spread")
		}
		for _, tok := range bad {
			problems = append(problems, fmt.Sprintf("%s: a member of the %s body cannot be read", js.at(tok), route))
		}
		for _, field := range fields {
			typ, declared := contract.types[request][field.name]
			if !declared {
				problems = append(problems, fmt.Sprintf("%s: body key %q is not a field of %s (%s)", js.at(field.tok), field.name, request, route))
				continue
			}
			if field.kind != "" {
				if !browserLiteralFits(field.kind, typ) {
					problems = append(problems, fmt.Sprintf("%s: body key %q is a form field sending a %s, but %s.%s is %s", js.at(field.tok), field.name, field.kind, request, field.name, typ))
				}
				continue
			}
			if kind, literal := js.literalKind(field.value); literal && !browserLiteralFits(kind, typ) {
				problems = append(problems, fmt.Sprintf("%s: body key %q is a %s literal (%s), but %s.%s is %s", js.at(field.tok), field.name, kind, js.text(field.value), request, field.name, typ))
			}
		}
	}
	return problems
}

// browserNoBody reports whether a body argument is undefined, which api.js
// sends as no body at all. null is not: JSON.stringify sends it as "null".
func browserNoBody(body []catchToken) bool {
	return len(body) == 1 && body[0].kind == "undefined" || len(body) >= 2 && body[0].kind == "void"
}

// browserPayloadProblems checks every file (name -> source) against the
// contract and the closed table of unreadable bodies, stale entries included.
func browserPayloadProblems(files map[string]string, contract browserPayloadContract, table map[browserUnresolvedBody]int) []string {
	var problems []string
	used := make(map[browserUnresolvedBody]int)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		problems = append(problems, newBrowserRouteSource(name, files[name]).payloadProblems(contract, table, used)...)
	}
	for key, count := range table {
		if used[key] < count {
			problems = append(problems, fmt.Sprintf("stale browserPayloadUnresolvedBodies entry {%s, %s, %s}: names %d sites, found %d", key.file, key.route, key.body, count, used[key]))
		}
	}
	sort.Strings(problems)
	return problems
}

func browserPayloadTable() map[browserUnresolvedBody]int {
	table := make(map[browserUnresolvedBody]int, len(browserPayloadUnresolvedBodies))
	for key, entry := range browserPayloadUnresolvedBodies {
		table[key] = entry.count
	}
	return table
}

func readBrowserPayloadContract(t *testing.T) browserPayloadContract {
	t.Helper()
	src, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := parseBrowserPayloadContract(string(src))
	if err != nil {
		t.Fatalf("app/%s: %v", apiFieldModule, err)
	}
	if len(contract.routes) == 0 || len(contract.types) == 0 {
		t.Fatalf("app/%s: no routes or types read", apiFieldModule)
	}
	return contract
}

func TestBrowserPayloadFields(t *testing.T) {
	contract := readBrowserPayloadContract(t)
	files := map[string]string{}
	err := fs.WalkDir(Static(false), "js", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !servedAsJS(file) {
			return err
		}
		src, err := fs.ReadFile(Static(false), file)
		files["static/"+file] = string(src)
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("read static/js: %v (%d files)", err, len(files))
	}
	for _, problem := range browserPayloadProblems(files, contract, browserPayloadTable()) {
		t.Error(problem)
	}
	for key, entry := range browserPayloadUnresolvedBodies {
		if entry.count < 1 || entry.why == "" {
			t.Errorf("browserPayloadUnresolvedBodies %v needs a count and a reason", key)
		}
	}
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
`

func TestBrowserPayloadRejectDrift(t *testing.T) {
	contract, err := parseBrowserPayloadContract(browserPayloadMiniContract)
	if err != nil {
		t.Fatal(err)
	}
	const pin = "api('POST', `/things/${t.id}/pin`, "
	const toBodyOf = "function f() { const toBody = (v) => ({ name: v.name, %s }); return api('POST', '/things', toBody(v)); }"
	const formOf = "form({ fields: [%s], submit: 'Go', onSubmit: async (v) => { await api('POST', '/things', %s); } })"
	unresolved := browserUnresolvedBody{"static/js/x.js", "POST /things/{id}/pin", "payload"}
	tests := []struct {
		name, js string
		table    map[browserUnresolvedBody]int
		want     []string // substrings, one problem each; none means clean
	}{
		// 1.1: keys.
		{"valid literal", `api('POST', '/things', { name: 'a', points: 3, ok: true, ids: [], when: null, opt: 'x', owner: null })`, nil, nil},
		{"unknown key", `api('POST', '/things', { name: 'a', pionts: 3 })`, nil, []string{`static/js/x.js:1:37: body key "pionts" is not a field of thing`}},
		{"key on another route's type", `api('POST', '/things', { pin: 'a' })`, nil, []string{`"pin" is not a field of thing`}},
		{"quoted unknown key", `api('POST', '/things', { 'nmae': 'a' })`, nil, []string{`"nmae" is not a field`}},
		{"unknown shorthand key", `const pinn = 1; api('POST', '/things', { name: 'a', pinn })`, nil, []string{`"pinn" is not a field`}},
		{"known shorthand key", `api('POST', '/things', { name, ok })`, nil, nil},
		{"unknown key after a spread", `api('POST', '/things', { ...v, nmae: 1 })`, nil, []string{`"nmae" is not a field`, `spread ...v of POST /things cannot be read`}},
		{"named spread", `api('POST', '/things', { ...v, name: 'a' })`, map[browserUnresolvedBody]int{{"static/js/x.js", "POST /things", "...v"}: 1}, nil},
		{"spread of a call", `api('POST', '/things', { ...pick(v), name: 'a' })`, nil, []string{`spread ...pick(v) of POST /things cannot be read`}},
		{"conditional spread with an unreadable branch", `api('POST', '/things', { ...(c ? v : { ok: true }) })`, nil, []string{`spread ...(c ? v : { ok: true }) of POST /things cannot be read`}},
		// Form values, as the body or spread into it (auth.js login).
		{"form values spread: keys match", fmt.Sprintf(formOf, `{ name: 'name', label: 'N' }, { name: 'ok', type: 'checkbox' }, { name: 'ids', type: 'multiselect' }, { type: 'note', text: 'x' }`, `{ ...v, points: 1 }`), nil, nil},
		{"form values spread: renamed field", fmt.Sprintf(formOf, `{ name: 'nmae', label: 'N' }`, `{ ...v, points: 1 }`), nil, []string{`body key "nmae" is not a field of thing`}},
		{"form values as the body: renamed field", fmt.Sprintf(formOf, `{ name: 'name' }, { name: 'emial', type: 'email' }`, `v`), nil, []string{`body key "emial" is not a field of thing`}},
		{"form values: a text input on a bool field", fmt.Sprintf(formOf, `{ name: 'ok', label: 'OK' }`, `v`), nil, []string{`body key "ok" is a form field sending a string, but thing.ok is bool`}},
		{"form values: a checkbox on a string field", fmt.Sprintf(formOf, `{ name: 'name', type: 'checkbox' }`, `v`), nil, []string{`form field sending a bool, but thing.name is string`}},
		{"form with computed field names cannot be read", fmt.Sprintf(formOf, `{ name: key }`, `{ ...v }`), nil, []string{`spread ...v of POST /things cannot be read`}},
		{"form with a built fields list cannot be read", "form({ fields: specs, onSubmit: async (v) => { await api('POST', '/things', v); } })", nil, []string{`body v of POST /things cannot be read`}},
		{"an inner arrow rebinding v is not the form's values", fmt.Sprintf(formOf, `{ name: 'name' }`, `x`) + "; form({ fields: [{ name: 'name' }], onSubmit: async (v) => { list.map((v) => api('POST', '/things', v)); } })", nil, []string{`body v of POST /things cannot be read`, `body x of POST /things cannot be read`}},
		{"v outside onSubmit is not form values", "const v = {}; api('POST', '/things', v)", nil, []string{`body v of POST /things cannot be read`}},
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
		{"undefined body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, undefined)`, nil, nil},
		{"void body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, void 0)`, nil, nil},
		{"null body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, null)`, nil, []string{`DELETE /things/{id} takes no body`}},
		{"parenthesised null body on a route with no request type", `api('DELETE', ` + "`/things/${t.id}`" + `, (null))`, nil, []string{`takes no body`}},
		{"null body on a route that reads an object", `api('POST', '/things', null)`, nil, []string{`body null is sent to POST /things, which reads a thing object`}},
		{"null body on an unknown route", `api('PUT', '/things', null)`, nil, []string{`API_ROUTES has no PUT /things`}},
		{"parenthesised object body is read", `api('POST', '/things', ({ nmae: 'a' }))`, nil, []string{`"nmae" is not a field`}},
		{"unknown route", `api('PUT', '/things', { name: 'a' })`, nil, []string{`API_ROUTES has no PUT /things`}},
		{"empty body type takes no keys", `api('POST', ` + "`/things/${t.id}/empty`" + `, { a: 1 })`, nil, []string{`"a" is not a field of emptyBody`}},
		{"empty body type takes {}", `api('POST', ` + "`/things/${t.id}/empty`" + `, {})`, nil, nil},
		// 1.2: literal kinds.
		{"string on integer", `api('POST', '/things', { points: 'x' })`, nil, []string{`"points" is a string literal ('x'), but thing.points is integer|null`}},
		{"grouped string on integer", `api('POST', '/things', { points: ('x') })`, nil, []string{`"points" is a string literal (('x')), but thing.points is integer|null`}},
		{"doubly grouped number on string", pin + `{ pin: ((5)) })`, nil, []string{`is a integer literal`}},
		{"grouped negative number on string", pin + `{ pin: (-5) })`, nil, []string{`pinBody.pin is string|null`}},
		{"grouped null on non-nullable", `api('POST', '/things', { name: (null) })`, nil, []string{`is a null literal`}},
		{"grouped bool, template, array and object", "api('POST', '/things', { name: (true), points: (`${n}`), ok: ([]), ids: ({}) })", nil, []string{`"name" is a bool literal`, `"points" is a string literal`, `"ok" is a array literal`, `"ids" is a object literal`}},
		{"grouped string via toBody", fmt.Sprintf(toBodyOf, "points: ('x')"), nil, []string{`is a string literal (('x'))`}},
		{"grouped computed value is not a literal", `api('POST', '/things', { points: (a + 1), name: ('a') })`, nil, nil},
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
		// 1.3: unreadable bodies.
		{"unnamed identifier body", pin + `payload)`, nil, []string{`static/js/x.js:1:1: api: body payload of POST /things/{id}/pin cannot be read`}},
		{"named identifier body", pin + `payload)`, map[browserUnresolvedBody]int{unresolved: 1}, nil},
		{"unnamed call body", pin + `build())`, nil, []string{`body build() of POST`}},
		{"a second site beyond the count", pin + `payload); ` + pin + `payload)`, map[browserUnresolvedBody]int{unresolved: 1}, []string{`body payload of POST`}},
		{"count covers its sites", pin + `payload); ` + pin + `payload)`, map[browserUnresolvedBody]int{unresolved: 2}, nil},
		{"entry for another body text", pin + `payload)`, map[browserUnresolvedBody]int{{"static/js/x.js", "POST /things/{id}/pin", "other"}: 1}, []string{`body payload of POST`, `stale browserPayloadUnresolvedBodies entry {static/js/x.js, POST /things/{id}/pin, other}`}},
		{"entry for another route", pin + `payload)`, map[browserUnresolvedBody]int{{"static/js/x.js", "POST /things", "payload"}: 1}, []string{`body payload of POST`, `stale browserPayloadUnresolvedBodies entry`}},
		{"entry for another file", pin + `payload)`, map[browserUnresolvedBody]int{{"static/js/y.js", "POST /things/{id}/pin", "payload"}: 1}, []string{`body payload of POST`, `stale browserPayloadUnresolvedBodies entry`}},
		{"stale entry with no site", `api('POST', '/things', { name: 'a' })`, map[browserUnresolvedBody]int{unresolved: 1}, []string{`stale browserPayloadUnresolvedBodies entry {static/js/x.js, POST /things/{id}/pin, payload}: names 1 sites, found 0`}},
		{"entry on a route with no request type is stale", `api('DELETE', ` + "`/things/${t.id}`" + `, payload)`, map[browserUnresolvedBody]int{{"static/js/x.js", "DELETE /things/{id}", "payload"}: 1}, []string{`takes no body`, `stale browserPayloadUnresolvedBodies entry`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := browserPayloadProblems(map[string]string{"static/js/x.js": tc.js}, contract, tc.table)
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

func TestBrowserPayloadContractParse(t *testing.T) {
	contract := readBrowserPayloadContract(t)
	for route, request := range contract.routes {
		if request != "" && contract.types[request] == nil {
			t.Errorf("%s: request type %s is not in API_TYPES", route, request)
		}
	}
	for _, tc := range []struct{ name, src, want string }{
		{"no routes", "export const API_TYPES = {\n};\n", "missing export API_ROUTES"},
		{"unclosed", "export const API_ROUTES = {\n", "not closed"},
		{"unknown request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"@nope\",\"response\":null},\n};\nexport const API_TYPES = {\n};\n", "not in API_TYPES"},
		{"unnamed request type", "export const API_ROUTES = {\n  \"POST /a\": {\"request\":\"thing\",\"response\":null},\n};\nexport const API_TYPES = {\n  \"thing\": {},\n};\n", "not in API_TYPES"},
		{"same shape twice", "export const API_ROUTES = {\n  \"POST /a/{x}\": {\"request\":null,\"response\":null},\n  \"POST /a/{y}\": {\"request\":null,\"response\":null},\n};\nexport const API_TYPES = {\n};\n", "share the shape"},
		{"bad line", "export const API_ROUTES = {\n  nonsense\n};\nexport const API_TYPES = {\n};\n", "cannot read line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseBrowserPayloadContract(tc.src); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// ---- Scope: the app client's tests and fixtures stay unchecked ----------

const (
	jstestHarness   = "harness.mjs"
	jstestAppBoot   = "family-app-boot.mjs"
	jstestTypedFile = "typed-fetch.mjs"
	jstestWireFile  = "wire-check.mjs"
)

// browserJSImports reads the relative module specifiers a script imports or
// re-exports, statically or with import(...), and the dynamic imports whose
// path is not a literal. Comments and strings do not count.
func browserJSImports(src string) (specs, unresolved []string) {
	tokens := browserCatchTokens(src)
	literal := func(i int) (string, bool) {
		if i >= len(tokens) || tokens[i].kind != "literal" {
			return "", false
		}
		text := src[tokens[i].start:tokens[i].end]
		return routeQuoted(text)
	}
	for i, tok := range tokens {
		if i > 0 && tokens[i-1].kind == "." {
			continue
		}
		next := i + 1
		switch tok.kind {
		case "import":
			if next >= len(tokens) || tokens[next].kind == "." {
				continue
			}
			if tokens[next].kind == "(" {
				end := catchGroupEnd(tokens, next)
				if end < 0 {
					unresolved = append(unresolved, fmt.Sprintf("import( at offset %d is not closed", tok.start))
					continue
				}
				inner := tokens[next+1 : end]
				if spec, ok := browserTemplateSpec(src, inner); ok {
					specs = append(specs, spec)
				} else if len(inner) >= 1 && len(inner) <= 2 && inner[0].kind == "literal" {
					if spec, ok := literal(next + 1); ok && (len(inner) == 1 || inner[1].kind == ",") {
						specs = append(specs, spec)
						continue
					}
					line, col := browserCatchLocation(src[:tok.start])
					unresolved = append(unresolved, fmt.Sprintf("%d:%d: import(%s) path is not a literal", line, col, src[inner[0].start:inner[len(inner)-1].end]))
				} else {
					line, col := browserCatchLocation(src[:tok.start])
					text := ""
					if len(inner) > 0 {
						text = src[inner[0].start:inner[len(inner)-1].end]
					}
					unresolved = append(unresolved, fmt.Sprintf("%d:%d: import(%s) path is not a literal", line, col, text))
				}
				continue
			}
			if spec, ok := literal(next); ok { // import 'x'
				specs = append(specs, spec)
				continue
			}
			for j := next; j < len(tokens); j++ {
				if tokens[j].kind == "{" {
					j = catchGroupEnd(tokens, j)
					if j < 0 {
						break
					}
				}
				if tokens[j].kind == ";" {
					break
				}
				if tokens[j].kind == "from" {
					if spec, ok := literal(j + 1); ok {
						specs = append(specs, spec)
					}
					break
				}
			}
		case "export":
			j := next
			if j < len(tokens) && tokens[j].kind == "{" {
				j = catchGroupEnd(tokens, j) + 1
			} else if j < len(tokens) && tokens[j].kind == "*" {
				j++
				if j+1 < len(tokens) && tokens[j].kind == "as" {
					j += 2
				}
			} else {
				continue
			}
			if j > 0 && j+1 < len(tokens) && tokens[j].kind == "from" {
				if spec, ok := literal(j + 1); ok {
					specs = append(specs, spec)
				}
			}
		}
	}
	return specs, unresolved
}

// browserTemplateSpec reads a template literal path such as
// `../app/js/app.js?boot=${n}`: the part before ? or # must hold no ${.
func browserTemplateSpec(src string, inner []catchToken) (string, bool) {
	if len(inner) < 2 || src[inner[0].start:inner[0].end] != "`" || src[inner[len(inner)-1].start:inner[len(inner)-1].end] != "`" {
		return "", false
	}
	js := browserRouteSource{src: src, tokens: inner}
	if !js.singleTemplate(inner) {
		return "", false
	}
	text := src[inner[0].end:inner[len(inner)-1].start]
	if cut := strings.IndexAny(text, "?#"); cut >= 0 {
		text = text[:cut]
	}
	if strings.ContainsAny(text, "${}`\\") {
		return "", false
	}
	return text, true
}

func browserJSFile(name string) bool {
	return slices.Contains([]string{".mjs", ".js", ".cjs"}, path.Ext(name))
}

// browserJSGraph reads every script under root (any directory depth) and
// returns each one's imports, by root-relative path. A target outside root
// is a leaf. Relative imports of a missing file and dynamic imports with no
// literal path are problems.
func browserJSGraph(root fs.FS) (map[string][]string, []string) {
	graph := map[string][]string{}
	var problems []string
	err := fs.WalkDir(root, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !browserJSFile(file) {
			return err
		}
		src, err := fs.ReadFile(root, file)
		if err != nil {
			return err
		}
		graph[file] = nil
		specs, unresolved := browserJSImports(string(src))
		for _, u := range unresolved {
			problems = append(problems, fmt.Sprintf("%s:%s", file, u))
		}
		for _, spec := range specs {
			if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
				continue // node:, package names
			}
			if cut := strings.IndexAny(spec, "?#"); cut >= 0 {
				spec = spec[:cut]
			}
			target := path.Join(path.Dir(file), spec)
			if target == ".." || strings.HasPrefix(target, "../") || !browserJSFile(target) {
				continue
			}
			if _, statErr := fs.Stat(root, target); statErr != nil {
				problems = append(problems, fmt.Sprintf("%s: imports %s, which does not exist", file, spec))
				continue
			}
			graph[file] = append(graph[file], target)
		}
		return nil
	})
	if err != nil {
		problems = append(problems, err.Error())
	}
	return graph, problems
}

// browserJSReach is every file reachable from start through any chain of
// imports (start itself only when a cycle leads back to it).
func browserJSReach(graph map[string][]string, start string) map[string]bool {
	seen := map[string]bool{}
	queue := slices.Clone(graph[start])
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		queue = append(queue, graph[file]...)
	}
	return seen
}

// browserPayloadScopeProblems is the scope rule over every script in root,
// whose dir holds the test files: harness.mjs (installFetch) reaches neither
// checker, and nothing that is or reaches family-app-boot.mjs reaches (or
// is) one. The graph spans all of root, so a chain that leaves dir (an
// import of '../jstest/x.mjs', a helper beside dir) is followed; names are
// reported relative to dir.
func browserPayloadScopeProblems(root fs.FS, dir string) []string {
	graph, problems := browserJSGraph(root)
	in := func(name string) string { return path.Join(dir, name) }
	rel := func(file string) string {
		if dir == "." {
			return file
		}
		if name, ok := strings.CutPrefix(file, dir+"/"); ok {
			return name
		}
		return strings.Repeat("../", strings.Count(dir, "/")+1) + file
	}
	harness, appBoot := in(jstestHarness), in(jstestAppBoot)
	for _, file := range []string{harness, appBoot} {
		if _, ok := graph[file]; !ok {
			problems = append(problems, rel(file)+" is missing, so the scope rule would hold vacuously")
		}
	}
	checkers := []string{in(jstestTypedFile), in(jstestWireFile)}
	for _, file := range slices.Sorted(maps.Keys(graph)) {
		reach := browserJSReach(graph, file)
		for _, checker := range checkers {
			if !reach[checker] && file != checker {
				continue
			}
			if file == harness {
				problems = append(problems, fmt.Sprintf("%s reaches %s: installFetch must stay unchecked", rel(file), rel(checker)))
			}
			if file == appBoot || reach[appBoot] {
				problems = append(problems, fmt.Sprintf("%s is or reaches %s and reaches %s: app tests and fixtures stay unchecked", rel(file), rel(appBoot), rel(checker)))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func TestBrowserPayloadScope(t *testing.T) {
	for _, problem := range browserPayloadScopeProblems(os.DirFS("."), "jstest") {
		t.Error(problem)
	}

	app := "import { x } from './family-app-boot.mjs';\n"
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"clean tree", map[string]string{
			jstestHarness: "export const installFetch = 1;\n", jstestAppBoot: "import { installFetch } from './harness.mjs';\n",
			"a.test.mjs": app, "dev.test.mjs": "import './typed-fetch.mjs';\n",
			jstestTypedFile:           "import { installFetch } from './harness.mjs';\nimport { w } from './wire-check.mjs';\n",
			jstestWireFile:            "import { API_ROUTES } from '../app/js/contract.gen.js';\n",
			"/app/js/contract.gen.js": "",
		}, nil},
		{"app test imports typed-fetch", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"a.test.mjs": app + "import './typed-fetch.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"app test imports wire-check", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"a.test.mjs": app + "import { w } from './wire-check.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"through a shared helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
			"a.test.mjs": app + "import { h } from './helper.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"helper that is an app test's dependency and a checker's user", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"quests-fixture.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
			"a.test.mjs":         app + "import { q } from './quests-fixture.mjs';\n",
			"dev.test.mjs":       "import { q } from './quests-fixture.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a re-export", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"barrel.mjs": "export * from './wire-check.mjs';\n",
			"a.test.mjs": app + "export { w } from './barrel.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"through a .js helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.js":  "import './typed-fetch.mjs';\nimport './family-app-boot.mjs';\n",
			"a.test.mjs": "import './helper.js';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs", "helper.js is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a .cjs helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.cjs": "import('./typed-fetch.mjs');\n",
			"a.test.mjs": app + "import './helper.cjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a subdirectory", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"fixtures/f.mjs": "import '../typed-fetch.mjs';\n",
			"a.test.mjs":     app + "import './fixtures/f.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"the boot file itself imports a checker", map[string]string{
			jstestHarness: "", jstestAppBoot: "import './typed-fetch.mjs';\n", jstestTypedFile: "",
		}, []string{"family-app-boot.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"app boot reached by a dynamic import", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"a.test.mjs": "import './typed-fetch.mjs';\nawait import(`./family-app-boot.mjs?n=${n}`);\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"harness imports typed-fetch", map[string]string{
			jstestHarness: "import { i } from './typed-fetch.mjs';\n", jstestAppBoot: "", jstestTypedFile: "",
		}, []string{"harness.mjs reaches typed-fetch.mjs: installFetch must stay unchecked"}},
		{"harness imports wire-check through a helper", map[string]string{
			jstestHarness: "import './helper.mjs';\n", jstestAppBoot: "", jstestWireFile: "",
			"helper.mjs": "export * as w from './wire-check.mjs';\n",
		}, []string{"harness.mjs reaches wire-check.mjs: installFetch must stay unchecked"}},
		{"harness imports a checker under another name", map[string]string{
			jstestHarness: "import { installTypedFetch as installFetch } from './typed-fetch.mjs';\n", jstestAppBoot: "", jstestTypedFile: "",
		}, []string{"harness.mjs reaches typed-fetch.mjs"}},
		{"harness imports a checker dynamically", map[string]string{
			jstestHarness: "const m = await import('./wire-check.mjs');\n", jstestAppBoot: "", jstestWireFile: "",
		}, []string{"harness.mjs reaches wire-check.mjs"}},
		{"harness reaches a checker in a cycle", map[string]string{
			jstestHarness: "import './a.mjs';\n", jstestAppBoot: "", jstestTypedFile: "import './harness.mjs';\n",
			"a.mjs": "import './b.mjs';\n", "b.mjs": "import './a.mjs';\nimport './typed-fetch.mjs';\n",
		}, []string{"harness.mjs reaches typed-fetch.mjs"}},
		{"dynamic import of a variable", map[string]string{
			jstestHarness: "const m = await import(mod);\n", jstestAppBoot: "",
		}, []string{"harness.mjs:1:17: import(mod) path is not a literal"}},
		{"dynamic import of a conditional", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import(cond ? a : b);\n",
		}, []string{"family-app-boot.mjs:1:7: import(cond ? a : b) path is not a literal"}},
		{"dynamic import of a template with a substitution in the path", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import(`./${name}.mjs`);\n",
		}, []string{"path is not a literal"}},
		{"dynamic import of an empty call", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import();\n",
		}, []string{"path is not a literal"}},
		{"import of a missing file", map[string]string{
			jstestHarness: "", jstestAppBoot: "import './gone.mjs';\n",
		}, []string{"family-app-boot.mjs: imports ./gone.mjs, which does not exist"}},
		{"missing harness or boot file", map[string]string{"a.mjs": ""}, []string{"harness.mjs is missing", "family-app-boot.mjs is missing"}},
		{"imports in comments and strings do not count", map[string]string{
			jstestHarness: "// import './typed-fetch.mjs';\nconst s = \"import './wire-check.mjs'\";\n/* import './typed-fetch.mjs' */\n", jstestAppBoot: "", jstestTypedFile: "",
		}, nil},
		{"importing contract.gen.js is not flagged", map[string]string{
			jstestHarness: "import { LIMITS } from '../app/js/contract.gen.js';\n", jstestAppBoot: app + "import '../app/js/contract.gen.js';\n",
			"/app/js/contract.gen.js": "",
		}, nil},
		{"a static test importing typed-fetch is allowed", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "", "dev.test.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
		}, nil},
		{"app-client imports beyond jstest are leaves", map[string]string{
			jstestHarness: "await import(`../static/js/app.js?run=${n}`);\n", jstestAppBoot: "await import('../app/js/store.js');\nawait import(`../app/js/app.js?boot=${n}`);\n",
			"/static/js/app.js": "", "/app/js/store.js": "", "/app/js/app.js": "",
		}, nil},
		// Chains that leave jstest (a leading / is a path from web/, outside jstest).
		{"jstest app test imports wire-check as ../jstest/wire-check.mjs", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"a.test.mjs": app + "import '../jstest/wire-check.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"app test beside jstest imports wire-check through ../jstest", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"/apptest/a.test.mjs": "import '../jstest/family-app-boot.mjs';\nimport '../jstest/wire-check.mjs';\n",
		}, []string{"../apptest/a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"jstest app test reaches typed-fetch through an outside helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"/helpers/h.mjs": "import '../jstest/typed-fetch.mjs';\n",
			"a.test.mjs":     app + "import '../helpers/h.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"harness reaches wire-check through an outside helper", map[string]string{
			jstestHarness: "import '../shared/w.mjs';\n", jstestAppBoot: "", jstestWireFile: "",
			"/shared/w.mjs": "export * from '../jstest/wire-check.mjs';\n",
		}, []string{"harness.mjs reaches wire-check.mjs"}},
		{"outside helper importing a missing jstest file", map[string]string{
			jstestHarness: "", jstestAppBoot: "",
			"/shared/w.mjs": "import '../jstest/gone.mjs';\n",
		}, []string{"shared/w.mjs: imports ../jstest/gone.mjs, which does not exist"}},
		// Alternate spellings of the same relative path resolve to one file.
		{"app test imports wire-check by alternate relative spellings", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "", jstestTypedFile: "",
			"a.test.mjs": app + "import './../jstest/wire-check.mjs';\n",
			"b.test.mjs": app + "import './x/../typed-fetch.mjs';\n",
			"c.test.mjs": app + "export * from './/wire-check.mjs?v=1';\n",
			"d.test.mjs": "import '../jstest/./family-app-boot.mjs';\nawait import('./../jstest/typed-fetch.mjs#x');\n",
		}, []string{
			"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs",
			"b.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
			"c.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs",
			"d.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
		}},
		{"an outside test using a checker without the app boot is allowed", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"/dev.test.mjs": "import './jstest/typed-fetch.mjs';\n",
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for name, src := range tc.files {
				if outside, ok := strings.CutPrefix(name, "/"); ok {
					name = outside
				} else {
					name = "jstest/" + name
				}
				files[name] = &fstest.MapFile{Data: []byte(src)}
			}
			got := browserPayloadScopeProblems(files, "jstest")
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
