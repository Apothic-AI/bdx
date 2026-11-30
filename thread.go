package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Threading is not special-cased in the data model: a thread is an array
// property whose items carry `id` and name another item through `reply_to`
// (or `parent`). These helpers only render and edit such arrays; everything
// else is ordinary JSON Schema data.

var idPattern = regexp.MustCompile(`^(.*?)(\d+)$`)

func itemIDString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	default:
		return "", false
	}
}

func integerOf(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		if strings.ContainsAny(x.String(), ".eE") {
			return 0, false
		}
		n, err := x.Int64()
		return n, err == nil
	case float64:
		if x != float64(int64(x)) {
			return 0, false
		}
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	default:
		return 0, false
	}
}

func asObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// isThreadArray reports whether v is an array of objects carrying an id and at
// least one reply_to/parent link. Arbitrary arrays are not thread-rendered.
func isThreadArray(v any) bool {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return false
	}
	linked := false
	for _, it := range arr {
		obj, ok := asObject(it)
		if !ok {
			return false
		}
		if _, ok := itemIDString(obj["id"]); !ok {
			return false
		}
		if _, ok := obj["reply_to"]; ok {
			linked = true
		}
		if _, ok := obj["parent"]; ok {
			linked = true
		}
	}
	return linked
}

type threadNode struct {
	id       string
	item     map[string]any
	parent   string
	order    int
	children []*threadNode
}

func parentFieldOf(arr []any) string {
	for _, it := range arr {
		obj, _ := asObject(it)
		if _, ok := obj["reply_to"]; ok {
			return "reply_to"
		}
	}
	return "parent"
}

// renderThread writes an indented nested thread: roots first, replies under
// the item they answer, in array order.
func renderThread(w io.Writer, arr []any, indent int) error {
	parentField := parentFieldOf(arr)
	nodes := make([]*threadNode, 0, len(arr))
	byID := map[string]*threadNode{}
	for i, it := range arr {
		obj, ok := asObject(it)
		if !ok {
			return fmt.Errorf("thread item %d is not an object", i+1)
		}
		id, _ := itemIDString(obj["id"])
		n := &threadNode{id: id, item: obj, order: i}
		if raw, ok := obj[parentField]; ok && raw != nil {
			if pid, ok := itemIDString(raw); ok {
				n.parent = pid
			}
		}
		nodes = append(nodes, n)
		if _, exists := byID[id]; !exists {
			byID[id] = n
		}
	}
	var roots []*threadNode
	for _, n := range nodes {
		if n.parent == "" {
			roots = append(roots, n)
			continue
		}
		if parent, ok := byID[n.parent]; ok && parent != n {
			parent.children = append(parent.children, n)
			continue
		}
		// A reply whose target is missing is shown at the top with its marker.
		roots = append(roots, n)
	}
	seen := map[*threadNode]bool{}
	var walk func(n *threadNode, depth int)
	walk = func(n *threadNode, depth int) {
		if seen[n] {
			return
		}
		seen[n] = true
		renderThreadNode(w, n, parentField, depth, indent)
		for _, c := range n.children {
			walk(c, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	// Cycles: anything not reachable from a root still gets shown, once.
	for _, n := range nodes {
		if !seen[n] {
			walk(n, 0)
		}
	}
	return nil
}

func renderThreadNode(w io.Writer, n *threadNode, parentField string, depth, indent int) {
	pad := strings.Repeat("  ", indent+depth)
	id := n.id
	if id == "" {
		id = "(no id)"
	}
	author := "unknown"
	if v, ok := itemIDString(n.item["author"]); ok {
		author = v
	}
	created := ""
	if v, ok := n.item["created_at"].(string); ok {
		created = v
	}
	header := fmt.Sprintf("%s%s  %s", pad, id, author)
	if created != "" {
		header += "  " + created
	}
	if n.parent != "" {
		marker := n.parent
		if parentField == "parent" {
			marker = "parent " + marker
		}
		header += "  reply to " + marker
	}
	fmt.Fprintln(w, header)

	if body, ok := n.item["body"]; ok {
		renderBody(w, body, pad+"    ")
	}
	// Show other scalar fields so edits are visible without --json.
	var extra []string
	for k, v := range n.item {
		switch k {
		case "id", "author", "body", "created_at", "reply_to", "parent":
			continue
		}
		extra = append(extra, fmt.Sprintf("%s=%s", k, mustJSON(v)))
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		fmt.Fprintf(w, "%s{%s}\n", pad+"    ", strings.Join(extra, ", "))
	}
}

func renderBody(w io.Writer, body any, pad string) {
	if s, ok := body.(string); ok {
		for _, line := range strings.Split(s, "\n") {
			fmt.Fprintln(w, pad+line)
		}
		return
	}
	renderJSON(w, body, pad)
}

// renderJSON pretty-prints any JSON value with a prefix on every line.
func renderJSON(w io.Writer, v any, pad string) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(w, "%s%v\n", pad, v)
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		fmt.Fprintln(w, pad+line)
	}
}

// nextItemID derives the next id from the ids already in the array: m4 after
// m1-m3, with the same prefix and zero-padding. Empty arrays start at m1.
func nextItemID(items []any) any {
	type parsedID struct {
		prefix string
		num    int
		width  int
	}
	var parsed []parsedID
	haveID := false
	allNumeric := true
	var maxNumeric int64
	for _, it := range items {
		obj, ok := asObject(it)
		if !ok {
			continue
		}
		idv, ok := obj["id"]
		if !ok {
			continue
		}
		haveID = true
		if n, ok := integerOf(idv); ok {
			if n > maxNumeric {
				maxNumeric = n
			}
			continue
		}
		allNumeric = false
		s, ok := idv.(string)
		if !ok {
			continue
		}
		if m := idPattern.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[2])
			parsed = append(parsed, parsedID{prefix: m[1], num: n, width: len(m[2])})
		}
	}
	if !haveID {
		return "m1"
	}
	if allNumeric && len(parsed) == 0 {
		return json.Number(strconv.FormatInt(maxNumeric+1, 10))
	}
	if len(parsed) > 0 {
		last := parsed[len(parsed)-1]
		max := last.num
		for _, p := range parsed {
			if p.prefix == last.prefix && p.num > max {
				max = p.num
			}
		}
		return fmt.Sprintf("%s%0*d", last.prefix, last.width, max+1)
	}
	for i := len(items) + 1; ; i++ {
		candidate := fmt.Sprintf("m%d", i)
		if !itemExists(items, candidate) {
			return candidate
		}
	}
}

func itemExists(items []any, id string) bool {
	for _, it := range items {
		obj, ok := asObject(it)
		if !ok {
			continue
		}
		if s, ok := itemIDString(obj["id"]); ok && s == id {
			return true
		}
	}
	return false
}

func arrayItems(v any) ([]any, bool) {
	arr, ok := v.([]any)
	return arr, ok
}

// parseFlagValue reads a flag value according to the item property's schema
// type: strings stay strings (so --body 42 is the text "42"), everything else
// must be real JSON (so --count 42 is a number and --flag true is a boolean).
func parseFlagValue(prop string, p map[string]any, raw string) (any, error) {
	types := typeSet(p)
	stringOnly := types["string"] && !types["integer"] && !types["number"] && !types["boolean"] && !types["array"] && !types["object"]
	if stringOnly {
		return raw, nil
	}
	if len(types) == 0 {
		return parseValue(raw), nil
	}
	v, err := parseJSONValue(raw)
	if err != nil {
		return nil, fmt.Errorf("--%s expects a JSON %s value: %v", strings.ReplaceAll(prop, "_", "-"), typeLabel(p), err)
	}
	return v, nil
}

func cloneJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = cloneJSON(vv)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			out[i] = cloneJSON(vv)
		}
		return out
	default:
		return v
	}
}

// buildAppendItem applies flags, defaults, generated id/created_at and the
// reply_to referential check, then validates the item against the property's
// items schema. Validation goes through the full document so $refs resolve.
// existing is the array before the append.
func buildAppendItem(rawJSON string, flags map[string]string, existing []any, s *storedSchema, property string) (map[string]any, string, error) {
	itemSchema, err := arrayItemSchema(s, property)
	if err != nil {
		return nil, "", err
	}
	item := map[string]any{}
	if rawJSON != "" {
		v, err := parseJSONValue(rawJSON)
		if err != nil {
			return nil, "", fmt.Errorf("the item argument must be a JSON object: %v", err)
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("the item argument must be a JSON object, got %s", jsonTypeName(v))
		}
		item = obj
	}
	props, _ := itemSchema["properties"].(map[string]any)

	if len(flags) > 0 {
		names := make([]string, 0, len(props))
		for n := range props {
			names = append(names, "--"+strings.ReplaceAll(n, "_", "-"))
		}
		sort.Strings(names)
		for flag, raw := range flags {
			name := ""
			var propSchema map[string]any
			for _, candidate := range []string{flag, strings.ReplaceAll(flag, "-", "_")} {
				pv, ok := props[candidate]
				if !ok {
					continue
				}
				pm, ok := pv.(map[string]any)
				if !ok {
					continue
				}
				name, propSchema = candidate, pm
				break
			}
			if name == "" {
				return nil, "", fmt.Errorf("unknown item flag --%s for this array; supported flags: %s", flag, strings.Join(names, ", "))
			}
			if _, exists := item[name]; exists {
				return nil, "", fmt.Errorf("field %q was supplied both in JSON and by flag", name)
			}
			v, err := parseFlagValue(name, propSchema, raw)
			if err != nil {
				return nil, "", err
			}
			item[name] = v
		}
	}

	// Schema defaults first, so the user's values always win.
	if props != nil {
		for name, pv := range props {
			pm, ok := pv.(map[string]any)
			if !ok {
				continue
			}
			if _, exists := item[name]; exists {
				continue
			}
			if def, ok := pm["default"]; ok {
				item[name] = cloneJSON(def)
			}
		}
	}

	if props != nil {
		if _, declared := props["id"]; declared {
			if _, exists := item["id"]; !exists {
				item["id"] = nextItemID(existing)
			}
		}
		if _, declared := props["created_at"]; declared {
			if _, exists := item["created_at"]; !exists {
				item["created_at"] = time.Now().UTC().Format(time.RFC3339)
			}
		}
	}

	if idv, ok := item["id"]; ok {
		if id, ok := itemIDString(idv); ok && itemExists(existing, id) {
			return nil, "", fmt.Errorf("id %q already exists in this array", id)
		}
	}

	for _, link := range []string{"reply_to", "parent"} {
		raw, ok := item[link]
		if !ok || raw == nil {
			continue
		}
		target, ok := itemIDString(raw)
		if !ok {
			return nil, "", fmt.Errorf("%s must be a string item id", link)
		}
		if !itemExists(existing, target) {
			return nil, "", fmt.Errorf("%s %q does not exist in this array (existing ids: %s)", link, target, existingIDs(existing))
		}
	}

	if err := validateItem(s, property, item); err != nil {
		return nil, "", err
	}
	id, _ := itemIDString(item["id"])
	return item, id, nil
}

func existingIDs(items []any) string {
	var ids []string
	for _, it := range items {
		obj, ok := asObject(it)
		if !ok {
			continue
		}
		if s, ok := itemIDString(obj["id"]); ok {
			ids = append(ids, s)
		}
	}
	if len(ids) == 0 {
		return "none"
	}
	return strings.Join(ids, ", ")
}

func jsonTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}
