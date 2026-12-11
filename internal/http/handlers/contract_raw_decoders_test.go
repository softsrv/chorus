package handlers

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
)

// decoderOf is the helper that reads a field declared with the given type.
var decoderOf = map[string]string{
	"integer":      "numberField",
	"integer|null": "numberField",
	"date|null":    "dateField",
	"uuid|null":    "idField",
}

var rawDecoders = map[string]bool{"numberField": true, "dateField": true, "idField": true}

// rawDecoderCalls resolves, for every call of numberField, dateField or
// idField in the non-test sources, the Struct.GoField its argument reads: the
// argument must be X.Field with X the method receiver, or a variable declared
// `var X T` or `X := T{}` in the same function. It returns the helper that
// reads each key, and a problem for each call it cannot resolve and for each
// field two different helpers read.
func rawDecoderCalls(sources fs.FS) (readBy map[string]string, problems []string, err error) {
	entries, err := fs.ReadDir(sources, ".")
	if err != nil {
		return nil, nil, err
	}
	readBy = make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := fs.ReadFile(sources, name)
		if err != nil {
			return nil, nil, err
		}
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || !rawDecoders[id.Name] {
					return true
				}
				where := positions.Position(call.Pos())
				key, problem := rawDecoderOwner(fn, call, id.Name)
				switch {
				case problem != "":
					problems = append(problems, fmt.Sprintf("%s: %s", where, problem))
				case readBy[key] != "" && readBy[key] != id.Name:
					problems = append(problems, fmt.Sprintf("%s: %s is read by both %s and %s", where, key, readBy[key], id.Name))
				default:
					readBy[key] = id.Name
				}
				return true
			})
		}
	}
	return readBy, problems, nil
}

// rawDecoderOwner resolves a decoder call's argument X.Field to its
// Struct.GoField key, through rawFieldKey.
func rawDecoderOwner(fn *ast.FuncDecl, call *ast.CallExpr, callee string) (key, problem string) {
	if len(call.Args) != 1 {
		return "", fmt.Sprintf("%s in %s takes %d arguments, want one X.Field", callee, fn.Name.Name, len(call.Args))
	}
	sel, ok := call.Args[0].(*ast.SelectorExpr)
	if !ok {
		return "", fmt.Sprintf("%s in %s: the argument is not X.Field", callee, fn.Name.Name)
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", fmt.Sprintf("%s in %s: the argument's owner is not a plain name", callee, fn.Name.Name)
	}
	owners := receiverTypes(fn, x.Name)
	owners = append(owners, declaredTypes(fn, x.Name)...)
	owners = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(owners))), func(s string) bool { return s == "" })
	switch len(owners) {
	case 0:
		return "", fmt.Sprintf("%s in %s: cannot resolve %s to a receiver or a `var %s T` / `%s := T{}` declaration", callee, fn.Name.Name, x.Name, x.Name, x.Name)
	case 1:
		return rawFieldKey(owners[0], sel.Sel.Name), ""
	default:
		return "", fmt.Sprintf("%s in %s: %s has more than one type (%s)", callee, fn.Name.Name, x.Name, strings.Join(owners, ", "))
	}
}

// receiverTypes is the receiver's type name when name is fn's receiver.
func receiverTypes(fn *ast.FuncDecl, name string) []string {
	if fn.Recv == nil {
		return nil
	}
	var types []string
	for _, field := range fn.Recv.List {
		for _, id := range field.Names {
			if id.Name != name {
				continue
			}
			typ := field.Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			if tid, ok := typ.(*ast.Ident); ok {
				types = append(types, tid.Name)
			} else {
				types = append(types, "")
			}
		}
	}
	return types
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
	readBy, problems, err := rawDecoderCalls(os.DirFS("."))
	if err != nil {
		t.Fatal(err)
	}
	problems = append(problems, rawDecoderProblems(readBy, rawFieldTypes)...)
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestDecoderCallOwnerResolution(t *testing.T) {
	const head = "package handlers\nimport \"encoding/json\"\ntype a struct { X, Y json.RawMessage }\n"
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
		{"two fields", "func f() { var r a; _, _ = numberField(r.X), dateField(r.Y) }", map[string]string{"a.X": "numberField", "a.Y": "dateField"}, ""},
		{"same helper twice", "func f() { var r a; _, _ = numberField(r.X), numberField(r.X) }", map[string]string{"a.X": "numberField"}, ""},
		{"two helpers for one field", "func f() { var r a; _, _ = numberField(r.X), dateField(r.X) }", nil, "a.X is read by both"},
		{"parameter owner", "func f(r a) { _ = numberField(r.X) }", nil, "cannot resolve r"},
		{"call result owner", "func f() { _ = numberField(g().X) }", nil, "not a plain name"},
		{"plain value", "func f(raw json.RawMessage) { _ = numberField(raw) }", nil, "not X.Field"},
		{"two arguments", "func f() { _ = numberField(nil, nil) }", nil, "takes 2 arguments"},
		{"two types for one name", "func f() { var r a; _ = numberField(r.X); { var r b; _ = numberField(r.X) } }", nil, "more than one type"},
		{"unrelated call", "func f() { _ = other(1) }", map[string]string{}, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			sources := fstest.MapFS{"a.go": {Data: []byte(head + tc.body)}}
			got, problems, err := rawDecoderCalls(sources)
			if err != nil {
				t.Fatal(err)
			}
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
// absent one, which the validators refuse (internal/app required_fields_test.go).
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
