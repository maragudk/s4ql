# Diary: Reading the schema through `sqlite_master`

Applications and migration tools ask the database which tables and indexes it has. No rewrite of such a statement existed. Markus decided on 2026-12-25 that s4ql answers reads of `sqlite_master`, read only, without its `sql` column, and with no pragma.

## Step 1: The table, its refusals, and its checks

**Author:** schema-read builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-schema-read/brief.md` and carry it out.

**Interpretation:** Let a `select` read `sqlite_master` as a table with the columns `type`, `name`, and `tbl_name`, with exactly SQLite's rows for the same schema, in a transaction and on another instance too. Refuse `sql`, `rootpage`, `*`, writes, the other names of the table, and every schema pragma, each with the statement to write where one exists. Check it with hand-written tests, a search against SQLite, a profile `schema` in slot 48, planted bugs, and the bootstrap statements of goose, golang-migrate, and dbmate.

**Inferred intent:** 75 statements in 11 of 24 applications ask whether a table or an index exists. One supported form that is exactly SQLite's answers most of them without a second way to say the same.

### What I did

I made `sqlite_master` a table of the engine in `/internal/engine/schema.go`: three text columns, the key `name`, and an index on `type` and on `tbl_name`. Its rows come from `core.ReadTx.Objects` and `core.Tx.Objects`, which read SQLite's own list of the cache's objects and leave out the cache's own table. The planner, the joins, the bodies, and the rule of `limit` then work without a line of their own. The statement pass takes the name in a FROM and refuses the columns `sql` and `rootpage`, `*`, the other names of the table, and the schema pragmas (`/internal/sql/stmt/schema.go`). Each message has the select to write, with the argument of the pragma in it.

The checks are hand tests against SQLite in `/internal/engine/schema_test.go`, the profile `schema` in slot 48 with its sequence in `/internal/sql/stmt/stmttest/schemas.go`, eleven planted bugs, and a wrapper that compares the whole table with SQLite after each change of the schema in every profile of both differential tests and of the driver check.

### Why

Reading SQLite's own list keeps one source of truth. The names of the automatic indexes come from SQLite itself, so no code of ours has to know that the primary key of a table without a rowid takes a number and is not listed.

### What worked

Describing the table to the engine as an ordinary table, and to the models of the generated checks in the same way (`SchemaColumns`, `SchemaIndexes`), meant that no model had to be written. The models of joins, bodies, compounds, and DISTINCT judge the reads.

### What didn't work

- The full `TestDifferential` failed in ten sequences of other profiles, such as `upserts-368`, with a message whose two lists were the same. The wrapper sorted the rows by the quoted text of the name, where `"\""` comes after `"MATERIALIZED"`, and the engine by its bytes. `byName` now unquotes the name. The profile `schema` alone had not shown it.
- The bug `schemaNameFolded`, which looked a name up without its case, was found by no seed, because the condition on the name is tested again on the row. `schemaBoundOpen` and `schemaOrderFirst` took its place.
- `schemaStale` was found by 1 of 100 seeds of the default environment. In `turns`, where the lease changes hands, 10 of 19 found it.
- The plan check of the core failed on the new fuzz seeds with `no such table: "sqlite_master"`: a scan of a table that the engine computes has no plan in the cache. `pair.checkPlan` leaves it out.
- `gofmt -w` after an unaligned insert reformatted the whole map `plantable`. I reverted it and gave the new entries a block of their own.

### What I learned

- SQLite numbers the automatic indexes over all constraints of the table, also over the one that it does not list, so `sqlite_autoindex_t_1` can be missing where `sqlite_autoindex_t_2` is there.
- `tbl_name` keeps the spelling of the `create table`, whatever the `create index` wrote.
- A common table expression named `sqlite_master` hides the table in SQLite.

### What was tricky

A bare `sql` can be a column of another table of the select, and the statement pass does not know the columns. It is refused with the advice to write the name of that table before it, which SQLite takes as well.

### What warrants review

`checkSchemaColumns` in `/internal/sql/stmt/schema.go`, which walks a select and has to pass over bodies, a hidden name, and EXISTS. `scanSchema` in `/internal/engine/schema.go`, which filters and sorts in Go what SQLite does for other tables: `TestScanSchema` pins its bounds and orders.

### Future work

Whether a table has a column cannot be asked. The measured cost of "no pragma" is in `/docs/todo/schema.md`.
