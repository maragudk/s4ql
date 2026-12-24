# The schema

**Agreed** with Markus on 2026-12-23. Primary keys of several columns are built, and the others are not. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md). The others change a storage format, and formats still break freely (see [AGENTS.md](../../AGENTS.md)).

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

Built on 2026-12-24. 15 of 24. What runs is in [the roadmap](../roadmap.md#schema), and the design in [the study](../research/unique-2026-12-23.md). No storage format changed: the commit format, the core, and the cache already held keys of several columns, and SQLite orders them, so there is no encoding of keys.

### Decisions of the builder

- **The key is a list of column positions in the order of the key**, in the plan, the access, the update, and the upsert. A conflict target matches the key as a set of names (`sameColumns` in `internal/engine/upsert.go`), and a row is found by its values at a list of positions (`valuesAt`). `unique (a, b)` can use both.
- **`primary key (a)` after the columns declares the same table as `a int primary key`.** `if not exists` and the replay cannot tell them apart.
- **`desc` is refused**, as the study recommends: `order by` with `desc` on every column reads the key backward without a sort, and an index serves an order of mixed directions. `asc`, `constraint pk`, `on conflict`, a column named twice, `collate binary`, and a column in parentheses or in single quotes change nothing that a statement cannot say otherwise, and are refused with the rewrite. For `on conflict` the rewrite is that of the action, as for `insert or`. It holds for an `insert`: SQLite also skips or replaces a row for an `update` that gives a row the key of another, and s4ql has no such form. `collate nocase` is written with `lower(?)` for every value of the column, in `values`, in `set`, and in a comparison, and the text as written in another column.
- **A key of more than 250 columns is refused.** The cache finds a row by one condition per column, and SQLite limits the depth of an expression to 1,000.
- **The refusal of a second `primary key`** says to write one after the columns, since that is what `a int primary key, b int primary key` usually means.
- **A join looks up its inner table by the first columns of a key.** A join on another column alone is refused as before, with the advice to create an index on it.
- **A `limit` needs every column of the key in the `order by`,** also one that the `where` pins, by the rule of one column. Where the `order by` holds some of them, the message names those that it lacks. A column that an alias of the select list hides has the name of its table before it.
- **`in` on a column of the key stays a filter,** by [the rule of `in`](in-list.md). So does an equality on a later column of the key without one on those before it.
- **A row value, `(a, b) = (1, 2)`, `(a, b) > (1, 2)`, or `(a, b) in (...)`, stays refused,** and its message names the rewrites: `a = 1 and b = 2`, such pairs with `or` in parentheses for `in`, and `a >= 1 and (a > 1 or b > 2)`, the usual condition of a page of rows by such a key, which reads the key from `a = 1` on.
- **The error of a key that exists** names the columns in the order of the key, as SQLite's does: `UNIQUE constraint failed: t.b, t.a`. `NOT NULL` fails for the first column in the order of the table, as for other columns.
- **A column of the key takes an expression in `values`,** as any column does. The insert computes the whole row before it looks for the key, so rows of one statement whose computed keys are the same meet each other, and `on conflict` and `excluded` see the computed values. The profile `keys` draws no expression in `values`: `TestEngine_computedKeyOfSeveralColumns` holds them, and `TestEngine_returningWithKeyOfSeveralColumns` the expressions of `returning`, which see the new key of an updated row and the old one of a deleted row.
- **No attribute of telemetry came with it.** `statement.access` is `primary_key` for one row and for a part of the key, as `index` is for any part of an index, and `statement.rows_read` says how much of the key was read. A test holds both for a key of several columns.

### Known differences from SQLite

- `create table t (a int, b int, primary key (a, b, a)) strict, without rowid` is refused. SQLite leaves the second `a` out.
- `insert into t values (1, 1, 1) on conflict (a, b, n) do update set n = 2` is refused as `assignment to a column of the conflict target`, where SQLite gives `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`: the pass refuses before the engine knows the key, as with a key of one column.

### Open

- Lookups by the elements of an `in` on the last column of the key, which is the [open question of `in`](in-list.md).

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
