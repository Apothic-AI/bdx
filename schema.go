package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	bdxSchemasTable = "bdx_schemas"
	defaultSchema   = "bdx"
	schemaBaseURL   = "bdx:///schema.json"
)

// createTableSQL creates the schema catalogue. One row per named schema; the
// table is deliberately capable of holding several names at once.
func createTableSQL(b *backend) string {
	return fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
  name VARCHAR(255) NOT NULL,
  schema_json JSON NOT NULL,
  version INT NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (name)
)`, b.qualified(bdxSchemasTable))
}

// storedSchema is one row of bdx_schemas, parsed for introspection.
type storedSchema struct {
	Name          string
	Version       int
	Raw           string
	Doc           map[string]any
	Properties    map[string]map[string]any
	PropertyNames []string
	Required      map[string]bool
	Title         string
	Description   string
}

func parseStoredSchema(name string, raw string, version int) (*storedSchema, error) {
	var doc any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("stored schema %q is not valid JSON: %w", name, err)
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("stored schema %q is not a JSON object", name)
	}
	s := &storedSchema{
		Name:        name,
		Version:     version,
		Raw:         raw,
		Doc:         obj,
		Properties:  map[string]map[string]any{},
		Required:    map[string]bool{},
		Title:       stringValue(obj["title"]),
		Description: stringValue(obj["description"]),
	}
	if props, ok := obj["properties"].(map[string]any); ok {
		for pname, pv := range props {
			if pm, ok := pv.(map[string]any); ok {
				s.Properties[pname] = pm
				s.PropertyNames = append(s.PropertyNames, pname)
			}
		}
	}
	sort.Strings(s.PropertyNames)
	if req, ok := obj["required"].([]any); ok {
		for _, r := range req {
			if rs, ok := r.(string); ok {
				s.Required[rs] = true
			}
		}
	}
	return s, nil
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// schemaCtx is every installed schema, loaded once per command.
type schemaCtx struct {
	list   []*storedSchema
	byName map[string]*storedSchema
}

func loadSchemaCtx(b *backend) (*schemaCtx, error) {
	exists, err := b.TableExists(bdxSchemasTable)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("table %s does not exist; run 'bdx install' first", bdxSchemasTable)
	}
	q := fmt.Sprintf("SELECT name AS name, version AS version, CAST(schema_json AS CHAR) AS schema_json FROM %s ORDER BY name",
		b.qualified(bdxSchemasTable))
	rows, err := b.Query(q)
	if err != nil {
		return nil, err
	}
	ctx := &schemaCtx{byName: map[string]*storedSchema{}}
	for _, row := range rows {
		name := asString(row["name"])
		s, err := parseStoredSchema(name, asString(row["schema_json"]), asInt(row["version"]))
		if err != nil {
			return nil, err
		}
		ctx.list = append(ctx.list, s)
		ctx.byName[name] = s
	}
	return ctx, nil
}

func (c *schemaCtx) names() []string {
	out := make([]string, 0, len(c.list))
	for _, s := range c.list {
		out = append(out, s.Name)
	}
	return out
}

func (c *schemaCtx) namesList() string {
	if len(c.list) == 0 {
		return "none installed"
	}
	return strings.Join(c.names(), ", ")
}

// require applies the documented default: --schema wins; otherwise a schema
// actually named "bdx" is used; otherwise the flag is required and the error
// names every available schema.
func (c *schemaCtx) require(flagValue string) (*storedSchema, error) {
	if flagValue != "" {
		s, ok := c.byName[flagValue]
		if !ok {
			return nil, fmt.Errorf("schema %q not found (available: %s)", flagValue, c.namesList())
		}
		return s, nil
	}
	if s, ok := c.byName[defaultSchema]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("--schema is required: no schema named %q is installed (available: %s)", defaultSchema, c.namesList())
}

// resolveProperty picks the schema for a read-only, property-addressed
// command: --schema wins; then "bdx"; then a unique schema that defines the
// property. Ambiguity is an error naming the candidates.
func (c *schemaCtx) resolveProperty(property, flagValue string) (*storedSchema, error) {
	if flagValue != "" {
		s, err := c.require(flagValue)
		if err != nil {
			return nil, err
		}
		if _, ok := s.Properties[property]; !ok {
			return nil, unknownPropertyError(s, property)
		}
		return s, nil
	}
	if s, ok := c.byName[defaultSchema]; ok {
		if _, ok := s.Properties[property]; !ok {
			return nil, unknownPropertyError(s, property)
		}
		return s, nil
	}
	var matches []*storedSchema
	for _, s := range c.list {
		if _, ok := s.Properties[property]; ok {
			matches = append(matches, s)
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("property %q is not defined in any installed schema (available schemas: %s)", property, c.namesList())
	case 1:
		return matches[0], nil
	default:
		names := make([]string, 0, len(matches))
		for _, s := range matches {
			names = append(names, s.Name)
		}
		return nil, fmt.Errorf("property %q is defined in more than one schema (%s); pass --schema <name>", property, strings.Join(names, ", "))
	}
}

func unknownPropertyError(s *storedSchema, property string) error {
	if len(s.PropertyNames) == 0 {
		return fmt.Errorf("schema %q defines no properties", s.Name)
	}
	return fmt.Errorf("schema %q has no property %q (properties: %s)", s.Name, property, strings.Join(s.PropertyNames, ", "))
}

// schemaSet validates the document as a JSON Schema, warns about missing
// descriptions, then inserts or bumps the named row.
func schemaSet(b *backend, name string, raw []byte) (int, []string, error) {
	if !validSchemaName(name) {
		return 0, nil, fmt.Errorf("invalid schema name %q: use letters, digits, underscores and dashes, starting with a letter or underscore", name)
	}
	var doc any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return 0, nil, fmt.Errorf("not valid JSON: %w", err)
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return 0, nil, fmt.Errorf("a schema must be a JSON object")
	}
	if _, err := compileDoc(obj); err != nil {
		return 0, nil, fmt.Errorf("not a valid JSON Schema: %w", err)
	}
	warnings := schemaWarnings(obj)

	q := fmt.Sprintf("SELECT version AS version FROM %s WHERE name = %s", b.qualified(bdxSchemasTable), quoteSQL(name))
	rows, err := b.Query(q)
	if err != nil {
		return 0, nil, err
	}
	if len(rows) == 0 {
		stmt := fmt.Sprintf("INSERT INTO %s (name, schema_json, version) VALUES (%s, %s, 1)",
			b.qualified(bdxSchemasTable), quoteSQL(name), quoteSQL(string(raw)))
		if err := b.Exec(stmt); err != nil {
			return 0, nil, err
		}
		return 1, warnings, nil
	}
	version := asInt(rows[0]["version"]) + 1
	stmt := fmt.Sprintf("UPDATE %s SET schema_json = %s, version = %d, updated_at = NOW() WHERE name = %s",
		b.qualified(bdxSchemasTable), quoteSQL(string(raw)), version, quoteSQL(name))
	if err := b.Exec(stmt); err != nil {
		return 0, nil, err
	}
	return version, warnings, nil
}

func validSchemaName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_':
		case r >= '0' && r <= '9', r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// schemaWarnings implements the authoring nudge: missing descriptions warn
// (they do not block), and missing titles get a lighter warning.
func schemaWarnings(doc map[string]any) []string {
	props, _ := doc["properties"].(map[string]any)
	if len(props) == 0 {
		return nil
	}
	var noDesc, noTitle []string
	for name, pv := range props {
		pm, ok := pv.(map[string]any)
		if !ok {
			continue
		}
		if stringValue(pm["description"]) == "" {
			noDesc = append(noDesc, name)
		}
		if stringValue(pm["title"]) == "" {
			noTitle = append(noTitle, name)
		}
	}
	sort.Strings(noDesc)
	sort.Strings(noTitle)
	var out []string
	if len(noDesc) > 0 {
		out = append(out, fmt.Sprintf("property(s) without a description: %s (good schemas describe every property)", quoteJoin(noDesc)))
	}
	if len(noTitle) > 0 {
		out = append(out, fmt.Sprintf("property(s) without a title: %s", quoteJoin(noTitle)))
	}
	return out
}

func quoteJoin(names []string) string {
	q := make([]string, 0, len(names))
	for _, n := range names {
		q = append(q, fmt.Sprintf("%q", n))
	}
	return strings.Join(q, ", ")
}

// propView is the schema-driven description of one property, used by
// `bdx describe`, `bdx properties` and their JSON output.
type propView struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Type        string         `json:"type"`
	Required    bool           `json:"required"`
	Constraints map[string]any `json:"constraints,omitempty"`
}

func propViewOf(s *storedSchema, name string) propView {
	p := s.Properties[name]
	return propView{
		Name:        name,
		Title:       stringValue(p["title"]),
		Description: stringValue(p["description"]),
		Type:        typeLabel(p),
		Required:    s.Required[name],
		Constraints: constraintsOf(p),
	}
}

// constraintsOf keeps the keywords a CLI user needs to see, in a stable form.
func constraintsOf(p map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{
		"enum", "const", "format", "default",
		"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
		"minLength", "maxLength", "pattern",
		"minItems", "maxItems", "uniqueItems",
	} {
		if v, ok := p[k]; ok {
			out[k] = v
		}
	}
	if items, ok := p["items"].(map[string]any); ok {
		if itemProps, ok := items["properties"].(map[string]any); ok {
			var names []string
			for n := range itemProps {
				names = append(names, n)
			}
			sort.Strings(names)
			out["itemProperties"] = names
		}
		if req, ok := items["required"].([]any); ok {
			var names []string
			for _, r := range req {
				if rs, ok := r.(string); ok {
					names = append(names, rs)
				}
			}
			sort.Strings(names)
			out["itemRequired"] = names
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func typeLabel(p map[string]any) string {
	t, ok := p["type"]
	if !ok {
		if _, has := p["enum"]; has {
			return "enum"
		}
		if _, has := p["$ref"]; has {
			return "ref"
		}
		if _, has := p["oneOf"]; has {
			return "oneOf"
		}
		if _, has := p["anyOf"]; has {
			return "anyOf"
		}
		return "any"
	}
	switch v := t.(type) {
	case string:
		if v == "array" {
			if items, ok := p["items"].(map[string]any); ok {
				return "array<" + typeLabel(items) + ">"
			}
			return "array"
		}
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				parts = append(parts, s)
			}
		}
		if len(parts) == 0 {
			return "any"
		}
		return strings.Join(parts, "|")
	default:
		return "any"
	}
}

func typeSet(p map[string]any) map[string]bool {
	out := map[string]bool{}
	switch v := p["type"].(type) {
	case string:
		out[v] = true
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

// compileDoc compiles a whole schema. Format assertions are enabled because
// `format` is part of the authoring contract bdx advertises.
func compileDoc(doc map[string]any) (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(schemaBaseURL, doc); err != nil {
		return nil, err
	}
	return c.Compile(schemaBaseURL)
}

// compileFragment compiles a subschema by JSON Pointer, keeping internal $refs
// resolvable against the full document.
func compileFragment(doc map[string]any, parts ...string) (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(schemaBaseURL, doc); err != nil {
		return nil, err
	}
	loc := schemaBaseURL + "#"
	for _, p := range parts {
		loc += "/" + escapeJSONPointer(p)
	}
	return c.Compile(loc)
}

func escapeJSONPointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}
