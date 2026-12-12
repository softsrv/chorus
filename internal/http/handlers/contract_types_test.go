package handlers

import (
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The wire vocabulary of the generated API_TYPES. One Go type maps to one
// string; nothing is guessed, so a type the encoder has no rule for fails.
const (
	wireUUID     = "uuid"
	wireDatetime = "datetime"
	wireInteger  = "integer"
	wireNumber   = "number"
	wireString   = "string"
	wireBool     = "bool"
	wireNullable = "|null"
)

var (
	rawMessageType    = reflect.TypeFor[json.RawMessage]()
	timeType          = reflect.TypeFor[time.Time]()
	uuidType          = reflect.TypeFor[uuid.UUID]()
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	// A package path followed by a dot, in front of a type name.
	packageQualifier = regexp.MustCompile(`[\w.\-/]+\.(\w+)`)
)

// wireStruct is one named struct's fields: wire name (with a trailing ? when
// omitempty can leave it out) to wire type.
type wireStruct map[string]string

// wireEncoder derives the wire shape of Go types from the types themselves.
type wireEncoder struct {
	structs map[string]wireStruct
	// raw is the declared type of each json.RawMessage field, by rawFieldKey.
	// A raw field with no entry fails: the encoder never publishes an
	// untyped field.
	raw map[string]string
	// required is each struct's keys marked contract:"required", sorted. A
	// struct with none has no entry.
	required map[string][]string
	// fieldKind optionally supplies an explicit kind for a field; the route encoder leaves it unset.
	fieldKind func(reflect.Type, reflect.StructField) string
}

func newWireEncoder() *wireEncoder {
	return &wireEncoder{
		structs:  make(map[string]wireStruct),
		raw:      rawFieldTypes,
		required: make(map[string][]string),
	}
}

// rawKind is the declared wire type of the json.RawMessage field goField of
// the struct declared as structName. The key is the one the source walk of
// contract_raw_test.go makes (rawFieldKey), so an embedded struct's raw field
// is keyed by the struct that declares it, never by the struct embedding it.
func (e *wireEncoder) rawKind(structName, goField, where string) (string, error) {
	key := rawFieldKey(structName, goField)
	declared, ok := e.raw[key]
	if !ok {
		return "", fmt.Errorf("%s: json.RawMessage field %s has no entry in rawFieldTypes; declare its intended type", where, key)
	}
	if !slices.Contains(rawDeclarableTypes, declared) {
		return "", fmt.Errorf("%s: rawFieldTypes[%s] = %q is not one of %q", where, key, declared, rawDeclarableTypes)
	}
	return declared, nil
}

// wireName is the name a struct is published under: its Go name, with a
// generic instantiation's package paths removed.
func wireName(t reflect.Type) string {
	return packageQualifier.ReplaceAllString(t.Name(), "$1")
}

// ref encodes a route's request or response type: a named struct, as @Name.
func (e *wireEncoder) ref(t reflect.Type) (string, error) {
	if t.Kind() != reflect.Struct || t.Name() == "" {
		return "", fmt.Errorf("route type %s is not a named struct", t)
	}
	return e.value(t, t.String())
}

// value encodes t. where names the type and field being encoded, for errors.
func (e *wireEncoder) value(t reflect.Type, where string) (string, error) {
	switch t {
	case rawMessageType:
		return "", fmt.Errorf("%s: json.RawMessage is only supported as a direct struct field, which takes its type from rawFieldTypes", where)
	case uuidType:
		return wireUUID, nil
	case timeType:
		return wireDatetime, nil
	}
	if t.Kind() == reflect.Pointer {
		inner, err := e.value(t.Elem(), where)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(inner, wireNullable) {
			return "", fmt.Errorf("%s: %s is already nullable", where, t)
		}
		return inner + wireNullable, nil
	}
	if t.Implements(jsonMarshalerType) || reflect.PointerTo(t).Implements(jsonMarshalerType) ||
		t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType) {
		return "", fmt.Errorf("%s: %s has its own JSON encoding the encoder has no rule for", where, t)
	}
	switch t.Kind() {
	case reflect.String:
		return wireString, nil
	case reflect.Bool:
		return wireBool, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return wireInteger, nil
	case reflect.Float32, reflect.Float64:
		return wireNumber, nil
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return "", fmt.Errorf("%s: %s is base64 text on the wire, which the encoder has no rule for", where, t)
		}
		elem, err := e.value(t.Elem(), where)
		if err != nil {
			return "", err
		}
		return "[" + elem + "]", nil
	case reflect.Struct:
		if t.Name() == "" {
			return "", fmt.Errorf("%s: unnamed struct %s; name the type", where, t)
		}
		return e.namedStruct(t)
	default:
		return "", fmt.Errorf("%s: cannot map %s (kind %s)", where, t, t.Kind())
	}
}

func (e *wireEncoder) namedStruct(t reflect.Type) (string, error) {
	name := wireName(t)
	ref := "@" + name
	if _, done := e.structs[name]; done {
		return ref, nil
	}
	fields := wireStruct{}
	e.structs[name] = fields // before the fields, so a recursive type terminates
	if err := e.collectFields(t, name, fields); err != nil {
		delete(e.structs, name)
		delete(e.required, name)
		return "", err
	}
	return ref, nil
}

// collectFields adds t's fields as encoding/json sees them: unexported and
// json:"-" fields are omitted, and an untagged embedded struct is flattened
// into its parent, where a field of the parent with the same JSON name wins
// over the embedded one. An embedded pointer, or an embedded type that is not
// a struct, has no rule and fails.
//
// A field tagged contract:"required" is recorded in e.required under owner.
// The marker is its own tag, never a json option, so the repo's json tag lint
// still reads every json option. Only the value "required" is a marker, and
// it fails where it cannot hold: on a field json leaves optional (omitempty
// or omitzero) and on a field json never writes.
func (e *wireEncoder) collectFields(t reflect.Type, owner string, out wireStruct) error {
	marks, err := e.collect(t, owner, out)
	if err != nil {
		return err
	}
	if len(marks) > 0 {
		e.required[owner] = slices.Sorted(maps.Keys(marks))
	}
	return nil
}

// contractRequired is the one value of the contract struct tag.
const contractRequired = "required"

// contractMark reads field's contract tag: whether it marks the field
// required, and an error for a value that is not exactly "required".
func contractMark(field reflect.StructField, where string) (bool, error) {
	value, ok := field.Tag.Lookup("contract")
	if !ok {
		return false, nil
	}
	if value != contractRequired {
		return false, fmt.Errorf("%s: contract tag %q is not %q, the only marker there is", where, value, contractRequired)
	}
	return true, nil
}

// collect is collectFields' walk. It returns the wire names marked required;
// an embedded struct's marks are flattened with its fields.
func (e *wireEncoder) collect(t reflect.Type, owner string, out wireStruct) (map[string]bool, error) {
	own := wireStruct{}
	embeddedFields := wireStruct{}
	ownMarks := map[string]bool{}
	embeddedMarks := map[string]bool{}
	for field := range t.Fields() {
		tag, tagged := field.Tag.Lookup("json")
		if tag == "-" {
			if _, marked := field.Tag.Lookup("contract"); marked {
				return nil, fmt.Errorf("%s.%s: a contract tag on a field json never writes", owner, field.Name)
			}
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if field.Anonymous && field.Type.Kind() == reflect.Pointer && name != "" {
			// A named tag keeps the embedded pointer as one nullable field;
			// the encoder has no rule for an embedded pointer either way.
			return nil, fmt.Errorf("%s.%s: embedded %s with json name %q has no rule", owner, field.Name, field.Type, name)
		}
		if field.Anonymous && name == "" {
			if field.Type.Kind() != reflect.Struct {
				if !field.IsExported() && field.Type.Kind() != reflect.Pointer {
					continue
				}
				return nil, fmt.Errorf("%s.%s: embedded %s has no json name", owner, field.Name, field.Type)
			}
			if _, marked := field.Tag.Lookup("contract"); marked {
				return nil, fmt.Errorf("%s.%s: a contract tag on an embedded struct; mark the fields of %s", owner, field.Name, field.Type)
			}
			inner := wireStruct{}
			innerMarks, err := e.collect(field.Type, owner, inner)
			if err != nil {
				return nil, err
			}
			for key := range innerMarks {
				embeddedMarks[key] = true
			}
			for key, kind := range inner {
				if _, dup := embeddedFields[key]; dup {
					return nil, fmt.Errorf("%s.%s: wire name %q is used twice", owner, field.Name, key)
				}
				embeddedFields[key] = kind
			}
			continue
		}
		// encoding/json keeps a tagged embedded struct as a field even when its
		// type is unexported.
		if !field.IsExported() && (!field.Anonymous || field.Type.Kind() != reflect.Struct) {
			if _, marked := field.Tag.Lookup("contract"); marked {
				return nil, fmt.Errorf("%s.%s: a contract tag on an unexported field json never writes", owner, field.Name)
			}
			continue
		}
		where := owner + "." + field.Name
		if name == "" {
			if tagged {
				return nil, fmt.Errorf("%s: json tag %q names no field", where, tag)
			}
			return nil, fmt.Errorf("%s: no json tag; the wire name would be the Go name", where)
		}
		var kind string
		if e.fieldKind != nil {
			kind = e.fieldKind(t, field)
		}
		if kind == "" {
			var err error
			if field.Type == rawMessageType {
				kind, err = e.rawKind(rawOwnerName(t), field.Name, where)
			} else {
				kind, err = e.value(field.Type, where)
			}
			if err != nil {
				return nil, err
			}
		}
		marked, err := contractMark(field, where)
		if err != nil {
			return nil, err
		}
		optional := false
		for _, opt := range strings.Split(opts, ",") {
			switch opt {
			case "":
			case "omitempty", "omitzero":
				optional = true
			default:
				// ,string quotes a number or bool, and any other option is one
				// the encoder has no rule for: fail rather than publish the
				// field's Go type as its wire type.
				return nil, fmt.Errorf("%s (%s): json option %q changes the wire encoding, which the encoder has no rule for", where, field.Type, opt)
			}
		}
		if marked && optional {
			return nil, fmt.Errorf("%s: contract:\"required\" on a field json may leave out (omitempty or omitzero)", where)
		}
		if marked {
			ownMarks[name] = true
		}
		if optional {
			name += "?"
		}
		if _, dup := own[name]; dup {
			return nil, fmt.Errorf("%s: wire name %q is used twice", where, name)
		}
		own[name] = kind
	}
	for key, kind := range embeddedFields {
		if ownHasName(own, key) {
			continue
		}
		own[key] = kind
		if embeddedMarks[key] {
			ownMarks[key] = true
		}
	}
	maps.Copy(out, own)
	return ownMarks, nil
}

// ownHasName reports whether fields has a field of key's JSON name, with or
// without the trailing ? that omitempty adds.
func ownHasName(fields wireStruct, key string) bool {
	base := strings.TrimSuffix(key, "?")
	_, plain := fields[base]
	_, optional := fields[base+"?"]
	return plain || optional
}

type wireFixtureInner struct {
	Note string `json:"note"`
}

type wireFixtureEmbedded struct {
	EmbeddedID  uuid.UUID       `json:"embedded_id"`
	EmbeddedRaw json.RawMessage `json:"embedded_raw"`
}

// fixtureRawTypes declares wireFixture's two raw fields, the second one
// under the struct that declares it.
func fixtureRawTypes() map[string]string {
	return map[string]string{
		"wireFixture.Raw":                 "integer|null",
		"wireFixtureEmbedded.EmbeddedRaw": "date|null",
	}
}

type wireFixtureEmpty struct{}

type wireFixtureOptionalMarked struct {
	Name string `json:"name,omitempty" contract:"required"`
}

type wireDupEmbedded struct {
	A string `json:"same"`
}

type wireDupEmbedded2 struct {
	A string `json:"same"`
}

type wireFixtureList[T any] struct {
	Items []T `json:"items"`
}

type wireFixture struct {
	wireFixtureEmbedded
	ID       uuid.UUID                           `json:"id"`
	At       time.Time                           `json:"at"`
	Until    *time.Time                          `json:"until"`
	Count    int32                               `json:"count"`
	Big      int64                               `json:"big"`
	Small    uint8                               `json:"small"`
	Ratio    float64                             `json:"ratio"`
	Single   float32                             `json:"single"`
	Name     string                              `json:"name"`
	Flag     bool                                `json:"flag"`
	Next     *int                                `json:"next"`
	Nick     *string                             `json:"nick,omitempty"`
	Seen     *time.Time                          `json:"seen,omitempty,omitzero"`
	Zeroed   int                                 `json:"zeroed,omitzero"`
	Tags     []string                            `json:"tags"`
	Inner    wireFixtureInner                    `json:"inner"`
	Maybe    *wireFixtureInner                   `json:"maybe"`
	Many     []wireFixtureInner                  `json:"many"`
	Nested   [][]int                             `json:"nested"`
	Empty    wireFixtureEmpty                    `json:"empty"`
	Listed   wireFixtureList[uuid.UUID]          `json:"listed"`
	Raw      json.RawMessage                     `json:"raw"`
	Omitted  string                              `json:"-"`
	hidden   string                              //nolint:unused // proves unexported fields are skipped
	Optional []wireFixtureList[wireFixtureInner] `json:"optional,omitempty"`
}

func TestWireTypeEncoding(t *testing.T) {
	enc := newWireEncoder()
	enc.raw = fixtureRawTypes()
	ref, err := enc.ref(reflect.TypeFor[wireFixture]())
	if err != nil {
		t.Fatal(err)
	}
	if ref != "@wireFixture" {
		t.Fatalf("ref = %q, want @wireFixture", ref)
	}
	got := map[string]wireStruct(enc.structs)
	want := map[string]wireStruct{
		"wireFixture": {
			"embedded_id": "uuid", "embedded_raw": "date|null", "id": "uuid", "at": "datetime", "until": "datetime|null",
			"count": "integer", "big": "integer", "small": "integer",
			"ratio": "number", "single": "number", "name": "string", "flag": "bool",
			"next": "integer|null", "nick?": "string|null", "seen?": "datetime|null", "zeroed?": "integer", "tags": "[string]",
			"inner": "@wireFixtureInner", "maybe": "@wireFixtureInner|null", "many": "[@wireFixtureInner]",
			"nested": "[[integer]]", "empty": "@wireFixtureEmpty", "listed": "@wireFixtureList[UUID]",
			"raw": "integer|null", "optional?": "[@wireFixtureList[wireFixtureInner]]",
		},
		"wireFixtureInner":                  {"note": "string"},
		"wireFixtureEmpty":                  {},
		"wireFixtureList[UUID]":             {"items": "[uuid]"},
		"wireFixtureList[wireFixtureInner]": {"items": "[@wireFixtureInner]"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("encoded structs differ:\n got %v\nwant %v", got, want)
	}
	if !reflect.DeepEqual(got["wireFixtureEmpty"], wireStruct{}) {
		t.Fatal("a named empty struct must encode as an empty object")
	}
}

type recursiveWire struct {
	Name  string         `json:"name"`
	Child *recursiveWire `json:"child"`
}

// encoding/json promotes an untagged embedded struct's fields into the
// parent, and a field of the parent with the same JSON name wins; a tagged
// embedded struct stays one field. pendingRedemptionJSON embeds
// rewardRedemptionJSON the first way.
func TestWireTypeEmbeddedStructFlattens(t *testing.T) {
	type shadowing struct {
		wireFixtureInner
		Note int `json:"note"`
	}
	type shadowingOptional struct {
		wireFixtureInner
		Note int `json:"note,omitempty"`
	}
	type tagged struct {
		Inner wireFixtureInner `json:"inner"`
	}
	type taggedEmbed struct {
		wireFixtureInner `json:"inner"`
	}
	for _, tc := range []struct {
		label string
		typ   reflect.Type
		want  wireStruct
	}{
		{"flattened", reflect.TypeFor[pendingRedemptionJSON](), nil},
		{"parent field wins", reflect.TypeFor[shadowing](), wireStruct{"note": "integer"}},
		{"parent optional field wins", reflect.TypeFor[shadowingOptional](), wireStruct{"note?": "integer"}},
		{"tagged field", reflect.TypeFor[tagged](), wireStruct{"inner": "@wireFixtureInner"}},
		{"tagged embedded struct stays one field", reflect.TypeFor[taggedEmbed](), wireStruct{"inner": "@wireFixtureInner"}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			enc := newWireEncoder()
			ref, err := enc.ref(tc.typ)
			if err != nil {
				t.Fatal(err)
			}
			got := enc.structs[strings.TrimPrefix(ref, "@")]
			if tc.want == nil {
				for _, key := range []string{"id", "member_id", "member_name", "status", "cost"} {
					if _, ok := got[key]; !ok {
						t.Errorf("flattened %s lacks %q: %v", ref, key, got)
					}
				}
				if len(got) != len(enc.structs[ref[1:]]) || len(enc.structs) != 1 {
					t.Errorf("embedded struct published on its own: %v", enc.structs)
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A contract:"required" field is recorded under the struct that owns it,
// sorted; an embedded struct's marked field is the parent's; a parent's
// unmarked field of the same name hides the embedded mark.
func TestWireTypeRecordsRequiredKeys(t *testing.T) {
	type marked struct {
		Zed   string  `json:"zed" contract:"required"`
		Alpha *string `json:"alpha" contract:"required"`
		Free  string  `json:"free"`
		Opt   string  `json:"opt,omitempty"`
	}
	type embedding struct {
		marked
		Own int `json:"own" contract:"required"`
	}
	type shadowed struct {
		marked
		Zed string `json:"zed"`
	}
	type unmarked struct {
		Free string `json:"free"`
	}
	for _, tc := range []struct {
		label string
		typ   reflect.Type
		owner string
		want  []string
	}{
		{"own fields, sorted", reflect.TypeFor[marked](), "marked", []string{"alpha", "zed"}},
		{"embedded fields join the parent", reflect.TypeFor[embedding](), "embedding", []string{"alpha", "own", "zed"}},
		{"a parent's unmarked field shadows the mark", reflect.TypeFor[shadowed](), "shadowed", []string{"alpha"}},
		{"no mark, no entry", reflect.TypeFor[unmarked](), "unmarked", nil},
	} {
		t.Run(tc.label, func(t *testing.T) {
			enc := newWireEncoder()
			if _, err := enc.ref(tc.typ); err != nil {
				t.Fatal(err)
			}
			if got := enc.required[tc.owner]; !slices.Equal(got, tc.want) {
				t.Fatalf("required = %v, want %v", got, tc.want)
			}
			if len(enc.required) > 1 || (len(enc.required) == 1 && tc.want == nil) {
				t.Fatalf("required recorded under another struct: %v", enc.required)
			}
		})
	}
}

func TestWireTypeRecursiveStructTerminates(t *testing.T) {
	enc := newWireEncoder()
	if _, err := enc.ref(reflect.TypeFor[recursiveWire]()); err != nil {
		t.Fatal(err)
	}
	if got := enc.structs["recursiveWire"]["child"]; got != "@recursiveWire|null" {
		t.Fatalf("child = %q", got)
	}
}

type stampedWire struct{ At int }

func (stampedWire) MarshalJSON() ([]byte, error) { return []byte(`"x"`), nil }

type textWire string

func (textWire) MarshalText() ([]byte, error) { return []byte("x"), nil }

func TestWireTypeRejectsUnmappable(t *testing.T) {
	type mapField struct {
		Fields map[string]string `json:"fields"`
	}
	type anyField struct {
		Value any `json:"value"`
	}
	type anonField struct {
		Inner struct {
			A int `json:"a"`
		} `json:"inner"`
	}
	type chanField struct {
		C chan int `json:"c"`
	}
	type funcField struct {
		F func() `json:"f"`
	}
	type complexField struct {
		C complex128 `json:"c"`
	}
	type arrayField struct {
		A [2]int `json:"a"`
	}
	type bytesField struct {
		B []byte `json:"b"`
	}
	type sliceOfMap struct {
		M []map[string]int `json:"m"`
	}
	type ptrToPtr struct {
		P **int `json:"p"`
	}
	type marshaler struct {
		M stampedWire `json:"m"`
	}
	type textMarshaler struct {
		T textWire `json:"t"`
	}
	type untagged struct {
		Name string
	}
	type optionsOnly struct {
		Name string `json:",omitempty"`
	}
	// Built at run time: a literal struct with a repeated tag fails go vet.
	duplicate := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
		{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
	})
	type embeddedPointer struct {
		*wireDupEmbedded
	}
	// encoding/json keeps a named embedded pointer as one nullable field.
	type namedEmbeddedPointer struct {
		*wireFixtureInner `json:"inner"`
	}
	type namedEmbeddedPointerOptional struct {
		*wireFixtureInner `json:"inner,omitempty"`
	}
	bothEmbedded := reflect.StructOf([]reflect.StructField{
		{Name: "WireDupEmbedded", Type: reflect.TypeFor[wireDupEmbedded](), Anonymous: true},
		{Name: "WireDupEmbedded2", Type: reflect.TypeFor[wireDupEmbedded2](), Anonymous: true},
	})
	type unnamedEmbed struct {
		Inner struct{ A int } `json:"inner"`
	}
	// questListResponse.NextOffset with ,string would send "20", not 20.
	type quotedNumber struct {
		NextOffset *int `json:"next_offset,omitempty,string"`
	}
	type quotedBool struct {
		Flag bool `json:"flag,string"`
	}
	type unknownOption struct {
		Name string `json:"name,inline"`
	}
	type requiredOmitempty struct {
		Name string `json:"name,omitempty" contract:"required"`
	}
	type requiredOmitzero struct {
		Name string `json:"name,omitzero" contract:"required"`
	}
	type requiredHidden struct {
		Name string `json:"-" contract:"required"`
	}
	type requiredUnexported struct {
		name string `contract:"required"` //nolint:unused // proves a marker on an unexported field is refused
	}
	type mandatory struct {
		Name string `json:"name" contract:"mandatory"`
	}
	type emptyMarker struct {
		Name string `json:"name" contract:""`
	}
	type wrongCase struct {
		Name string `json:"name" contract:"Required"`
	}
	type requiredEmbedded struct {
		wireFixtureInner `contract:"required"`
	}
	type requiredNestedOmitempty struct {
		wireFixtureOptionalMarked
	}
	for _, tc := range []struct {
		label string
		typ   reflect.Type
		want  string // the error names the type and field
	}{
		{"map", reflect.TypeFor[mapField](), "mapField.Fields"},
		{"interface", reflect.TypeFor[anyField](), "anyField.Value"},
		{"anonymous struct", reflect.TypeFor[anonField](), "anonField.Inner: unnamed struct"},
		{"channel", reflect.TypeFor[chanField](), "chanField.C"},
		{"func", reflect.TypeFor[funcField](), "funcField.F"},
		{"complex", reflect.TypeFor[complexField](), "complexField.C"},
		{"array", reflect.TypeFor[arrayField](), "arrayField.A"},
		{"bytes", reflect.TypeFor[bytesField](), "bytesField.B"},
		{"slice of map", reflect.TypeFor[sliceOfMap](), "sliceOfMap.M"},
		{"pointer to pointer", reflect.TypeFor[ptrToPtr](), "ptrToPtr.P"},
		{"json marshaler", reflect.TypeFor[marshaler](), "marshaler.M"},
		{"text marshaler", reflect.TypeFor[textMarshaler](), "textMarshaler.T"},
		{"untagged field", reflect.TypeFor[untagged](), "untagged.Name: no json tag"},
		{"options-only tag", reflect.TypeFor[optionsOnly](), "optionsOnly.Name"},
		{"duplicate name", duplicate, "built.B: wire name"},
		{"embedded pointer", reflect.TypeFor[embeddedPointer](), "embeddedPointer.wireDupEmbedded: embedded *handlers.wireDupEmbedded has no json name"},
		{"named embedded pointer", reflect.TypeFor[namedEmbeddedPointer](), `namedEmbeddedPointer.wireFixtureInner: embedded *handlers.wireFixtureInner with json name "inner" has no rule`},
		{"named embedded pointer with options", reflect.TypeFor[namedEmbeddedPointerOptional](), `namedEmbeddedPointerOptional.wireFixtureInner: embedded *handlers.wireFixtureInner with json name "inner" has no rule`},
		{"two embedded structs with one name", bothEmbedded, "built.WireDupEmbedded2"},
		{"unnamed struct field", reflect.TypeFor[unnamedEmbed](), "unnamedEmbed.Inner: unnamed struct"},
		{"quoted number", reflect.TypeFor[quotedNumber](), `quotedNumber.NextOffset (*int): json option "string"`},
		{"quoted bool", reflect.TypeFor[quotedBool](), `quotedBool.Flag (bool): json option "string"`},
		{"unknown option", reflect.TypeFor[unknownOption](), `unknownOption.Name (string): json option "inline"`},
		{"required with omitempty", reflect.TypeFor[requiredOmitempty](), `requiredOmitempty.Name: contract:"required" on a field json may leave out`},
		{"required with omitzero", reflect.TypeFor[requiredOmitzero](), `requiredOmitzero.Name: contract:"required" on a field json may leave out`},
		{"required on a hidden field", reflect.TypeFor[requiredHidden](), "requiredHidden.Name: a contract tag on a field json never writes"},
		{"required on an unexported field", reflect.TypeFor[requiredUnexported](), "requiredUnexported.name: a contract tag on an unexported field"},
		{"contract tag other than required", reflect.TypeFor[mandatory](), `mandatory.Name: contract tag "mandatory" is not "required"`},
		{"empty contract tag", reflect.TypeFor[emptyMarker](), `emptyMarker.Name: contract tag "" is not "required"`},
		{"contract tag in another case", reflect.TypeFor[wrongCase](), `wrongCase.Name: contract tag "Required" is not "required"`},
		{"required on an embedded struct", reflect.TypeFor[requiredEmbedded](), "requiredEmbedded.wireFixtureInner: a contract tag on an embedded struct"},
		{"embedded struct's required omitempty field", reflect.TypeFor[requiredNestedOmitempty](), "requiredNestedOmitempty.Name: contract:\"required\" on a field json may leave out"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			enc := newWireEncoder()
			var got string
			var err error
			if tc.typ.Name() == "" {
				// A run-time struct has no name for ref; its fields are
				// collected the same way namedStruct does.
				err = enc.collectFields(tc.typ, "built", wireStruct{})
			} else {
				got, err = enc.ref(tc.typ)
			}
			if err == nil {
				t.Fatalf("rendered %q for an unmappable type; want an error", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name %q", err, tc.want)
			}
			if len(enc.structs) != 0 {
				t.Fatalf("a failed encode left structs behind: %v", slices.Collect(maps.Keys(enc.structs)))
			}
		})
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[map[string]string](), reflect.TypeFor[int](), reflect.TypeFor[struct{}]()} {
		if got, err := newWireEncoder().ref(typ); err == nil {
			t.Fatalf("route type %s rendered %q; want an error: a route names a struct", typ, got)
		}
	}
}

func TestWireTypeRawMessageTakesDeclaredType(t *testing.T) {
	type rawField struct {
		Cost json.RawMessage `json:"cost"`
	}
	for _, declared := range rawDeclarableTypes {
		enc := newWireEncoder()
		enc.raw = map[string]string{"rawField.Cost": declared}
		if _, err := enc.ref(reflect.TypeFor[rawField]()); err != nil {
			t.Fatal(err)
		}
		if got := enc.structs["rawField"]["cost"]; got != declared {
			t.Errorf("json.RawMessage declared %q encoded as %q", declared, got)
		}
	}
}

// An undeclared raw field fails the render, whatever shape holds it.
func TestWireTypeRawMessageUndeclaredFails(t *testing.T) {
	type rawField struct {
		Cost json.RawMessage `json:"cost"`
	}
	type rawPointer struct {
		Cost *json.RawMessage `json:"cost"`
	}
	type rawList struct {
		Costs []json.RawMessage `json:"costs"`
	}
	for _, tc := range []struct {
		label    string
		typ      reflect.Type
		declared map[string]string
		want     string
	}{
		{"no entry", reflect.TypeFor[rawField](), nil, "rawField.Cost has no entry in rawFieldTypes"},
		{"entry for another struct", reflect.TypeFor[rawField](), map[string]string{"other.Cost": "integer"}, "rawField.Cost has no entry"},
		{"undeclarable type", reflect.TypeFor[rawField](), map[string]string{"rawField.Cost": "raw"}, `"raw" is not one of`},
		{"pointer to raw", reflect.TypeFor[rawPointer](), map[string]string{"rawPointer.Cost": "integer"}, "only supported as a direct struct field"},
		{"slice of raw", reflect.TypeFor[rawList](), map[string]string{"rawList.Costs": "integer"}, "only supported as a direct struct field"},
		{"embedded raw keyed by the embedding struct", reflect.TypeFor[wireFixture](), map[string]string{"wireFixture.Raw": "integer", "wireFixture.EmbeddedRaw": "date|null"}, "wireFixtureEmbedded.EmbeddedRaw has no entry"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			enc := newWireEncoder()
			enc.raw = tc.declared
			got, err := enc.ref(tc.typ)
			if err == nil {
				t.Fatalf("rendered %q; want an error", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestWireName(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[userJSON]():                   "userJSON",
		reflect.TypeFor[listResponse[questJSON]]():    "listResponse[questJSON]",
		reflect.TypeFor[listResponse[uuid.UUID]]():    "listResponse[UUID]",
		reflect.TypeFor[wireFixtureList[uuid.UUID]](): "wireFixtureList[UUID]",
	} {
		if got := wireName(typ); got != want {
			t.Errorf("wireName(%s) = %q, want %q", typ, got, want)
		}
	}
}
