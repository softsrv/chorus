package handlers

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// decoderOf is the helper that reads a field declared with the given type.
// One helper serves integer and integer|null, so this table cannot tell the
// two apart, and no source walk can: whether the server refuses null is the
// validator's decision. TestRequestNullability
// (internal/http/request_nullability_integration_test.go) sends null for every
// published raw field through the real router, handler, service and database
// and fails when the answer contradicts the nullability contract.gen.js
// publishes from rawFieldTypes; it refuses a published field it has no case
// for, so a new raw field cannot go unchecked.
var decoderOf = map[string]string{
	"integer":      "numberField",
	"integer|null": "numberField",
	"date|null":    "dateField",
	"uuid|null":    "idField",
	"string|null":  "stringField",
}

var rawDecoderNames = []string{"numberField", "dateField", "idField", "stringField"}

// rawDecoderCalls finds every call of the package-level numberField,
// dateField or idField in c (function literals and package-level
// initializers included) and resolves, through the type checker, the field
// its argument reads: the argument must select a field, and the selection's
// field object (wherever the struct value comes from: a receiver, a
// parameter, a shadowing local, an embedded struct) must be a raw field of
// inv. A callee is the helper by its object, not its name. It returns the
// helper that reads each key, and a problem for each call it cannot resolve
// and each field two different helpers read.
func rawDecoderCalls(c *checkedSources, inv rawInventory) (readBy map[string]string, problems []string) {
	helpers := make(map[types.Object]string)
	for _, name := range rawDecoderNames {
		if obj, ok := c.pkg.Scope().Lookup(name).(*types.Func); ok {
			helpers[obj] = name
		}
	}
	readBy = make(map[string]string)
	for _, file := range c.files {
		for n := range ast.Preorder(file) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			id, ok := ast.Unparen(call.Fun).(*ast.Ident)
			if !ok {
				continue
			}
			helper, ok := helpers[c.info.Uses[id]]
			if !ok {
				continue
			}
			where := c.fset.Position(call.Pos())
			key, problem := rawDecoderOwner(c, inv, call, helper)
			switch {
			case problem != "":
				problems = append(problems, fmt.Sprintf("%s: %s", where, problem))
			case readBy[key] != "" && readBy[key] != helper:
				problems = append(problems, fmt.Sprintf("%s: %s is read by both %s and %s", where, key, readBy[key], helper))
			default:
				readBy[key] = helper
			}
		}
	}
	return readBy, problems
}

// rawDecoderOwner resolves a decoder call's argument to the Struct.GoField
// key of the raw field it selects: the type checker's field object, so a
// shadowed name reads the field of the type it is bound to.
func rawDecoderOwner(c *checkedSources, inv rawInventory, call *ast.CallExpr, helper string) (key, problem string) {
	if len(call.Args) != 1 {
		return "", fmt.Sprintf("%s takes %d arguments, want one field", helper, len(call.Args))
	}
	sel, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr)
	if !ok {
		return "", fmt.Sprintf("%s: the argument does not select a struct field", helper)
	}
	selection := c.info.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal {
		return "", fmt.Sprintf("%s: the argument does not select a struct field", helper)
	}
	field, ok := selection.Obj().(*types.Var)
	if !ok {
		return "", fmt.Sprintf("%s: the argument does not select a struct field", helper)
	}
	key, ok = inv.byField[field]
	if !ok {
		return "", fmt.Sprintf("%s reads %s, which is no keyed json.RawMessage field", helper, sel.Sel.Name)
	}
	return key, ""
}

// rawDecoderProblems checks each declared raw field against the helper that
// reads it: the declared type's helper must be the one, and a field no call
// reads is a problem.
func rawDecoderProblems(readBy map[string]string, declared map[string]string) []string {
	var problems []string
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		want, known := decoderOf[declared[key]]
		got, read := readBy[key]
		switch {
		case !known:
			problems = append(problems, fmt.Sprintf("%s is declared %q, which no decoder reads", key, declared[key]))
		case !read:
			problems = append(problems, fmt.Sprintf("%s is declared %q but no decoder call receives it", key, declared[key]))
		case got != want:
			problems = append(problems, fmt.Sprintf("%s is declared %q (read by %s) but %s reads it", key, declared[key], want, got))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(readBy)) {
		if _, ok := declared[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s is read by %s but is no declared json.RawMessage field", key, readBy[key]))
		}
	}
	return problems
}

func TestRawFieldTypesMatchDecoders(t *testing.T) {
	c, err := handlersSources()
	if err != nil {
		t.Fatal(err)
	}
	readBy, problems := rawDecoderCalls(c, rawFieldsIn(c))
	problems = append(problems, rawDecoderProblems(readBy, rawFieldTypes)...)
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestDecoderCallOwnerResolution(t *testing.T) {
	const head = "package handlers\nimport \"encoding/json\"\n" +
		"type a struct { X, Y json.RawMessage }\ntype b struct { X json.RawMessage }\n" +
		"type outer struct { a }\n" +
		"func numberField(json.RawMessage) int { return 0 }\nfunc dateField(json.RawMessage) int { return 0 }\nfunc idField(json.RawMessage) int { return 0 }\n"
	for _, tc := range []struct {
		label  string
		body   string
		want   map[string]string
		reason string // "" is no problem
	}{
		{"receiver value", "func (req a) f() { _ = numberField(req.X) }", map[string]string{"a.X": "numberField"}, ""},
		{"receiver pointer", "func (req *a) f() { _ = dateField(req.X) }", map[string]string{"a.X": "dateField"}, ""},
		{"var declaration", "func f() { var req a; _ = idField(req.X) }", map[string]string{"a.X": "idField"}, ""},
		{"short declaration", "func f() { req := a{}; _ = numberField(req.Y) }", map[string]string{"a.Y": "numberField"}, ""},
		{"parameter", "func f(r b) { _ = numberField(r.X) }", map[string]string{"b.X": "numberField"}, ""},
		{"call result", "func g() a { return a{} }\nfunc f() { _ = numberField(g().X) }", map[string]string{"a.X": "numberField"}, ""},
		{"promoted through embedding", "func f(o outer) { _ = numberField(o.X) }", map[string]string{"a.X": "numberField"}, ""},
		{"two fields", "func f() { var r a; _, _ = numberField(r.X), dateField(r.Y) }", map[string]string{"a.X": "numberField", "a.Y": "dateField"}, ""},
		{"same helper twice", "func f() { var r a; _, _ = numberField(r.X), numberField(r.X) }", map[string]string{"a.X": "numberField"}, ""},
		// The regression: a function literal binds req to another request
		// type sharing the field name; its read is that type's, and the outer
		// receiver's field stays unread.
		{"function literal shadows the receiver", "func (req a) f() { g := func(req b) int { return numberField(req.X) }; _ = g(b{}) }", map[string]string{"b.X": "numberField"}, ""},
		{"block shadows a local", "func f() { var r a; _ = numberField(r.X); { var r b; _ = dateField(r.X) } }", map[string]string{"a.X": "numberField", "b.X": "dateField"}, ""},
		{"package-level initializer", "var _ = numberField(b{}.X)", map[string]string{"b.X": "numberField"}, ""},
		{"a method named like a helper is not one", "type h struct{}\nfunc (h) numberField(json.RawMessage) int { return 0 }\nfunc f(r a) { _ = h{}.numberField(r.X) }", map[string]string{}, ""},
		{"two helpers for one field", "func f() { var r a; _, _ = numberField(r.X), dateField(r.X) }", nil, "a.X is read by both"},
		{"plain value", "func f(raw json.RawMessage) { _ = numberField(raw) }", nil, "does not select a struct field"},
		{"field of an unnamed struct", "func f() { var r struct{ Z json.RawMessage }; _ = numberField(r.Z) }", nil, "no keyed json.RawMessage field"},
		{"unrelated call", "func other(int) int { return 0 }\nfunc f() { _ = other(1) }", map[string]string{}, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			c, err := checkSources(fstest.MapFS{"a.go": {Data: []byte(head + tc.body + "\n")}})
			if err != nil {
				t.Fatal(err)
			}
			got, problems := rawDecoderCalls(c, rawFieldsIn(c))
			text := strings.Join(problems, "\n")
			switch {
			case tc.reason == "" && text != "":
				t.Fatalf("unexpected problems: %s", text)
			case tc.reason != "" && !strings.Contains(text, tc.reason):
				t.Fatalf("problems %q do not contain %q", text, tc.reason)
			}
			if tc.reason == "" && !maps.Equal(got, tc.want) {
				t.Fatalf("read by = %v, want %v", got, tc.want)
			}
		})
	}
	// The shadowed case through the table check: the outer owner's field is
	// declared but no decoder reaches it, so it is reported.
	c, err := checkSources(fstest.MapFS{"a.go": {Data: []byte(head + "func (req a) f() { g := func(req b) int { return numberField(req.X) }; _ = g(b{}); _ = numberField(req.Y) }\n")}})
	if err != nil {
		t.Fatal(err)
	}
	readBy, _ := rawDecoderCalls(c, rawFieldsIn(c))
	text := strings.Join(rawDecoderProblems(readBy, map[string]string{"a.X": "integer", "a.Y": "integer", "b.X": "integer"}), "\n")
	if !strings.Contains(text, "a.X is declared \"integer\" but no decoder call receives it") {
		t.Fatalf("shadowed read credited to the outer owner: problems %q", text)
	}
}

func TestRawDecoderProblems(t *testing.T) {
	declared := map[string]string{"a.X": "integer", "a.Y": "date|null", "a.Z": "uuid|null"}
	ok := map[string]string{"a.X": "numberField", "a.Y": "dateField", "a.Z": "idField"}
	if problems := rawDecoderProblems(ok, declared); len(problems) != 0 {
		t.Fatalf("matching table has problems: %v", problems)
	}
	for _, tc := range []struct {
		label    string
		readBy   map[string]string
		declared map[string]string
		want     string
	}{
		{"wrong helper", map[string]string{"a.X": "dateField", "a.Y": "dateField", "a.Z": "idField"}, declared, "a.X is declared \"integer\" (read by numberField) but dateField reads it"},
		{"date read as number", map[string]string{"a.X": "numberField", "a.Y": "numberField", "a.Z": "idField"}, declared, "a.Y"},
		{"id read as date", map[string]string{"a.X": "numberField", "a.Y": "dateField", "a.Z": "dateField"}, declared, "a.Z"},
		{"no decoder call", map[string]string{"a.X": "numberField", "a.Y": "dateField"}, declared, "a.Z is declared \"uuid|null\" but no decoder call receives it"},
		{"read but undeclared", map[string]string{"a.X": "numberField", "a.Y": "dateField", "a.Z": "idField", "a.W": "numberField"}, declared, "a.W is read by numberField but is no declared"},
		{"type no decoder reads", ok, map[string]string{"a.X": "integer", "a.Y": "date|null", "a.Z": "bool"}, "a.Z is declared \"bool\""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			text := strings.Join(rawDecoderProblems(tc.readBy, tc.declared), "\n")
			if !strings.Contains(text, tc.want) {
				t.Fatalf("problems %q do not contain %q", text, tc.want)
			}
		})
	}
}

func rawJSON(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

// numberField serves the integer and integer|null fields: a whole number is
// its value, absent and null are both unset, anything else is Invalid.
func TestNumberFieldAcceptsDeclaredType(t *testing.T) {
	for _, tc := range []struct {
		label string
		raw   string
		want  app.NumberField
	}{
		{"integer", `42`, app.NumberField{Set: true, Value: 42}},
		{"negative integer", `-7`, app.NumberField{Set: true, Value: -7}},
		{"zero", `0`, app.NumberField{Set: true}},
		{"absent", ``, app.NumberField{}},
		{"null", `null`, app.NumberField{}},
		{"string", `"5"`, app.NumberField{Set: true, Invalid: true}},
		{"empty string", `""`, app.NumberField{Set: true, Invalid: true}},
		{"fraction", `1.5`, app.NumberField{Set: true, Invalid: true}},
		{"bool", `true`, app.NumberField{Set: true, Invalid: true}},
		{"array", `[1]`, app.NumberField{Set: true, Invalid: true}},
		{"object", `{}`, app.NumberField{Set: true, Invalid: true}},
		{"beyond int64", `9223372036854775808`, app.NumberField{Set: true, Invalid: true}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := numberField(rawJSON(tc.raw)); got != tc.want {
				t.Fatalf("numberField(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

// idField serves the uuid|null field.
func TestIDFieldAcceptsDeclaredType(t *testing.T) {
	id := uuid.MustParse("6f1d3a52-0b0e-4a6e-9a0e-3c1f6d9b7a11")
	for _, tc := range []struct {
		label string
		raw   string
		want  app.IDField
	}{
		{"uuid", `"` + id.String() + `"`, app.IDField{Set: true, Value: id}},
		{"absent", ``, app.IDField{}},
		{"null", `null`, app.IDField{}},
		{"number", `5`, app.IDField{Set: true, Invalid: true}},
		{"not a uuid", `"abc"`, app.IDField{Set: true, Invalid: true}},
		{"empty string", `""`, app.IDField{Set: true, Invalid: true}},
		{"object", `{}`, app.IDField{Set: true, Invalid: true}},
		{"bool", `false`, app.IDField{Set: true, Invalid: true}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := idField(rawJSON(tc.raw)); got != tc.want {
				t.Fatalf("idField(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

// stringField serves the string|null field doneRequest.word, where an omitted
// key and an explicit null stay apart.
func TestStringFieldAcceptsDeclaredType(t *testing.T) {
	for _, tc := range []struct {
		label string
		raw   string
		want  stringValue
	}{
		{"word", `"brave"`, stringValue{Value: "brave"}},
		{"empty string", `""`, stringValue{}},
		{"absent", ``, stringValue{}},
		{"null", `null`, stringValue{Null: true}},
		{"number", `5`, stringValue{Invalid: true}},
		{"bool", `false`, stringValue{Invalid: true}},
		{"object", `{}`, stringValue{Invalid: true}},
		{"array", `["a"]`, stringValue{Invalid: true}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := stringField(rawJSON(tc.raw)); got != tc.want {
				t.Fatalf("stringField(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
	if stringField(nil) == stringField(json.RawMessage(`null`)) {
		t.Fatal("absent and null decode alike; a mark done could not tell no word sent from no word shown")
	}
}

// dateField serves the date|null fields.
func TestDateFieldAcceptsDeclaredType(t *testing.T) {
	for _, tc := range []struct {
		label string
		raw   string
		want  app.DateField
	}{
		{"date", `"2030-06-15"`, app.DateField{Present: true, Value: "2030-06-15"}},
		{"any string, checked by the service", `"soon"`, app.DateField{Present: true, Value: "soon"}},
		{"number", `20300615`, app.DateField{Present: true, Invalid: true}},
		{"bool", `true`, app.DateField{Present: true, Invalid: true}},
		{"object", `{}`, app.DateField{Present: true, Invalid: true}},
		{"array", `[]`, app.DateField{Present: true, Invalid: true}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := dateField(rawJSON(tc.raw)); got != tc.want {
				t.Fatalf("dateField(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

// An absent key and a null stay apart: the update path keeps the stored
// event window for an absent pair and clears it for null.
func TestDateFieldAbsentVersusNull(t *testing.T) {
	absent := dateField(nil)
	if absent != (app.DateField{}) {
		t.Fatalf("absent = %+v, want the zero DateField", absent)
	}
	if empty := dateField(json.RawMessage{}); empty != (app.DateField{}) {
		t.Fatalf("empty = %+v, want the zero DateField", empty)
	}
	null := dateField(json.RawMessage(`null`))
	if null != (app.DateField{Present: true, Null: true}) {
		t.Fatalf("null = %+v, want {Present, Null}", null)
	}
	if absent == null {
		t.Fatal("absent and null decode alike; an update could not tell keeping the window from clearing it")
	}
	// Through a real request body, as decodeJSON hands the struct to toInput.
	var absentReq, nullReq questRequest
	if err := json.Unmarshal([]byte(`{"name":"x"}`), &absentReq); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"name":"x","event_start_date":null,"event_end_date":null}`), &nullReq); err != nil {
		t.Fatal(err)
	}
	if got := absentReq.toInput(); got.EventStartDate.Present || got.EventEndDate.Present {
		t.Fatalf("absent body decoded to %+v / %+v", got.EventStartDate, got.EventEndDate)
	}
	if got := nullReq.toInput(); !got.EventStartDate.Null || !got.EventEndDate.Null {
		t.Fatalf("null body decoded to %+v / %+v", got.EventStartDate, got.EventEndDate)
	}
}

// A null body for a required integer decodes to the same unset value as an
// absent one, which the validators refuse (TestRequestNullability).
func TestRequiredIntegerNullDecodesAsAbsent(t *testing.T) {
	var absent, null rewardRequest
	if err := json.Unmarshal([]byte(`{"description":"x"}`), &absent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"description":"x","cost":null}`), &null); err != nil {
		t.Fatal(err)
	}
	if absent.toInput().Cost != null.toInput().Cost {
		t.Fatalf("absent cost %+v and null cost %+v differ", absent.toInput().Cost, null.toInput().Cost)
	}
	var combo comboRequest
	if err := json.Unmarshal([]byte(`{"name":"x","bonus_points":null}`), &combo); err != nil {
		t.Fatal(err)
	}
	if got := combo.toInput().BonusPoints; got != (app.NumberField{}) {
		t.Fatalf("null bonus_points = %+v, want unset", got)
	}
}
