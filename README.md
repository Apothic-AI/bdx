# bdx — BD extended

A Go CLI that extends beads (`bd`) with JSON-Schema-defined metadata.

- Define a schema for bead metadata (`bdx schema set`), print it (`bdx schema get`).
- Set, get, and delete individual BDX properties on a bead (`bdx set`, `bdx get`, `bdx unset`) — validated against the stored schema, one property at a time, without re-entering the whole record.
- Query metadata across all beads (`bdx query`) and validate it (`bdx validate`).

BDX data lives under its own `bdx` key in a bead's metadata, alongside any other metadata.

Schemas live in the beads Dolt database (`bdx_schemas` table). Reads go straight to the Dolt server; bead writes go through `bd` so they stay in beads' provenance.
