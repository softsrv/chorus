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
	wireRaw      = "raw" // json.RawMessage: the one deliberate untyped field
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
}

func newWireEncoder() *wireEncoder {
	return &wireEncoder{structs: make(map[string]wireStruct)}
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
		return wireRaw, nil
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
		if strings.HasSuffix(inner, wireNullable) || inner == wireRaw {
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
		return "", err
	}
	return ref, nil
}

// collectFields adds t's fields as encoding/json sees them: unexported and
// json:"-" fields are omitted, and an embedded struct without a name is
// flattened into its parent.
func (e *wireEncoder) collectFields(t reflect.Type, owner string, out wireStruct) error {
	for field := range t.Fields() {
		tag, tagged := field.Tag.Lookup("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() != reflect.Struct {
				if !field.IsExported() {
					continue
				}
				return fmt.Errorf("%s.%s: embedded %s has no json name", owner, field.Name, field.Type)
			}
			if err := e.collectFields(embedded, owner, out); err != nil {
				return err
			}
			continue
		}
		if !field.IsExported() {
			continue
		}
		where := owner + "." + field.Name
		if name == "" {
			if tagged {
				return fmt.Errorf("%s: json tag %q names no field", where, tag)
			}
			return fmt.Errorf("%s: no json tag; the wire name would be the Go name", where)
		}
		kind, err := e.value(field.Type, where)
		if err != nil {
			return err
		}
		for _, opt := range strings.Split(opts, ",") {
			switch opt {
			case "":
			case "omitempty", "omitzero":
				name += "?"
			default:
				// ,string quotes a number or bool, and any other option is one
				// the encoder has no rule for: fail rather than publish the
				// field's Go type as its wire type.
				return fmt.Errorf("%s (%s): json option %q changes the wire encoding, which the encoder has no rule for", where, field.Type, opt)
			}
		}
		if _, dup := out[name]; dup {
			return fmt.Errorf("%s: wire name %q is used twice", where, name)
		}
		out[name] = kind
	}
	return nil
}

type wireFixtureInner struct {
	Note string `json:"note"`
}

type wireFixtureEmbedded struct {
	EmbeddedID uuid.UUID `json:"embedded_id"`
}

type wireFixtureEmpty struct{}

type wireDupEmbedded struct {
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
			"embedded_id": "uuid", "id": "uuid", "at": "datetime", "until": "datetime|null",
			"count": "integer", "big": "integer", "small": "integer",
			"ratio": "number", "single": "number", "name": "string", "flag": "bool",
			"next": "integer|null", "nick?": "string|null", "tags": "[string]",
			"inner": "@wireFixtureInner", "maybe": "@wireFixtureInner|null", "many": "[@wireFixtureInner]",
			"nested": "[[integer]]", "empty": "@wireFixtureEmpty", "listed": "@wireFixtureList[UUID]",
			"raw": "raw", "optional?": "[@wireFixtureList[wireFixtureInner]]",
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
	type duplicate struct {
		wireDupEmbedded
		B string `json:"same"`
	}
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
		{"duplicate name", reflect.TypeFor[duplicate](), "duplicate.B"},
		{"unnamed struct field", reflect.TypeFor[unnamedEmbed](), "unnamedEmbed.Inner: unnamed struct"},
		{"quoted number", reflect.TypeFor[quotedNumber](), `quotedNumber.NextOffset (*int): json option "string"`},
		{"quoted bool", reflect.TypeFor[quotedBool](), `quotedBool.Flag (bool): json option "string"`},
		{"unknown option", reflect.TypeFor[unknownOption](), `unknownOption.Name (string): json option "inline"`},
	} {
		t.Run(tc.label, func(t *testing.T) {
			enc := newWireEncoder()
			got, err := enc.ref(tc.typ)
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

func TestWireTypeRawMessageIsRaw(t *testing.T) {
	type rawField struct {
		Cost json.RawMessage `json:"cost"`
	}
	enc := newWireEncoder()
	if _, err := enc.ref(reflect.TypeFor[rawField]()); err != nil {
		t.Fatal(err)
	}
	if got := enc.structs["rawField"]["cost"]; got != "raw" {
		t.Fatalf("json.RawMessage encoded as %q, want raw (never string or integer)", got)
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
