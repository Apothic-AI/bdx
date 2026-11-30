# bdx — BD extended

`bdx` adds **JSON-Schema-defined metadata** to [beads](https://github.com/Apothic-AI/beads) (`bd`).
It has no database of its own: it talks to the beads Dolt database, stores schemas in a table bd
does not know about (`bdx_schemas`), and hangs metadata off each bead under its own top-level
metadata key, `bdx`.

The stored schema **is the CLI definition**. Property names, `title`, `description`, `type`,
`enum`, `format`, `default` and constraints drive bdx's validation, its value handling, and its
`--help` output. Point bdx at a different schema and the CLI's property list changes with it.

## Data model

A bead's metadata keeps every existing key. bdx owns only `metadata.bdx`, and that key is a **map of
named schemas** — one data object per schema name:

```json
{
  "team": "platform",
  "bdx": {
    "threads": {"messages": [{"id": "m1", "author": "bitnom", "body": "..."}], "resolved": false},
    "fleet": {"due_date": "2026-12-22", "status_class": "blocked"}
  }
}
```

- A write to `threads` never drops `fleet`, and vice versa. Every other top-level metadata key (for
  example `team`) is untouched.
- Schemas live in the beads database in `bdx_schemas`:

  ```sql
  CREATE TABLE bdx_schemas (
    name VARCHAR(255) NOT NULL PRIMARY KEY,
    schema_json JSON NOT NULL,
    version INT NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
  )
  ```

  One row per schema name. `bdx install` creates the table if it is missing and is idempotent.

## Install — server mode and embedded mode

bdx reads the deployment mode from `bd dolt show --json` (never from the human output) and refuses
to guess:

```
bdx install [--database N] [--host H] [--port P] [--json]
```

- **Server mode** (`"embedded": false`): bdx verifies the connection first, then creates
  `bdx_schemas` over the MySQL protocol with `github.com/go-sql-driver/mysql`. The reported
  host/port/database are used; `--host`, `--port` and `--database` override them. TLS is used when
  bd reports `"tls": true`. A password, if the deployment needs one, comes from
  `BDX_MYSQL_PASSWORD` and is never printed.
- **Embedded mode** (`"embedded": true`, the default when there is no server): bdx shells out to
  `dolt --data-dir <reported data_dir> sql -q ...`. The `dolt` CLI must be on `PATH`; bd runs Dolt
  in-process, bdx does not. `--host`/`--port` are rejected in embedded mode because there is no
  endpoint.

Both modes report: mode, database, address or data dir, whether the table was **created** or
**already existed**, and the installed schema names.

```
$ bdx install
mode:        server
database:    swarm
address:     127.0.0.1:3307
bdx_schemas: created
schemas:     none installed — run 'bdx schema set <file> [--name <name>]'
```

```
$ bdx install
mode:        embedded
database:    emb
data dir:    /tmp/repo/.beads/embeddeddolt
bdx_schemas: already existed
schemas:     none installed — run 'bdx schema set <file> [--name <name>]'
```

## Quick start

```bash
bdx install
bdx schema set fleet.json --name fleet      # validate + store, bump version
bdx set swarm-abc due_date 2026-12-22 --schema fleet
bdx set swarm-abc queue_position 7 --schema fleet
bdx get swarm-abc --schema fleet
bdx validate swarm-abc
```

Use `--json` wherever a command reports data to get machine-readable output.

## Schema files on disk

A schema has two copies: the **file** in the Yellowstone repository and the **row** in the
`bdx_schemas` table. The file is the version-controlled definition; the table is the runtime copy
bdx reads. **Changes flow file → table**, never the other way:

```sh
bdx schema set bdx-schemas/fleet.bdx.schema.json
bdx schema get --name fleet        # prove the table copy matches the file
```

Schema files use the **`.bdx.schema.json`** extension and live in the top-level `bdx-schemas/`
directory of the Yellowstone repository — not in this component, which carries the tool rather than
its data. One file per named schema, named for the schema. Do not hand-edit rows in `bdx_schemas`:
an edit made there is invisible to review and is lost the next time a file is published.

## Commands

### `bdx schema set <schema.json> [--name <name>] [--json]`

Validates the document as a JSON Schema (draft 2020-12 by default; an explicit `$schema` selects
another supported draft), then inserts the named row or bumps its `version`. `--name` defaults to
`bdx`. `-` reads the schema from stdin.

Warnings do not block the write; they name the offending properties:

```
$ bdx schema set warnprobe.json --name warnprobe
bdx: warning: property(s) without a description: "bare" (good schemas describe every property)
bdx: warning: property(s) without a title: "bare"
schema "warnprobe" stored (version 1)
```

The document is stored verbatim and returned by `schema get` (canonicalised round-trip is identical).

### `bdx schema get [--name <name>]`

Prints the stored schema as pretty JSON on stdout (safe to pipe). Name and version go to stderr.
`--name` defaults to `bdx`.

```bash
bdx schema get --name threads > /tmp/threads.json
```

### `bdx schema list [--json]`

Every named schema with its version:

```
NAME     VERSION  TITLE
fleet    2        Fleet properties
threads  1        Discussion thread
```

### `bdx describe <property> [--schema <name>] [--json]`

Title, description, type and constraints (`enum`, `const`, `format`, `default`, `required`, numeric
/ string / array bounds, and for array properties the item field names and required item fields).

```
$ bdx describe messages --schema threads
property:    messages
schema:      threads (version 1)
title:       Messages
type:        array<object>
required:    no
description: Discussion messages in this thread.
constraints:
  itemProperties:  author, body, created_at, id, reply_to
  itemRequired:    author, body, created_at, id
```

Without `--schema`, `describe` uses `bdx` when it is installed, otherwise the unique schema that
defines the property; an ambiguous property is an error naming the candidates.

### `bdx properties [--schema <name>] [--json]`

The generated-CLI help view. No `--schema` lists every installed schema, grouped; with `--schema`
it lists one.

```
$ bdx properties --schema threads
schema "threads" (version 1) — Discussion thread
  PROPERTY  TYPE           REQ  TITLE     DESCRIPTION
  messages  array<object>  no   Messages  Discussion messages in this thread.
  resolved  boolean        no   Resolved  Whether the discussion is resolved.
```

### `bdx set <bead-id> <property> <value> [--schema <name>] [--json]`

Sets ONE property (add or update). Values are parsed as JSON first — `42` is a number, `true` a
boolean, `["a"]` an array — and fall back to a plain string when not valid JSON.

Validation is **per-property**: the property's type, `enum`, `format` and constraints are enforced,
but the schema's `required` list is not, so properties can be set one at a time. `bdx validate`
checks the whole object.

```
$ bdx set swarm-abc queue_position 7 --schema fleet
swarm-abc: fleet.queue_position = 7
$ bdx set swarm-abc queue_position high --schema fleet
bdx: value for fleet.queue_position does not match the schema:
  - got string, want integer
$ echo $?
3
```

### `bdx set <bead-id> <property>[<item-id>] <field> <value> [--schema <name>]`

Path-addressed set: edits one field of one item in an array property. The field value is validated
against the item schema, and a missing item id is an error naming the id.

```
$ bdx set swarm-abc 'messages[m2]' body "corrected text" --schema threads
swarm-abc: threads.messages[m2].body = "corrected text"
$ bdx set swarm-abc 'messages[m9]' body "x" --schema threads
bdx: no item with id "m9" in threads.messages (existing ids: m1, m2, m3)
```

### `bdx unset <bead-id> <property> [--schema <name>] [--json]`

Removes one property. Removing a property that is not set is a no-op (exit 0).

```
$ bdx unset swarm-abc time_spent_minutes --schema fleet
swarm-abc: removed fleet.time_spent_minutes
```

### `bdx append <bead-id> <property> [<json-item>] [item flags] [--schema <name>] [--json]`

Appends ONE item to an array property. The item is supplied either as a JSON object argument or as
flags named after the **items schema's** properties (the flag set is derived from the stored schema
and shown by `bdx append --help`). Appending to a missing array creates it.

Auto-filled when the items schema declares them and the value was not supplied:

- `id` — next id in sequence, derived from existing ids (`m4` after `m1`–`m3`; `m1` for an empty
  array; zero-padding is preserved).
- `created_at` — now, ISO 8601 (RFC 3339, UTC).
- any property with a schema `default`.

Referential check: `reply_to` (or `parent`) must name an id already in the same array, otherwise
the append is rejected and the missing id is named.

```
$ bdx append swarm-abc messages --author bitnom --body "Opening message." --schema threads
Message m1 added.
$ bdx append swarm-abc messages --author alice --body "A reply." --reply-to m1 --schema threads
Message m2 added as a reply to m1.
$ bdx append swarm-abc messages '{"author":"bob","body":"JSON form.","reply_to":"m2"}' --schema threads
Message m3 added as a reply to m2.
$ bdx append swarm-abc messages --author carol --body "orphan" --reply-to m9 --schema threads
bdx: reply_to "m9" does not exist in this array (existing ids: m1, m2, m3)
```

Flags are typed by the item schema: a `string` field takes the raw text (`--body 42` is `"42"`),
while numbers, booleans, arrays and objects must be valid JSON.

### `bdx remove <bead-id> <property> <item-id> [--schema <name>] [--json]`

Deletes one item by its `id`. A missing id is an error naming it.

```
$ bdx remove swarm-abc messages m3 --schema threads
swarm-abc: removed m3 from threads.messages
```

### `bdx get <bead-id> [property] [--schema <name>] [--json]`

- **No property**: prints every schema grouped by name, each property with its title and
  description from the schema, and its value. `--json` prints the whole `bdx` map raw.
- **With a property**: an array of objects carrying `id` plus `reply_to` (or `parent`) renders as an
  indented nested thread; anything else is pretty JSON. `--json` always prints the raw value.

```
$ bdx get swarm-abc messages --schema threads
m1  bitnom  2026-11-30T03:33:13Z
    Opening message from bitnom.
  m2  alice  2026-11-30T03:33:13Z  reply to m1
      Alice replies to the opening message.
    m3  bob  2026-11-30T03:33:13Z  reply to m2
        Bob replies to alice.

$ bdx get swarm-abc messages --schema threads --json
[
  {"author": "bitnom", "body": "Opening message from bitnom.", "created_at": "...", "id": "m1"},
  {"author": "alice", "body": "Alice replies...", "created_at": "...", "id": "m2", "reply_to": "m1"},
  {"author": "bob", "body": "Bob replies...", "created_at": "...", "id": "m3", "reply_to": "m2"}
]
```

### `bdx query <expression> [--json] [--sql]`

Queries bdx data across all beads with the Dolt JSON functions. `--sql` prints the generated SQL
instead of running it, which is useful for auditing.

### `bdx validate [bead-id] [--schema <name>] [--json]`

Validates each bead's data against the schema that produced it, **including `required`**.

- No bead id: every bead carrying a `bdx` key is checked.
- No `--schema`: every installed schema is checked and reported per schema.
- `--schema`: only that schema's data is checked; a bead without data for it is a violation.

Exit code 3 when violations are found.

```
$ bdx validate
schema "fleet" (version 2)
  swarm-jqe: 2 violation(s)
    - missing property 'due_date'
    - at '/queue_position': got string, want integer

schema "threads" (version 1)
  ok — 0 bead(s) checked

checked 1 bead/schema pair(s) across 2 schema(s): 1 bead(s) with violations, 2 error(s)
$ echo $?
3
```

## Multiple named schemas and `--schema`

Every data command takes `--schema <name>`. Resolution is deliberate and simple:

- `--schema <name>` wins; an unknown name is an error listing the installed names.
- With no flag, a schema **actually named `bdx`** is used when it exists.
- Otherwise `--schema` is required, and the error lists the available names:

  ```
  bdx: --schema is required: no schema named "bdx" is installed (available: fleet, threads)
  ```

Unscoped reads span every schema and report per schema:

- `bdx get <bead>` (no property, no `--schema`) — every schema grouped.
- `bdx properties` (no `--schema`) — all schemas and their properties.
- `bdx validate` (no `--schema`) — every schema's data against its own document, reported per schema.
- `bdx query` accepts schema-qualified paths: `threads.resolved = false`. An unqualified path uses
  `bdx` when it exists, else the only installed schema, else the query is rejected with the names.

`bdx_schemas` holds one row per name; several schemas coexist and are versioned independently.

**Recommendation (not enforced):** name a general-properties schema `fleet` and pass
`--schema fleet` explicitly. A schema literally named `bdx` would put its data at
`metadata.bdx.bdx` — legal, but easy to misread.

## Discussion threads are just a schema

Threading is **not special-cased in the storage model**. A thread is an array property whose items
carry `id` and name another item through `reply_to` (or `parent`):

```json
{
  "type": "object",
  "properties": {
    "messages": {
      "type": "array",
      "title": "Messages",
      "description": "Discussion messages in this thread.",
      "items": {
        "type": "object",
        "title": "Message",
        "required": ["id", "author", "body", "created_at"],
        "additionalProperties": false,
        "properties": {
          "id":          {"type": "string",  "title": "Id",         "description": "Message id."},
          "author":      {"type": "string",  "title": "Author",     "description": "Who wrote it."},
          "body":        {"type": "string",  "title": "Body",       "description": "Message text."},
          "reply_to":    {"type": "string",  "title": "Reply to",   "description": "Message answered."},
          "created_at":  {"type": "string",  "format": "date-time", "title": "Created at", "description": "ISO 8601."}
        }
      }
    },
    "resolved": {"type": "boolean", "title": "Resolved", "description": "Whether the discussion is resolved."}
  }
}
```

From that schema alone, bdx gets `bdx append` flags, thread rendering in `bdx get`, path-addressed
edits, `bdx remove`, and array/nested query filters. No bdisc, no thread table, no hooks.

## Query language

Deliberately small, and anything outside it is rejected with a column-numbered error rather than
silently doing something surprising.

```
expression := orExpr
orExpr     := andExpr ( "OR" andExpr )*
andExpr    := unary ( "AND" unary )*
unary      := "NOT" unary | "(" orExpr ")" | comparison
comparison := path op value
            | path "CONTAINS" value
            | path "IS" [ "NOT" ] ( "NULL" | "PRESENT" )

path       := [schema.]property ( "." field | "[" index "]" | "[*]" )*
op         := "=" | "!=" | "<" | "<=" | ">" | ">="
value      := a JSON literal: number, double-quoted string, true, false, null, array or object
```

Rules:

- **Path**: the first segment is a schema name when it matches an installed schema; otherwise the
  default schema applies (see above). Array indexes are **0-based** (`messages[0].body`).
- **`[*]` wildcard**: matches any element; it supports only `=` and `!=` and must be followed by
  field names (`threads.messages[*].author = "bitnom"`). It is implemented with `JSON_CONTAINS`,
  so it is true when any element contains the named field/value. Different elements may satisfy
  different parts of a multi-field candidate — use one field per wildcard comparison if that matters.
- **`=`** compares JSON values by type; `= null` matches an explicit JSON null.
- **`IS NULL`** tests that the property is **absent**. A JSON null is a value, not absence;
  `IS NOT NULL` / `IS PRESENT` test presence.
- **`!=` and `NOT`** follow SQL three-valued logic: a bead where the property is absent does not
  match `!=`.
- **`CONTAINS`** is structural containment (`JSON_CONTAINS`):
  `fleet.tags CONTAINS "go"`, `threads.messages CONTAINS {"author":"bitnom"}`.
- **Ordering** compares same-type JSON scalars: numbers numerically, strings lexically. Mixed JSON
  types follow Dolt's type order.
- **Not supported**: `LIKE`, regular expressions, arithmetic, aggregation, wildcards with ordering
  or `IS`, and more than one `[*]` per path.

Examples:

```bash
bdx query 'fleet.due_date < "2026-12-01"'
bdx query 'threads.resolved = false'
bdx query 'threads.messages[*].author = "bitnom"'
bdx query 'fleet.status_class = "blocked" AND threads.resolved = false'
bdx query 'threads.messages CONTAINS {"reply_to":"m2"}'
bdx query 'fleet.tags CONTAINS "go"'
bdx query --sql 'threads.resolved = false'
```

## Schema-driven help

`bdx --help`, `bdx set --help`, `bdx append --help` and the other command help screens append a
section read from the stored schemas: every schema with its version and title, every property with
its type, description, title and required marker. For `append` the help lists the item flags derived
from each array property's `items` schema. Change the schema and the help changes with it. If no
schema is installed, bdx says so and points at `bdx schema set`; it never prints an invented list.

## Write path — read-modify-write through `bd`

**Bead metadata is never written with raw SQL.** Every write:

1. reads the bead through `bd show --json` (the same data bd itself sees),
2. reads the current `bdx` map,
3. modifies only the named schema's sub-object,
4. writes the **full `bdx` map** back with `bd update <id> --metadata @file`.

The reason is provenance: bd owns revisions, events, history and its own merge semantics; a raw SQL
update would bypass all of it. `bd update --set-metadata key=value` cannot express a JSON object,
and `bd update --metadata '<json>'` replaces the named top-level key wholesale — so the only correct
path is to read the whole map, change one part, and write the whole map back. That is also what
keeps sibling schemas and other top-level metadata keys intact.

`bdx_schemas` is the opposite case: bd knows nothing about it, so it is written directly: MySQL
protocol in server mode, `dolt sql --data-dir` in embedded mode.

Concurrency note: this read-modify-write is not a transaction. Two bdx writes to the same bead at the
same time can lose one update (last writer wins); bd offers no compare-and-swap for metadata. It is
fine for single-actor CLI use, which is the intended use.

## Exit codes

| code | meaning |
|------|---------|
| 0 | success |
| 1 | runtime failure (bd/dolt/SQL/IO, missing bead, missing item) |
| 2 | usage error, unknown flag, schema-selection error, query syntax error |
| 3 | validation failure (`set`, `append`, `validate`) |

## Read paths

- Single-bead reads used by `set`, `unset`, `append`, `remove`, `get` and `validate <bead>` go
  through `bd show --json` in **both** modes. This is the authoritative read half of the
  read-modify-write, and it works identically in server and embedded mode.
- Bulk reads used by `query`, `validate` (all beads) and the help view use SQL directly: the MySQL
  protocol in server mode, `dolt sql --data-dir` in embedded mode. The JSON functions and the
  schema table live there, and the same SQL runs in both modes.

## Build and test

Pure Go, no CGO:

```bash
CGO_ENABLED=0 go build -o bdx ./...   # single static binary
go test ./...
go vet ./...
```

Dependencies:

- `github.com/go-sql-driver/mysql` — maintained MySQL driver (v1.11.0).
- `github.com/santhosh-tekuri/jsonschema/v6` — maintained pure-Go JSON Schema validator
  (v6.0.3, drafts 4/6/7/2019-09/2020-12; format assertions enabled).

## Limitations

- Embedded mode requires the `dolt` CLI on `PATH`. Server mode does not.
- `query` is the small subset above, not SQL and not JMESPath.
- Wildcard extraction in Dolt 2.6 errors on empty arrays, so bdx implements `[*]` with
  `JSON_CONTAINS` instead of `JSON_EXTRACT(... '[*]' ...)`.
- Thread rendering applies to arrays of objects with `id` and at least one `reply_to`/`parent`;
  other arrays print as JSON.
- Generated ids assume a trailing numeric suffix (`m1`, `m2`, ...); arrays whose ids do not match
  fall back to `m<len+1>` and then bump until unique.
- One `bdx_schemas` table per beads database; the table name is fixed.