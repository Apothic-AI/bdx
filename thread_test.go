package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestNextItemID(t *testing.T) {
	mk := func(ids ...any) []any {
		var out []any
		for _, id := range ids {
			out = append(out, map[string]any{"id": id})
		}
		return out
	}
	cases := []struct {
		name  string
		items []any
		want  any
	}{
		{"empty starts at m1", nil, "m1"},
		{"sequence", mk("m1", "m2", "m3"), "m4"},
		{"zero padded", mk("m01", "m02"), "m03"},
		{"gap uses max", mk("m1", "m7"), "m8"},
		{"numeric ids", mk(json.Number("1"), json.Number("2")), json.Number("3")},
		{"non sequential falls back", mk("alpha", "beta"), "m3"},
	}
	for _, c := range cases {
		if got := nextItemID(c.items); got != c.want {
			t.Errorf("%s: nextItemID = %#v, want %#v", c.name, got, c.want)
		}
	}
}

func TestIsThreadArray(t *testing.T) {
	if isThreadArray([]any{}) {
		t.Error("empty array must not be a thread")
	}
	if isThreadArray([]any{map[string]any{"id": "m1", "body": "x"}}) {
		t.Error("array without reply link must not be a thread")
	}
	if isThreadArray([]any{"a", "b"}) {
		t.Error("scalar array must not be a thread")
	}
	arr := []any{
		map[string]any{"id": "m1", "body": "x"},
		map[string]any{"id": "m2", "body": "y", "reply_to": "m1"},
	}
	if !isThreadArray(arr) {
		t.Error("array with ids and a reply link should be a thread")
	}
}

func TestRenderThread(t *testing.T) {
	arr := []any{
		map[string]any{"id": "m1", "author": "bitnom", "created_at": "2026-11-30T01:00:00Z", "body": "First post"},
		map[string]any{"id": "m2", "author": "alice", "created_at": "2026-11-30T02:00:00Z", "body": "A reply", "reply_to": "m1"},
		map[string]any{"id": "m3", "author": "bob", "created_at": "2026-11-30T03:00:00Z", "body": "Nested", "reply_to": "m2"},
	}
	var buf bytes.Buffer
	if err := renderThread(&buf, arr, 0); err != nil {
		t.Fatalf("renderThread: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"m1  bitnom", "  m2  alice", "    m3  bob", "reply to m1", "reply to m2", "    A reply"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered thread missing %q:\n%s", want, out)
		}
	}
}

func TestBuildAppendItem(t *testing.T) {
	s := mustTestSchema(t)
	existing := []any{
		map[string]any{"id": "m1", "author": "bitnom", "body": "one"},
		map[string]any{"id": "m2", "author": "alice", "body": "two"},
	}
	item, id, err := buildAppendItem("", map[string]string{"author": "bob", "body": "three", "reply-to": "m2"}, existing, s, "messages")
	if err != nil {
		t.Fatalf("buildAppendItem: %v", err)
	}
	if id != "m3" {
		t.Errorf("generated id = %q, want m3", id)
	}
	if item["reply_to"] != "m2" {
		t.Errorf("reply_to = %#v, want m2", item["reply_to"])
	}
	if item["kind"] != "note" {
		t.Errorf("schema default not applied: kind = %#v", item["kind"])
	}
	if s, ok := item["created_at"].(string); !ok || s == "" {
		t.Errorf("created_at not auto-filled: %#v", item["created_at"])
	}

	if _, _, err := buildAppendItem("", map[string]string{"author": "x", "body": "y", "reply_to": "m9"}, existing, s, "messages"); err == nil || !strings.Contains(err.Error(), "m9") {
		t.Errorf("missing reply target not rejected naming m9: %v", err)
	}
	if _, _, err := buildAppendItem("", map[string]string{"author": "x", "body": "y", "id": "m1"}, existing, s, "messages"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate id not rejected: %v", err)
	}
	if _, _, err := buildAppendItem("", map[string]string{"body": "no author"}, existing, s, "messages"); err == nil {
		t.Error("missing author was not rejected")
	}
	item2, id2, err := buildAppendItem("{\"author\":\"carol\",\"body\":\"json\"}", nil, nil, s, "messages")
	if err != nil {
		t.Fatalf("JSON-form append: %v", err)
	}
	if id2 != "m1" {
		t.Errorf("empty array id = %q, want m1", id2)
	}
	if item2["author"] != "carol" {
		t.Errorf("JSON item author = %#v", item2["author"])
	}
}
