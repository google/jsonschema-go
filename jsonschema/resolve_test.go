// Copyright 2025 The JSON Schema Go Project Authors. All rights reserved.
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package jsonschema

import (
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var defaultRegexpCompiler RegexpCompiler = func(pattern string) (Regexp, error) {
	return regexp.Compile(pattern)
}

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

var _ Regexp = alwaysMatch{}

type alwaysMatch struct{}

func (alwaysMatch) MatchString(string) bool { return true }

func TestCustomRegexpCompiler(t *testing.T) {
	always := func(string) (Regexp, error) {
		return alwaysMatch{}, nil
	}

	t.Run("pattern uses custom compiler", func(t *testing.T) {
		// "pattern" should fail with standard regexp (value doesn't match),
		// but pass with alwaysMatch.
		s := &Schema{
			Type:    "string",
			Pattern: "^foo$",
		}
		rs, err := s.Resolve(&ResolveOptions{RegexpCompiler: always})
		if err != nil {
			t.Fatal(err)
		}
		// "bar" does not match ^foo$ but alwaysMatch accepts everything.
		if err := rs.Validate("bar"); err != nil {
			t.Errorf("expected validation to pass with custom compiler, got: %v", err)
		}
	})

	t.Run("patternProperties uses custom compiler", func(t *testing.T) {
		// With standard regexp "^x" matches "x1", but alwaysMatch matches every key.
		s := &Schema{
			Type: "object",
			PatternProperties: map[string]*Schema{
				"^x": {Type: "integer"},
			},
		}
		rs, err := s.Resolve(&ResolveOptions{RegexpCompiler: always})
		if err != nil {
			t.Fatal(err)
		}
		// "other" key would not match "^x" normally, but alwaysMatch makes it match.
		// Since alwaysMatch matches, the value must satisfy {type: integer}.
		err = rs.Validate(map[string]any{"other": "not-an-int"})
		if err == nil {
			t.Error("expected validation error because alwaysMatch matched patternProperties")
		}
	})

	t.Run("compiler error is propagated", func(t *testing.T) {
		failing := func(pattern string) (Regexp, error) {
			return nil, errors.New("custom compile error")
		}
		s := &Schema{
			Type:    "string",
			Pattern: "anything",
		}
		_, err := s.Resolve(&ResolveOptions{RegexpCompiler: failing})
		if err == nil {
			t.Fatal("expected error from failing compiler")
		}
		if !strings.Contains(err.Error(), "custom compile error") {
			t.Errorf("expected custom error message, got: %v", err)
		}
	})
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
