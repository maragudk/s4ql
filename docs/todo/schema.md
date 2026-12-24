# The schema

**Agreed** with Markus on 2026-12-23, none built. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md). All four change a storage format, and formats still break freely (see [AGENTS.md](../../AGENTS.md)).

## `unique` constraints

Built: "Yes, build unique". 22 of 24 applications.

- `unique` on a column, `unique (a, b)` in a table, and `create unique index`.
- A duplicate gives SQLite's error, also between concurrent writers.
- `on conflict (col)` of an upsert can target them.

The design study is [unique-2026-12-23.md](../research/unique-2026-12-23.md). It corrected two assumptions:

- Enforcement needs no new conflict check at commit: there is one writer, and the manifest swap is checked against its parent, so a check inside the write transaction is safe.
- Keys of several columns need no new key encoding: the format and the core already support them, and only the engine and the statement pass change.

Order: keys of several columns first (built on the branch `composite-keys`, in verification), then `unique` as a flag on an index.

**Agreed** with Markus on 2026-12-24:

- A multi-row `update` of a unique column follows s4ql's written order of rows and gives SQLite's error for that order. So it can fail where SQLite's plan would have succeeded, and the reverse. The stored data never differs.
- Uniqueness is not checked at the end of the statement.

Markus on 2026-12-24, asked what replay does with a log whose commit holds a duplicate: "How would it get into the log in the first place? Let's not build features around handling that while we're still building heavily. Maybe once everything is more stable." So nothing is built for that case. What stays is what correct operation needs:

- Replay applies a commit's deletes before its upserts and tracks displaced rows, so that valid commits are never refused. In the study's model, today's method refused 53% of valid commits and accepted 57% of invalid ones once unique columns exist.
- The cache has real unique indexes, so SQLite itself errors if a duplicate ever arrived.

The cache layout's version rises, so existing caches are refused and rebuilt from the log once. Logs written before still read.

The spec is silent on constraints. The lead proposes wording to Markus once the behaviour is built and measured.

## Primary keys of several columns

Built. 15 of 24.

- `primary key (a, b)` and `on conflict (a, b)`.
- Equality on all columns finds one row. Equality on a leading part gives a range in key order.
- Lookups in a join on several columns.

Designed together with `unique`, so that both use one key encoding, in the same study.

## `alter table ... add column`

Built. Every other `alter table` form stays refused, with a message that names the rewrite. 18 of 24.

- Existing rows read the new column as its default.

The design study is [add-column-2026-12-23.md](../research/add-column-2026-12-23.md).

**Agreed** with Markus on 2026-12-24, after the study's table of what other engines do:

- A commit records only the schema change (`AddColumn`: table, column, type, `not null`, constant default), no rows.
- Existing rows take the default by implication, without any commit listing their values. That default is a constant fixed when the column is added and can never change.
- The live transaction and replay both run SQLite's own `alter table ... add column` on the cache. Replay computes nothing.
- No schema versions, column ids, or intermediate states.
- An older s4ql refuses a log from its first `add column` on.

Decided by the lead: a transaction that empties a table and then adds a `not null` column without a default, or one with an expression default, is refused with the rewrite. The commit records the column before the deletes, so its replay would meet rows.

Being built on the branch `add-column`, started 2026-12-24.

## Foreign keys

Enforced always, as SQLite does with `pragma foreign_keys = on`, never accepted and ignored. 15 of 24, 13 with `on delete cascade`.

- Built after `unique` and keys of several columns, since a parent key must be a primary key or unique.
- A design study comes at that point.
- Until then `references` stays refused, and its message names the rewrite.
