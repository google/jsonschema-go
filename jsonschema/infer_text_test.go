// Copyright 2025 The JSON Schema Go Project Authors. All rights reserved.
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package jsonschema_test

import (
	"encoding"
	"encoding/json"
	"log/slog"
	"math/big"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/jsonschema-go/jsonschema"
)

// textUUID has the shape of the common UUID types.
type textUUID [16]byte

func (textUUID) MarshalText() ([]byte, error) { return []byte("uuid"), nil }

// textPtr implements encoding.TextMarshaler with a pointer receiver.
type textPtr struct{ N int }

func (*textPtr) MarshalText() ([]byte, error) { return []byte("ptr"), nil }

// textAndJSON marshals as a number, because encoding/json prefers MarshalJSON.
type textAndJSON int

func (textAndJSON) MarshalText() ([]byte, error) { return []byte("text"), nil }
func (textAndJSON) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

// textAndPtrJSON has a MarshalJSON method only when it is addressable.
type textAndPtrJSON int

func (textAndPtrJSON) MarshalText() ([]byte, error)  { return []byte("text"), nil }
func (*textAndPtrJSON) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

// textFunc has an underlying type that has no schema.
type textFunc func()

func (textFunc) MarshalText() ([]byte, error) { return []byte("func"), nil }

// textPanic checks that inference does not call MarshalText.
type textPanic struct{}

func (textPanic) MarshalText() ([]byte, error) { panic("MarshalText called") }

type (
	embedsText struct {
		textUUID
		X int
	}
	embedsTextPtr struct {
		*textUUID
		X int
	}
	embedsPtrText struct {
		textPtr
		X int
	}
	embedsInterface struct {
		encoding.TextMarshaler
		X int
	}
	embedsTwo struct { // MarshalText is ambiguous, so it is not promoted
		textPtr
		textPanic
		X int
	}
	HasPtrField struct{ P textPtr }

	embedsPtrStruct struct{ *HasPtrField }
)

func TestForTextMarshaler(t *testing.T) {
	type schema = jsonschema.Schema

	str := func() *schema { return &schema{Type: "string"} }
	nullStr := func() *schema { return &schema{Types: []string{"null", "string"}} }
	integer := func() *schema { return &schema{Type: "integer"} }
	object := func(name string, s *schema) *schema {
		return &schema{
			Type:                 "object",
			Properties:           map[string]*schema{name: s},
			Required:             []string{name},
			AdditionalProperties: falseSchema(),
			PropertyOrder:        []string{name},
		}
	}
	slice := func(s *schema) *schema { return &schema{Types: []string{"null", "array"}, Items: s} }
	array1 := func(s *schema) *schema {
		return &schema{Type: "array", Items: s, MinItems: jsonschema.Ptr(1), MaxItems: jsonschema.Ptr(1)}
	}
	mapOf := func(s *schema) *schema { return &schema{Type: "object", AdditionalProperties: s} }

	u := textUUID{}
	addr := netip.MustParseAddr("127.0.0.1")

	// Each value is marshaled and validated against the inferred schema, to check
	// that inference agrees with encoding/json.
	for _, tt := range []struct {
		name  string
		value any
		want  *schema
	}{
		{"value receiver", custom(1), str()},
		{"pointer to value receiver", jsonschema.Ptr(custom(1)), nullStr()},
		{"nil pointer", (*custom)(nil), nullStr()},
		{"uuid", u, str()},
		{"netip.Addr", addr, str()},
		{"netip.Addr pointer", &addr, nullStr()},
		{"unsupported kind", textFunc(nil), str()},

		// Methods with pointer receivers need an addressable value.
		{"pointer receiver", textPtr{}, object("N", integer())},
		{"pointer to pointer receiver", &textPtr{}, nullStr()},
		{"pointer receiver field", HasPtrField{}, object("P", object("N", integer()))},
		{"pointer receiver field of pointer", []*HasPtrField{{}}, slice(&schema{
			Types:                []string{"null", "object"},
			Properties:           map[string]*schema{"P": str()},
			Required:             []string{"P"},
			AdditionalProperties: falseSchema(),
			PropertyOrder:        []string{"P"},
		})},
		{"pointer receiver field through embedded pointer", embedsPtrStruct{&HasPtrField{}}, object("P", str())},
		{"pointer receiver slice", []textPtr{{}}, slice(str())},
		{"pointer receiver array", [1]textPtr{}, array1(object("N", integer()))},
		{"pointer receiver array in slice", [][1]textPtr{{}}, slice(array1(str()))},
		{"pointer receiver map value", map[string]textPtr{"a": {}}, mapOf(object("N", integer()))},
		{"pointer receiver map value in slice", []map[string]textPtr{{"a": {}}}, slice(mapOf(object("N", integer())))},

		{"field", struct{ U textUUID }{}, object("U", str())},
		{"pointer field", struct{ U *textUUID }{}, object("U", nullStr())},
		{"slice", []textUUID{u}, slice(str())},
		{"slice of pointers", []*textUUID{&u, nil}, slice(nullStr())},
		{"map value", map[string]textUUID{"a": u}, mapOf(str())},
		{"map key", map[textUUID]int{u: 1}, mapOf(integer())},
		{"map key and value", map[netip.Addr]netip.Addr{addr: addr}, mapOf(str())},

		// Embedding promotes MarshalText to the outer struct.
		{"embedded", embedsText{X: 1}, str()},
		{"embedded pointer", embedsTextPtr{&u, 1}, str()},
		{"embedded interface", embedsInterface{u, 1}, str()},
		{"pointer to embedded pointer receiver", &embedsPtrText{X: 1}, nullStr()},
		{"ambiguous embedded", embedsTwo{X: 1}, &schema{
			Type:                 "object",
			Properties:           map[string]*schema{"N": integer(), "X": integer()},
			Required:             []string{"N", "X"},
			AdditionalProperties: falseSchema(),
			PropertyOrder:        []string{"N", "X"},
		}},

		// MarshalJSON takes priority, so the schema comes from the underlying type.
		{"json.Marshaler", textAndJSON(1), integer()},
		{"json.Marshaler with pointer receiver", textAndPtrJSON(1), str()},
		{"pointer to json.Marshaler with pointer receiver", jsonschema.Ptr(textAndPtrJSON(1)),
			&schema{Types: []string{"null", "integer"}}},

		{"interface field", struct{ T encoding.TextMarshaler }{u}, object("T", &schema{})},

		{"time.Time", time.Time{}, str()},
		{"slog.Level", slog.LevelInfo, str()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := jsonschema.ForType(reflect.TypeOf(tt.value), nil)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got, cmpopts.IgnoreUnexported(schema{})); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
			data, err := json.Marshal(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			var instance any
			if err := json.Unmarshal(data, &instance); err != nil {
				t.Fatal(err)
			}
			rs, err := got.Resolve(nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := rs.Validate(instance); err != nil {
				t.Errorf("validating %s: %v", data, err)
			}
		})
	}

	t.Run("MarshalText not called", func(t *testing.T) {
		if _, err := jsonschema.For[[]*textPanic](nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("big.Int", func(t *testing.T) {
		// Unlike inferred types, big.Int is a string even if not addressable.
		got, err := jsonschema.For[big.Int](nil)
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(str(), got, cmpopts.IgnoreUnexported(schema{})); diff != "" {
			t.Errorf("mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestForTextMarshalerTypeSchemas(t *testing.T) {
	type schema = jsonschema.Schema

	opts := &jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*schema{
		reflect.TypeFor[textUUID]():   {Type: "string", Format: "uuid"},
		reflect.TypeFor[embedsText](): {Type: "integer"},
	}}
	for _, tt := range []struct {
		typ  reflect.Type
		want *schema
	}{
		{reflect.TypeFor[textUUID](), &schema{Type: "string", Format: "uuid"}},
		{reflect.TypeFor[*textUUID](), &schema{Types: []string{"null", "string"}, Format: "uuid"}},
		{reflect.TypeFor[embedsText](), &schema{Type: "integer"}},
		// An override for an embedded type does not apply to the outer struct,
		// which is a TextMarshaler in its own right.
		{reflect.TypeFor[embedsTextPtr](), &schema{Type: "string"}},
	} {
		t.Run(tt.typ.String(), func(t *testing.T) {
			got, err := jsonschema.ForType(tt.typ, opts)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got, cmpopts.IgnoreUnexported(schema{})); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestForTextMarshalerDebug(t *testing.T) {
	const (
		nullable = `{"type":["null","string"]}`
		plain    = `{"type":"string"}`
		slice    = `{"type":["null","array"],"items":{"type":"integer"}}`
		oldSlice = `{"type":"array","items":{"type":"integer"}}`
		oldPtr   = `{"type":["null","integer"]}`
	)
	for _, tt := range []struct {
		env       string
		wantPtr   string // *custom
		wantSlice string // []int
	}{
		{"", nullable, slice},
		{"typeschemasnull=1", plain, oldSlice},
		{"notextmarshaler=1", oldPtr, slice},
		{"notextmarshaler=0", nullable, slice},
		{"typeschemasnull=1,notextmarshaler=1", oldPtr, oldSlice},
		{"notextmarshaler=1,typeschemasnull=1", oldPtr, oldSlice},
	} {
		t.Run(tt.env, func(t *testing.T) {
			t.Setenv("JSONSCHEMAGODEBUG", tt.env)
			for typ, want := range map[reflect.Type]string{
				reflect.TypeFor[*custom](): tt.wantPtr,
				reflect.TypeFor[[]int]():   tt.wantSlice,
			} {
				s, err := jsonschema.ForType(typ, nil)
				if err != nil {
					t.Fatal(err)
				}
				got, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Errorf("%s: got %s, want %s", typ, got, want)
				}
			}
		})
	}
}
