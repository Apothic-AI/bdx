package main

import (
	"strings"
	"testing"
)

const threadsSchemaJSON = `{
  "type": "object",
  "properties": {
    "messages": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id": {"type": "string"},
          "author": {"type": "string"},
          "body": {"type": "string"},
          "reply_to": {"type": "string"}
        }
      }
    },
    "resolved": {"type": "boolean"}
  }
}`

const fleetSchemaJSON = `{
  "type": "object",
  "properties": {
    "due_date": {"type": "string"},
    "queue_position": {"type": "integer"},
    "status_class": {"type": "string"},
    "tags": {"type": "array", "items": {"type": "string"}}
  }
}`

func testQueryCtx(t *testing.T) *schemaCtx {
	t.Helper()
	threads, err := parseStoredSchema("threads", threadsSchemaJSON, 1)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := parseStoredSchema("fleet", fleetSchemaJSON, 1)
	if err != nil {
		t.Fatal(err)
	}
	return &schemaCtx{
		list:   []*storedSchema{fleet, threads},
		byName: map[string]*storedSchema{"fleet": fleet, "threads": threads},
	}
}

func TestQuerySQL(t *testing.T) {
	ctx := testQueryCtx(t)
	b := &backend{database: "db"}
	cases := []struct {
		expr string
		want string
	}{
		{"threads.resolved = false", "JSON_EXTRACT('false', '$')"},
		{"threads.messages[*].author = \"bitnom\"", `JSON_CONTAINS(metadata, '{"author":"bitnom"}', '$."bdx"."threads"."messages"')`},
		{"fleet.queue_position > 2", " > "},
		{"threads.messages CONTAINS {\"reply_to\":\"m2\"}", "JSON_CONTAINS("},
		{"threads.resolved = false AND fleet.queue_position > 2", " AND "},
		{"NOT threads.resolved = true", "NOT ("},
		{"threads.messages[0].author = \"x\"", "[0]"},
	}
	for _, c := range cases {
		sql, err := buildQuerySQL(b, ctx, c.expr)
		if err != nil {
			t.Errorf("buildQuerySQL(%s): %v", c.expr, err)
			continue
		}
		if !strings.Contains(sql, c.want) {
			t.Errorf("SQL for %s does not contain %q:\n%s", c.expr, c.want, sql)
		}
	}
}

func TestQueryRejectsUnsupportedSyntax(t *testing.T) {
	ctx := testQueryCtx(t)
	b := &backend{database: "db"}
	cases := []struct {
		expr string
		want string
	}{
		{"threads.resolved LIKE false", "unsupported operator"},
		{"threads.messages[*].author > \"x\"", "wildcard"},
		{"threads.messages[*].author IS NULL", "wildcard"},
		{"threads.messages[*].author CONTAINS \"x\"", "wildcard"},
		{"threads.resolved = ", "expected a JSON value"},
		{"resolved = false", "unqualified"},
		{"threads.resolved = false extra", "unexpected text"},
		{"threads.nope = 1", "has no property"},
	}
	for _, c := range cases {
		_, err := buildQuerySQL(b, ctx, c.expr)
		if err == nil {
			t.Errorf("buildQuerySQL(%s) unexpectedly succeeded", c.expr)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("error for %s = %q, want it to contain %q", c.expr, err, c.want)
		}
	}
}

func TestQueryUnqualifiedSingleSchema(t *testing.T) {
	threads, err := parseStoredSchema("threads", threadsSchemaJSON, 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &schemaCtx{list: []*storedSchema{threads}, byName: map[string]*storedSchema{"threads": threads}}
	sql, err := buildQuerySQL(&backend{database: "db"}, ctx, "resolved = false")
	if err != nil {
		t.Fatalf("single-schema unqualified query rejected: %v", err)
	}
	if !strings.Contains(sql, `$."bdx"."threads"."resolved"`) {
		t.Errorf("unexpected SQL: %s", sql)
	}
}
