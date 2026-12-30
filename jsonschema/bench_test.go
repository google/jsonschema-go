// Copyright 2025 The JSON Schema Go Project Authors. All rights reserved.
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package jsonschema

import (
	"encoding/json"
	"fmt"
	"testing"
)

const benchObjectSchema = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"additionalProperties": false,
	"required": ["name", "slug"],
	"properties": {
		"name": {"type": "string"},
		"slug": {"type": "string"},
		"status": {"type": "string", "enum": ["active", "inactive", "pending"]},
		"description": {"type": "string"},
		"latitude": {"type": "number", "minimum": -90, "maximum": 90},
		"longitude": {"type": "number", "minimum": -180, "maximum": 180},
		"contact_name": {"type": "string"},
		"contact_email": {"type": "string"}
	}
}`

const benchListSchema = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"additionalProperties": false,
	"properties": {
		"query": {"type": "string"},
		"limit": {"type": "integer", "minimum": 1, "maximum": 100},
		"cursor": {"type": "string"}
	}
}`

const benchBatchSchema = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"additionalProperties": false,
	"required": ["group_id"],
	"properties": {
		"group_id": {"type": "string"},
		"items": {
			"type": "array",
			"maxItems": 100,
			"items": {
				"type": "object",
				"properties": {
					"address": {"type": "string"},
					"hostname": {"type": "string"},
					"notes": {"type": "string"},
					"status": {"type": "string", "enum": ["active", "reserved", "disabled"]}
				}
			}
		}
	}
}`

func resolveBenchmarkSchema(b *testing.B, raw string) *Resolved {
	b.Helper()
	var schema Schema
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		b.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		b.Fatal(err)
	}
	return resolved
}

func BenchmarkValidateObject(b *testing.B) {
	resolved := resolveBenchmarkSchema(b, benchObjectSchema)
	instance := map[string]any{
		"name":          "Example",
		"slug":          "example",
		"status":        "active",
		"description":   "A representative object payload",
		"latitude":      50.1109,
		"longitude":     8.6821,
		"contact_name":  "Ops",
		"contact_email": "ops@example.com",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := resolved.Validate(instance); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidateList(b *testing.B) {
	resolved := resolveBenchmarkSchema(b, benchListSchema)
	instance := map[string]any{"query": "abc", "limit": float64(20), "cursor": "opaque"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := resolved.Validate(instance); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidateBatch50(b *testing.B) {
	resolved := resolveBenchmarkSchema(b, benchBatchSchema)
	items := make([]any, 50)
	for i := range items {
		items[i] = map[string]any{
			"address":  fmt.Sprintf("10.0.0.%d", i+1),
			"hostname": fmt.Sprintf("node-%d", i+1),
			"notes":    "example item",
			"status":   "active",
		}
	}
	instance := map[string]any{"group_id": "group-1", "items": items}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := resolved.Validate(instance); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidateBatchInvalidNested(b *testing.B) {
	resolved := resolveBenchmarkSchema(b, benchBatchSchema)
	instance := map[string]any{
		"group_id": "group-1",
		"items":    []any{map[string]any{"address": float64(123)}},
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := resolved.Validate(instance); err == nil {
			b.Fatal("expected validation error")
		}
	}
}

func BenchmarkResolveObjectSchema(b *testing.B) {
	var schema Schema
	if err := json.Unmarshal([]byte(benchObjectSchema), &schema); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := schema.Resolve(nil); err != nil {
			b.Fatal(err)
		}
	}
}
