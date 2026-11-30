package main

import (
	"encoding/json"
	"testing"
)

func TestQuoteSQL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain", "'plain'"},
		{"a'b", "'a\\'b'"},
		{"a\\b", "'a\\\\b'"},
		{"line\nbreak", "'line\\nbreak'"},
	}
	for _, c := range cases {
		if got := quoteSQL(c.in); got != c.want {
			t.Errorf("quoteSQL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormValue(t *testing.T) {
	if got := normValue([]byte("x")); got != "x" {
		t.Errorf("normValue([]byte) = %#v", got)
	}
	if got := normValue(int64(7)); got != json.Number("7") {
		t.Errorf("normValue(int64) = %#v", got)
	}
	if got := normValue(map[string]any{"a": json.Number("1")}); got != "{\"a\":1}" {
		t.Errorf("normValue(map) = %#v", got)
	}
}

func TestAsInt(t *testing.T) {
	if got := asInt(json.Number("12")); got != 12 {
		t.Errorf("asInt(json.Number) = %d", got)
	}
	if got := asInt("9"); got != 9 {
		t.Errorf("asInt(string) = %d", got)
	}
}
