package main

import (
	"strings"
	"testing"
)

func TestValidSchemaName(t *testing.T) {
	good := []string{"bdx", "fleet", "threads", "_x", "a1", "a-b"}
	for _, n := range good {
		if !validSchemaName(n) {
			t.Errorf("validSchemaName(%q) = false, want true", n)
		}
	}
	bad := []string{"", "1abc", "a b", "a/b", "a.b", "-a"}
	for _, n := range bad {
		if validSchemaName(n) {
			t.Errorf("validSchemaName(%q) = true, want false", n)
		}
	}
}

func TestTypeLabel(t *testing.T) {
	cases := []struct {
		p    map[string]any
		want string
	}{
		{map[string]any{"type": "string"}, "string"},
		{map[string]any{"type": "array", "items": map[string]any{"type": "object"}}, "array<object>"},
		{map[string]any{"type": "array"}, "array"},
		{map[string]any{"type": []any{"integer", "null"}}, "integer|null"},
		{map[string]any{}, "any"},
		{map[string]any{"enum": []any{"a"}}, "enum"},
	}
	for _, c := range cases {
		if got := typeLabel(c.p); got != c.want {
			t.Errorf("typeLabel(%v) = %q, want %q", c.p, got, c.want)
		}
	}
}

func TestSchemaWarningsNameProperties(t *testing.T) {
	doc := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"type": "string"},
			"b": map[string]any{"type": "string", "title": "B", "description": "described"},
		},
	}
	warnings := strings.Join(schemaWarnings(doc), " ")
	if !strings.Contains(warnings, "\"a\"") {
		t.Errorf("warning does not name property a: %s", warnings)
	}
	if strings.Contains(warnings, "\"b\"") {
		t.Errorf("warning names the described property b: %s", warnings)
	}
}

func TestParsePropertySpec(t *testing.T) {
	prop, id, addressed, err := parsePropertySpec("messages[m4]")
	if err != nil || prop != "messages" || id != "m4" || !addressed {
		t.Errorf("parsePropertySpec(messages[m4]) = %q, %q, %v, %v", prop, id, addressed, err)
	}
	prop, id, addressed, err = parsePropertySpec("messages")
	if err != nil || prop != "messages" || id != "" || addressed {
		t.Errorf("parsePropertySpec(messages) = %q, %q, %v, %v", prop, id, addressed, err)
	}
	for _, bad := range []string{"messages[", "messages[]", "messages[m4"} {
		if _, _, _, err := parsePropertySpec(bad); err == nil {
			t.Errorf("parsePropertySpec(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestEscapeJSONPointer(t *testing.T) {
	if got := escapeJSONPointer("a/b~c"); got != "a~1b~0c" {
		t.Errorf("escapeJSONPointer = %q", got)
	}
}
