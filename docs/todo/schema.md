# The schema

**Agreed** with Markus on 2026-12-23. Primary keys of several columns and `alter table ... add column` are built, and the others are not. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md). The others change a storage format, and formats still break freely (see [AGENTS.md](../../AGENTS.md)).

## `unique` constraints

Being built on the branch `unique`: "Yes, build unique". 22 of 24 applications.

- `unique` on a column, `unique (a, b)` in a table, and `create unique index`.
- A duplicate gives SQLite's error, also between concurrent writers.
- `on conflict (col)` of an upsert can target them.

The design study is [unique-2026-12-23.md](../research/unique-2026-12-23.md). It corrected two assumptions:

- Enforcement needs no new conflict check at commit: there is one writer, and the manifest swap is checked against its parent, so a check inside the write transaction is safe.
- Keys of several columns need no new key encoding: the format and the core already support them, and only the engine and the statement pass change.

Order: keys of several columns first (built in #390), then `unique` as a flag on an index.

**Agreed** with Markus on 2026-12-24:

- A multi-row `update` of a unique column follows s4ql's written order of rows and gives SQLite's error for that order. So it can fail where SQLite's plan would have succeeded, and the reverse. The stored data never differs.
- Uniqueness is not checked at the end of the statement.

Markus on 2026-12-24, asked what replay does with a log whose commit holds a duplicate: "How would it get into the log in the first place? Let's not build features around handling that while we're still building heavily. Maybe once everything is more stable." So nothing is built for that case. What stays is what correct operation needs:

- Replay applies a commit's deletes before its upserts and tracks displaced rows, so that valid commits are never refused. In the study's model, today's method refused 53% of valid commits and accepted 57% of invalid ones once unique columns exist.
- The cache has real unique indexes, so SQLite itself errors if a duplicate ever arrived.

The cache layout's version rises, so existing caches are refused and rebuilt from the log once. Logs written before still read.

The spec is silent on constraints. The lead proposes wording to Markus once the behaviour is built and measured.

## Primary keys of several columns

Built on 2026-12-24 in #390. 15 of 24. What runs is in [the roadmap](../roadmap.md#schema), and the design in [the study](../research/unique-2026-12-23.md). No storage format changed: the commit format, the core, and the cache already held keys of several columns, and SQLite orders them, so there is no encoding of keys.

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

Built on 2026-12-24. 18 of 24. What runs is in [the roadmap](../roadmap.md#schema). Every other `alter table` form stays refused, with a message that names the rewrite.

The design study is [add-column-2026-12-23.md](../research/add-column-2026-12-23.md).

**Agreed** with Markus on 2026-12-24, after the study's table of what other engines do:

- A commit records only the schema change (`AddColumn`: table, column, type, `not null`, constant default), no rows.
- Existing rows take the default by implication, without any commit listing their values. That default is a constant fixed when the column is added and can never change.
- The live transaction and replay both run SQLite's own `alter table ... add column` on the cache. Replay computes nothing.
- No schema versions, column ids, or intermediate states.
- An older s4ql refuses a log from its first `add column` on.

Decided by the lead: a transaction that empties a table and then adds a `not null` column without a default, or one with an expression default, is refused with the rewrite. The commit records the column before the deletes, so its replay would meet rows.

### Decisions of the builder of add column

- **The change is `AddColumn`, member 7 of the change of a commit object,** and the version of the format stayed. An s4ql from before it refuses the log at the first commit object that has one, with the error for a newer version. The version of the cache stayed too, since its layout did. In a commit it comes before the deletes and the upserts of its table, and created indexes come last.
- **SQLite writes the text of the cache's table.** The core writes the column into the statement as it writes the columns of a new table, so the text is the one that a table created with the column has. The core checks that after each `add column`, and a cache that says otherwise is refused at the next open. In a table with a `primary key (a, b)`, SQLite puts the column before the key.
- **The core refuses the emptied table, and not only the engine.** It tells a table that the transaction emptied from one that never had a row by the rows of the state that the transaction began from. A table that the same transaction dropped and created again has none of them, so it takes any column. A roll back to a savepoint puts the answer back.
- **A default that makes a row of the same transaction too large is refused** with SQLite's `string or blob too big`. The commit lists such a row with the value of the new column, and its replay could not write it. A row of an earlier commit keeps its bytes, and the column adds none.
- **An expression default on a table without rows is stored as an expression,** as `create table` stores it. Each later row computes it, and the commit lists the value, so the replay reads no clock and draws nothing.
- **SQLite's order of errors is kept:** the table, too many columns, the name, a default that is not constant, `primary key`, a read-only transaction, and then the two errors of a table with rows. The last two come when the statement runs, and the others when it is planned.
- **`unique` is refused with a rewrite that runs:** the column without `unique`, without `not null`, and without a default, which would give each older row the same value, and before each write a `select` for another row with the value, in one transaction. It is `create unique index` once that exists. SQLite refuses `unique` here too.
- **A comment that ends the column is refused,** as in `alter table t add c int -- why`. SQLite copies the text up to the end of the statement into the table, so the comment swallows the rest of the text, and SQLite gives `error in table t after add column: incomplete input`. After a semicolon the comment runs.
- **The rewrites of the other forms read the rows and insert them again,** since s4ql has no `insert into ... select`. `rename to` needs no change of the rows. `TestEngine_alterRewrites` runs each and compares the table with the one that SQLite's own form gives.
- **Telemetry:** the event of the statement has `add_column` as its kind, and its table, and no attribute came with it. The statement changes no row, and its time and its error say what an operator needs.
- **The checks have a model and a twin.** SQLite pads the older rows on both sides of a comparison, so a wrong default would agree with itself. `stmttest.RuleOfAdd` says in Go what a statement gives and what the older rows hold. The oracle also holds a second database, whose tables are created with every column from the start and filled again, and each statement must give the same on both.

### Known differences from SQLite of add column

- `delete from t` and then `alter table t add c int not null` in one transaction is refused, as is a default that is an expression, such as `default (unixepoch())` or `default current_timestamp`. SQLite takes both, since the table is empty.
- `insert into t values (1, <a text of 900 bytes>)` and then `alter table t add c text default '<200 bytes>'` in one transaction, under a length limit of 1,000, gives `string or blob too big`. SQLite takes it.
- Under a lowered length limit, `alter table t add c text default '<n bytes>'` gives SQLite's `string or blob too big` where the text of the column alone is too long. Where the text of the table with the column is, or a few bytes decide, or the default is longer than the limit, it is refused as not supported. A text at the limit, by the few bytes that SQLite's allocator leaves free, also gives `string or blob too big` where SQLite takes it, as three lengths do under a limit of 1,397 and none under 1,000. SQLite keeps the text of the table as it was written, with its comments, which s4ql does not have, so a table created with a long comment, or a column added with one, as in `alter table t add c int /* <640 bytes> */` on a table of 380 bytes under a limit of 1,000, can fit in s4ql and be too long in SQLite.
- A row of an earlier commit can be longer than a lowered length limit with the default of an added column, and SQLite then fails the statements that copy it: with a row of 700 bytes under a limit of 1,000, after `alter table t add c text default '<400 bytes>'`, `create index i on t (a, c)` and `select k from t order by c, a` give `string or blob too big`, and s4ql runs them. Under the default limit that takes a row of a gigabyte.
- `alter table nosuch add c int x` gives `near "x": syntax error`, where SQLite gives `no such table: nosuch`, and likewise for a column that exists and for a default that is not constant: the [gap of a syntax error](sql-front-end.md) that every statement has.
- `alter table t add c int default (?)` without an argument gives the driver's wrong number of arguments, as `create table` does. SQLite gives `default value of column [c] is not constant`, and so does s4ql with the argument.
- The forms that `create table` refuses in a column are refused here, with the same messages: `check`, `references`, `collate`, `constraint nn not null`, `null`, `not null on conflict`, generated columns, and types other than the five.

### A failed read of the check that SQLite makes

SQLite checks a strict table with `pragma quick_check` after it adds a column, and does not report a read of the cache that fails there. The instance stops for it, in the transaction and at replay, since the binding records failures of the disk below SQLite: see [storage-core-tests.md](storage-core-tests.md#a-failure-of-the-disk-that-sqlite-does-not-report-2026-12-24).

### Open for add column

- An older s4ql that opens a cache in which the column is already added serves from it, since it does not read that commit object again. It refuses the log only when it builds a cache. A new version of the cache closes this, and has every instance delete its cache by hand; the piece of work `unique` raises that version anyway.
- `unique` on an added column names `create unique index` once that runs.
- Mutation testing of the new code, in the workflow in CI.

## Foreign keys

Enforced always, as SQLite does with `pragma foreign_keys = on`, never accepted and ignored. 15 of 24, 13 with `on delete cascade`.

- Built after `unique` and keys of several columns, since a parent key must be a primary key or unique.
- A design study comes at that point.
- Until then `references` stays refused, and its message names the rewrite.
