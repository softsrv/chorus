package handlers

import (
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
)

// rawFieldTypes is the one owner of the intended wire type of every
// json.RawMessage field in a non-test handlers struct, keyed Struct.GoField
// by rawFieldKey. A raw field is decoded by hand (numberField, dateField or
// idField) so that a wrong-typed value is reported as its own field error;
// the table says what the field really accepts. The generated contract
// publishes these types, and the tests of this file and of
// contract_raw_decoders_test.go keep the table complete, free of stale
// entries and in line with the decoder each field reaches.
//
// integer is a required whole number: the validator answers "is required"
// for an unset one, and null is unset. integer|null, date|null and uuid|null
// are optional: absent or null means the field's default.
var rawFieldTypes = map[string]string{
	"comboRequest.BonusPoints":        "integer",
	"pointsAdjustmentRequest.Points":  "integer",
	"questRequest.EventEndDate":       "date|null",
	"questRequest.EventStartDate":     "date|null",
	"questRequest.ForMemberID":        "uuid|null",
	"questRequest.MaxAge":             "integer|null",
	"questRequest.MinAge":             "integer|null",
	"questRequest.Points":             "integer|null",
	"questRequest.RepeatDays":         "integer|null",
	"questRequest.StreakBonus":        "integer|null",
	"questRequest.TeamworkBonus":      "integer|null",
	"rewardRequest.Cost":              "integer",
	"wordOfTheDayRequest.Points":      "integer|null",
	"wordOfTheDayRequest.StreakBonus": "integer|null",
}

// The only types a raw field may be declared with.
var rawDeclarableTypes = []string{"integer", "integer|null", "date|null", "uuid|null"}

// rawFieldKey is the one way a raw field is named: the struct that declares
// it and its Go field name. The source walk and the wire encoder both key
// through it, so an embedded struct's raw field is the embedded struct's, in
// both.
func rawFieldKey(structName, goField string) string { return structName + "." + goField }

// rawOwnerName is the declared name of a struct type, without a generic
// instantiation's arguments (the source declares it without them).
func rawOwnerName(t interface{ Name() string }) string {
	name, _, _ := strings.Cut(t.Name(), "[")
	return name
}

// rawFieldsIn lists the key of every json.RawMessage field declared in the
// non-test Go sources of sources, and a problem for each one it cannot key:
// a raw field in an unnamed struct, one nested in a composite type, or a key
// declared twice.
func rawFieldsIn(sources fs.FS) (keys []string, problems []string, err error) {
	entries, err := fs.ReadDir(sources, ".")
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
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
		owners := make(map[*ast.StructType]string)
		for node := range ast.Preorder(file) {
			if spec, ok := node.(*ast.TypeSpec); ok {
				if strct, ok := spec.Type.(*ast.StructType); ok {
					owners[strct] = spec.Name.Name
				}
			}
		}
		for node := range ast.Preorder(file) {
			strct, ok := node.(*ast.StructType)
			if !ok {
				continue
			}
			owner, named := owners[strct]
			for _, field := range strct.Fields.List {
				direct := isRawMessage(field.Type)
				if !direct && !mentionsRawMessage(field.Type) {
					continue
				}
				where := positions.Position(field.Pos())
				goFields := rawGoFieldNames(field)
				switch {
				case !direct:
					problems = append(problems, fmt.Sprintf("%s: json.RawMessage inside a composite type; declare a direct json.RawMessage field", where))
				case !named:
					problems = append(problems, fmt.Sprintf("%s: json.RawMessage field %s in an unnamed struct; name the struct", where, strings.Join(goFields, ", ")))
				default:
					for _, goField := range goFields {
						key := rawFieldKey(owner, goField)
						if seen[key] {
							problems = append(problems, fmt.Sprintf("%s: %s is declared twice in package handlers", where, key))
						}
						seen[key] = true
						keys = append(keys, key)
					}
				}
			}
		}
	}
	slices.Sort(keys)
	return keys, problems, nil
}

func rawGoFieldNames(field *ast.Field) []string {
	if len(field.Names) == 0 {
		return []string{"RawMessage"} // embedded
	}
	names := make([]string, 0, len(field.Names))
	for _, id := range field.Names {
		names = append(names, id.Name)
	}
	return names
}

// isRawMessage reports whether expr is exactly json.RawMessage.
func isRawMessage(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "RawMessage" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "json"
}

// mentionsRawMessage reports whether expr is json.RawMessage inside a
// pointer, slice, array, map or channel.
func mentionsRawMessage(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return isRawMessage(e.X) || mentionsRawMessage(e.X)
	case *ast.ArrayType:
		return isRawMessage(e.Elt) || mentionsRawMessage(e.Elt)
	case *ast.MapType:
		return isRawMessage(e.Key) || isRawMessage(e.Value) || mentionsRawMessage(e.Key) || mentionsRawMessage(e.Value)
	case *ast.ChanType:
		return isRawMessage(e.Value) || mentionsRawMessage(e.Value)
	}
	return false
}

// rawDeclarationProblems compares the raw fields of sources with declared:
// each must have one entry of a declarable type, and each entry one field.
func rawDeclarationProblems(sources fs.FS, declared map[string]string) ([]string, error) {
	keys, problems, err := rawFieldsIn(sources)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		if _, ok := declared[key]; !ok {
			problems = append(problems, fmt.Sprintf("%s is a json.RawMessage field with no entry in rawFieldTypes; declare its intended type", key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(declared)) {
		if !slices.Contains(keys, key) {
			problems = append(problems, fmt.Sprintf("rawFieldTypes[%s] is stale: no such json.RawMessage field", key))
		}
		if !slices.Contains(rawDeclarableTypes, declared[key]) {
			problems = append(problems, fmt.Sprintf("rawFieldTypes[%s] = %q is not one of %q", key, declared[key], rawDeclarableTypes))
		}
	}
	return problems, nil
}

func TestRawFieldsDeclareTypes(t *testing.T) {
	problems, err := rawDeclarationProblems(os.DirFS("."), rawFieldTypes)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	if len(rawFieldTypes) != 14 {
		t.Errorf("rawFieldTypes declares %d fields, want the 14 json.RawMessage request fields", len(rawFieldTypes))
	}
}

func TestRawDeclarationProblems(t *testing.T) {
	const base = "package handlers\nimport \"encoding/json\"\ntype a struct { X json.RawMessage `json:\"x\"` }\n"
	for _, tc := range []struct {
		label    string
		files    map[string]string
		declared map[string]string
		want     string // "" is no problem
	}{
		{"declared", map[string]string{"a.go": base}, map[string]string{"a.X": "integer"}, ""},
		{"undeclared field", map[string]string{"a.go": base}, nil, "a.X is a json.RawMessage field with no entry"},
		{"stale entry", map[string]string{"a.go": base}, map[string]string{"a.X": "integer", "a.Gone": "integer"}, "rawFieldTypes[a.Gone] is stale"},
		{"entry for a removed struct", map[string]string{"a.go": "package handlers\n"}, map[string]string{"a.X": "integer"}, "rawFieldTypes[a.X] is stale"},
		{"unknown type", map[string]string{"a.go": base}, map[string]string{"a.X": "raw"}, `"raw" is not one of`},
		{"null alone is no type", map[string]string{"a.go": base}, map[string]string{"a.X": "null"}, `"null" is not one of`},
		{"undeclared in a second file", map[string]string{"a.go": base, "b.go": "package handlers\nimport \"encoding/json\"\ntype b struct { Y, Z json.RawMessage }\n"}, map[string]string{"a.X": "integer", "b.Y": "date|null"}, "b.Z is a json.RawMessage field with no entry"},
		{"local struct type", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\nfunc f() { type local struct { X json.RawMessage }; _ = local{} }\n"}, nil, "local.X is a json.RawMessage field with no entry"},
		{"nested struct type", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype outer struct { in struct { X json.RawMessage } }\n"}, nil, "unnamed struct"},
		{"inline struct", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\nfunc f() { var req struct { X json.RawMessage }; _ = req }\n"}, nil, "unnamed struct"},
		{"slice of raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype a struct { X []json.RawMessage }\n"}, nil, "composite type"},
		{"pointer to raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype a struct { X *json.RawMessage }\n"}, nil, "composite type"},
		{"map of raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype a struct { X map[string]json.RawMessage }\n"}, nil, "composite type"},
		{"embedded raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype a struct { json.RawMessage }\n"}, nil, "a.RawMessage is a json.RawMessage field with no entry"},
		{"same struct name twice", map[string]string{"a.go": base, "b.go": base}, map[string]string{"a.X": "integer"}, "a.X is declared twice"},
		{"test files are not read", map[string]string{"a_test.go": base}, nil, ""},
		{"other raw message is not read", map[string]string{"a.go": "package handlers\ntype a struct { X rawish.RawMessage; Y json.Number }\n"}, nil, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			sources := fstest.MapFS{}
			for name, src := range tc.files {
				sources[name] = &fstest.MapFile{Data: []byte(src)}
			}
			problems, err := rawDeclarationProblems(sources, tc.declared)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(problems, "\n")
			switch {
			case tc.want == "" && got != "":
				t.Fatalf("unexpected problems:\n%s", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Fatalf("problems %q do not contain %q", got, tc.want)
			}
		})
	}
}
