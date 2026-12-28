// Copyright 2025 The JSON Schema Go Project Authors. All rights reserved.
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file.

package jsonschema

import (
	"errors"
	"fmt"
	"hash/maphash"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// validateAny validates an untyped JSON value. It uses a fast path for the
// concrete Go types produced by encoding/json (nil, bool, string, float64,
// map[string]any and []any), and falls back to the reflection-based validator
// for everything else.
func (st *state) validateAny(instance any, schema *Schema, callerAnns *annotations) error {
	if st.fatalErr != nil {
		return st.fatalErr
	}
	if slices.Contains(st.stack[st.instanceStart:], schema) {
		st.fatalErr = fmt.Errorf("reference cycle: %s is already being applied to this instance", st.rs.schemaString(schema))
		return st.fatalErr
	}
	st.stack = append(st.stack, schema)
	var err error
	switch instance.(type) {
	case nil, bool, string, float64, map[string]any, []any:
		err = st.validateNative(instance, schema, callerAnns)
	default:
		err = st.validateReflect(reflect.ValueOf(instance), schema, callerAnns)
	}
	st.stack = st.stack[:len(st.stack)-1]
	if err != nil {
		return &validatePathError{schema: st.rs.schemaString(schema), err: err}
	}
	return nil
}

// validateChildAny is like validateChild for untyped JSON values.
func (st *state) validateChildAny(instance any, schema *Schema) error {
	start := st.instanceStart
	st.instanceStart = len(st.stack)
	err := st.validateAny(instance, schema, nil)
	st.instanceStart = start
	return err
}

// validateNative validates a JSON value represented by native Go types. The
// caller must have updated the schema stack and handled cycle detection and
// error wrapping.
func (st *state) validateNative(instance any, schema *Schema, callerAnns *annotations) error {
	schemaInfo := st.rs.resolvedInfos[schema]

	// Annotations are only needed when this schema inspects them
	// (unevaluatedItems/unevaluatedProperties) or its caller does.
	var anns *annotations
	if callerAnns != nil || schema.UnevaluatedProperties != nil || schema.UnevaluatedItems != nil {
		anns = new(annotations)
	}

	// $ref: https://json-schema.org/draft/2020-12/json-schema-core#section-8.2.3.1
	if schema.Ref != "" {
		if err := st.validateAny(instance, schemaInfo.resolvedRef, anns); err != nil {
			return err
		}
		// https://json-schema.org/draft-07/draft-handrews-json-schema-01#rfc.section.8.3
		// "All other properties in a "$ref" object MUST be ignored."
		if st.rs.draft == draft7 {
			return nil
		}
	}

	// type: https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.1.1
	if schema.Type != "" || schema.Types != nil {
		gotType, ok := jsonTypeAny(instance)
		if !ok {
			return fmt.Errorf("type: %v of type %[1]T is not a valid JSON value", errorValue(instance))
		}
		if schema.Type != "" {
			if !(gotType == schema.Type || gotType == "integer" && schema.Type == "number") {
				return fmt.Errorf("type: %v has type %q, want %q", errorValue(instance), gotType, schema.Type)
			}
		} else {
			if !(slices.Contains(schema.Types, gotType) || (gotType == "integer" && slices.Contains(schema.Types, "number"))) {
				return fmt.Errorf("type: %v has type %q, want one of %q",
					errorValue(instance), gotType, strings.Join(schema.Types, ", "))
			}
		}
	}

	// enum: https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.1.2
	if schema.Enum != nil {
		ok := false
		for _, e := range schema.Enum {
			if equalAny(e, instance) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("enum: %v does not equal any of: %v", errorValue(instance), schema.Enum)
		}
	}

	// const: https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.1.3
	if schema.Const != nil {
		if !equalAny(*schema.Const, instance) {
			return fmt.Errorf("const: %v does not equal %v", errorValue(instance), *schema.Const)
		}
	}

	// numbers: https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.2
	if schema.MultipleOf != nil || schema.Minimum != nil || schema.Maximum != nil || schema.ExclusiveMinimum != nil || schema.ExclusiveMaximum != nil {
		if f, ok := instance.(float64); ok {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				// Preserve the exact behavior of the big.Rat path for non-finite values.
				if err := st.validateNumbersSlow(instance, schema); err != nil {
					return err
				}
			} else {
				if schema.MultipleOf != nil {
					if _, frac := math.Modf(f / *schema.MultipleOf); frac != 0 {
						return fmt.Errorf("multipleOf: %s is not a multiple of %f", ratString(f), *schema.MultipleOf)
					}
				}
				if schema.Minimum != nil && f < *schema.Minimum {
					return fmt.Errorf("minimum: %s is less than %f", ratString(f), *schema.Minimum)
				}
				if schema.Maximum != nil && f > *schema.Maximum {
					return fmt.Errorf("maximum: %s is greater than %f", ratString(f), *schema.Maximum)
				}
				if schema.ExclusiveMinimum != nil && f <= *schema.ExclusiveMinimum {
					return fmt.Errorf("exclusiveMinimum: %s is less than or equal to %f", ratString(f), *schema.ExclusiveMinimum)
				}
				if schema.ExclusiveMaximum != nil && f >= *schema.ExclusiveMaximum {
					return fmt.Errorf("exclusiveMaximum: %s is greater than or equal to %f", ratString(f), *schema.ExclusiveMaximum)
				}
			}
		}
	}

	// strings: https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.3
	if schema.MinLength != nil || schema.MaxLength != nil || schema.Pattern != "" {
		if str, ok := instance.(string); ok {
			n := utf8.RuneCountInString(str)
			if schema.MinLength != nil {
				if m := *schema.MinLength; n < m {
					return fmt.Errorf("minLength: %q contains %d Unicode code points, fewer than %d", str, n, m)
				}
			}
			if schema.MaxLength != nil {
				if m := *schema.MaxLength; n > m {
					return fmt.Errorf("maxLength: %q contains %d Unicode code points, more than %d", str, n, m)
				}
			}
			if schema.Pattern != "" {
				matched, err := st.match(schema, "pattern", schema.Pattern, schemaInfo.pattern, str)
				if err != nil {
					return err
				}
				if !matched {
					return fmt.Errorf("pattern: %q does not match regular expression %q", str, schema.Pattern)
				}
			}
		}
	}

	// $dynamicRef: https://json-schema.org/draft/2020-12/json-schema-core#section-8.2.3.2
	if schema.DynamicRef != "" {
		assert((schemaInfo.resolvedDynamicRef == nil) != (schemaInfo.dynamicRefAnchor == ""),
			"DynamicRef not resolved properly")
		if schemaInfo.resolvedDynamicRef != nil {
			if err := st.validateAny(instance, schemaInfo.resolvedDynamicRef, anns); err != nil {
				return err
			}
		} else {
			var dynamicSchema *Schema
			for _, s := range st.stack {
				base := st.rs.resolvedInfos[s].base
				info, ok := st.rs.resolvedInfos[base].anchors[schemaInfo.dynamicRefAnchor]
				if ok && info.dynamic {
					dynamicSchema = info.schema
					break
				}
			}
			if dynamicSchema == nil {
				return fmt.Errorf("missing dynamic anchor %q", schemaInfo.dynamicRefAnchor)
			}
			if err := st.validateAny(instance, dynamicSchema, anns); err != nil {
				return err
			}
		}
	}

	// logic
	// https://json-schema.org/draft/2020-12/json-schema-core#section-10.2
	if schema.AllOf != nil {
		for _, ss := range schema.AllOf {
			if err := st.validateAny(instance, ss, anns); err != nil {
				return err
			}
		}
	}
	if schema.AnyOf != nil {
		var errs []error
		for _, ss := range schema.AnyOf {
			if err := st.validateAny(instance, ss, anns); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) == len(schema.AnyOf) {
			return fmt.Errorf("anyOf: did not validate against any of %v:\n%v",
				schema.AnyOf, errors.Join(errs...))
		}
	}
	if schema.OneOf != nil {
		var okSchema *Schema
		for _, ss := range schema.OneOf {
			if st.validateAny(instance, ss, anns) == nil {
				if okSchema != nil {
					return fmt.Errorf("oneOf: validated against both %v and %v", okSchema, ss)
				}
				okSchema = ss
			}
		}
		if okSchema == nil {
			return fmt.Errorf("oneOf: did not validate against any of %v", schema.OneOf)
		}
	}
	if schema.Not != nil {
		if st.validateAny(instance, schema.Not, nil) == nil {
			return fmt.Errorf("not: validated against %v", schema.Not)
		}
	}
	if schema.If != nil {
		var ss *Schema
		if st.validateAny(instance, schema.If, anns) == nil {
			ss = schema.Then
		} else {
			ss = schema.Else
		}
		if ss != nil {
			if err := st.validateAny(instance, ss, anns); err != nil {
				return err
			}
		}
	}

	// arrays
	if arr, ok := instance.([]any); ok {
		if st.rs.draft == draft7 {
			if schema.ItemsArray != nil {
				for i, ischema := range schema.ItemsArray {
					if i >= len(arr) {
						break
					}
					if err := st.validateChildAny(arr[i], ischema); err != nil {
						return err
					}
				}
				if anns != nil {
					anns.noteEndIndex(min(len(schema.ItemsArray), len(arr)))
				}
				if schema.AdditionalItems != nil {
					for i := len(schema.ItemsArray); i < len(arr); i++ {
						if err := st.validateChildAny(arr[i], schema.AdditionalItems); err != nil {
							return err
						}
					}
					if anns != nil {
						anns.allItems = true
					}
				}
			} else if schema.Items != nil {
				for i := 0; i < len(arr); i++ {
					if err := st.validateChildAny(arr[i], schema.Items); err != nil {
						return err
					}
				}
				if anns != nil {
					anns.allItems = true
				}
			}
		} else if st.rs.draft == draft2020 {
			for i, ischema := range schema.PrefixItems {
				if i >= len(arr) {
					break
				}
				if err := st.validateChildAny(arr[i], ischema); err != nil {
					return err
				}
			}
			if anns != nil {
				anns.noteEndIndex(min(len(schema.PrefixItems), len(arr)))
			}
			if schema.Items != nil {
				for i := len(schema.PrefixItems); i < len(arr); i++ {
					if err := st.validateChildAny(arr[i], schema.Items); err != nil {
						return err
					}
				}
				if anns != nil {
					anns.allItems = true
				}
			}
		}
		nContains := 0
		if schema.Contains != nil {
			for i := range arr {
				if err := st.validateChildAny(arr[i], schema.Contains); err == nil {
					nContains++
					if anns != nil {
						anns.noteIndex(i)
					}
				}
			}
			if nContains == 0 && (schema.MinContains == nil || *schema.MinContains > 0) {
				return fmt.Errorf("contains: %s does not have an item matching %s", errorValue(instance), schema.Contains)
			}
		}
		if schema.MinContains != nil && schema.Contains != nil {
			if m := *schema.MinContains; nContains < m {
				return fmt.Errorf("minContains: contains validated %d items, less than %d", nContains, m)
			}
		}
		if schema.MaxContains != nil && schema.Contains != nil {
			if m := *schema.MaxContains; nContains > m {
				return fmt.Errorf("maxContains: contains validated %d items, greater than %d", nContains, m)
			}
		}
		if schema.MinItems != nil {
			if m := *schema.MinItems; len(arr) < m {
				return fmt.Errorf("minItems: array length %d is less than %d", len(arr), m)
			}
		}
		if schema.MaxItems != nil {
			if m := *schema.MaxItems; len(arr) > m {
				return fmt.Errorf("maxItems: array length %d is greater than %d", len(arr), m)
			}
		}
		if schema.UniqueItems {
			if len(arr) > 1 {
				hashes := map[uint64][]int{}
				seed := maphash.MakeSeed()
				for i := range arr {
					item := arr[i]
					var h maphash.Hash
					h.SetSeed(seed)
					hashValue(&h, reflect.ValueOf(item))
					hv := h.Sum64()
					if sames := hashes[hv]; len(sames) > 0 {
						for _, j := range sames {
							if equalAny(arr[j], item) {
								return fmt.Errorf("uniqueItems: array items %d and %d are equal", i, j)
							}
						}
					}
					hashes[hv] = append(hashes[hv], i)
				}
			}
		}
		if schema.UnevaluatedItems != nil && !anns.allItems {
			for i := anns.endIndex; i < len(arr); i++ {
				if !anns.evaluatedIndexes[i] {
					if err := st.validateChildAny(arr[i], schema.UnevaluatedItems); err != nil {
						return err
					}
				}
			}
			anns.allItems = true
		}
	}

	// objects
	if m, ok := instance.(map[string]any); ok {
		needEval := anns != nil || len(schemaInfo.patternProperties) > 0
		var evalProps map[string]bool
		if needEval {
			evalProps = make(map[string]bool, len(schema.Properties))
		}
		for prop, subschema := range schema.Properties {
			val, exists := m[prop]
			if !exists {
				continue
			}
			if err := st.validateChildAny(val, subschema); err != nil {
				return err
			}
			if evalProps != nil {
				evalProps[prop] = true
			}
		}
		if len(schema.PatternProperties) > 0 {
			for prop, val := range m {
				for _, pp := range schemaInfo.patternProperties {
					matched, err := st.match(schema, "patternProperties", pp.pattern, pp.match, prop)
					if err != nil {
						return err
					}
					if matched {
						if err := st.validateChildAny(val, pp.schema); err != nil {
							return err
						}
						evalProps[prop] = true
					}
				}
			}
		}
		if schema.AdditionalProperties != nil {
			if schemaInfo.additionalPropertiesFalsy {
				var disallowed []string
				for prop := range m {
					if _, known := schema.Properties[prop]; known {
						continue
					}
					if evalProps != nil && evalProps[prop] {
						continue
					}
					disallowed = append(disallowed, prop)
				}
				if len(disallowed) > 0 {
					return fmt.Errorf("unexpected additional properties %q", disallowed)
				}
			} else {
				for prop, val := range m {
					if _, known := schema.Properties[prop]; known {
						continue
					}
					if evalProps != nil && evalProps[prop] {
						continue
					}
					if err := st.validateChildAny(val, schema.AdditionalProperties); err != nil {
						return err
					}
					if evalProps != nil {
						evalProps[prop] = true
					}
				}
			}
		}
		if anns != nil && len(evalProps) > 0 {
			if anns.evaluatedProperties == nil {
				anns.evaluatedProperties = evalProps
			} else {
				for prop := range evalProps {
					anns.evaluatedProperties[prop] = true
				}
			}
		}
		if schema.PropertyNames != nil {
			for prop := range m {
				if err := st.validateChildAny(prop, schema.PropertyNames); err != nil {
					return err
				}
			}
		}

		// https://json-schema.org/draft/2020-12/draft-bhutton-json-schema-validation-01#section-6.5
		if schema.MinProperties != nil || schema.MaxProperties != nil {
			n := len(m)
			if schema.MinProperties != nil {
				if m := *schema.MinProperties; n < m {
					return fmt.Errorf("minProperties: object has %d properties, less than %d", n, m)
				}
			}
			if schema.MaxProperties != nil {
				if m := *schema.MaxProperties; n > m {
					return fmt.Errorf("maxProperties: object has %d properties, greater than %d", n, m)
				}
			}
		}

		if schema.Required != nil {
			var missing []string
			for _, prop := range schema.Required {
				if _, ok := m[prop]; !ok {
					missing = append(missing, prop)
				}
			}
			if len(missing) > 0 {
				return fmt.Errorf("required: missing properties: %q", missing)
			}
		}

		if st.rs.draft == draft7 {
			if schema.DependencyStrings != nil {
				for dprop, dstrings := range schema.DependencyStrings {
					if _, ok := m[dprop]; ok {
						var missing []string
						for _, prop := range dstrings {
							if _, ok := m[prop]; !ok {
								missing = append(missing, prop)
							}
						}
						if len(missing) > 0 {
							return fmt.Errorf("dependentRequired[%q]: missing properties %q", dprop, missing)
						}
					}
				}
			}
			if schema.DependencySchemas != nil {
				for dprop, dschema := range schema.DependencySchemas {
					if _, ok := m[dprop]; ok {
						if err := st.validateAny(instance, dschema, anns); err != nil {
							return err
						}
					}
				}
			}
		} else if st.rs.draft == draft2020 {
			if schema.DependentRequired != nil {
				for dprop, reqs := range schema.DependentRequired {
					if _, ok := m[dprop]; ok {
						var missing []string
						for _, prop := range reqs {
							if _, ok := m[prop]; !ok {
								missing = append(missing, prop)
							}
						}
						if len(missing) > 0 {
							return fmt.Errorf("dependentRequired[%q]: missing properties %q", dprop, missing)
						}
					}
				}
			}
			if schema.DependentSchemas != nil {
				for dprop, ss := range schema.DependentSchemas {
					if _, ok := m[dprop]; ok {
						if err := st.validateAny(instance, ss, anns); err != nil {
							return err
						}
					}
				}
			}
		}

		if schema.UnevaluatedProperties != nil && !anns.allProperties {
			for prop, val := range m {
				if !anns.evaluatedProperties[prop] {
					if err := st.validateChildAny(val, schema.UnevaluatedProperties); err != nil {
						return err
					}
				}
			}
			anns.allProperties = true
		}
	}

	if callerAnns != nil {
		callerAnns.merge(anns)
	}
	return nil
}

func jsonTypeAny(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "null", true
	case bool:
		return "boolean", true
	case string:
		return "string", true
	case float64:
		if _, frac := math.Modf(v); frac == 0 {
			return "integer", true
		}
		return "number", true
	case map[string]any:
		return "object", true
	case []any:
		return "array", true
	default:
		return jsonType(reflect.ValueOf(v))
	}
}

// equalAny reports whether two values are equal according to the JSON Schema
// spec. It has a fast path for native JSON values and falls back to equalValue
// for other Go types.
func equalAny(x, y any) bool {
	switch a := x.(type) {
	case nil:
		return y == nil
	case bool:
		b, ok := y.(bool)
		return ok && a == b
	case string:
		b, ok := y.(string)
		return ok && a == b
	case float64:
		if b, ok := y.(float64); ok {
			if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
				return equalValue(reflect.ValueOf(x), reflect.ValueOf(y))
			}
			return a == b
		}
		return equalValue(reflect.ValueOf(x), reflect.ValueOf(y))
	case map[string]any:
		b, ok := y.(map[string]any)
		if !ok {
			return equalValue(reflect.ValueOf(x), reflect.ValueOf(y))
		}
		if (a == nil) != (b == nil) {
			return false
		}
		if len(a) != len(b) {
			return false
		}
		for k, va := range a {
			vb, ok := b[k]
			if !ok || !equalAny(va, vb) {
				return false
			}
		}
		return true
	case []any:
		b, ok := y.([]any)
		if !ok {
			return equalValue(reflect.ValueOf(x), reflect.ValueOf(y))
		}
		if (a == nil) != (b == nil) {
			return false
		}
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if !equalAny(a[i], b[i]) {
				return false
			}
		}
		return true
	default:
		return equalValue(reflect.ValueOf(x), reflect.ValueOf(y))
	}
}

// errorValue formats native values the same way a reflect.Value would in
// fmt error messages (in particular, nil is an invalid reflect.Value).
func errorValue(v any) any {
	if v == nil {
		return reflect.Value{}
	}
	return v
}

// ratString formats a finite float64 the same way big.Rat's %s verb does.
func ratString(f float64) string {
	return new(big.Rat).SetFloat64(f).String()
}

// validateNumbersSlow is the big.Rat numeric check, used for non-finite
// float64 values where comparisons are not defined.
func (st *state) validateNumbersSlow(instance any, schema *Schema) error {
	n, ok := jsonNumber(reflect.ValueOf(instance))
	if !ok {
		return nil
	}
	if schema.MultipleOf != nil {
		nf, _ := n.Float64()
		if _, f := math.Modf(nf / *schema.MultipleOf); f != 0 {
			return fmt.Errorf("multipleOf: %s is not a multiple of %f", n, *schema.MultipleOf)
		}
	}
	m := new(big.Rat)
	cmp := func(f float64) int { return n.Cmp(m.SetFloat64(f)) }
	if schema.Minimum != nil && cmp(*schema.Minimum) < 0 {
		return fmt.Errorf("minimum: %s is less than %f", n, *schema.Minimum)
	}
	if schema.Maximum != nil && cmp(*schema.Maximum) > 0 {
		return fmt.Errorf("maximum: %s is greater than %f", n, *schema.Maximum)
	}
	if schema.ExclusiveMinimum != nil && cmp(*schema.ExclusiveMinimum) <= 0 {
		return fmt.Errorf("exclusiveMinimum: %s is less than or equal to %f", n, *schema.ExclusiveMinimum)
	}
	if schema.ExclusiveMaximum != nil && cmp(*schema.ExclusiveMaximum) >= 0 {
		return fmt.Errorf("exclusiveMaximum: %s is greater than or equal to %f", n, *schema.ExclusiveMaximum)
	}
	return nil
}
