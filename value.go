package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// parseValue implements the CLI value rule: try JSON first, fall back to a
// plain string. This is what makes `bdx set x n 42` store the number 42.
func parseValue(s string) any {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s
	}
	// Reject trailing tokens: "42 and more" is a string, not a number.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return s
	}
	return v
}

// parseJSONValue is the strict form, used for flag values whose schema type is
// not a string: there the user must supply a real JSON value.
func parseJSONValue(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("trailing text after the JSON value")
	}
	return v, nil
}

// violationMessages flattens a validation error into one line per leaf.
func violationMessages(err error) []string {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []string{err.Error()}
	}
	var out []string
	var walk func(*jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			msg := e.Error()
			if len(e.InstanceLocation) == 0 {
				msg = strings.TrimPrefix(msg, "at '': ")
			}
			out = append(out, msg)
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	if len(out) == 0 {
		out = append(out, err.Error())
	}
	return out
}

// validateValue validates v against a compiled schema and returns a plain
// error carrying the leaf violations.
func validateValue(sch *jsonschema.Schema, v any, what string) error {
	if err := sch.Validate(v); err != nil {
		msgs := violationMessages(err)
		return fmt.Errorf("%s does not match the schema:\n  - %s", what, strings.Join(msgs, "\n  - "))
	}
	return nil
}

// validateSchemaProperty validates one property value against that property's
// own subschema. `required` is deliberately not enforced here: properties are
// set one at a time.
func validateSchemaProperty(s *storedSchema, property string, v any) error {
	if _, ok := s.Properties[property]; !ok {
		return unknownPropertyError(s, property)
	}
	sch, err := compileFragment(s.Doc, "properties", property)
	if err != nil {
		return fmt.Errorf("schema %q property %q is not a usable schema: %w", s.Name, property, err)
	}
	return validateValue(sch, v, fmt.Sprintf("value for %s.%s", s.Name, property))
}

// arrayItemSchema returns the items schema of an array property, or a clear
// error when the property is not an array of typed items.
func arrayItemSchema(s *storedSchema, property string) (map[string]any, error) {
	p, ok := s.Properties[property]
	if !ok {
		return nil, unknownPropertyError(s, property)
	}
	if !typeSet(p)["array"] {
		return nil, fmt.Errorf("schema %q property %q is not an array (type: %s)", s.Name, property, typeLabel(p))
	}
	items, ok := p["items"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema %q property %q has no items schema; bdx cannot append or address items of an untyped array", s.Name, property)
	}
	return items, nil
}

// validateItem validates an array item against the property's items schema.
func validateItem(s *storedSchema, property string, v any) error {
	if _, err := arrayItemSchema(s, property); err != nil {
		return err
	}
	sch, err := compileFragment(s.Doc, "properties", property, "items")
	if err != nil {
		return fmt.Errorf("schema %q items schema for %q is not usable: %w", s.Name, property, err)
	}
	return validateValue(sch, v, fmt.Sprintf("item for %s.%s", s.Name, property))
}

// validateItemField validates one field of one array item.
func validateItemField(s *storedSchema, property, field string, v any) error {
	items, err := arrayItemSchema(s, property)
	if err != nil {
		return err
	}
	if _, ok := items["properties"].(map[string]any); !ok {
		return fmt.Errorf("schema %q items for property %q define no properties", s.Name, property)
	}
	props := items["properties"].(map[string]any)
	if _, ok := props[field]; !ok {
		names := sortedKeys(props)
		return fmt.Errorf("schema %q property %q items have no field %q (fields: %s)", s.Name, property, field, strings.Join(names, ", "))
	}
	sch, err := compileFragment(s.Doc, "properties", property, "items", "properties", field)
	if err != nil {
		return fmt.Errorf("schema %q item field %q is not a usable schema: %w", s.Name, field, err)
	}
	return validateValue(sch, v, fmt.Sprintf("value for %s.%s[].%s", s.Name, property, field))
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
