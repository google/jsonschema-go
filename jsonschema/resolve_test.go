// Copyright 2025 The JSON Schema Go Project Authors. All rights reserved.
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package jsonschema

import (
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSchemaStructure(t *testing.T) {
	check := func(s *Schema, want string) {
		t.Helper()
		infos := map[*Schema]*resolvedInfo{}
		err := s.checkStructure(infos)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("checkStructure returned error %q, want %q", err, want)
		}
	}

	dag := &Schema{Type: "number"}
	dag = &Schema{Items: dag, Contains: dag}
	check(dag, "do not form a tree")

	tree := &Schema{Type: "number"}
	tree.Items = tree
	check(tree, "do not form a tree")

	sliceNil := &Schema{PrefixItems: []*Schema{nil}}
	check(sliceNil, "is nil")

	sliceMap := &Schema{Properties: map[string]*Schema{"a": nil}}
	check(sliceMap, "is nil")
}

func TestCheckLocal(t *testing.T) {
	for _, tt := range []struct {
		s    *Schema
		want string // error must be non-nil and match this regexp
	}{
		{
			&Schema{Pattern: "]["},
			"regexp",
		},
		{
			&Schema{PatternProperties: map[string]*Schema{"*": {}}},
			"regexp",
		},
	} {
		_, err := tt.s.Resolve(nil)
		if err == nil {
			t.Errorf("%s: unexpectedly passed", tt.s.json())
			continue
		}
		if !regexp.MustCompile(tt.want).MatchString(err.Error()) {
			t.Errorf("checkLocal returned error\n%q\nwanted it to match\n%s\nregexp: %s",
				tt.s.json(), err, tt.want)
		}
	}
}

func TestBasicChecks(t *testing.T) {
	for _, tt := range []struct {
		s    *Schema
		want string // error must be non-nil and match this regexp
	}{
		{
			&Schema{Type: "test", Types: []string{"test"}},
			"both Type and Types are set; at most one should be",
		},
		{
			&Schema{Defs: map[string]*Schema{}, Definitions: map[string]*Schema{}},
			"both Defs and Definitions are set; at most one should be",
		},
		{
			&Schema{Items: &Schema{}, ItemsArray: []*Schema{{}}},
			"both Items and ItemsArray are set; at most one should be",
		},
		{
			&Schema{DependencySchemas: map[string]*Schema{"A": {}}, DependencyStrings: map[string][]string{"A": {"B"}}},
			"dependency key \"A\" cannot be defined as both a schema and a string array",
		},
	} {
		_, err := tt.s.Resolve(nil)
		if err == nil {
			t.Errorf("%s: unexpectedly passed", tt.s.json())
			continue
		}
		if !regexp.MustCompile(tt.want).MatchString(err.Error()) {
			t.Errorf("checkLocal returned error\n%q\nwanted it to match\n%s\nregexp: %s",
				tt.s.json(), err, tt.want)
		}
	}
}

func TestPaths(t *testing.T) {
	// CheckStructure should assign paths to schemas.
	// This test also verifies that Schema.all visits maps in sorted order.
	root := &Schema{
		Type:        "string",
		PrefixItems: []*Schema{{Type: "int"}, {Items: &Schema{Type: "null"}}},
		Contains: &Schema{Properties: map[string]*Schema{
			"~1": {Type: "boolean"},
			"p":  {},
		}},
	}

	type item struct {
		s *Schema
		p string
	}
	want := []item{
		{root, "root"},
		{root.Contains, "/contains"},
		{root.Contains.Properties["p"], "/contains/properties/p"},
		{root.Contains.Properties["~1"], "/contains/properties/~01"},
		{root.PrefixItems[0], "/prefixItems/0"},
		{root.PrefixItems[1], "/prefixItems/1"},
		{root.PrefixItems[1].Items, "/prefixItems/1/items"},
	}
	rs := newResolved(root)
	if err := root.checkStructure(rs.resolvedInfos); err != nil {
		t.Fatal(err)
	}

	var got []item
	for s := range root.all() {
		got = append(got, item{s, rs.resolvedInfos[s].path})
	}
	if !slices.Equal(got, want) {
		t.Errorf("\ngot  %v\nwant %v", got, want)
	}
}

func TestDependenciesPaths(t *testing.T) {
	// CheckStructure should assign paths to schemas.
	// This test also verifies that Schema.all visits maps in sorted order.
	root := &Schema{
		Type: "string",
		DependencySchemas: map[string]*Schema{
			"foo": {Type: "int", Items: &Schema{Type: "null"}},
			"bar": {Type: "int", ItemsArray: []*Schema{{Type: "null"}}},
		},
	}

	type item struct {
		s *Schema
		p string
	}
	want := []item{
		{root, "root"},
		{root.DependencySchemas["bar"], "/dependencies/bar"},
		{root.DependencySchemas["bar"].ItemsArray[0], "/dependencies/bar/items/0"},
		{root.DependencySchemas["foo"], "/dependencies/foo"},
		{root.DependencySchemas["foo"].Items, "/dependencies/foo/items"},
	}
	rs := newResolved(root)
	if err := root.checkStructure(rs.resolvedInfos); err != nil {
		t.Fatal(err)
	}

	var got []item
	for s := range root.all() {
		got = append(got, item{s, rs.resolvedInfos[s].path})
	}
	if !slices.Equal(got, want) {
		t.Errorf("\ngot  %v\nwant %v", got, want)
	}
}

func TestResolveURIs(t *testing.T) {
	for _, baseURI := range []string{"", "http://a.com"} {
		t.Run(baseURI, func(t *testing.T) {
			root := &Schema{
				ID: "http://b.com",
				Items: &Schema{
					ID: "/foo.json",
				},
				Contains: &Schema{
					ID:            "/bar.json",
					Anchor:        "a",
					DynamicAnchor: "da",
					Items: &Schema{
						Anchor: "b",
						Items: &Schema{
							// An ID shouldn't be a query param, but this tests
							// resolving an ID with its parent.
							ID:     "?items",
							Anchor: "c",
						},
					},
				},
			}
			base, err := url.Parse(baseURI)
			if err != nil {
				t.Fatal(err)
			}

			rs := newResolved(root)
			if err := root.check(rs.resolvedInfos, defaultRegexpCompiler); err != nil {
				t.Fatal(err)
			}
			if err := resolveURIs(rs, base); err != nil {
				t.Fatal(err)
			}

			wantIDs := map[string]*Schema{
				baseURI:                       root,
				"http://b.com/foo.json":       root.Items,
				"http://b.com/bar.json":       root.Contains,
				"http://b.com/bar.json?items": root.Contains.Items.Items,
			}
			if baseURI != root.ID {
				wantIDs[root.ID] = root
			}
			wantAnchors := map[*Schema]map[string]anchorInfo{
				root.Contains: {
					"a":  anchorInfo{root.Contains, false},
					"da": anchorInfo{root.Contains, true},
					"b":  anchorInfo{root.Contains.Items, false},
				},
				root.Contains.Items.Items: {
					"c": anchorInfo{root.Contains.Items.Items, false},
				},
			}

			got := rs.resolvedURIs
			gotKeys := slices.Sorted(maps.Keys(got))
			wantKeys := slices.Sorted(maps.Keys(wantIDs))
			if !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("ID keys:\ngot  %q\nwant %q", gotKeys, wantKeys)
			}
			if !maps.Equal(got, wantIDs) {
				t.Errorf("IDs:\ngot  %+v\n\nwant %+v", got, wantIDs)
			}
			for s := range root.all() {
				info := rs.resolvedInfos[s]
				if want := wantAnchors[s]; want != nil {
					if got := info.anchors; !maps.Equal(got, want) {
						t.Errorf("anchors:\ngot  %+v\n\nwant %+v", got, want)
					}
				} else if info.anchors != nil {
					t.Errorf("non-nil anchors for %s", s)
				}
			}
		})
	}
}

func TestCustomRegexpCompiler(t *testing.T) {
	alwaysMatch := func(string) (bool, error) { return true, nil }
	always := func(string) (func(string) (bool, error), error) {
		return alwaysMatch, nil
	}

	t.Run("pattern", func(t *testing.T) {
		s := &Schema{Pattern: "^foo$"}
		rs, err := s.Resolve(&ResolveOptions{RegexpCompiler: always})
		if err != nil {
			t.Fatal(err)
		}
		if err := rs.Validate("bar"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("remote ref", func(t *testing.T) {
		s := &Schema{Ref: "https://example.com/remote"}
		rs, err := s.Resolve(&ResolveOptions{
			RegexpCompiler: always,
			Loader: func(uri *url.URL) (*Schema, error) {
				if uri.String() != s.Ref {
					t.Fatalf("unexpected URI: %s", uri)
				}
				return &Schema{Pattern: "^foo$"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := rs.Validate("bar"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("shared matcher", func(t *testing.T) {
		// Both patterns compile to the same function. Both constraints must apply.
		s := &Schema{
			PatternProperties: map[string]*Schema{
				"^x": {MinLength: Ptr(2)},
				"^y": {MaxLength: Ptr(3)},
			},
			AdditionalProperties: &Schema{Not: &Schema{}},
		}
		rs, err := s.Resolve(&ResolveOptions{RegexpCompiler: always})
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"a", "abcd"} {
			if err := rs.Validate(map[string]any{"other": v}); err == nil {
				t.Errorf("unexpectedly accepted %q", v)
			}
		}
		if err := rs.Validate(map[string]any{"other": "ab"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("distinct matchers", func(t *testing.T) {
		s := &Schema{
			PatternProperties: map[string]*Schema{
				"^y": {Type: "number"},
				"^x": {Type: "string"},
			},
			AdditionalProperties: &Schema{Not: &Schema{}},
		}
		var compiled, matched []string
		compile := func(p string) (func(string) (bool, error), error) {
			compiled = append(compiled, p)
			match, err := defaultRegexpCompiler(p)
			if err != nil {
				return nil, err
			}
			return func(value string) (bool, error) {
				matched = append(matched, p)
				return match(value)
			}, nil
		}
		rs, err := s.Resolve(&ResolveOptions{RegexpCompiler: compile})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"^x", "^y"}
		if !slices.Equal(compiled, want) {
			t.Errorf("compiled %v, want %v", compiled, want)
		}
		for key, value := range map[string]any{"x1": "text", "y1": 1} {
			matched = nil
			if err := rs.Validate(map[string]any{key: value}); err != nil {
				t.Error(err)
			}
			if !slices.Equal(matched, want) {
				t.Errorf("checked %v for %q, want %v", matched, key, want)
			}
		}
		for key, value := range map[string]any{"x1": 1, "y1": "text", "other": 1} {
			if err := rs.Validate(map[string]any{key: value}); err == nil {
				t.Errorf("unexpectedly accepted %q: %v", key, value)
			}
		}
	})

	for keyword, s := range map[string]*Schema{
		"pattern":           {Pattern: "x"},
		"patternProperties": {PatternProperties: map[string]*Schema{"x": {}}},
	} {
		t.Run(keyword+"/compile error", func(t *testing.T) {
			for _, compileErr := range []error{errors.New("custom compile error"), nil} {
				compile := func(string) (func(string) (bool, error), error) {
					return nil, compileErr
				}
				want := "nil matcher"
				if compileErr != nil {
					want = compileErr.Error()
				}
				_, err := s.Resolve(&ResolveOptions{RegexpCompiler: compile})
				if err == nil || !strings.Contains(err.Error(), keyword) || !strings.Contains(err.Error(), want) {
					t.Errorf("Resolve returned %v, want error containing %q and %q", err, keyword, want)
				}
			}
		})
	}

	pattern := &Schema{Pattern: "^test$"}
	props := &Schema{PatternProperties: map[string]*Schema{"^test$": {}}}
	for _, tt := range []struct {
		name    string
		schema  *Schema
		value   any
		keyword string
	}{
		{"pattern", pattern, "x", "pattern"},
		{"not", &Schema{Not: pattern}, "x", "pattern"},
		{"if", &Schema{If: pattern, Else: &Schema{Pattern: "y"}}, "x", "pattern"},
		{"oneOf", &Schema{OneOf: []*Schema{pattern, {}}}, "x", "pattern"},
		{"anyOf", &Schema{AnyOf: []*Schema{pattern, {}, {Pattern: "y"}}}, "x", "pattern"},
		{"contains", &Schema{Contains: pattern}, []any{"x", "y"}, "pattern"},
		{"patternProperties", props, map[string]any{"x": 1}, "patternProperties"},
		// An error under "not" must stop the outer matcher from running.
		{"nested", &Schema{Not: props, PatternProperties: map[string]*Schema{"y": {}}}, map[string]any{"x": 1}, "patternProperties"},
	} {
		t.Run(tt.name+"/match error", func(t *testing.T) {
			matchErr := errors.New("match timeout")
			calls := 0
			opts := &ResolveOptions{RegexpCompiler: func(string) (func(string) (bool, error), error) {
				return func(string) (bool, error) {
					calls++
					return false, matchErr
				}, nil
			}}
			rs, err := tt.schema.Resolve(opts)
			if err != nil {
				t.Fatal(err)
			}
			checkError := func(err error) {
				t.Helper()
				if !errors.Is(err, matchErr) || calls != 1 {
					t.Fatalf("got %v after %d calls, want match error after one call", err, calls)
				}
				if !strings.Contains(err.Error(), tt.keyword+":") || !strings.Contains(err.Error(), "^test$") {
					t.Errorf("error %q lacks keyword %q or pattern", err, tt.keyword)
				}
			}
			checkError(rs.Validate(tt.value))

			calls = 0
			opts.ValidateDefaults = true
			s := *tt.schema
			s.Default, err = json.Marshal(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Resolve(opts)
			checkError(err)
		})
	}
}

func TestConcurrentRegexpValidation(t *testing.T) {
	matchErr := errors.New("match timeout")
	match := func(s string) (bool, error) {
		if s == "boom" {
			return false, matchErr
		}
		return true, nil
	}
	s := &Schema{Pattern: ".*"}
	rs, err := s.Resolve(&ResolveOptions{
		RegexpCompiler: func(string) (func(string) (bool, error), error) { return match, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"ok", "boom", "ok", "boom"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			err := rs.Validate(input)
			if input == "boom" {
				if !errors.Is(err, matchErr) || strings.Contains(err.Error(), input) {
					t.Errorf("got %v, want match error without input", err)
				}
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

func TestRefCycle(t *testing.T) {
	// Verify that cycles of refs are OK.
	// The test suite doesn't check this, surprisingly.
	schemas := map[string]*Schema{
		"root": {Ref: "a"},
		"a":    {Ref: "b"},
		"b":    {Ref: "a"},
	}

	loader := func(uri *url.URL) (*Schema, error) {
		s, ok := schemas[uri.Path[1:]]
		if !ok {
			return nil, errors.New("not found")
		}
		return s, nil
	}

	rs, err := schemas["root"].Resolve(&ResolveOptions{Loader: loader})
	if err != nil {
		t.Fatal(err)
	}

	check := func(s *Schema, key string) {
		t.Helper()
		if rs.resolvedInfos[s].resolvedRef != schemas[key] {
			t.Errorf("%s resolvedRef != schemas[%q]", s.json(), key)
		}
	}

	check(rs.root, "a")
	check(schemas["a"], "b")
	check(schemas["b"], "a")

	if err := rs.Validate(1); err == nil || !strings.Contains(err.Error(), "reference cycle") {
		t.Errorf("Validate returned error %v, want a reference cycle", err)
	}
}

func TestRefAnchorInLoadedSchema(t *testing.T) {
	// Verify that a ref can use an anchor in a remote schema that has already been
	// loaded by a different schema.
	const draft7 = `"$schema": "http://json-schema.org/draft-07/schema#"`
	for _, tt := range []struct {
		name    string
		schemas map[string]string
	}{
		{
			"shared",
			map[string]string{
				"root": `{"allOf": [{"$ref": "a#str"}, {"$ref": "b"}]}`,
				"a":    `{"$defs": {"s": {"$anchor": "str", "type": "string"}}}`,
				"b":    `{"$ref": "a#str"}`,
			},
		},
		{
			"cycle",
			map[string]string{
				"root": `{"$ref": "a", "$defs": {"s": {"$anchor": "str", "type": "string"}}}`,
				"a":    `{"$ref": "root#str"}`,
			},
		},
		{
			"dynamic",
			map[string]string{
				"root": `{"$ref": "a", "$defs": {"s": {"$dynamicAnchor": "str", "type": "string"}}}`,
				"a":    `{"$dynamicRef": "root#str"}`,
			},
		},
		{
			"draft7",
			map[string]string{
				"root": `{` + draft7 + `, "allOf": [{"$ref": "a"}], "definitions": {"s": {"$id": "#str", "type": "string"}}}`,
				"a":    `{` + draft7 + `, "$ref": "root#str"}`,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			loader := func(uri *url.URL) (*Schema, error) {
				data, ok := tt.schemas[uri.Path[1:]]
				if !ok {
					return nil, errors.New("not found")
				}
				var s Schema
				if err := json.Unmarshal([]byte(data), &s); err != nil {
					return nil, err
				}
				return &s, nil
			}
			root, err := loader(&url.URL{Path: "/root"})
			if err != nil {
				t.Fatal(err)
			}
			rs, err := root.Resolve(&ResolveOptions{BaseURI: "http://a.com/root", Loader: loader})
			if err != nil {
				t.Fatal(err)
			}
			if err := rs.Validate("x"); err != nil {
				t.Errorf("Validate(string) returned error %v, want nil", err)
			}
			if err := rs.Validate(1); err == nil {
				t.Error("Validate(int) succeeded, want an error")
			}
		})
	}
}
