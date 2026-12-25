# Diary: Reading the schema through `sqlite_master`

Applications and migration tools ask the database which tables and indexes it has. No rewrite of such a statement existed. Markus decided on 2026-12-25 that s4ql answers reads of `sqlite_master`, read only, without its `sql` column, and with no pragma.

## Step 1: The table, its refusals, and its checks

**Author:** schema-read builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-schema-read/brief.md` and carry it out.

**Interpretation:** Let a `select` read `sqlite_master` as a table with the columns `type`, `name`, and `tbl_name`, with exactly SQLite's rows for the same schema, in a transaction and on another instance too. Refuse `sql`, `rootpage`, `*`, writes, the other names of the table, and every schema pragma, each with the statement to write where one exists. Check it with hand-written tests, a search against SQLite, a profile `schema` in slot 48, planted bugs, and the bootstrap statements of goose, golang-migrate, and dbmate.

**Inferred intent:** 75 statements in 11 of 24 applications ask whether a table or an index exists. One supported form that is exactly SQLite's answers most of them without a second way to say the same.
