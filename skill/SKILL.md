---
name: bdx
description: "Use when a bead needs JSON-Schema-defined metadata through bdx: defining or updating a bead-metadata schema, setting/reading/unsetting typed properties, keeping a discussion thread on a bead with replies, querying metadata across beads, or validating bead metadata. Trigger signals: \"bdx metadata\", \"beads JSON Schema metadata\", \"schema-driven CLI\", \"discussion thread on a bead\", \"bdx schema\", \"bdx append\". Do NOT use for ordinary bead fields (title, status, priority, assignee, labels, dependencies) — use bd directly; do not use for a separate discussion tool (bdisc was cancelled); do not hand-write bead metadata with SQL."
---

# bdx — schema-defined metadata for beads

`bdx` adds **JSON-Schema-defined metadata** to beads (`bd`). It has no database of its own: schemas
live in the beads Dolt database (`bdx_schemas`) and metadata hangs off each bead under one top-level
metadata key, `bdx`.

**The stored schema is the CLI definition.** Property names, `title`, `description`, `type`, `enum`,
`format`, `default` and constraints drive bdx's validation, its value handling and its help text.
There are no hardcoded property names: change the schema and `bdx --help`, `bdx set --help`,
`bdx append --help`, `bdx properties` and `bdx describe` change with it. Property descriptions are
the help text — write them for the lane that will use the schema.

## Data model

- `metadata.bdx` is a **map of named schemas**: `{"bdx":{"threads":{...},"fleet":{...}}}`.
- `bdx_schemas` holds **one row per schema name**, versioned independently.
- A bead keeps every other metadata key. A write to `threads` never drops `fleet`, and vice versa.
- Writes are read-modify-write through `bd update --metadata`: read the whole `bdx` map, change one
  schema's sub-object, write the full map back. **Never write bead metadata with raw SQL** — that
  bypasses bd's provenance. (`bdx` does this for you; use the commands.)

## Install

```bash
bdx install
bdx install --json
```

Reports **mode** (`server` or `embedded`), database, address or data dir, whether `bdx_schemas` was
`created` or `already existed`, and the installed schemas. It is idempotent.

- **Server mode** verifies the MySQL connection first and uses the host/port/database reported by
  `bd dolt show --json`; `--database`, `--host`, `--port` override them.
- **Embedded mode** shells out to `dolt sql --data-dir <reported data dir>`. The `dolt` CLI must be
  on `PATH`; `--host`/`--port` are rejected because there is no endpoint.

Example report:

```
mode:        server
database:    swarm
address:     127.0.0.1:3307
bdx_schemas: already existed
schemas:     fleet v3, threads v2
```

## See what exists (schema-driven help)

```bash
bdx schema list                 # names + versions + titles
bdx schema list --json
bdx schema get --name threads   # full schema as pretty JSON (stdout; version on stderr)
bdx properties                  # all schemas, every property with title/description/type
bdx properties --schema threads
bdx describe messages --schema threads
bdx --help
bdx set --help
bdx append --help               # lists item flags derived from each items schema
```

`bdx describe` prints title, description, type, `required`, and constraints (`enum`, `format`,
`default`, bounds, and for arrays the item fields and required item fields).

## Set a schema

`bdx schema set <file> [--name <name>]` validates the document as a JSON Schema, then inserts a row
or bumps the named row's version. `--name` defaults to `bdx`; `-` reads stdin. Missing descriptions
(or titles) produce a warning naming the properties, and **do not** block the write.

```bash
bdx schema set /tmp/fleet.json --name fleet
bdx schema set /tmp/threads.json --name threads
bdx schema list
```

A minimal fleet schema looks like this (`/tmp/fleet.json`):

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "title": "Fleet properties",
  "description": "General bead properties used by the fleet.",
  "type": "object",
  "required": ["due_date"],
  "properties": {
    "due_date": {
      "type": "string", "format": "date",
      "title": "Due date", "description": "When the bead is due (YYYY-MM-DD)."
    },
    "status_class": {
      "type": "string", "enum": ["active", "blocked", "waiting", "done"],
      "title": "Status class", "description": "Coarse status used by boards and queries."
    }
  }
}
```

To **add a property**, edit the schema file and re-run `bdx schema set` (it bumps the version); then
set the new property on beads. Do not edit `bdx_schemas` by hand.

**Naming recommendation (not enforced):** name general bead properties `fleet` and pass
`--schema fleet` explicitly. A schema literally named `bdx` would put its data at
`metadata.bdx.bdx` — legal, but easy to misread.

## `--schema` selection

Every data command takes `--schema <name>`:

```bash
bdx set     <bead> <property> <value>          --schema fleet
bdx unset   <bead> <property>                  --schema fleet
bdx get     <bead> [property]                  --schema fleet
bdx append  <bead> <property> ...              --schema threads
bdx remove  <bead> <property> <item-id>        --schema threads
bdx describe <property>                        --schema threads
bdx properties                                 --schema threads
bdx validate [bead]                            --schema threads
```

- `--schema` wins; an unknown name errors with the installed names.
- With no flag, a schema **actually named `bdx`** is used if it exists.
- Otherwise `--schema` is required and the error lists the names:

  ```
  bdx: --schema is required: no schema named "bdx" is installed (available: fleet, threads)
  ```

Unscoped reads span all schemas, grouped by name: `bdx get <bead>` with no property, `bdx properties`
with no `--schema`, and `bdx validate` with no `--schema` (each schema's data against its own
document, reported per schema). `bdx query` accepts schema-qualified paths.

## Set, read, unset

```bash
bdx set swarm-abc due_date 2026-12-22 --schema fleet
bdx set swarm-abc status_class blocked --schema fleet
bdx get swarm-abc --schema fleet
bdx get swarm-abc due_date --schema fleet
bdx get swarm-abc                      # grouped across every schema
bdx unset swarm-abc status_class --schema fleet
```

Values are parsed as JSON first (`42` is a number, `true` a boolean, `["a"]` an array, `{"a":1}` an
object), falling back to a plain string. `set` validates **one property** against that property's
piece of the schema — type, `enum`, `format`, constraints — and deliberately does **not** enforce
the schema's `required` list, so properties can be set one at a time. A rejected value exits 3 and
leaves the bead unchanged.

## Discussion thread on a bead

A thread is **just an array property** whose items carry `id` and name another item through
`reply_to` (or `parent`). Nothing about threading is special-cased in storage. Example items schema:
`id`, `author`, `body`, `reply_to`, `created_at` with `required: [id, author, body, created_at]`.

```bash
# Start a thread (flags from the items schema)
bdx append swarm-abc messages --author bitnom --body "Opening message." --schema threads

# Reply (reply_to must already exist in the array)
bdx append swarm-abc messages --author alice --body "A reply." --reply-to m1 --schema threads

# Same thing with a JSON item
bdx append swarm-abc messages '{"author":"bob","body":"JSON form.","reply_to":"m2"}' --schema threads

# Read it as an indented nested thread
bdx get swarm-abc messages --schema threads
bdx get swarm-abc messages --schema threads --json   # raw for scripting
```

Rendered output:

```
m1  bitnom  2026-11-30T03:43:04Z
    Skill smoke: opening message.
  m2  alice  2026-11-30T03:43:05Z  reply to m1
      Skill smoke: reply.
```

Auto-filled when the items schema declares them and you did not supply them: `id` (next in sequence:
`m4` after `m1`–`m3`, `m1` for an empty array, same prefix and zero-padding), `created_at` (now,
RFC 3339 UTC), and any schema `default`. A `reply_to`/`parent` naming an id that is not in the array
is rejected, naming the missing id:

```
bdx: reply_to "m9" does not exist in this array (existing ids: m1, m2)
```

Edit and delete one item:

```bash
bdx set swarm-abc 'messages[m1]' body "edited opening" --schema threads
bdx set swarm-abc resolved false --schema threads          # resolve the thread
bdx remove swarm-abc messages m2 --schema threads
```

A missing item id is an error naming the id, never a silent no-op. Thread rendering applies only to
arrays of objects carrying `id` and at least one `reply_to`/`parent`; after all replies are removed,
the remaining array prints as JSON.

## Query across beads

```bash
bdx query 'threads.messages[*].author = "bitnom"'
bdx query 'threads.resolved = false'
bdx query 'threads.messages[*].author = "alice" AND threads.resolved = false'
bdx query 'fleet.status_class = "blocked" AND threads.resolved = false'
bdx query 'fleet.due_date < "2026-12-01"'
bdx query 'fleet.tags CONTAINS "go"'
bdx query 'threads.messages CONTAINS {"reply_to":"m2"}'
bdx query 'threads.resolved = false' --json
bdx query --sql 'threads.resolved = false'     # print the generated SQL
```

Supported subset: `=` `!=` `<` `<=` `>` `>=`, `CONTAINS`, `IS NULL` / `IS NOT NULL` / `IS PRESENT` /
`IS NOT PRESENT`, `AND` / `OR` / `NOT`, parentheses; paths are
`[schema.]property[.field][index][[*]]`. Indexes are 0-based. `[*]` supports only `=`/`!=` and is
implemented with `JSON_CONTAINS`. `IS NULL` means absent (a JSON null is a value). `LIKE`, regex and
arithmetic are rejected with a column-numbered error. Unqualified paths use `bdx` if installed, else
the only installed schema, else the query is rejected with the names.

## Validate

```bash
bdx validate                    # every schema, every bead with a bdx key
bdx validate swarm-abc          # one bead, every schema
bdx validate swarm-abc --schema threads
```

Validation enforces the **full** object, including `required`. Exit code 3 when violations are found.

```
schema "fleet" (version 2)
  swarm-jqe: 2 violation(s)
    - missing property 'due_date'
    - at '/queue_position': got string, want integer
```

## Exit codes

| code | meaning |
|------|---------|
| 0 | success |
| 1 | runtime failure (bd/dolt/SQL/IO, missing bead or item) |
| 2 | usage, unknown flag, schema selection, query syntax |
| 3 | validation failure |

## Do not

- Write bead metadata with raw SQL. Use `bdx` (which uses `bd update --metadata`), or `bd` itself.
- Guess property names. Read `bdx properties`, `bdx describe <property>`, or the help text first.
- Assume `bdx` is the default schema. If no schema named `bdx` exists, pass `--schema`.
- Use bdx for ordinary bead fields (title, status, priority, assignee, labels, dependencies) — bd
  handles those directly.
- Reintroduce `bdisc`. Discussion threads are a schema plus the array commands above; nothing else.

## Quick reference

| Task | Command |
|------|---------|
| Create the schema table | `bdx install` |
| Store/update a schema | `bdx schema set <file> --name <name>` |
| Show one schema | `bdx schema get --name <name>` |
| List schemas | `bdx schema list` |
| Discover properties | `bdx properties [--schema <name>]` |
| Explain a property | `bdx describe <property> [--schema <name>]` |
| Set one property | `bdx set <bead> <property> <value> --schema <name>` |
| Edit one thread item field | `bdx set <bead> '<property>[<id>]' <field> <value> --schema <name>` |
| Read a bead | `bdx get <bead> [property] [--schema <name>] [--json]` |
| Remove a property | `bdx unset <bead> <property> --schema <name>` |
| Append an array item / reply | `bdx append <bead> <property> [json] [--field value ...] --schema <name>` |
| Remove an array item | `bdx remove <bead> <property> <item-id> --schema <name>` |
| Query across beads | `bdx query '<expression>' [--json] [--sql]` |
| Validate | `bdx validate [bead] [--schema <name>]` |
