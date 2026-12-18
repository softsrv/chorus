package handlers

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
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
// Nullability and defaulting are two facts. Nullability is whether the
// server accepts null: integer is a required whole number, refused when
// unset ("is required"), and numberField reads null as unset, so null is
// refused too; integer|null, date|null and uuid|null accept null. Defaulting
// is what an unset value then means, and it differs by kind: an unset
// integer|null takes the validator's default and an unset uuid|null means
// no one in particular, whether the key is absent or null; for the event
// dates (date|null) absent and null differ, because dateField keeps them
// apart: on update an absent pair keeps the stored event window and a null
// pair clears it (on create both mean no window). The same holds for
// doneRequest.word (string|null, read by stringField): an omitted key is not
// checked against the completion's word, an explicit null is. TestRequestNullability in
// internal/app ties each published nullability to the real validator.
var rawFieldTypes = map[string]string{
	"comboRequest.BonusPoints":        "integer",
	"doneRequest.Word":                "string|null",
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
var rawDeclarableTypes = []string{"integer", "integer|null", "date|null", "uuid|null", "string|null"}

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

// checkedSources is a type-checked Go package: the non-test files of one
// directory, with the type checker's facts about every expression in them.
// The raw-field guards decide by what a name denotes here, never by how it is
// spelled.
type checkedSources struct {
	fset  *token.FileSet
	files []*ast.File
	pkg   *types.Package
	info  *types.Info
}

// One source importer for every check, so each imported package is checked
// once per test binary; it is not safe for concurrent use.
var (
	sourceImporterMu sync.Mutex
	sourceImporter   = importer.ForCompiler(token.NewFileSet(), "source", nil)
)

// checkSources type-checks the non-test Go files of sources. A type error is
// an error: a guard over code that does not compile proves nothing.
func checkSources(sources fs.FS) (*checkedSources, error) {
	if _, err := rawMessage(); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(sources, ".")
	if err != nil {
		return nil, err
	}
	c := &checkedSources{
		fset: token.NewFileSet(),
		info: &types.Info{
			Types:      make(map[ast.Expr]types.TypeAndValue),
			Defs:       make(map[*ast.Ident]types.Object),
			Uses:       make(map[*ast.Ident]types.Object),
			Selections: make(map[*ast.SelectorExpr]*types.Selection),
		},
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := fs.ReadFile(sources, name)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(c.fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		c.files = append(c.files, file)
	}
	if len(c.files) == 0 {
		c.pkg = types.NewPackage("handlers", "handlers")
		return c, nil
	}
	sourceImporterMu.Lock()
	defer sourceImporterMu.Unlock()
	conf := types.Config{Importer: sourceImporter}
	if c.pkg, err = conf.Check(c.files[0].Name.Name, c.fset, c.files, c.info); err != nil {
		return nil, fmt.Errorf("type-check: %w", err)
	}
	return c, nil
}

// handlersSources is this package's own non-test sources, checked once.
var handlersSources = sync.OnceValues(func() (*checkedSources, error) { return checkSources(os.DirFS(".")) })

// rawMessage is encoding/json's RawMessage as the type checker resolves it:
// the type an alias or a renamed import of it denotes too (in this toolchain
// it is itself an alias of encoding/json/jsontext.Value).
var rawMessage = sync.OnceValues(func() (types.Type, error) {
	sourceImporterMu.Lock()
	defer sourceImporterMu.Unlock()
	pkg, err := sourceImporter.Import("encoding/json")
	if err != nil {
		return nil, err
	}
	obj := pkg.Scope().Lookup("RawMessage")
	if obj == nil {
		return nil, fmt.Errorf("encoding/json declares no RawMessage")
	}
	return types.Unalias(obj.Type()), nil
})

// isRawMessage reports whether t is identical to json.RawMessage, through
// any alias: what the type denotes decides, never how it is spelled. A
// defined type over it (type mine json.RawMessage) is another type.
func isRawMessage(t types.Type) bool {
	raw, err := rawMessage()
	return err == nil && types.Identical(types.Unalias(t), raw)
}

// containsRaw reports whether t holds json.RawMessage inside a pointer,
// slice, array, map, channel, a named non-struct type or a generic type's
// arguments. A struct type is not entered: its own declaration is walked.
func containsRaw(t types.Type, seen map[*types.Named]bool) bool {
	switch u := types.Unalias(t).(type) {
	case *types.Named:
		if isRawMessage(u) {
			return true
		}
		if seen[u] {
			return false
		}
		seen[u] = true
		for arg := range u.TypeArgs().Types() {
			if containsRaw(arg, seen) {
				return true
			}
		}
		if _, isStruct := u.Underlying().(*types.Struct); isStruct {
			return false
		}
		return containsRaw(u.Underlying(), seen)
	case *types.Pointer:
		return containsRaw(u.Elem(), seen)
	case *types.Slice:
		return containsRaw(u.Elem(), seen)
	case *types.Array:
		return containsRaw(u.Elem(), seen)
	case *types.Map:
		return containsRaw(u.Key(), seen) || containsRaw(u.Elem(), seen)
	case *types.Chan:
		return containsRaw(u.Elem(), seen)
	}
	return false
}

// rawInventory is every json.RawMessage field of a checked package.
type rawInventory struct {
	keys     []string              // sorted
	byField  map[*types.Var]string // each raw field's declared object, to its key
	problems []string
}

// rawFieldsIn lists the key of every json.RawMessage field declared in c, by
// its type-checked type, and a problem for each one it cannot key: a raw
// field in an unnamed struct, one nested in a composite type, or a key
// declared twice.
func rawFieldsIn(c *checkedSources) rawInventory {
	inv := rawInventory{byField: make(map[*types.Var]string)}
	seen := make(map[string]bool)
	for _, file := range c.files {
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
			st, ok := c.info.TypeOf(strct).(*types.Struct)
			if !ok {
				continue
			}
			owner, named := owners[strct]
			for field := range st.Fields() {
				direct := isRawMessage(field.Type())
				if !direct && !containsRaw(field.Type(), make(map[*types.Named]bool)) {
					continue
				}
				where := c.fset.Position(field.Pos())
				switch {
				case !direct:
					inv.problems = append(inv.problems, fmt.Sprintf("%s: json.RawMessage inside a composite type; declare a direct json.RawMessage field", where))
				case !named:
					inv.problems = append(inv.problems, fmt.Sprintf("%s: json.RawMessage field %s in an unnamed struct; name the struct", where, field.Name()))
				default:
					key := rawFieldKey(owner, field.Name())
					if seen[key] {
						inv.problems = append(inv.problems, fmt.Sprintf("%s: %s is declared twice in package handlers", where, key))
					}
					seen[key] = true
					inv.keys = append(inv.keys, key)
					inv.byField[field] = key
				}
			}
		}
	}
	slices.Sort(inv.keys)
	return inv
}

// rawDeclarationProblems compares the raw fields of sources with declared:
// each must have one entry of a declarable type, and each entry one field.
func rawDeclarationProblems(c *checkedSources, declared map[string]string) []string {
	inv := rawFieldsIn(c)
	keys, problems := inv.keys, inv.problems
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
	return problems
}

func TestRawFieldsDeclareTypes(t *testing.T) {
	c, err := handlersSources()
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range rawDeclarationProblems(c, rawFieldTypes) {
		t.Error(problem)
	}
	if len(rawFieldTypes) != 15 {
		t.Errorf("rawFieldTypes declares %d fields, want the 15 json.RawMessage request fields", len(rawFieldTypes))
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
		{"same struct name twice", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\nfunc f() { type a struct { X json.RawMessage }; _ = a{} }\nfunc g() { type a struct { X json.RawMessage }; _ = a{} }\n"}, map[string]string{"a.X": "integer"}, "a.X is declared twice"},
		// Type identity, not spelling: neither struct is rendered by a route.
		{"renamed encoding/json import", map[string]string{"a.go": "package handlers\nimport enc \"encoding/json\"\ntype helper struct { X enc.RawMessage }\n"}, nil, "helper.X is a json.RawMessage field with no entry"},
		{"alias of json.RawMessage", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype rawBody = json.RawMessage\ntype helper struct { X rawBody }\n"}, nil, "helper.X is a json.RawMessage field with no entry"},
		{"dot import", map[string]string{"a.go": "package handlers\nimport . \"encoding/json\"\ntype helper struct { X RawMessage }\n"}, nil, "helper.X is a json.RawMessage field with no entry"},
		{"slice of an alias", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype rawBody = json.RawMessage\ntype a struct { X []rawBody }\n"}, nil, "composite type"},
		{"named slice of raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype raws []json.RawMessage\ntype a struct { X raws }\n"}, nil, "composite type"},
		{"a defined type over raw is not raw", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype mine json.RawMessage\ntype a struct { X mine }\n"}, nil, ""},
		{"test files are not read", map[string]string{"a_test.go": base}, nil, ""},
		{"a RawMessage of another package is not read", map[string]string{"a.go": "package handlers\nimport \"encoding/json\"\ntype RawMessage []byte\ntype a struct { X RawMessage; Y json.Number }\n"}, nil, ""},
		{"a json name that is not encoding/json", map[string]string{"a.go": "package handlers\nimport json \"net/http\"\ntype RawMessage = json.Header\ntype a struct { X RawMessage }\n"}, nil, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			sources := fstest.MapFS{}
			for name, src := range tc.files {
				sources[name] = &fstest.MapFile{Data: []byte(src)}
			}
			c, err := checkSources(sources)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(rawDeclarationProblems(c, tc.declared), "\n")
			switch {
			case tc.want == "" && got != "":
				t.Fatalf("unexpected problems:\n%s", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Fatalf("problems %q do not contain %q", got, tc.want)
			}
		})
	}
}
