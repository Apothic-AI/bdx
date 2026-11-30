# bdx decisions

Short records of why this code looks the way it does. Each entry: the problem, the change, why this
approach (and what was rejected), what it was tested against, and what breaks if it is reverted.

## 2026-11-30 — JSON Schema library: santhosh-tekuri/jsonschema/v6

**Problem.** bdx must validate schemas themselves, validate single property values against a piece
of a schema, and validate a whole object including `required`.

**Change.** Use `github.com/santhosh-tekuri/jsonschema/v6` v6.0.3 (pure Go, no CGO).

**Why.** It is actively maintained (v6.0.3, 2026-06), supports drafts 4/6/7/2019-09/2020-12, and
can compile a **JSON Pointer fragment** of a document (`Compile("bdx:///schema.json#/properties/x")`)
while keeping internal `$ref`s resolvable against the whole document. That is exactly what
per-property and per-item validation need, without constructing a synthetic wrapper object (which
would drag in the enclosing `required` list). `xeipuuv/gojsonschema` is unmaintained (last release
2019) and `qri-io/jsonschema` has had little activity; maintenance status mattered more than
feature count here.

**Tested against.** Unit tests cover type, `minimum`, `minLength`, `enum`, `format` (assertions are
enabled), missing `required`, and item-field validation; end-to-end runs cover accepted and rejected
values on the fleet server and in an embedded scratch repo.

**If reverted.** Per-property validation would either enforce `required` too early or need a
hand-written validator; both are worse and neither handles `$ref`.

## 2026-11-30 — Multi-schema data model under one `bdx` key

**Problem.** Several independent schemas (for example `threads` and `fleet`) must coexist on one
bead, change on different schedules, and be versioned independently.

**Change.** `metadata.bdx` is a map of schema name to that schema's data object. `bdx_schemas` holds
one row per name. Data commands take `--schema`; the default is `bdx` only when a schema named `bdx`
exists. Writes read the whole map, change one sub-object, and write the whole map back.

**Why.** One document per schema gives independent versions and independent writes; a single
document with `$defs`/`$ref` or nested object properties was explicitly rejected because the schemas
change on different schedules. Writing the whole map back is what preserves sibling schemas, and it
is required anyway because `bd update --metadata` replaces the named top-level key wholesale.

**Tested against.** Item 10 verification: append under `threads`, set under `fleet`, append again
under `threads`, show `fleet` data unchanged; grouped `bdx get`; per-schema `validate`; the
`--schema`-required error listing `fleet, threads`.

**If reverted.** Sibling schemas would be dropped on every write, or one schema would have to absorb
the others.

## 2026-11-30 — Bead writes only through `bd update --metadata`

**Problem.** bdx must write nested JSON metadata while keeping bd's provenance (revisions, events,
history) and every other metadata key.

**Change.** Every bead write is read-modify-write: `bd show --json` → modify the `bdx` map in Go →
`bd update <id> --metadata @file.json` with the full map.

**Why.** Raw SQL updates bypass bd's provenance, and `bd update --set-metadata key=value` stores a
string, not JSON. `bd update --metadata` merges at the top level but replaces the named key
wholesale, so the only correct use is to send the complete `bdx` map. The schema table is the
opposite: bd does not know `bdx_schemas`, so it is written directly (MySQL protocol in server mode,
`dolt sql --data-dir` in embedded mode).

**Tested against.** Every scratch-bead run shows a non-bdx key (`team`) surviving, and item 10 shows
a sibling schema surviving repeated writes.

**If reverted.** Either provenance is lost (raw SQL) or sibling data and other metadata keys are
dropped (partial writes).

**Known limit.** Read-modify-write is not a transaction; concurrent bdx writes to one bead can lose
one update. bd has no metadata compare-and-swap. Acceptable for single-actor CLI use; documented.

## 2026-11-30 — Read paths: `bd show` for single beads, SQL for bulk

**Problem.** Embedded mode has no MySQL endpoint, but bulk queries want the Dolt JSON functions.

**Change.** `set`/`unset`/`append`/`remove`/`get` and `validate <bead>` read the bead through
`bd show --json` in both modes. `query`, `validate` (all beads) and the help view use SQL: MySQL in
server mode, `dolt sql --data-dir` in embedded mode.

**Why.** The single-bead read is the authoritative read half of the read-modify-write, so it must be
the same data bd will write back; `bd show` abstracts the mode. Bulk reads need `JSON_EXTRACT`,
`JSON_CONTAINS` and `information_schema`, which is SQL in either mode; keeping one SQL path means the
same query semantics in server and embedded mode. `dolt sql --data-dir` was chosen over
`bd list --json` for bulk reads because `bd list` cannot push a JSON predicate down.

**Tested against.** Embedded end-to-end run (install, schema set/get, set, get, validate) and the
full thread flow, both in a `/tmp` scratch repo; server runs on `swarm`.

**If reverted.** Bulk queries would have to load every bead and filter in Go, which contradicts the
brief and is slower.

## 2026-11-30 — Query subset, and `[*]` implemented with JSON_CONTAINS

**Problem.** The query language must be small, documented, and able to filter array/nested fields.

**Change.** Equality/ordering on paths, `CONTAINS`, `IS NULL`/`IS PRESENT`, `AND`/`OR`/`NOT`,
parentheses, 0-based indexes, and a single `[*]` wildcard that supports only `=`/`!=`. Anything else
is a column-numbered error.

**Why.** Dolt 2.6 errors when a wildcard extraction is applied to an empty array
(`JSON_EXTRACT('{"a":[]}','$.a[*]')` fails), so `[*]` is translated to
`JSON_CONTAINS(metadata, candidate, '$.bdx.<schema>.<array>')`, which returns 0 for empty arrays and
does structural matching for object elements. Rejected: `JSON_TABLE` (its JSON column type returns
null in this Dolt build) and client-side filtering (defeats the purpose).

**Tested against.** `threads.messages[*].author = "alice"` returns exactly the alice bead and not the
carol bead; `threads.resolved = false`; combined queries; empty result; `LIKE` rejected with a clear
error.

**If reverted.** Wildcard queries would break on any bead holding an empty array.

## 2026-11-30 — Thread rendering is a view, not a data model

**Problem.** Discussion threads are wanted, but a second tool (`bdisc`) was cancelled.

**Change.** Threads are an array property whose items carry `id` and `reply_to`/`parent`. `bdx get`
detects exactly that shape and renders an indented thread; `append`, path-addressed `set` and
`remove` operate on items. Nothing about threading is stored differently.

**Why.** The schema is the feature. Hard-coding a thread type would have added a storage concept the
operator rejected; deriving it from `items` keeps every command generic.

**Tested against.** Item 9: three appends (flags and JSON forms), rejected `reply_to`, rendered
thread, body edit, remove, nested-field query, deletion.

**If reverted.** Threads would need bespoke storage and commands, which is the cancelled design.

## 2026-11-30 — No single-schema enforcement

**Problem.** The brief briefly parked "one schema per database", then withdrew it in favour of
multiple named schemas.

**Change.** No code enforces or guards a single schema. `bdx_schemas` is keyed by name and holds
several rows; the `bdx` name is only a default.

**Why.** The decision is multiple named schemas; enforcing one would contradict it and block the
corrected spec.

**Tested against.** Item 10 installs `threads` and `fleet` side by side.

**If reverted.** Nothing to revert: single-schema enforcement was never implemented, so nothing was
backed out.
