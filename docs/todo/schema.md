# The schema

**Agreed** with Markus on 2026-12-23. Primary keys of several columns, `unique` constraints, `alter table ... add column`, `rename column`, and `rename to`, `alter table ... drop column`, and foreign keys are built, and so is reading the schema, agreed on 2026-12-25. The counts are of the 24 sampled applications in [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md). Formats still break freely (see [AGENTS.md](../../AGENTS.md)).

## `unique` constraints

Built on 2026-12-24: "Yes, build unique". 22 of 24 applications. What runs is in [the roadmap](../roadmap.md#schema), the design in [the study](../research/unique-2026-12-23.md), and how the engine does it in [its README](../../internal/engine/README.md#uniqueness). The cache's layout went from version 5 to 6, so a cache of before is refused and built again from the log. Logs of before still read.

**Agreed** with Markus on 2026-12-24:

- A multi-row `update` of a unique column follows s4ql's written order of rows and gives SQLite's error for that order. So it can fail where SQLite's plan would have succeeded, and the reverse. The stored data never differs.
- Uniqueness is not checked at the end of the statement.

Markus on 2026-12-24, asked what replay does with a log whose commit holds a duplicate: "How would it get into the log in the first place? Let's not build features around handling that while we're still building heavily. Maybe once everything is more stable." So nothing is built for that case. The cache has real unique indexes, so the replay stops with `the log is broken`, since a row that it took out is not written again.

The spec is silent on constraints. The lead proposes wording to Markus.

### Decisions of the builder

- **SQLite judges uniqueness, in the cache.** The table of the cache has the constraints of the statement, on their side of the primary key, and the unique indexes. So the error, its code, 1555 for the primary key and 2067 for the others, and which of several broken constraints gives it are SQLite's own.
- **The order in which SQLite checks the constraints is that of their indexes, the newest first,** after the target of `on conflict`, which comes before all others. The study says that the key stands where the text declares it. That does not hold for a primary key of one column of the type `integer`: SQLite makes its index last, so the key is checked first of the table's constraints, unless a `unique` on the column comes before it.
- **The commit format gets `unique` on `CreateIndex`, and on `CreateTable` the list of the constraints with the number of those before the primary key.** That number decides the order of the errors.
- **A commit writes the deletes of a table before its upserts,** and the replay takes a row out that is in the way of the values of another, which a later row of the same commit writes again. So a commit that exchanges unique values is replayed as any other.
- **An `update` that sets a unique column runs once, in the order of the rule,** where another `update` runs in the order of the key and is replayed only for its error.
- **The error of such an `update` says what to write where its own order made it fail:** `UNIQUE constraint failed: t.n; the UPDATE changes the row that has these values after this one; write two in one transaction: where no value is negative before or after, SET n = -1 - (n + 1) in place of SET n = n + 1, and then SET n = -1 - n WHERE n < 0; otherwise give each row values that no row has, and then each row its new values, by its key`. `Error.Message` of the driver holds SQLite's message alone. For values without an integer it says to give each row values that no row has, and then to write one `update` for each row. Where the values belong to a row that the `update` leaves alone or has changed already, or gives the same values, no order helps, and there is no advice. It does not look further: where that row in turn meets a row that the `update` leaves alone, the advice comes, and the two statements fail with the same constraint.
- **`do update` on a unique target may set the key,** which moves the row. Setting a column of the target stays refused.
- **`do update` without a target is refused.** SQLite takes it, and which row it changes then depends on the order in which the indexes were made.
- **A `unique` on the columns of the primary key, or of an earlier `unique`, is refused,** in the same order of the columns, since SQLite makes no index for it. In another order it is another index, and is taken.
- **`insert or ignore` names `on conflict do nothing` without a target,** and `replace` says to delete first a row that has other unique values of the new row, since both have to hold in a table with unique columns.
- **`drop index` of the index of a constraint** gives SQLite's `index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped`, for the name that SQLite gives it, `sqlite_autoindex_t_1`.
- **Two attributes of telemetry came with it:** `statement.index.unique` for a `create index`, and `statement.insert.conflict` for an `insert` with `on conflict`, the columns of its target. A write that fails for a unique value has the constraint in `error` and the code in `sqlite.extended_code` already.

### Known differences from SQLite

With `t (k int primary key, n int unique, v int)`, an index on `(v desc)`, and the rows `(1, 1, 1)` and `(2, 2, 2)`:

- `update t set n = n + 1 where v > 0` succeeds in s4ql, which reads the rows by the index on `v` and so changes the row of 2 first. SQLite's planner may read by the key, and then fails with `UNIQUE constraint failed: t.n`. With `n = n - 1` it is the reverse.
- `insert into t values (3, 1, 1) on conflict (n) do update set n = 5` is refused as `assignment to a column of the conflict target`, where SQLite moves the row.
- `select * from t order by n limit 1` is refused: `n` takes `null`, so two rows can tie. With `n int not null unique` it runs.

### Open

- **`distinct` over unique columns** still compares the rows, and a lookup that pins a unique index is a scan that ends after one row.
- Lookups by the elements of an `in` on a unique column, which is the [open question of `in`](in-list.md).

## Orders by a unique set

Built on 2026-12-25. An order that must tie no two rows, that of a `limit` or of the window of a `row_number()`, may hold the columns of a unique set in place of the primary key: those of one `unique` constraint or unique index of which no column takes `null`. The rule is in [the roadmap](../roadmap.md#slice-13-order-by-and-limit-on-select), and how the engine does it in [its README](../../internal/engine/README.md#the-order-under-a-limit).

### Decisions of the builder

- **One set must be whole.** Columns of two sets do not add up, and the first column of `unique (a, b)` is not enough. Each table of a join needs a key or a set of its own, and one table can bring its key where the other brings a set.
- **A body passes on what it shows.** `select e from (select e, v from t) order by e limit 2` runs if `e` is unique and `not null`, though the body hides the key. A set of which the body shows one column does not count.
- **The columns of `partition by` count,** as those of the key do.
- **An expression counts for no column,** also where it has the name of one: `select lower(e) as e, k from t order by e limit 2` orders by the expression, and is refused.
- **A `distinct` is asked for each column that its `order by` leaves out:** the order must hold the key or a unique set of the table that has the column.
- **The rule of groups and of a compound is unchanged:** every grouping term, and every column.
- **A refusal names the primary key first, then the first unique set that would do,** `add u.k, v.k to the ORDER BY of its window; u.email, which is unique and NOT NULL, does in place of u.k`, and says why a set that the order has is not enough: `; u.n is unique too, but several rows can have NULL there`. Of a set that the order has in part it names the rest, `; b, which with a is unique and NOT NULL, does in place of k`, since a column named twice is refused. Over a body it says `; e does in place of k` alone: a join in the body can repeat a unique value or fill it with `null`, and the order with `e` still ties nothing. Each names an order that runs. The refusal of a `distinct` says which columns to add, and that of a body that hides its key says to list the key; neither names another set.
- **The indexes are those of the transaction.** A `drop index` in a transaction makes the statement refused there, and `rollback` lets it run again. The index of a constraint cannot be dropped.
- **The event says which unique indexes the statement cannot lose,** in `statement.order.unique`, sorted, also where it reads by another index. So a query over the events finds what a `drop index` would break. An order that holds the primary key, two unique sets, or a `row_number()` needs no index, and neither does one of every column of a `distinct` body, also under a second `distinct`. A statement that is refused for something else names none.
- **No access path changed.** An index that delivers the order was read before, too.

### Known differences from SQLite

SQLite runs every one of these, and gives rows by its plan where they tie. With `t (k int primary key, e text not null unique, n int unique, a int not null, b int not null, unique (a, b))`:

- `select k from t order by n limit 2` is refused. Write `order by n, k`.
- `select k from t order by a limit 2` is refused. Write `order by a, b` or `order by a, k`.
- `select k from t where a = 1 order by b limit 2` is refused, though `a` is pinned and no two rows tie. Write `order by a, b`.
- `select k from t where n is not null order by n limit 2` is refused, though no `null` is left. Write `order by n, k`.
- `select y from (select e as x, e as y from t) order by y limit 2` is refused, as it is for the primary key: a body that shows a column twice passes on the first. Write `order by y, x`.
- `select distinct e, n from (select t.e, t.n, s.k as s from t join s on s.t = t.k) order by e limit 2` is refused, as it is for the primary key, though `e` decides `n`: for a body that is a join, each column counts as one of every table. Write `order by e, n`.

### Open

- **A `where` that pins or excludes.** `a = 1` beside `order by b`, and `n is not null` beside `order by n`, would make both orders total from the text alone.
- **A shorter sort.** `order by e, a` with a unique `e` that takes no `null` sorts, though the index on `e` gives the order, since the engine does not cut an order after a set that decides it.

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

Built on 2026-12-24. 18 of 24. What runs is in [the roadmap](../roadmap.md#schema). The forms other than this one, [`drop column`](#alter-table--drop-column), and [the renames](#alter-table--rename) stay refused, with a message that names the rewrite.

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
- **`unique` is refused with a rewrite that runs:** the column without `unique`, without `not null`, and without a default, which would give each older row the same value, and then `create unique index` on it. The older rows hold `null` there, and two of them are no violation. SQLite refuses `unique` here too.
- **A comment that ends the column is refused,** as in `alter table t add c int -- why`. SQLite copies the text up to the end of the statement into the table, so the comment swallows the rest of the text, and SQLite gives `error in table t after add column: incomplete input`. After a semicolon the comment runs.
- **The rewrites of the other forms copy the rows with `insert into ... select`,** since 2026-12-25. They copy them to a second table and back, around a drop and a create of the first. `TestEngine_alterRewrites` runs each and compares the table with the one that SQLite's own form gives.
- **Telemetry:** the event of the statement has `add_column` as its kind, and its table, and no attribute came with it. The statement changes no row, and its time and its error say what an operator needs.
- **The checks have a model and a twin.** SQLite pads the older rows on both sides of a comparison, so a wrong default would agree with itself. `stmttest.RuleOfAdd` says in Go what a statement gives and what the older rows hold. The oracle also holds a second database, whose tables are created with every column from the start and filled again, and each statement must give the same on both.

### Known differences from SQLite of add column

- `alter table t add c int default (cast('12' as int))` on a table with rows is refused as not supported, and the message says to write the value as a literal, `default 12`. A `cast` of a literal is the only expression that SQLite computes for the older rows: every other one, also under a `cast`, gives its `Cannot add a column with non-constant default`, as here. On a table without rows it runs.
- `delete from t` and then `alter table t add c int not null` in one transaction is refused, as is a default that is an expression, such as `default (unixepoch())` or `default current_timestamp`. SQLite takes both, since the table is empty.
- `insert into t values (1, <a text of 900 bytes>)` and then `alter table t add c text default '<200 bytes>'` in one transaction, under a length limit of 1,000, gives `string or blob too big`. SQLite takes it.
- Under a lowered length limit, `alter table t add c text default '<n bytes>'` gives SQLite's `string or blob too big` where the text of the column alone is too long. Where the text of the table with the column is, or a few bytes decide, or the default is longer than the limit, it is refused as not supported. A text at the limit, by the few bytes that SQLite's allocator leaves free, also gives `string or blob too big` where SQLite takes it, as three lengths do under a limit of 1,397 and none under 1,000. SQLite keeps the text of the table as it was written, with its comments, which s4ql does not have, so a table created with a long comment, or a column added with one, as in `alter table t add c int /* <640 bytes> */` on a table of 380 bytes under a limit of 1,000, can fit in s4ql and be too long in SQLite.
- A row of an earlier commit can be longer than a lowered length limit with the default of an added column, and SQLite then fails the statements that copy it: with a row of 700 bytes under a limit of 1,000, after `alter table t add c text default '<400 bytes>'`, `create index i on t (a, c)` and `select k from t order by c, a` give `string or blob too big`, and s4ql runs them. Under the default limit that takes a row of a gigabyte.
- `alter table nosuch add c int x` gives `near "x": syntax error`, where SQLite gives `no such table: nosuch`, and likewise for a column that exists and for a default that is not constant: the [gap of a syntax error](sql-front-end.md) that every statement has.
- `alter table t add c int default (?)` without an argument gives the driver's wrong number of arguments, as `create table` does. SQLite gives `default value of column [c] is not constant`, and so does s4ql with the argument.
- The forms that `create table` refuses in a column are refused here, with the same messages: `check`, `collate`, `constraint nn not null`, `null`, `not null on conflict`, generated columns, and types other than the five.

### A failed read of the check that SQLite makes

SQLite checks a strict table with `pragma quick_check` after it adds a column, and does not report a read of the cache that fails there. The instance stops for it, in the transaction and at replay, since the binding records failures of the disk below SQLite: see [storage-core-tests.md](storage-core-tests.md#a-failure-of-the-disk-that-sqlite-does-not-report-2026-12-24).

### Open for add column

- Mutation testing of the new code, in the workflow in CI.

## Reading the schema

Built on 2026-12-25. 75 statements in 11 of 24 applications, two of three migration tools, and the tests of glue and goqite read the schema ([gaps-2026-12-25.md](../research/gaps-2026-12-25.md)). Markus on 2026-12-25: "No pragma, only sqlite_master". What runs is in [the roadmap](../roadmap.md#schema), and every message in [the README of the statement pass](../../internal/sql/stmt/README.md#reading-the-schema).

**Agreed** with Markus on 2026-12-25: s4ql answers reads of `sqlite_master`, read only, without its column `sql`, and answers no pragma.

### Decisions of the builder of reading the schema

- **`rootpage` is refused by name,** as `sql` is. It is the number of a page in SQLite's file, and in s4ql it would differ between two instances. Of the 75 statements only four of datasette name it, and each reads `sql` too. `rowid` is refused as well, as on every table.
- **`*` is refused,** and not given three columns, because SQLite gives five. `exists (select * from sqlite_master where ...)` runs, since its `*` gives nothing. Beside another result column, `order by`, `group by`, or a join it is refused too, because SQLite counts five columns there.
- **The rows are SQLite's own.** The cache of an instance holds the same tables and indexes, with the constraints of the statements, so the core reads SQLite's list of them (`ReadTx.Objects`) and leaves out the tables of the cache itself. So the names of the automatic indexes are SQLite's. The index of the primary key is not listed for a table without a rowid but takes a number, so in `create table t (a int primary key, b int unique) strict, without rowid` the index of `b` is `sqlite_autoindex_t_2`, and with `b int unique, a int primary key` it is `sqlite_autoindex_t_1`. `tbl_name` has the spelling of the `create table`, also where the `create index` wrote another.
- **It is a table to the engine,** with the key `name`, since a table and an index of a database never share a name, and with an index on `type` and one on `tbl_name` for the lookups of a join. So joins, bodies, `group by`, subqueries, and the rule of `limit` hold for it without a rule of their own.
- **The names are compared as bytes,** as SQLite does: `where name = 'T'` does not find the table `t`.
- **The columns of a table are those of the result of `select * from t where 1 = 0`,** with their declared types, which gives no row. A caller reads them from the rows, as with `Columns` and `ColumnTypes` of `database/sql`. The message of `pragma table_info` says so. Which of them are in the key or say `not null`, and their defaults, no statement gives. A review found this, after the message had said that columns cannot be read.
- **A common table expression named `sqlite_master` hides the table,** as in SQLite.
- **One name.** `sqlite_schema` and a schema name before either are refused with `write sqlite_master`, and a common table expression that hides that table is to be renamed. `sqlite_schema` before a column is refused beside `sqlite_master`, also as the alias of another table, because SQLite takes it for the name of both.
- **A name that SQLite could take for a column that is not kept is refused,** also where it is another table's: a bare `sql` beside the table, `m.sql` in a subquery that gives another table the alias `m` of `sqlite_master`, and `order by sql` of a compound with a select of it. SQLite resolves these names with five columns, and s4ql has three. `sqlite_temp_master` is empty in SQLite where no table is temporary, and the message says that. `sqlite_sequence` exists in SQLite only after a table with `autoincrement`.
- **The message of a pragma has the statement to write with the argument in it,** with `lower` around both names, since SQLite finds the object of a pragma in any case of its letters, as in `write SELECT name FROM sqlite_master WHERE type = 'index' AND lower(tbl_name) = lower('t')`, and says what the statement does not answer: whether an index is unique, and that the index of a primary key is not listed.
- **No attribute of telemetry came with it.** `statement.table` is `sqlite_master`, `statement.access` and `statement.index` say how it is read, and `statement.rows_read` counts every table and index of the schema for each time that it is read, so a schema with thousands of tables shows.

### What the study's statements and the migration tools give

Of the 75 statements, 29 run and 21 have a rewrite. For 17 of these the message names it: `*` (3), `main.` (2), a `limit` without `order by` (2), a value in double quotes (4), and the names of a table's columns (6), which are those of the result of a `select` of no row. For four with `collate nocase` it is `lower(name) = lower(?)`, which the message does not say. 25 have none:

| Application | Runs | A rewrite | None | What it asks for |
| --- | --- | --- | --- | --- |
| datasette | 12 | 14 | 13 | `sql` or `rootpage` (11), the key of each table, `json_each` |
| Trilium | 7 | 2 | 5 | numbers of pages (4), `sqlite_sequence` |
| tg-spam | 2 | 2 | 3 | the key of a table, `sql` (2) |
| navidrome | 2 | 1 | 2 | tables with a rowid, broken foreign keys |
| joplin | 2 | 0 | 1 | `sqlite_sequence` |
| crush | 1 | 1 | 0 | |
| beets | 0 | 1 | 0 | |
| Signal-Desktop | 0 | 0 | 1 | `sql` |
| authelia, memos, writefreely | 3 | 0 | 0 | |

Eight statements in five applications ask for the columns of a table, two of them for those of its key, and 14 in three for the text of a statement.

| Tool | Reads of the schema | What still stops it before the first migration |
| --- | --- | --- |
| dbmate | `select 1 from sqlite_master where type='table' and name=$1` runs with `?` | `$1`; `varchar(128)` and no `strict, without rowid` in its table |
| golang-migrate | `select name from sqlite_master where type = 'table'` runs | `uint64` and `bool`, and no primary key, in its table; `limit 1` without `order by`; `vacuum` after a drop of every table |
| goose | none: it reads its own table and takes an error for its absence | `autoincrement`, `timestamp`, and no `strict, without rowid` in its table; `order by tstamp desc limit 1` |

The statements of glue and goqite run as they are.

### Known differences from SQLite of reading the schema

- `select name from sqlite_master` gives the rows in the order of the names or in its reverse. SQLite gives them in the order of creation.
- `select name from sqlite_master where name in (select sql from t)`, where `t` has a column `sql`, is refused, and the message says to write `t.sql`. SQLite reads the column of `t`. The statement pass sees only the text, and no other table's columns.
- `drop table sqlite_master` and `create table sqlite_x (a int primary key) strict, without rowid` are refused as `reserved table name`, where SQLite gives `table sqlite_master may not be dropped` and `object name reserved for internal use: sqlite_x`.

### Open for reading the schema

- `collate nocase` names no rewrite in its message.

## `alter table ... drop column`

Built on 2026-12-25. 8 of 24, by [gaps-2026-12-25.md](../research/gaps-2026-12-25.md). Markus decided on 2026-12-25 that it runs. What runs and the rule are in [the roadmap](../roadmap.md#schema), the design in [the study](../research/alter-rename-drop-2026-12-25.md), and what the core does in [its README](../../internal/core/README.md).

### Decisions of the builder of drop column

- **The change is `DropColumn`, member 10 of the change of a commit object:** the table and the position that the column has at that point of the log, and no row. The version of the format stayed 0. Logs of before still read. An s4ql from before refuses a log at its first drop, with the error for a newer version. The layout of the cache did not change.
- **Positions count from one shape of a table.** All changes of tables come before all rows of a commit object, in the order in which the transaction made them, and the rows are those of the table as it is at the end. The reader and the writer refuse a drop after a row.
- **SQLite drops the column,** in the transaction and at replay. It writes every row of the cache's table again: 613 ms for 300,000 rows of about 80 bytes on a busy machine, where `add column` took 148 ms.
- **Rejected: a dropped position that stays taken.** No position would move, but every batch, key, and index would need a translation between the positions of the log and those of the cache. A drop and a create of the table with every row was rejected too, since the commit would list the whole table.
- **A foreign key that is written on the column goes with it,** as in SQLite, whose documentation says that such a column is not dropped. The other keys keep their actions: the core numbers the rows of `s4ql_foreign_keys` again.
- **What holds a column is refused by s4ql, with a rewrite that runs.** For an index it is `drop index`, and then the drop of the column. For a `unique`, and for a `foreign key (...)` after the columns, the table is made again without the column. So it is for an index through which a foreign key references the column, since `drop index` is refused there too. For a column that several hold, the message names the constraint before the index, since making the table again takes its indexes with it. `TestEngine_dropColumnRewrites` follows each message and compares the table with SQLite's.
- **A column that a foreign key references is always held,** by the primary key, a `unique`, or a unique index, so no drop leaves a key without its parent.
- **SQLite's order of errors is kept:** the table, the column, the primary key, a `unique` that holds the column, a read-only transaction, and then what else holds it. `string or blob too big` comes when the statement runs, for a row that is longer than a lowered length limit once it holds the defaults of the columns added after it. The transaction goes on.
- **`drop table` in a circle names the way out.** Where two tables reference each other, or more do in a circle, the message names the column of a key to drop: `first break the cycle with ALTER TABLE a DROP COLUMN b`. Where an index holds that column, the message first names what goes before it: the columns or the tables whose keys reference it, and then the index. Of the keys that can go without the drop of a table, or of all where there is none, it takes the one that references the table to drop, or else the one with the fewest statements. There always is such a column, since the last key of a circle comes from `alter table ... add column`.
- **Telemetry:** the event and the span have `drop_column` as the kind of the statement, and its table. The text names the column, and the duration shows the rows that SQLite writes again. A count of them would cost a scan.
- **The checks have a model.** `stmttest.RuleOfDrop` says in Go what a statement gives, and the checks compare the values that each row holds before and after. A search of 75,951 drops against SQLite 3.54.1, which is not committed, found no difference. Of these, 17,553 ran and 11,793 were refused, each of which SQLite refuses too. The advice to drop the indexes first was followed 1,684 times, and the drop then ran.

### Known differences from SQLite of drop column

- **The text for a column that something holds.** The storage holds neither where a `unique` was written nor how the constraint or the index spells the column, so s4ql cannot give SQLite's text. It gives a "not supported" with the rewrite, where SQLite fails too:
  - `create table t (k int primary key, a int unique) strict, without rowid` and `alter table t drop column a`: `cannot drop UNIQUE column: "a"`.
  - The same with `unique (a)` after the columns: `error in table t after drop column: no such column: a`.
  - With `foreign key (a) references p (id)` after the columns: `error in table t after drop column: unknown column "a" in foreign key definition`.
  - With `create index i on t (a)`: `error in index i after drop column: no such column: a`.
- **In a read-only transaction,** a drop of a column that a `unique (a)` after the columns holds gives s4ql's refusal, where SQLite gives `attempt to write a readonly database`. For a `unique` on the column SQLite too gives its own error first, and s4ql does not tell the two apart. For an index and a `foreign key (...)` s4ql gives SQLite's error.

### Open for drop column

- A replay fails for a row of about 1,000,000,000 bytes, with the defaults of its added columns, that the same transaction deleted before the drop ([internal/core/README.md](../../internal/core/README.md)).
- The way to make a table again does not fit two schemas. Where the table keeps a foreign key to itself through a unique index, that key has to come after the index, with `alter table ... add column`: `t (k int primary key, a int unique, x int)`, `create unique index ux on t (x)`, `alter table t add up int references t (x)`, and then `alter table t drop a`. And where the table that references the column is in a circle with this one, the `drop table` that comes first is refused, and its message names the way out. The rewrites of the other `alter table` forms have the same limits.
- The profile `alterdrop` draws no foreign key that references a column with a unique index, so the refusal for it is checked by `TestEngine_dropColumnRewrites` and by the search only.
- Mutation testing of the new code, in the workflow in CI.

## `alter table ... rename`

Built on 2026-12-25: `rename column` and `rename to`. What runs is in [the roadmap](../roadmap.md#schema), and the study of other engines in [alter-rename-drop-2026-12-25.md](../research/alter-rename-drop-2026-12-25.md).

### Decisions of the builder of the renames

- **The commit records the rename:** `RenameColumn` with the table, the position of the column, and the new name, and `RenameTable` with the two names, members 8 and 9 of the change of a commit object. No row is in the commit for them. The version of the format stayed, and an s4ql from before refuses the log at the first commit object with one, with the error for a newer version. The version of the cache stayed too.
- **The changes of the schema are in the order in which the transaction made them, over all tables.** `t` to `u` and then a new `t`, or an exchange of two names through a third, has another meaning in every other order. Until now a commit grouped them by table. The rows come after all of them, each table once under its last name, and the created indexes last. An index that existed before and was dropped comes first. A reader refuses a commit object with a rename after a row.
- **A table that the transaction created and dropped again leaves nothing in the commit,** unless a change of another table in the commit has a foreign key to a name that it had at any time. Then all its changes stay, since the replay of that change may need it. What the transaction did to an older table that it then dropped stays too, such as a column that it added, where a commit used to hold the drop alone.
- **SQLite rewrites the cache,** in the transaction and at replay, and the core checks that the statements are those that it writes itself for the new names. The record of the foreign keys, which holds names, follows in the core.
- **`rename to` the same name in another case is SQLite's error** `there is already another table or index with this name`. Two renames through a third name do it.
- **A column that gets the name that it has, in the same case, changes nothing,** and such a statement alone makes no commit object. In another case it is a rename.
- **A new name goes through the rules of `create table`,** so a name that cannot be created cannot come from a rename. For a column that needs nothing of its own.
- **A rename that makes a statement of the cache longer than a lowered length limit is refused** as not supported, and undone.
- **The planning of a statement reads no old name:** a prepared statement looks its names up when it runs, so it needs no invalidation. An old name that another table has by then means that table.
- **Telemetry:** the event of the statement has the kind `rename_column` or `rename_table`, the table by its old name, and `statement.renamed_to` with the new one, which joins the events before the rename with those after it.
- **The checks have a model.** `stmttest.RuleOfRename` says in Go what each rename gives, and SQLite is asked for the names and the rows after it. The profile `alterrename` draws the renames of columns with every role beside other changes of the schema, writes, and reads by the new and by the old names.

### Known differences from SQLite of the renames

- `alter table t rename to sqlite_x` is refused as `reserved table name`, where SQLite gives `object name reserved for internal use: sqlite_x`, and so is `alter table t rename to s4ql_x`, which SQLite takes.
- `alter table t rename a to cast` is refused, and so are `raise`, `current_date`, `current_time`, and `current_timestamp` without quotes, with the advice to write the name in double quotes. SQLite takes them, unless an index or a key names the column without quotes.
- `alter table t rename to 'u'` and `alter table t rename a to [b]` are refused, as in every statement, and SQLite takes them.
- `alter table t rename a to <a long name>`, and `rename to` with a long name before or after it, under a lowered length limit is refused where a statement in the cache, or one with which SQLite renames, could then be longer than the limit. That of an unrelated table that is close to the limit is one of them. SQLite takes such a rename, or gives `string or blob too big`, or its error of a new name that is taken, which it looks for first. The other way round, SQLite gives `string or blob too big` where the statement of the table as it was written gets too long, with its comments, for example, and s4ql, which keeps only its own, runs the rename.
- `alter table nosuch rename a to b x` gives `near "x": syntax error`, where SQLite gives `no such table: nosuch`: the [gap of a syntax error](sql-front-end.md) that every statement has.

### Open for the renames

- Mutation testing of the new code, in the workflow in CI.
- The simulation of the core draws no rename. `TestTx_Commit_schemas_random` of the core and the simulation of the engine do.

## Foreign keys

Built on 2026-12-25. 15 of 24, 13 with `on delete cascade`. **Agreed** with Markus on 2026-12-23: enforced always, as SQLite does with `pragma foreign_keys = on`, never accepted and ignored. What runs and the rule are in [the roadmap](../roadmap.md#schema), the design in [the study](../research/foreign-keys-2026-12-25.md), and what the core does in [its README](../../internal/core/README.md).

Decided by the lead: the three actions of `on delete`; a parent that is missing, or that has no key with the columns, is refused where the child is created; a referenced table cannot be dropped; and replay trusts the log, with no check there and none at an open.

### Decisions of the builder of foreign keys

- **SQLite counts, and s4ql judges.** The cache declares each key `deferrable initially deferred` and without its action, which it keeps in the table `s4ql_foreign_keys`. A write of the cache then never fails for a key. SQLite counts the broken ones of the transaction, and the engine reads the count when a statement ends. The core refuses a commit while the count is above zero, which only a fault of the engine can cause.
- **The engine runs the actions,** so every row that they change is in the commit object. The cache fires none.
- **Replay switches the enforcement off** with `pragma foreign_keys = off` before its transaction and on again after it, and reads the setting back both times, since SQLite ignores the pragma inside a transaction. If it cannot, the instance stops.
- **The formats.** `CreateTable` and `AddColumn` of a commit object got the list of foreign keys. Each says in `table_constraint` whether it was written after the columns, and the cache keeps that in `s4ql_foreign_keys`. [`drop column`](#alter-table--drop-column) reads it, since SQLite drops a column with its own `references` and refuses one of a `foreign key (...)`. The layout of the cache went from version 6 to 7, so a cache of before is refused and built again from the log. Logs of before still read. An s4ql from before refuses a log at its first foreign key, with the error for a newer version.
- **The cache writes a row whole** where an update sets a referenced column of a table that references itself, since SQLite's count is wrong otherwise. See the known differences.
- **`on delete no action` is not exact for `on delete restrict`,** and the message says so. `restrict` fails as soon as the row goes, also when the same statement deletes the rows that reference it. The oracle cannot be followed there without a second rule of when a key is judged.
- **What an action reads is found by an index of the child** whose first columns are those of the key, in any order. The columns of the primary key follow those of an index. The statement names the index, since SQLite can choose another with only some of the columns, and then reads the same rows for each child. Without such an index, each deleted row reads the child, as in SQLite. s4ql does not require the index, since the answer does not depend on it. It reads the child up to the first row that references the deleted one, and then once more to the end, however many there are.
- **An action holds one row for each level,** at most 1,000. The changed rows count against the size of the commit as those of any `delete`, and the time against the context of the statement, which ends an action between two rows. Nothing goes to a spool.
- **Two keys that would make the order of the actions matter are refused.** The study asks for the same action on both, which is not enough: the rows that stay also depend on the order where both set a column in common to `null`, and where a key references a column that another sets to `null`.
- **`drop table` of a table that references itself** deletes its rows 100 at a time first, by an index on each such key that has none, which goes with the table. SQLite would read the whole table for each row, in one step that no context ends. A context that ends between two steps ends the statement, and the table is as it was. Replay drops the table at once, since nothing is counted there.
- **The advice of the refused `alter table` forms and of `drop table`** says what to do with the tables that reference the one that is rebuilt.
- **The error has the keys beside it:** `Error.Message` is SQLite's text, and the advice names the keys that the statement can break and what to do. SQLite names none, and s4ql does not know which one broke.
- **Telemetry:** `statement.delete.cascaded` and `statement.delete.nulled`, the rows that the actions changed, for a `delete` from a table that a key with an action references. The duration, the size of the commit, and the count of changes do not explain each other without them.

### Decisions of the builder of `on update cascade`

Built on 2026-12-25. The rule on the order is in [the roadmap](../roadmap.md#order-of-rows-and-expressions). SQLite 3.54.1 and 3.55.0 give the same answers for it.

- **The engine runs the cascades,** as it runs the actions of `on delete`, so every changed row is in the commit object. Replay applies the rows and runs no cascade.
- **The formats.** A foreign key of a commit object got the optional field `on_update`, which is absent for `no action`. An s4ql from before refuses a log at the first key that has it, by the rule for unknown fields. A log of before reads as it did. The layout of the cache went from version 8 to 9, for the column `on_update` of `s4ql_foreign_keys`, so a cache of before is refused and built again from the log.
- **The children of a changed row are found before the first of them changes,** as a set of primary keys in a temporary table, which `Tx.ChildKeys` of the core makes. The actions of `on delete` read one child after another, but a child that changes can come to reference what a later child is looked for by. A row without a child costs one lookup and no table.
- **Two keys that would make the order of the cascades matter are refused** where they are declared: both cascade, and a column that they share gets its value from two columns of one table, over any number of keys. With `p (id, u)` and `c (a references p (id) on update cascade references p (u) on update cascade)`, an update of both leaves the one or the other, where other rows have the values too. SQLite's answer then hangs on the order of the declarations, which nobody means to say something with, so the refusal is for strictness. Two keys that share the column of a tenant take it from one column, and run.
- **The keys come in SQLite's order,** since the rows, and whether a statement fails, can depend on it for other keys too. With the keys `(a, b)` and `(a)` on one table, the first cascade can make the second find no row, and with a `null` in a key of two columns further down, one of two cascades finds a row only after the other. An independent review found both, after a search that had declared its keys in one order only had found neither. SQLite reads the tables in the order in which they were created, also after an `add column`, and keeps its list of the keys to a table with the newest first. For the same order in an empty cache, a commit object has its created tables in the order of their creation, and the cache declares a key of one column where the user wrote it. A [snapshot](snapshots.md) has its tables in the same order (`TestEngine_foreignKeyOrder`). A log written before that drops a table and creates it again in one transaction can give it another age than SQLite would, but the same one on every instance. The actions of `on delete` take the same order, where they had that of the names of the tables.
- **An `update` whose cascade moves a row that it has yet to change is refused.** SQLite finds the rows of the `update` first, by their primary keys. If the cascade of one row then changes the primary key of a later one, SQLite does not find that row again, leaves it out, and says nothing. The refusal comes only for an `update` that meets such a row.
- **A correlated subquery in `set` that reads a table which a cascade of the `update` changes is refused,** as one that reads the table of the `update` is. SQLite runs it on the rows as they are by then.
- **`on update set null`, `set default`, and `restrict` stay refused.** The first two are an `update` before the statement. `restrict` differs from no action only in when it fails.
- **The depth** counts as that of `on delete`: SQLite nests 1,000 triggers, and gives the error before it looks for a child of the 1,000th row. The advice is to cut the chain in the middle.
- **A cascade holds one row, and one temporary table of keys, for each level.** The changed rows count against the size of the commit, and the context of the statement ends a cascade between two rows.
- **What a cascade costs.** On 2026-12-25, on a loaded Mac Mini, an `update` of 2,000 rows took 0.3 s without a child, 2.0 s with one child for each row, and 2.7 s with five. Most of the difference is the temporary table for each changed row that has children. A direct path for a row with one child would save it, and is not built.
- **The advice of `FOREIGN KEY constraint failed`** names, for an `update`, only the keys whose columns it can change, over the cascades too. Before, it named every key that references the table.
- **Telemetry:** `statement.update.cascaded`, the rows that the cascades changed, for an `update` or an upsert that sets a column which a key with `on update cascade` references. `statement.rows` does not count them, so without it a large commit of an `update` of one row has no explanation.

### Known differences from SQLite of foreign keys

With `p (id int primary key, u int unique)`:

- **SQLite 3.54.1, the pinned version, counts wrongly for some updates of a table that references itself,** which set a referenced column and no column of the key. s4ql follows the rule in both directions. The shell of macOS, 3.54.0, does the same, and SQLite 3.55.0 gives s4ql's answer in each case below, though its release notes do not name the fix. When the pin moves to 3.55.0, `TestEngine_foreignKeyMiscounted` fails, and the excuse of the checks (`stmttest.CountedRight`) and the whole write of a row go.
  - It refuses a statement that breaks nothing. With `t (k int primary key, a int, b int unique, d int references t (b))` and the rows `(1, 1, 1, 1)` and `(2, 2, 2, 1)`, `update t set b = a` changes no value, and SQLite gives `FOREIGN KEY constraint failed`. `update t set b = a, d = d` runs there.
  - It takes one that breaks a key. With `t (k int primary key, u int, a int, unique (k, u), foreign key (a, k) references t (u, k))` and the rows `(3, 1, 1)` and `(4, 0, 0)`, `update t set u = 0` leaves the row of 3 without its parent, as `pragma foreign_key_check` then says.
  - A cascade into such a table brings the same fault to a statement on another table. With `g (x, y, z references h (q))`, and `f (a, b, k, d)` with the keys `(k, d)` to `f (a, b)`, and `(b, a)` and `(k, d)` to `g (x, y)` with `on update cascade`, `update g set x = 11, y = 11, z = 9` is taken, though no row of `h` has 9.
  - Over a cascade it also refuses a statement that breaks nothing. With `t (k int primary key, id int unique references p (id) on update cascade, q int references t (id))`, the rows 1, 2, 3, and 5 of `p`, and `(0, 1, 1)` and `(1, 2, 1)` of `t`, `update p set id = id - 1` gives `FOREIGN KEY constraint failed`. The generated checks do not excuse this one, since `stmttest.CountedRight` cannot rewrite the cascade, so a new seed of the nightly can report it until the pin moves.
- `create table c (k int primary key, a int references nosuch (id))` is refused, as are a key to columns that are not unique together, to a column that the parent does not have, and to one of another type, such as `a text references p (id)`. SQLite takes them all.
- `drop table p` with a table `c` that references it is refused. SQLite deletes the rows first, and drops the table if that breaks no key.
- `drop index` of the last unique index of referenced columns is refused. SQLite drops it.
- `changes()` after `drop table t` of a table that references itself is what it was before. SQLite gives the number of its rows.
- `drop table t` of a table whose rows reference each other over more than 1,000 levels by `on delete cascade` runs. SQLite gives `triggers nested too deep`.
- Where two ways lead to the same row, of which only one is deeper than 1,000 rows, whether a `delete` gives `triggers nested too deep` depends on which way comes first. The keys come in one order in both, but where an index of the child columns has more columns, s4ql takes the rows of a key in its order, and SQLite by their primary key. So one can delete the rows where the other fails and keeps them.
- `create table c (k int primary key, a int references p (id) on update cascade references p (u) on update cascade)` is refused. SQLite takes it. With the rows `(1, 1)` and `(6, 5)` of `p` and `(1, 1)` of `c`, `update p set id = 5, u = 6 where id = 1` then leaves 6 in `a`, and 5 if the two keys are declared the other way round.
- With `t (o int, id int, up int, primary key (o, id), foreign key (o, up) references t (o, id) on update cascade)` and the rows `(1, 1, null)` and `(1, 2, 1)`, `update t set o = 9` is refused. SQLite counts one row of the two that the statement found.
- `on delete set null` on a `not null` column is refused. SQLite takes the declaration, and gives `NOT NULL constraint failed` for each `delete` of a referenced row.

### Why replay runs without SQLite's enforcement

The product owner asked on 2026-12-25 that SQLite is never used with its enforcement off. Every live write runs with it on, with deferred keys. Replay runs with it off, and with it on it is not sound:

- **It refuses commits that are right, and the instance then never starts again.** SQLite gives `foreign key mismatch` for the statement that writes a row of a child, deferred or not, while no unique index is on the parent's columns, and a commit object holds its new indexes last. Three transactions that s4ql runs stopped a replay: one that makes the parent, its unique index, the child, and a row of each; one that makes a unique index again under another name and writes a row of the child; and one that sets the values of a column apart, makes them unique, and adds a column that references them. For the third no order of the net changes works, since the index cannot be built before the rows are written, and the rows hold the reference already.
- **It costs far more than now.** Into an empty cache, with 20,000 parents and 20,000 children and no index on the child's column: an update of another column of 2,000 parents took 6.6 seconds in place of under 0.1, since replay replaces the row, and a tree of 20,000 rows in one commit, whose parents have the higher keys, 16 seconds in place of under one, since the rows come in the order of the key and SQLite then looks for the children of each.

So a commit object that leaves a row without its parent, which only a fault of the writer makes, is applied without an error. **Open, for the lead:** a check of s4ql's own at the end of each replayed commit, in the same transaction of the cache: for each row of a child that the commit wrote, that its parent is there, and for each value that went from a parent, that no child has it. It would stop the instance with the name of the commit. It costs a lookup for each such row, and one read of the child for each commit that takes values from a parent without an index on the key.

### Open for foreign keys

- `statement.rows_read` counts the rows that an action reads. Those that SQLite reads to count a broken key, which is the whole child without an index on the key, show only in the duration.
- Mutation testing of the new code, in the workflow in CI.
