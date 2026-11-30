package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

const helpRoot = `bdx — JSON-Schema-defined metadata for beads

bdx stores JSON metadata on beads under one top-level metadata key, bdx.
That key is a map of named schemas: {"bdx":{"threads":{...},"fleet":{...}}}.
Each schema is a JSON Schema stored in the beads Dolt database (bdx_schemas).
The stored schema is the CLI definition: property names, titles, descriptions
and constraints drive bdx's help text, validation and value handling.

Usage:
  bdx <command> [arguments] [--schema <name>] [--json]

Commands:
  install                          create the bdx_schemas table (idempotent)
  schema set <file> [--name N]     validate and store a schema (bumps version)
  schema get [--name N]            print one schema as pretty JSON
  schema list                      list every named schema with its version
  describe <property>              title, description, type, constraints
  properties                       properties (all schemas, or one with --schema)
  set <bead> <property> <value>    set one property
  set <bead> <property>[<id>] <field> <value>
                                   edit one field of one array item
  unset <bead> <property>          remove one property
  append <bead> <property> [json]  add one item to an array property
  remove <bead> <property> <id>    remove one array item
  get <bead> [property]            read a bead's bdx data (threads rendered)
  query <expression>               query bdx data across beads
  validate [bead]                  validate bdx data against its schema

Schema selection:
  Data commands take --schema <name>. It defaults to "bdx" only when a schema
  named "bdx" exists; otherwise --schema is required and the error lists the
  installed names. Unscoped reads (get with no property, properties, validate)
  span every schema and report per schema.

Values:
  Values are parsed as JSON first, so 42 is a number and true is a boolean;
  anything that is not valid JSON is stored as a string.

Writes:
  Bead metadata is written only through 'bd update --metadata': read the whole
  bdx map, change one schema's sub-object, write the full map back. Other
  top-level metadata keys and sibling schemas survive.

Exit codes: 0 success, 2 usage or query syntax, 3 validation failure, 1 other.
`

const helpInstall = `Usage:
  bdx install [--database N] [--host H] [--port P] [--json]

Reads 'bd dolt show --json' to learn the deployment mode, verifies the
connection, then creates bdx_schemas if it is missing. It is idempotent:
re-running reports "already existed" and changes nothing.

  server mode    MySQL protocol to the reported host/port/database (TLS only
                 when bd reports tls:true); --host/--port/--database override
  embedded mode  'dolt sql --data-dir <reported data dir>'; --host/--port are
                 rejected because there is no endpoint

Reports: mode, database, address or data dir, created/already existed, and the
installed schema names.
`

const helpSchema = `bdx schema — one named JSON Schema per row of bdx_schemas

Usage:
  bdx schema set <schema.json> [--name <name>]   validate and store (version++)
  bdx schema get [--name <name>]                 print as pretty JSON
  bdx schema list                                every name and version

--name defaults to "bdx". Several named schemas may coexist: the table is keyed
by name and each schema's bead data lives at metadata.bdx.<name>. A write to
one schema preserves the others.

Recommendation (not enforced): name a general-properties schema "fleet" and
pass --schema fleet explicitly. A schema literally named "bdx" would put its
data at metadata.bdx.bdx, which is legal but easy to misread.
`

const helpSchemaSet = `Usage:
  bdx schema set <schema.json> [--name <name>] [--json]

Validates the document as a JSON Schema, then inserts a row in bdx_schemas or
bumps the version of the named row. An explicit $schema selects the draft;
without one, draft 2020-12 is used.

Warnings (they do not block the write):
  - properties without a description are named
  - properties without a title are named

Use - as the file to read the schema from stdin. The document is stored
verbatim; bdx schema get prints it back as pretty JSON.
`

const helpSchemaGet = `Usage:
  bdx schema get [--name <name>]

Prints the stored schema as pretty JSON on stdout, so it can be piped. The name
and version go to stderr. --name defaults to "bdx".
`

const helpSchemaList = `Usage:
  bdx schema list [--json]

Prints every named schema with its version. bdx_schemas holds one row per name,
so several schemas may coexist.
`

const helpDescribe = `Usage:
  bdx describe <property> [--schema <name>] [--json]

Prints the property's title, description, type and constraints (enum, const,
format, default, required, numeric/string/array bounds, and for an array
property its item field names and required item fields).

Without --schema: uses "bdx" when it is installed, otherwise the unique schema
that defines the property. If several schemas define it, the error names them.
`

const helpProperties = `Usage:
  bdx properties [--schema <name>] [--json]

The generated-CLI help view: every property with its title, description and
type. With no --schema it lists every installed schema, grouped by name; with
--schema it lists that one.
`

const helpSet = `Usage:
  bdx set <bead-id> <property> <value> [--schema <name>] [--json]
  bdx set <bead-id> <property>[<item-id>] <field> <value> [--schema <name>]

Sets ONE property (add or update) or ONE field of ONE array item.

Values are parsed as JSON first: 42 becomes a number, true a boolean, ["a"] an
array; anything that is not valid JSON becomes a string.

Validation is per-property: that property's type, enum, format and constraints
are enforced, but the schema's required list is not, so properties can be set
one at a time. bdx validate checks the whole object.

Path-addressed form:
  bdx set swarm-abc messages[m2] body "corrected text" --schema threads
The item id must already exist in the array; a missing id is an error naming it.
`

const helpUnset = `Usage:
  bdx unset <bead-id> <property> [--schema <name>] [--json]

Removes one property from one schema's data via the same read-modify-write path
as set. Removing a property that is not set is a no-op (exit 0). Sibling
schemas and other top-level metadata keys are preserved.
`

const helpAppend = `Usage:
  bdx append <bead-id> <property> [<json-item>] [item flags] [--schema <name>] [--json]
  bdx append <bead-id> <property> --<field> <value> ... [--schema <name>]

Appends ONE item to an array property. Supply the item either as a JSON object
argument or as flags named after the items schema's properties. The flag list
below comes from the stored schema, not from bdx.

Auto-filled when the items schema declares them and you did not supply them:
  id          next id in sequence, derived from ids already in the array
              (m4 after m1-m3; m1 for an empty array)
  created_at  now, ISO 8601 (RFC 3339, UTC)
  <property>  any schema default

Referential check: reply_to (or parent) must name an id already in the same
array. Otherwise the append is rejected and the missing id is named.

Examples:
  bdx append swarm-abc messages --author bitnom --body "First post" --schema threads
  bdx append swarm-abc messages --author alice --body "Reply" --reply-to m1 --schema threads
  bdx append swarm-abc messages '{"author":"bob","body":"JSON form"}' --schema threads
`

const helpRemove = `Usage:
  bdx remove <bead-id> <property> <item-id> [--schema <name>] [--json]

Removes one item (matched on its id field) from an array property. A missing
item id is an error naming the id; it is never a silent no-op.
`

const helpGet = `Usage:
  bdx get <bead-id> [property] [--schema <name>] [--json]

No property:
  human   prints every schema grouped by name, each property with its title and
          description from the schema
  --json  prints the whole bdx map raw

With a property:
  arrays of objects carrying id plus reply_to (or parent) render as an indented
  nested thread: id, author, created time, a reply-to marker and the body;
  everything else is pretty JSON
  --json  prints the raw value
`

const helpQuery = `Usage:
  bdx query <expression> [--json] [--sql]

Supported subset (deliberately small):
  path = value      path != value
  path < value      path <= value      path > value      path >= value
  path CONTAINS value
  path IS NULL | path IS NOT NULL | path IS PRESENT | path IS NOT PRESENT
  NOT expr | expr AND expr | expr OR expr | ( expr )

path:
  [schema.]property[.field][index]["[*]"]...
  - The first segment is a schema name when it matches an installed schema;
    otherwise the default schema is used (bdx if installed, else the only
    installed schema, else the query is rejected with the list of names).
  - Array indexes are 0-based: threads.messages[0].body
  - [*] matches any element. It supports only = and != and must be followed by
    field names: threads.messages[*].author = "bitnom". It is evaluated with
    JSON_CONTAINS, so it is true when any element contains the named
    field/value.

values: JSON literals — numbers, double-quoted strings, true, false, null,
arrays and objects.

semantics:
  - = compares JSON values by type; = null matches an explicit JSON null.
  - IS NULL tests that a property is absent (a JSON null is not absence).
  - != and NOT follow SQL logic: an absent property does not match.
  - CONTAINS is structural containment: tags CONTAINS "go", or
    messages CONTAINS {"author":"bitnom"}.
  - Ordering compares same-type JSON scalars (numbers numerically, strings
    lexically); mixed types follow Dolt's JSON type order.

Unsupported syntax is rejected with a column-numbered error, never silently
ignored. LIKE, regular expressions and arithmetic are not supported.

Examples:
  bdx query 'fleet.due_date < "2026-12-01"'
  bdx query 'threads.resolved = false'
  bdx query 'threads.messages[*].author = "bitnom"'
  bdx query 'fleet.status_class = "blocked" AND threads.resolved = false'
  bdx query 'threads.messages CONTAINS {"reply_to":"m2"}'
  bdx query 'fleet.tags CONTAINS "go"'
  bdx query --sql 'threads.resolved = false'
`

const helpValidate = `Usage:
  bdx validate [bead-id] [--schema <name>] [--json]

Validates each bead's data against the schema that produced it, including the
schema's required list (unlike set, which validates one property at a time).

With no bead id: every bead carrying a bdx key is checked.
With no --schema: every installed schema is checked and reported per schema.
With --schema: only that schema's data is checked; a bead without data for it
is a violation.
Exit code 3 when violations are found.
`

func printHelp(w io.Writer, topic string) {
	switch topic {
	case "":
		fmt.Fprint(w, helpRoot)
	case "install":
		fmt.Fprint(w, helpInstall)
	case "schema":
		fmt.Fprint(w, helpSchema)
	case "schema set":
		fmt.Fprint(w, helpSchemaSet)
	case "schema get":
		fmt.Fprint(w, helpSchemaGet)
	case "schema list":
		fmt.Fprint(w, helpSchemaList)
	case "describe":
		fmt.Fprint(w, helpDescribe)
	case "properties":
		fmt.Fprint(w, helpProperties)
	case "set":
		fmt.Fprint(w, helpSet)
	case "unset":
		fmt.Fprint(w, helpUnset)
	case "append":
		fmt.Fprint(w, helpAppend)
	case "remove":
		fmt.Fprint(w, helpRemove)
	case "get":
		fmt.Fprint(w, helpGet)
	case "query":
		fmt.Fprint(w, helpQuery)
	case "validate":
		fmt.Fprint(w, helpValidate)
	default:
		fmt.Fprint(w, helpRoot)
		return
	}
	printSchemaHelp(w, topic)
}

// printSchemaHelp appends the schema-derived section. It is best effort: help
// must still print when there is no beads database or no schema installed.
func printSchemaHelp(w io.Writer, topic string) {
	fmt.Fprintln(w)
	info, err := bdDoltShow()
	if err != nil {
		fmt.Fprintf(w, "Could not read the beads database: %v", err)
		fmt.Fprintln(w)
		return
	}
	b, err := newBackend(info, dbOverrides{})
	if err != nil {
		fmt.Fprintf(w, "Could not open the beads database: %v", err)
		fmt.Fprintln(w)
		return
	}
	defer b.Close()
	ctx, err := loadSchemaCtx(b)
	if err != nil {
		fmt.Fprintf(w, "No schemas available: %v", err)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  Create the table with: bdx install")
		fmt.Fprintln(w, "  Then install a schema: bdx schema set <schema.json> [--name <name>]")
		return
	}
	if len(ctx.list) == 0 {
		fmt.Fprintln(w, "No schemas installed yet.")
		fmt.Fprintln(w, "  Install one with: bdx schema set <schema.json> [--name <name>]")
		return
	}
	switch topic {
	case "install", "schema", "schema get", "schema list":
		fmt.Fprintln(w, "Installed schemas:")
		for _, s := range ctx.list {
			line := fmt.Sprintf("  %-12s version %d", s.Name, s.Version)
			if s.Title != "" {
				line += "  " + s.Title
			}
			fmt.Fprintln(w, line)
		}
	case "append":
		fmt.Fprintln(w, "Appendable array properties (flags come from each items schema):")
		for _, s := range ctx.list {
			printAppendSection(w, s)
		}
	case "query":
		fmt.Fprintln(w, "Queryable schemas and properties:")
		for _, s := range ctx.list {
			printPropertyList(w, s)
		}
	default:
		fmt.Fprintln(w, "Properties by schema:")
		for _, s := range ctx.list {
			printPropertyList(w, s)
		}
	}
}

func printPropertyList(w io.Writer, s *storedSchema) {
	header := fmt.Sprintf("  schema %q version %d", s.Name, s.Version)
	if s.Title != "" {
		header += " — " + s.Title
	}
	fmt.Fprintln(w, header)
	if len(s.PropertyNames) == 0 {
		fmt.Fprintln(w, "    (no properties)")
		return
	}
	for _, name := range s.PropertyNames {
		v := propViewOf(s, name)
		desc := v.Description
		if desc == "" {
			desc = "(no description)"
		}
		line := fmt.Sprintf("    %-18s %-16s %s", v.Name, v.Type, desc)
		if v.Title != "" {
			line += "  [" + v.Title + "]"
		}
		if v.Required {
			line += "  (required)"
		}
		fmt.Fprintln(w, line)
	}
}

func printAppendSection(w io.Writer, s *storedSchema) {
	fmt.Fprintf(w, "  schema %q version %d", s.Name, s.Version)
	fmt.Fprintln(w)
	found := false
	for _, name := range s.PropertyNames {
		p := s.Properties[name]
		if !typeSet(p)["array"] {
			continue
		}
		items, ok := p["items"].(map[string]any)
		if !ok {
			continue
		}
		found = true
		line := fmt.Sprintf("    %s.%s  %s", s.Name, name, typeLabel(p))
		if title := stringValue(p["title"]); title != "" {
			line += " — " + title
		}
		fmt.Fprintln(w, line)
		props, _ := items["properties"].(map[string]any)
		if len(props) == 0 {
			fmt.Fprintln(w, "      item flags: (none — supply a JSON item)")
			continue
		}
		flags := make([]string, 0, len(props))
		for n := range props {
			flags = append(flags, "--"+strings.ReplaceAll(n, "_", "-"))
		}
		sort.Strings(flags)
		fmt.Fprintln(w, "      item flags: "+strings.Join(flags, ", "))
	}
	if !found {
		fmt.Fprintln(w, "    (no array properties with an items schema)")
	}
}
