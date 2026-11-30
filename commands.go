package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
)

const bdxVersion = "0.1.0"

func die(code int, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "bdx: "+format+"\n", args...)
	return code
}

func openBackend(ov dbOverrides) (*backend, error) {
	info, err := bdDoltShow()
	if err != nil {
		return nil, err
	}
	b, err := newBackend(info, ov)
	if err != nil {
		return nil, err
	}
	if err := b.Verify(); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}

func overridesFrom(p *parsedArgs) (dbOverrides, error) {
	var ov dbOverrides
	if v, ok := p.vals["database"]; ok {
		ov.database, ov.hasDatabase = v, true
	}
	if v, ok := p.vals["host"]; ok {
		ov.host, ov.hasHost = v, true
	}
	if v, ok := p.vals["port"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > 65535 {
			return ov, fmt.Errorf("invalid --port %q: expected 1-65535", v)
		}
		ov.port, ov.hasPort = n, true
	}
	return ov, nil
}

// --- install ---

func cmdInstall(args []string) int {
	p, err := parseArgs(args, argSpec{
		boolFlags:  []string{"json", "help"},
		valueFlags: []string{"database", "host", "port"},
	})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "install")
		return 0
	}
	if len(p.pos) != 0 {
		return die(2, "install takes no positional arguments")
	}
	ov, err := overridesFrom(p)
	if err != nil {
		return die(2, "%v", err)
	}

	info, err := bdDoltShow()
	if err != nil {
		return die(1, "%v", err)
	}
	b, err := newBackend(info, ov)
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	if err := b.Verify(); err != nil {
		return die(1, "%v", err)
	}

	existed, err := b.TableExists(bdxSchemasTable)
	if err != nil {
		return die(1, "cannot check for table %s: %v", bdxSchemasTable, err)
	}
	if !existed {
		if err := b.Exec(createTableSQL(b)); err != nil {
			return die(1, "cannot create table %s: %v", bdxSchemasTable, err)
		}
	}
	nowExists, err := b.TableExists(bdxSchemasTable)
	if err != nil {
		return die(1, "cannot re-check table %s: %v", bdxSchemasTable, err)
	}
	if !nowExists {
		return die(1, "CREATE TABLE reported success but %s is still missing", bdxSchemasTable)
	}

	var schemas []*storedSchema
	if ctx, err := loadSchemaCtx(b); err == nil {
		schemas = ctx.list
	}

	action := "already existed"
	if !existed {
		action = "created"
	}
	if p.bools["json"] {
		out := map[string]any{
			"mode":     b.mode,
			"database": b.database,
			"table":    bdxSchemasTable,
			"created":  !existed,
		}
		if b.mode == "server" {
			out["host"] = b.info.Host
			out["port"] = b.info.Port
		} else {
			out["data_dir"] = b.dataDir
		}
		list := make([]map[string]any, 0, len(schemas))
		for _, s := range schemas {
			list = append(list, map[string]any{"name": s.Name, "version": s.Version})
		}
		out["schemas"] = list
		printJSON(os.Stdout, out)
		return 0
	}

	fmt.Printf("mode:        %s\n", b.mode)
	fmt.Printf("database:    %s\n", b.database)
	if b.mode == "server" {
		fmt.Printf("address:     %s\n", b.Address())
	} else {
		fmt.Printf("data dir:    %s\n", b.dataDir)
	}
	fmt.Printf("bdx_schemas: %s\n", action)
	if len(schemas) == 0 {
		fmt.Printf("schemas:     none installed — run 'bdx schema set <file> [--name <name>]'\n")
	} else {
		var parts []string
		for _, s := range schemas {
			parts = append(parts, fmt.Sprintf("%s v%d", s.Name, s.Version))
		}
		fmt.Printf("schemas:     %s\n", strings.Join(parts, ", "))
	}
	return 0
}

// --- schema ---

func cmdSchema(args []string) int {
	if len(args) == 0 {
		return die(2, "usage: bdx schema set <schema.json> [--name <name>] | bdx schema get [--name <name>] | bdx schema list")
	}
	switch args[0] {
	case "set":
		return cmdSchemaSet(args[1:])
	case "get":
		return cmdSchemaGet(args[1:])
	case "list":
		return cmdSchemaList(args[1:])
	case "-h", "--help", "help":
		printHelp(os.Stdout, "schema")
		return 0
	}
	return die(2, "unknown schema subcommand %q (expected set, get or list)", args[0])
}

func cmdSchemaSet(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"name"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "schema set")
		return 0
	}
	if len(p.pos) != 1 {
		return die(2, "usage: bdx schema set <schema.json> [--name <name>] (use - for stdin)")
	}
	name := p.vals["name"]
	if name == "" {
		name = defaultSchema
	}
	var raw []byte
	if p.pos[0] == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(p.pos[0])
	}
	if err != nil {
		return die(1, "cannot read schema: %v", err)
	}

	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	version, warnings, err := schemaSet(b, name, raw)
	if err != nil {
		return die(1, "%v", err)
	}
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "bdx: warning: %s\n", w)
	}
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{"name": name, "version": version, "warnings": warnings})
		return 0
	}
	fmt.Printf("schema %q stored (version %d)\n", name, version)
	return 0
}

func cmdSchemaGet(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"name"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "schema get")
		return 0
	}
	if len(p.pos) != 0 {
		return die(2, "usage: bdx schema get [--name <name>]")
	}
	name := p.vals["name"]
	if name == "" {
		name = defaultSchema
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, ok := ctx.byName[name]
	if !ok {
		return die(1, "no schema named %q (available: %s)", name, ctx.namesList())
	}
	printPrettyRaw(os.Stdout, s.Raw)
	fmt.Fprintf(os.Stderr, "schema %q version %d\n", s.Name, s.Version)
	return 0
}

func cmdSchemaList(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "schema list")
		return 0
	}
	if len(p.pos) != 0 {
		return die(2, "usage: bdx schema list")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	if p.bools["json"] {
		list := make([]map[string]any, 0, len(ctx.list))
		for _, s := range ctx.list {
			list = append(list, map[string]any{"name": s.Name, "version": s.Version, "title": s.Title})
		}
		printJSON(os.Stdout, map[string]any{"schemas": list})
		return 0
	}
	if len(ctx.list) == 0 {
		fmt.Println("no schemas installed — run 'bdx schema set <file> [--name <name>]'")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tVERSION\tTITLE")
	for _, s := range ctx.list {
		fmt.Fprintf(tw, "%s\t%d\t%s\n", s.Name, s.Version, s.Title)
	}
	tw.Flush()
	return 0
}

// --- describe / properties ---

func cmdDescribe(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "describe")
		return 0
	}
	if len(p.pos) != 1 {
		return die(2, "usage: bdx describe <property> [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, err := ctx.resolveProperty(p.pos[0], p.vals["schema"])
	if err != nil {
		return die(2, "%v", err)
	}
	view := propViewOf(s, p.pos[0])
	if p.bools["json"] {
		out := map[string]any{
			"schema":      s.Name,
			"version":     s.Version,
			"name":        view.Name,
			"title":       view.Title,
			"description": view.Description,
			"type":        view.Type,
			"required":    view.Required,
		}
		if view.Constraints != nil {
			out["constraints"] = view.Constraints
		}
		printJSON(os.Stdout, out)
		return 0
	}
	fmt.Printf("property:    %s\n", view.Name)
	fmt.Printf("schema:      %s (version %d)\n", s.Name, s.Version)
	fmt.Printf("title:       %s\n", orNone(view.Title))
	fmt.Printf("type:        %s\n", view.Type)
	fmt.Printf("required:    %s\n", yesNo(view.Required))
	fmt.Printf("description: %s\n", orNone(view.Description))
	if len(view.Constraints) > 0 {
		fmt.Println("constraints:")
		keys := make([]string, 0, len(view.Constraints))
		for k := range view.Constraints {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("  %-16s %s\n", k+":", formatConstraint(view.Constraints[k]))
		}
	}
	return 0
}

func cmdProperties(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "properties")
		return 0
	}
	if len(p.pos) != 0 {
		return die(2, "usage: bdx properties [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	scope := ctx.list
	if p.vals["schema"] != "" {
		s, err := ctx.require(p.vals["schema"])
		if err != nil {
			return die(2, "%v", err)
		}
		scope = []*storedSchema{s}
	}
	if p.bools["json"] {
		list := make([]map[string]any, 0, len(scope))
		for _, s := range scope {
			props := make([]propView, 0, len(s.PropertyNames))
			for _, name := range s.PropertyNames {
				props = append(props, propViewOf(s, name))
			}
			list = append(list, map[string]any{
				"name":        s.Name,
				"version":     s.Version,
				"title":       s.Title,
				"description": s.Description,
				"properties":  props,
			})
		}
		printJSON(os.Stdout, map[string]any{"schemas": list})
		return 0
	}
	if len(scope) == 0 {
		fmt.Println("no schemas installed — run 'bdx schema set <file> [--name <name>]'")
		return 0
	}
	for i, s := range scope {
		if i > 0 {
			fmt.Println()
		}
		header := fmt.Sprintf("schema %q (version %d)", s.Name, s.Version)
		if s.Title != "" {
			header += " — " + s.Title
		}
		fmt.Println(header)
		if len(s.PropertyNames) == 0 {
			fmt.Println("  (no properties defined)")
			continue
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  PROPERTY\tTYPE\tREQ\tTITLE\tDESCRIPTION")
		for _, name := range s.PropertyNames {
			v := propViewOf(s, name)
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", v.Name, v.Type, yesNo(v.Required), orDash(v.Title), orDash(v.Description))
		}
		tw.Flush()
	}
	return 0
}

// --- set / unset / remove ---

var propertySpecPattern = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)\[(.+)\]$`)

func parsePropertySpec(spec string) (property, itemID string, addressed bool, err error) {
	if !strings.ContainsAny(spec, "[]") {
		return spec, "", false, nil
	}
	m := propertySpecPattern.FindStringSubmatch(spec)
	if m == nil {
		return "", "", false, fmt.Errorf("invalid property path %q: expected <property> or <property>[<item-id>] (for example messages[m4])", spec)
	}
	if strings.TrimSpace(m[2]) == "" {
		return "", "", false, fmt.Errorf("property path %q has an empty item id", spec)
	}
	return m[1], m[2], true, nil
}

func findItemIndex(arr []any, id string) int {
	for i, it := range arr {
		obj, ok := asObject(it)
		if !ok {
			continue
		}
		if s, ok := itemIDString(obj["id"]); ok && s == id {
			return i
		}
	}
	return -1
}

func cmdSet(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "set")
		return 0
	}
	if len(p.pos) != 3 && len(p.pos) != 4 {
		return die(2, "usage: bdx set <bead-id> <property> <value> [--schema <name>]\n       bdx set <bead-id> <property>[<item-id>] <field> <value> [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, err := ctx.require(p.vals["schema"])
	if err != nil {
		return die(2, "%v", err)
	}
	beadID := p.pos[0]

	if len(p.pos) == 3 {
		property, valueText := p.pos[1], p.pos[2]
		if _, _, addressed, _ := parsePropertySpec(property); addressed {
			return die(2, "bdx set %s %s: path-addressed set needs a field and a value: bdx set <bead> %s <field> <value>", beadID, property, property)
		}
		if _, ok := s.Properties[property]; !ok {
			return die(2, "%v", unknownPropertyError(s, property))
		}
		value := parseValue(valueText)
		if err := validateSchemaProperty(s, property, value); err != nil {
			return die(3, "%v", err)
		}
		bead, err := bdShowBead(beadID)
		if err != nil {
			return die(1, "%v", err)
		}
		md, err := metadataOf(bead)
		if err != nil {
			return die(1, "%v", err)
		}
		m, err := bdxMap(md)
		if err != nil {
			return die(1, "%v", err)
		}
		data, err := bdxSchemaData(m, s.Name)
		if err != nil {
			return die(1, "%v", err)
		}
		data[property] = value
		if err := bdWriteBdx(beadID, md, m); err != nil {
			return die(1, "%v", err)
		}
		if p.bools["json"] {
			printJSON(os.Stdout, map[string]any{"bead": beadID, "schema": s.Name, "property": property, "value": value})
			return 0
		}
		fmt.Printf("%s: %s.%s = %s\n", beadID, s.Name, property, compactJSON(value))
		return 0
	}

	// Path-addressed set: <property>[<item-id>] <field> <value>
	spec, field, valueText := p.pos[1], p.pos[2], p.pos[3]
	property, itemID, addressed, err := parsePropertySpec(spec)
	if err != nil {
		return die(2, "%v", err)
	}
	if !addressed {
		return die(2, "to set a field inside an array item, address the item: bdx set <bead> %s[<item-id>] %s <value>", property, field)
	}
	items, err := arrayItemSchema(s, property)
	if err != nil {
		return die(2, "%v", err)
	}
	if props, ok := items["properties"].(map[string]any); ok {
		if _, ok := props[field]; !ok {
			return die(2, "schema %q property %q items have no field %q (fields: %s)", s.Name, property, field, strings.Join(sortedKeys(props), ", "))
		}
	}
	value := parseValue(valueText)
	if err := validateItemField(s, property, field, value); err != nil {
		return die(3, "%v", err)
	}
	bead, err := bdShowBead(beadID)
	if err != nil {
		return die(1, "%v", err)
	}
	md, err := metadataOf(bead)
	if err != nil {
		return die(1, "%v", err)
	}
	m, err := bdxMap(md)
	if err != nil {
		return die(1, "%v", err)
	}
	data, ok := m[s.Name].(map[string]any)
	if !ok {
		return die(1, "bead %s has no data for schema %q", beadID, s.Name)
	}
	arr, ok := data[property].([]any)
	if !ok {
		return die(1, "bead %s has no array %s.%s", beadID, s.Name, property)
	}
	idx := findItemIndex(arr, itemID)
	if idx < 0 {
		return die(1, "no item with id %q in %s.%s (existing ids: %s)", itemID, s.Name, property, existingIDs(arr))
	}
	item, ok := asObject(arr[idx])
	if !ok {
		return die(1, "item %q in %s.%s is not an object", itemID, s.Name, property)
	}
	item[field] = value
	if err := bdWriteBdx(beadID, md, m); err != nil {
		return die(1, "%v", err)
	}
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{"bead": beadID, "schema": s.Name, "property": property, "id": itemID, "field": field, "value": value})
		return 0
	}
	fmt.Printf("%s: %s.%s[%s].%s = %s\n", beadID, s.Name, property, itemID, field, compactJSON(value))
	return 0
}

func cmdUnset(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "unset")
		return 0
	}
	if len(p.pos) != 2 {
		return die(2, "usage: bdx unset <bead-id> <property> [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, err := ctx.require(p.vals["schema"])
	if err != nil {
		return die(2, "%v", err)
	}
	beadID, property := p.pos[0], p.pos[1]
	if _, ok := s.Properties[property]; !ok {
		fmt.Fprintf(os.Stderr, "bdx: note: property %q is not in schema %q; removing it from the bead anyway\n", property, s.Name)
	}
	bead, err := bdShowBead(beadID)
	if err != nil {
		return die(1, "%v", err)
	}
	md, err := metadataOf(bead)
	if err != nil {
		return die(1, "%v", err)
	}
	m, err := bdxMap(md)
	if err != nil {
		return die(1, "%v", err)
	}
	data, ok := m[s.Name].(map[string]any)
	if !ok {
		return unsetNothing(p, beadID, s.Name, property)
	}
	if _, ok := data[property]; !ok {
		return unsetNothing(p, beadID, s.Name, property)
	}
	delete(data, property)
	if err := bdWriteBdx(beadID, md, m); err != nil {
		return die(1, "%v", err)
	}
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{"bead": beadID, "schema": s.Name, "property": property, "removed": true})
		return 0
	}
	fmt.Printf("%s: removed %s.%s\n", beadID, s.Name, property)
	return 0
}

func unsetNothing(p *parsedArgs, beadID, schemaName, property string) int {
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{"bead": beadID, "schema": schemaName, "property": property, "removed": false})
		return 0
	}
	fmt.Fprintf(os.Stderr, "bdx: %s: %s.%s was not set\n", beadID, schemaName, property)
	return 0
}

func cmdRemove(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "remove")
		return 0
	}
	if len(p.pos) != 3 {
		return die(2, "usage: bdx remove <bead-id> <property> <item-id> [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, err := ctx.require(p.vals["schema"])
	if err != nil {
		return die(2, "%v", err)
	}
	beadID, property, itemID := p.pos[0], p.pos[1], p.pos[2]
	if _, err := arrayItemSchema(s, property); err != nil {
		return die(2, "%v", err)
	}
	bead, err := bdShowBead(beadID)
	if err != nil {
		return die(1, "%v", err)
	}
	md, err := metadataOf(bead)
	if err != nil {
		return die(1, "%v", err)
	}
	m, err := bdxMap(md)
	if err != nil {
		return die(1, "%v", err)
	}
	data, ok := m[s.Name].(map[string]any)
	if !ok {
		return die(1, "bead %s has no data for schema %q", beadID, s.Name)
	}
	arr, ok := data[property].([]any)
	if !ok {
		return die(1, "bead %s has no array %s.%s", beadID, s.Name, property)
	}
	idx := findItemIndex(arr, itemID)
	if idx < 0 {
		return die(1, "no item with id %q in %s.%s (existing ids: %s)", itemID, s.Name, property, existingIDs(arr))
	}
	data[property] = append(arr[:idx], arr[idx+1:]...)
	if err := bdWriteBdx(beadID, md, m); err != nil {
		return die(1, "%v", err)
	}
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{"bead": beadID, "schema": s.Name, "property": property, "id": itemID, "removed": true})
		return 0
	}
	fmt.Printf("%s: removed %s from %s.%s\n", beadID, itemID, s.Name, property)
	return 0
}

// --- append ---

func cmdAppend(args []string) int {
	p, err := parseArgs(args, argSpec{
		boolFlags:          []string{"json", "help"},
		valueFlags:         []string{"schema"},
		allowUnknownValues: true,
	})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "append")
		return 0
	}
	if len(p.pos) < 2 || len(p.pos) > 3 {
		return die(2, "usage: bdx append <bead-id> <property> [<json-item>] [item flags] [--schema <name>]\n       bdx append <bead-id> <property> --[field] <value> ... [--schema <name>]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	s, err := ctx.require(p.vals["schema"])
	if err != nil {
		return die(2, "%v", err)
	}
	beadID, property := p.pos[0], p.pos[1]
	items, err := arrayItemSchema(s, property)
	if err != nil {
		return die(2, "%v", err)
	}
	bead, err := bdShowBead(beadID)
	if err != nil {
		return die(1, "%v", err)
	}
	md, err := metadataOf(bead)
	if err != nil {
		return die(1, "%v", err)
	}
	m, err := bdxMap(md)
	if err != nil {
		return die(1, "%v", err)
	}
	var existing []any
	if data, ok := m[s.Name].(map[string]any); ok {
		if v, ok := data[property]; ok {
			arr, ok := v.([]any)
			if !ok {
				return die(1, "%s.%s on %s is not an array", s.Name, property, beadID)
			}
			existing = arr
		}
	}
	rawJSON := ""
	if len(p.pos) == 3 {
		if len(p.extra) > 0 {
			return die(2, "supply the item either as JSON or as flags, not both")
		}
		rawJSON = p.pos[2]
	}
	item, id, err := buildAppendItem(rawJSON, p.extra, existing, s, property)
	if err != nil {
		return die(3, "%v", err)
	}
	data, err := bdxSchemaData(m, s.Name)
	if err != nil {
		return die(1, "%v", err)
	}
	data[property] = append(existing, item)
	if err := bdWriteBdx(beadID, md, m); err != nil {
		return die(1, "%v", err)
	}

	label := "Item"
	if t := stringValue(items["title"]); t != "" {
		label = t
	}
	replyTo := ""
	if v, ok := item["reply_to"]; ok {
		if s, ok := itemIDString(v); ok {
			replyTo = s
		}
	}
	if p.bools["json"] {
		out := map[string]any{"bead": beadID, "schema": s.Name, "property": property, "item": item}
		if id != "" {
			out["id"] = id
		}
		if replyTo != "" {
			out["reply_to"] = replyTo
		}
		printJSON(os.Stdout, out)
		return 0
	}
	switch {
	case id != "" && replyTo != "":
		fmt.Printf("%s %s added as a reply to %s.\n", label, id, replyTo)
	case id != "":
		fmt.Printf("%s %s added.\n", label, id)
	default:
		fmt.Printf("%s added to %s.%s.\n", label, s.Name, property)
	}
	return 0
}

// --- get ---

func cmdGet(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "get")
		return 0
	}
	if len(p.pos) < 1 || len(p.pos) > 2 {
		return die(2, "usage: bdx get <bead-id> [property] [--schema <name>] [--json]")
	}
	beadID := p.pos[0]
	bead, err := bdShowBead(beadID)
	if err != nil {
		return die(1, "%v", err)
	}
	md, err := metadataOf(bead)
	if err != nil {
		return die(1, "%v", err)
	}
	m, err := bdxMap(md)
	if err != nil {
		return die(1, "%v", err)
	}

	// Schema context is best effort: raw --json reads still work without it.
	var ctx *schemaCtx
	var ctxErr error
	if b, err := openBackend(dbOverrides{}); err == nil {
		defer b.Close()
		ctx, ctxErr = loadSchemaCtx(b)
	} else {
		ctxErr = err
	}

	if len(p.pos) == 1 {
		if p.vals["schema"] != "" {
			if ctx == nil {
				return die(1, "cannot read schemas: %v", ctxErr)
			}
			s, err := ctx.require(p.vals["schema"])
			if err != nil {
				return die(2, "%v", err)
			}
			data, _ := m[s.Name].(map[string]any)
			if p.bools["json"] {
				if data == nil {
					data = map[string]any{}
				}
				printJSON(os.Stdout, data)
				return 0
			}
			renderSchemaBlock(os.Stdout, s, data)
			return 0
		}
		if p.bools["json"] {
			printJSON(os.Stdout, m)
			return 0
		}
		renderAllSchemas(os.Stdout, ctx, m)
		return 0
	}

	property := p.pos[1]
	schemaName := p.vals["schema"]
	data := map[string]any{}
	if ctx != nil {
		s, err := ctx.resolveProperty(property, schemaName)
		if err == nil {
			schemaName = s.Name
			data, _ = m[schemaName].(map[string]any)
		} else if schemaName == "" {
			return die(2, "%v", err)
		} else {
			return die(2, "%v", err)
		}
	} else if schemaName == "" {
		// No schema catalogue available: fall back to a unique data key.
		if len(m) == 1 {
			for k := range m {
				schemaName = k
			}
		} else {
			return die(1, "cannot read schemas (%v) and the property is not schema-qualified", ctxErr)
		}
	}
	value, ok := data[property]
	if !ok {
		if p.bools["json"] {
			fmt.Println("null")
			return 0
		}
		fmt.Fprintf(os.Stderr, "bdx: %s: %s.%s is not set\n", beadID, schemaName, property)
		return 0
	}
	if p.bools["json"] {
		printJSON(os.Stdout, value)
		return 0
	}
	if arr, ok := arrayItems(value); ok && isThreadArray(value) {
		if err := renderThread(os.Stdout, arr, 0); err != nil {
			return die(1, "%v", err)
		}
		return 0
	}
	renderJSON(os.Stdout, value, "")
	return 0
}

func renderAllSchemas(w io.Writer, ctx *schemaCtx, m map[string]any) {
	names := map[string]bool{}
	if ctx != nil {
		for _, s := range ctx.list {
			names[s.Name] = true
		}
	}
	for name := range m {
		names[name] = true
	}
	if len(names) == 0 {
		fmt.Fprintln(w, "no bdx data")
		return
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	for i, name := range sorted {
		if i > 0 {
			fmt.Fprintln(w)
		}
		var s *storedSchema
		if ctx != nil {
			s = ctx.byName[name]
		}
		if s != nil {
			header := fmt.Sprintf("schema %q (version %d)", s.Name, s.Version)
			if s.Title != "" {
				header += " — " + s.Title
			}
			fmt.Fprintln(w, header)
		} else {
			fmt.Fprintf(w, "schema %q (no schema installed)\n", name)
		}
		data, _ := m[name].(map[string]any)
		if data == nil {
			fmt.Fprintln(w, "  (no data)")
			continue
		}
		renderProperties(w, s, data, 1)
	}
}

func renderSchemaBlock(w io.Writer, s *storedSchema, data map[string]any) {
	header := fmt.Sprintf("schema %q (version %d)", s.Name, s.Version)
	if s.Title != "" {
		header += " — " + s.Title
	}
	fmt.Fprintln(w, header)
	if data == nil {
		fmt.Fprintln(w, "  (no data)")
		return
	}
	renderProperties(w, s, data, 1)
}

// renderProperties prints one schema's data: every schema property with its
// title/description, then any data keys the schema does not know about.
func renderProperties(w io.Writer, s *storedSchema, data map[string]any, indent int) {
	pad := strings.Repeat("  ", indent)
	seen := map[string]bool{}
	var names []string
	if s != nil {
		for _, n := range s.PropertyNames {
			seen[n] = true
			names = append(names, n)
		}
	}
	var extra []string
	for n := range data {
		if !seen[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	names = append(names, extra...)
	if len(names) == 0 {
		fmt.Fprintln(w, pad+"(no properties)")
		return
	}
	for _, name := range names {
		title := ""
		desc := ""
		inSchema := false
		if s != nil {
			if p, ok := s.Properties[name]; ok {
				inSchema = true
				title = stringValue(p["title"])
				desc = stringValue(p["description"])
			}
		}
		head := pad + name
		if title != "" {
			head += " — " + title
		}
		if !inSchema {
			head += " (not in schema)"
		}
		fmt.Fprintln(w, head)
		if desc != "" {
			fmt.Fprintln(w, pad+"  "+desc)
		}
		v, ok := data[name]
		if !ok {
			fmt.Fprintln(w, pad+"  (not set)")
			continue
		}
		if arr, ok := arrayItems(v); ok && isThreadArray(v) {
			_ = renderThread(w, arr, indent+1)
			continue
		}
		if str, ok := v.(string); ok {
			for _, line := range strings.Split(str, "\n") {
				fmt.Fprintln(w, pad+"  "+line)
			}
			continue
		}
		renderJSON(w, v, pad+"  ")
	}
}

// --- query ---

func cmdQuery(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help", "sql"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "query")
		return 0
	}
	if len(p.pos) == 0 {
		return die(2, "usage: bdx query <expression> [--json] [--sql]")
	}
	expr := strings.Join(p.pos, " ")
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	sqlText, err := buildQuerySQL(b, ctx, expr)
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["sql"] {
		fmt.Println(sqlText)
		return 0
	}
	rows, err := b.Query(sqlText)
	if err != nil {
		return die(1, "%v", err)
	}
	type hit struct {
		ID  string         `json:"id"`
		Bdx map[string]any `json:"bdx"`
	}
	hits := make([]hit, 0, len(rows))
	for _, row := range rows {
		id := asString(row["id"])
		m := map[string]any{}
		if raw := asString(row["metadata_json"]); raw != "" {
			parsed, err := parseJSONObject(raw)
			if err != nil {
				return die(1, "cannot parse metadata for %s: %v", id, err)
			}
			if bdx, ok := parsed["bdx"].(map[string]any); ok {
				m = bdx
			}
		}
		hits = append(hits, hit{ID: id, Bdx: m})
	}
	if p.bools["json"] {
		printJSON(os.Stdout, hits)
		return 0
	}
	if len(hits) == 0 {
		fmt.Println("0 beads matched")
		return 0
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tBDX")
	for _, h := range hits {
		fmt.Fprintf(tw, "%s\t%s\n", h.ID, compactJSON(h.Bdx))
	}
	tw.Flush()
	fmt.Printf("%d bead(s) matched\n", len(hits))
	return 0
}

// --- validate ---

type validateViolation struct {
	ID     string   `json:"id"`
	Errors []string `json:"errors"`
}

type validateSchemaResult struct {
	Name       string              `json:"name"`
	Version    int                 `json:"version"`
	Beads      int                 `json:"beads"`
	Violations []validateViolation `json:"violations"`
}

func cmdValidate(args []string) int {
	p, err := parseArgs(args, argSpec{boolFlags: []string{"json", "help"}, valueFlags: []string{"schema"}})
	if err != nil {
		return die(2, "%v", err)
	}
	if p.bools["help"] {
		printHelp(os.Stdout, "validate")
		return 0
	}
	if len(p.pos) > 1 {
		return die(2, "usage: bdx validate [bead-id] [--schema <name>] [--json]")
	}
	b, err := openBackend(dbOverrides{})
	if err != nil {
		return die(1, "%v", err)
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		return die(1, "%v", err)
	}
	scope := ctx.list
	explicitSchema := p.vals["schema"]
	if explicitSchema != "" {
		s, err := ctx.require(explicitSchema)
		if err != nil {
			return die(2, "%v", err)
		}
		scope = []*storedSchema{s}
	}
	if len(scope) == 0 {
		if p.bools["json"] {
			printJSON(os.Stdout, map[string]any{"ok": true, "checked": 0, "schemas": []any{}})
			return 0
		}
		fmt.Println("no schemas installed — nothing to validate")
		return 0
	}

	type validator interface {
		Validate(any) error
	}
	compiled := map[string]validator{}
	for _, s := range scope {
		sch, err := compileDoc(s.Doc)
		if err != nil {
			return die(1, "schema %q is not a usable JSON Schema: %v", s.Name, err)
		}
		compiled[s.Name] = sch
	}

	results := make([]*validateSchemaResult, 0, len(scope))
	byName := map[string]*validateSchemaResult{}
	for _, s := range scope {
		r := &validateSchemaResult{Name: s.Name, Version: s.Version, Violations: []validateViolation{}}
		results = append(results, r)
		byName[s.Name] = r
	}
	checked := 0

	validateOne := func(id string, m map[string]any) {
		for _, s := range scope {
			r := byName[s.Name]
			raw, ok := m[s.Name]
			if !ok || raw == nil {
				if explicitSchema != "" {
					r.Beads++
					checked++
					r.Violations = append(r.Violations, validateViolation{ID: id, Errors: []string{"no data for schema " + strconv.Quote(s.Name)}})
				}
				continue
			}
			r.Beads++
			checked++
			data, ok := raw.(map[string]any)
			if !ok {
				r.Violations = append(r.Violations, validateViolation{ID: id, Errors: []string{"bdx data for this schema is not a JSON object"}})
				continue
			}
			if err := compiled[s.Name].Validate(data); err != nil {
				r.Violations = append(r.Violations, validateViolation{ID: id, Errors: violationMessages(err)})
			}
		}
	}

	if len(p.pos) == 1 {
		beadID := p.pos[0]
		bead, err := bdShowBead(beadID)
		if err != nil {
			return die(1, "%v", err)
		}
		md, err := metadataOf(bead)
		if err != nil {
			return die(1, "%v", err)
		}
		m, err := bdxMap(md)
		if err != nil {
			return die(1, "%v", err)
		}
		validateOne(beadID, m)
	} else {
		q := fmt.Sprintf("SELECT id AS id, CAST(metadata AS CHAR) AS metadata_json FROM %s WHERE JSON_EXTRACT(metadata, '$\"bdx\"') IS NOT NULL ORDER BY id", b.qualified("issues"))
		rows, err := b.Query(q)
		if err != nil {
			return die(1, "%v", err)
		}
		for _, row := range rows {
			id := asString(row["id"])
			obj, err := parseJSONObject(asString(row["metadata_json"]))
			if err != nil {
				return die(1, "cannot parse metadata for %s: %v", id, err)
			}
			m, err := bdxMap(obj)
			if err != nil {
				return die(1, "%s: %v", id, err)
			}
			validateOne(id, m)
		}
	}

	beadsWithViolations := 0
	totalErrors := 0
	for _, r := range results {
		beadsWithViolations += len(r.Violations)
		for _, v := range r.Violations {
			totalErrors += len(v.Errors)
		}
	}
	if p.bools["json"] {
		printJSON(os.Stdout, map[string]any{
			"ok":         totalErrors == 0,
			"checked":    checked,
			"violations": beadsWithViolations,
			"errors":     totalErrors,
			"schemas":    results,
		})
	} else {
		for i, r := range results {
			if i > 0 {
				fmt.Println()
			}
			fmt.Printf("schema %q (version %d)\n", r.Name, r.Version)
			if len(r.Violations) == 0 {
				fmt.Printf("  ok — %d bead(s) checked\n", r.Beads)
				continue
			}
			for _, v := range r.Violations {
				fmt.Printf("  %s: %d violation(s)\n", v.ID, len(v.Errors))
				for _, e := range v.Errors {
					fmt.Printf("    - %s\n", e)
				}
			}
		}
		fmt.Printf("\nchecked %d bead/schema pair(s) across %d schema(s): %d bead(s) with violations, %d error(s)\n", checked, len(results), beadsWithViolations, totalErrors)
	}
	if totalErrors > 0 {
		return 3
	}
	return 0
}

// --- output helpers ---

func printJSON(w io.Writer, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(w, "%v\n", v)
		return
	}
	fmt.Fprintln(w, string(b))
}

func printPrettyRaw(w io.Writer, raw string) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(raw), "", "  "); err != nil {
		fmt.Fprintln(w, raw)
		return
	}
	fmt.Fprintln(w, buf.String())
}

func compactJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func parseJSONObject(s string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected a JSON object")
	}
	return obj, nil
}

func formatConstraint(v any) string {
	switch x := v.(type) {
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, fmt.Sprint(item))
		}
		return strings.Join(parts, ", ")
	case []string:
		return strings.Join(x, ", ")
	default:
		return compactJSON(v)
	}
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
