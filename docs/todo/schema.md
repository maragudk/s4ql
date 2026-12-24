# The schema

**Agreed** with Markus on 2026-12-23, none built. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md). All four change a storage format, and formats still break freely (see [AGENTS.md](../../AGENTS.md)).

## `unique` constraints

Built: "Yes, build unique". 22 of 24 applications.

- `unique` on a column, `unique (a, b)` in a table, and `create unique index`.
- A duplicate gives SQLite's error, also between concurrent writers.
- `on conflict (col)` of an upsert can target them.

A design study comes first, `docs/research/unique-2026-12-23.md`, being written. The design goes to Markus before a builder starts.

## Primary keys of several columns

Built. 15 of 24.

- `primary key (a, b)` and `on conflict (a, b)`.
- Equality on all columns finds one row. Equality on a leading part gives a range in key order.
- Lookups in a join on several columns.

Designed together with `unique`, so that both use one key encoding, in the same study.

## `alter table ... add column`

Built. Every other `alter table` form stays refused, with a message that names the rewrite. 18 of 24.

- Existing rows read the new column as its default.

A design study comes first, `docs/research/add-column-2026-12-23.md`, being written.

## Foreign keys

Enforced always, as SQLite does with `pragma foreign_keys = on`, never accepted and ignored. 15 of 24, 13 with `on delete cascade`.

- Built after `unique` and keys of several columns, since a parent key must be a primary key or unique.
- A design study comes at that point.
- Until then `references` stays refused, and its message names the rewrite.
