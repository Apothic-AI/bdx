package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseValue(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"42", json.Number("42")},
		{"-1.5", json.Number("-1.5")},
		{"true", true},
		{"false", false},
		{"null", nil},
		{"\"42\"", "42"},
		{"[\"a\",\"b\"]", []any{"a", "b"}},
		{"{\"a\":1}", map[string]any{"a": json.Number("1")}},
		{"hello", "hello"},
		{"42 and more", "42 and more"},
		{"", ""},
	}
	for _, c := range cases {
		if got := parseValue(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseValue(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

const testSchemaJSON = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Test schema",
  "description": "A throwaway schema used by the unit tests.",
  "type": "object",
  "required": ["name"],
  "properties": {
    "name": {"type": "string", "title": "Name", "description": "A name", "minLength": 2},
    "n": {"type": "integer", "title": "N", "description": "A number", "minimum": 1},
    "flag": {"type": "boolean", "title": "Flag", "description": "A flag"},
    "mode": {"type": "string", "title": "Mode", "description": "A mode", "enum": ["a", "b"]},
    "tags": {"type": "array", "title": "Tags", "description": "Tags", "items": {"type": "string"}},
    "when": {"type": "string", "title": "When", "description": "A date", "format": "date"},
    "messages": {
      "type": "array",
      "title": "Messages",
      "description": "Thread messages",
      "items": {
        "type": "object",
        "title": "Message",
        "required": ["author", "body"],
        "properties": {
          "id": {"type": "string", "title": "Id", "description": "Message id"},
          "author": {"type": "string", "title": "Author", "description": "Who wrote it"},
          "body": {"type": "string", "title": "Body", "description": "What they wrote"},
          "reply_to": {"type": "string", "title": "Reply to", "description": "Message answered"},
          "created_at": {"type": "string", "title": "Created", "description": "When", "format": "date-time"},
          "kind": {"type": "string", "title": "Kind", "description": "Message kind", "default": "note"}
        }
      }
    }
  }
}`

func mustTestSchema(t *testing.T) *storedSchema {
	t.Helper()
	s, err := parseStoredSchema("threads", testSchemaJSON, 1)
	if err != nil {
		t.Fatalf("parseStoredSchema: %v", err)
	}
	return s
}

func TestValidateSchemaPropertyIsPerProperty(t *testing.T) {
	s := mustTestSchema(t)
	good := []struct {
		prop  string
		value any
	}{
		{"name", "ab"},
		{"n", json.Number("2")},
		{"flag", true},
		{"mode", "a"},
		{"tags", []any{"x"}},
		{"when", "2026-12-01"},
	}
	for _, c := range good {
		if err := validateSchemaProperty(s, c.prop, c.value); err != nil {
			t.Errorf("validateSchemaProperty(%s, %#v) rejected a valid value: %v", c.prop, c.value, err)
		}
	}
	bad := []struct {
		prop  string
		value any
	}{
		{"name", "x"},
		{"n", json.Number("0")},
		{"n", "2"},
		{"flag", "true"},
		{"mode", "c"},
		{"when", "not-a-date"},
	}
	for _, c := range bad {
		if err := validateSchemaProperty(s, c.prop, c.value); err == nil {
			t.Errorf("validateSchemaProperty(%s, %#v) accepted an invalid value", c.prop, c.value)
		}
	}
}

func TestFullSchemaValidationEnforcesRequired(t *testing.T) {
	s := mustTestSchema(t)
	sch, err := compileDoc(s.Doc)
	if err != nil {
		t.Fatalf("compileDoc: %v", err)
	}
	err = sch.Validate(map[string]any{"n": json.Number("2")})
	if err == nil {
		t.Fatal("expected a required-property violation")
	}
	msgs := strings.Join(violationMessages(err), " ")
	if !strings.Contains(msgs, "missing property 'name'") {
		t.Fatalf("violations do not name the missing required property: %s", msgs)
	}
	if err := sch.Validate(map[string]any{"name": "ab"}); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
}

func TestValidateItemUsesItemsSchema(t *testing.T) {
	s := mustTestSchema(t)
	good := map[string]any{"id": "m1", "author": "a", "body": "b", "kind": "note"}
	if err := validateItem(s, "messages", good); err != nil {
		t.Fatalf("valid item rejected: %v", err)
	}
	err := validateItem(s, "messages", map[string]any{"id": "m1", "body": "b"})
	if err == nil {
		t.Fatal("expected a missing-author violation")
	}
	if !strings.Contains(strings.Join(violationMessages(err), " "), "author") {
		t.Fatalf("violation does not name author: %v", err)
	}
}

func TestValidateItemField(t *testing.T) {
	s := mustTestSchema(t)
	if err := validateItemField(s, "messages", "body", "new text"); err != nil {
		t.Fatalf("valid body rejected: %v", err)
	}
	if err := validateItemField(s, "messages", "body", json.Number("3")); err == nil {
		t.Fatal("expected a type violation for a numeric body")
	}
	if err := validateItemField(s, "messages", "nope", "x"); err == nil {
		t.Fatal("expected an unknown-field error")
	}
}
