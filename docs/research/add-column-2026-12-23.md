# `alter table ... add column`: a design study

Date: 2026-12-23. The question: how s4ql should record, store, and check `alter table ... add column`, so that Markus can decide on the design before a builder starts. What is agreed is in [todo/schema.md](../todo/schema.md): `add column` is built, existing rows read the new column as its default, and every other `alter table` form stays refused with its rewrite.

Studied: s4ql at `5b282dfd`, SQLite 3.54.1 through the repository's binding. Marks: **[run]** measured here, **[code]** read in source, **[doc]** read in documentation or an issue tracker, **[search]** seen only in a search result, **[inferred]** concluded.

## Summary

Record one new change in the commit object, `AddColumn`, with the table and the column, and no rows. The live transaction and replay both run SQLite's own `alter table ... add column` on the cache. SQLite leaves old rows short and reads the missing last column as its default, which must be a constant. So every old row gets one fixed value, and replay computes nothing.

This gives SQLite's rows. The current engine already reads a table altered this way [run].

No writer can commit under an old schema: there is one writer, and a stale instance's manifest swap fails.

One trap: SQLite allows `not null` without a default, or an expression as the default, only on an empty table. A transaction that empties a table, adds such a column, and inserts again cannot be replayed from its net effect. Refuse it, and name the rewrite.

The strongest argument against: SQLite does the padding in s4ql and in the oracle, so the differential tests cannot see a fault in it. A model in Go and a twin table must check it.

## 1. How s4ql works today

### The rules of the spec that bear on it

From [spec.md](../spec.md):

- "Commit objects are row-based. A commit object records results, not statements: the rows a commit inserted or changed, the keys of the rows it deleted, and its schema changes, as the net effect of the commit. Replaying the log applies these results and does not run SQL."
- "The local cache is a SQLite database. It holds the same tables and rows as the database [...] S3 holds the truth in our own format, and the cache can be rebuilt from it at any time."
- "A stored expression keeps its meaning. Where the database stores an expression to compute later, such as the default of a column, every later version of s4ql computes it by the rules under which it was stored."
- "Storage formats are compatible across versions. [...] An older version that meets something it does not know skips it only where that cannot change the data [...] Otherwise it refuses, and asks for a newer version."
- "The storage formats are drafts until version 1."
- "One write transaction at a time." and "Each read transaction sees one consistent state of the cache, even while a write is in progress."
- "Errors match SQLite's", "What is not supported is rejected", and "SQLite's answer or an error."

### How a schema change is recorded

All [code].

- A `Change` is one of six kinds: `CreateTable`, `DropTable`, `UpsertRows`, `DeleteRows`, `CreateIndex`, `DropIndex` (`proto/s4ql/v1/commit.proto`). A reader refuses a kind that it does not know. The manifest holds no schema, only the head of the log.
- `internal/format/README.md`, "The kinds of change", already expects this step: "`alter table` will become a new kind [...] Adding a column with a default will be one change, with no rows repeated."
- `CreateTable` holds the columns as data, with the key as positions. `CreateIndex` holds only the definition, and replay builds the entries. So a change that has an effect on data that it does not list exists already.
- `Tx.spoolCommit` (`internal/core/tx.go`) writes the net effect in this order: dropped indexes; then for each table its drop, its create with all rows, or its touched rows; then created indexes. A primary key appears at most once for each table.
- A transaction keeps the keys that it touched in temporary tables that hold only keys, and reads the rows back at the commit. So rows that were touched before an `add column` come out with the new column without further work.

### Rows, defaults, and the cache

- **Rows rely on positions.** An `UpsertRows` lists its columns as positions in the table's columns, and holds no names or types. The writer always lists every column today. Replay checks each position against the table as it is at that point of the log.
- **A default is a tree of the format,** `Column.default`: a literal alone, or operators and functions. The engine computes it at each insert. The rows in the log hold every value, so replay never computes a default (`internal/format/README.md`, "Keys and values").
- **The cache holds one strict, without-rowid table per table** (`table.createSQL`, `internal/core/cache.go`). A default that is an expression is declared as `abs(-9223372036854775808) || x'<tree>'`, which SQLite can never compute (`internal/core/default.go`).
- **The cache refuses foreign declarations.** `conn.load` compares the text in `sqlite_schema` with the text that `createSQL` would write. Its comment says "this package never alters a table"; that sentence must change.
- **The cache is rebuilt by replaying the log,** one commit object in one local transaction, together with the position (`replay`, `internal/core/replay.go`). A checkpoint only moves SQLite's own log into its file ([cache-checkpoints.md](../todo/cache-checkpoints.md)), so it knows nothing of tables.

### Who learns that the schema changed, and conflicts

- **Nothing is kept between runs.** A prepared statement of the driver holds its text, and each run parses it and looks its tables up in its own transaction (`prepared` in `conn.go`, `buildSink` in `internal/engine/operator.go`). The core forgets its tables and statements at every schema change and at the end of a transaction (`conn.changeSchema`, `conn.forget`). Only planted bugs keep a schema: `tableKept`, `accessKept`, `indexesKept`, `columnsKept`, `defaultKept`.
- **Within an instance there is no conflict.** The second writer waits, begins after the first has ended, and then sees the new schema.
- **Across instances the later swap fails.** `Tx.publish` commits only if the head is still the parent that the transaction began from. A lost lease fails the whole transaction. Nothing is rebased or merged.
- **An open read keeps its snapshot,** with the old columns, while the `alter` commits.
- **A statement on a transaction whose rows are open is refused** (`ErrRowsOpen`), so an `alter` never runs under a scan of its own transaction.

## 2. What SQLite does

All measured with 3.54.1 on strict, without-rowid tables, with foreign keys on, unless marked otherwise.

### Restrictions and errors

Every error below has code 1. "Prepare" errors come before the statement runs, also on an empty table. "Step" errors need at least one row in the table.

| Definition added | Answer | When |
| --- | --- | --- |
| Table missing, or the name is an index | `no such table: nosuch` | Prepare, before every other |
| Column exists, in any case of the letters | `duplicate column name: Z` | Prepare |
| 2,000 columns already | `too many columns on sqlite_altertab_t` | Prepare |
| `default (k)`, `default (?)`, `default ((select 1))` | `default value of column [q2] is not constant` | Prepare |
| `primary key` | `Cannot add a PRIMARY KEY column` | Prepare, always |
| `unique` | `Cannot add a UNIQUE column` | Prepare, always |
| `not null` with no default, `default null`, or `default (null)` | `Cannot add a NOT NULL column with default value NULL` | Step, only with rows |
| `default current_timestamp`, `(1+1)`, `('a' \|\| 'b')`, `(strftime('%Y'))`, `(randomblob(4))` | `Cannot add a column with non-constant default` | Step, only with rows |
| `references p (k) default 1` | `Cannot add a REFERENCES column with non-NULL default value` | Step, only with rows |
| `references p (k)` with no default or `default null` | Accepted | |
| `generated ... stored` | `cannot add a STORED column` | Step, only with rows |
| `generated ... virtual` | Accepted | |
| `check` that an existing row fails | `CHECK constraint failed` | Step |
| Default of another type, such as `int default 'x'` or `1.5` | `type mismatch on DEFAULT` | Step, only with rows |
| No type | `error in table t after add column: missing datatype for t.h` | Step |
| `add column if not exists` | `near "exists": syntax error` | Prepare: SQLite has no such form |
| Two columns in one statement | `near ",": syntax error` | Prepare |

- **"Refused with rows or always":** the expression defaults and `not null` are refused only on a table with rows. SQLite's documentation states both as unconditional [doc], and the code checks for rows (`sqlite3ErrorIfNotEmpty`) [code].
- **What counts as constant** is a literal, with signs, parentheses, `cast`, or `true` and `false` around it: `(1)`, `(-(-1))`, `(- -1)`, `(cast(1 as int))`. s4ql's pass already refuses every such form except a literal alone with at most one minus sign. So today "a literal alone" in s4ql and "constant" in SQLite agree on every default that s4ql takes.
- **Under `pragma query_only`,** the prepare errors come first, and then `attempt to write a readonly database`, code 8, before the step errors.
- **A failed `alter` leaves `changes()` as it was,** and so does one that succeeds. In a transaction, a failed one leaves the earlier statements in place.
- **A lowered length limit** gives `string or blob too big`, code 18, at prepare.

### What existing rows read

- **The default as a value, always the same.** The definition is stored in the schema text and the rows are not rewritten. A read fills the missing last columns from the schema. The documentation of the file format says: "Missing values at the end of the record are filled in using the default value for the corresponding columns defined in the table schema" [doc].
- **There is no question of "when".** Only constants are allowed with rows, so the time of the statement and the time of the read give the same value.
- **The type is the column's.** `real default 1` reads as the real 1.0, and `real default -0.0` reads as 0.0, for old and new rows alike.
- **The column is last** in `select *`, also where a table constraint such as `primary key (b, a)` follows the columns.
- **An index works.** An index made before stays right. An index made on the new column finds the old rows, and `integrity_check` is ok after updates and deletes. `create unique index` on a column added with `default 5` to two rows gives `UNIQUE constraint failed: t.n`, code 2067. On one added without a default it succeeds.
- **A row can end up larger than the limit.** With the length limit lowered to 118, the padded row still reads, and an update that rewrites it gives `string or blob too big`.

### Transactions and prepared statements

- An `add column` in a transaction applies to rows written before it, is seen by later statements, and is undone by `rollback to` and by `rollback`.
- **A table that was emptied in the same transaction counts as empty.** `delete from t`, `add column g int not null`, and `insert into t values (1, 3)` work in one transaction, also where a row with the key 1 existed before. This is the trap of section 4.
- A statement prepared before the change is prepared again. `select *` gives the new column. `insert into t values (3)` then gives `table t has 2 columns but 1 values were supplied`. `insert into t (k) values (4)` goes on.
- A read transaction of another connection keeps the old columns until it ends.

### The cost

On a strict table, SQLite reads the whole table after the change, with `pragma_quick_check`, to look for a default of the wrong type [code]. A million rows of about 70 MB took 0.19 s to 0.38 s here, at a load of about 40 on 12 cores [run]. The documentation's "execution time [...] is independent of the amount of data" does not hold for strict tables. No row is written.

### The other forms, and their rewrites

SQLite 3.54.1 also has `rename to`, `rename column`, `drop column`, `alter column ... set not null`, `alter column ... drop not null`, `add constraint ... check`, and `drop constraint`. s4ql refuses each as `ALTER TABLE` today [run].

`insert ... select` is refused in s4ql, so no rewrite is SQL text alone: the application reads the rows and inserts them again. Each rewrite below ran on s4ql, and was read back from an empty cache where noted.

- **Rename a column, drop a column, or change a constraint, and keep the table's name** [run, with replay]. In one transaction: read the rows that are kept with `select`, and close them; `drop table t`; `create table t (...)` with the new columns; insert the rows; create the indexes again.
- **The same for rows that do not fit in memory** [run, small]. Create a second table, copy in pages by the key, drop the old one, create it with the new columns, copy back, and drop the second. That is two copies in one commit object.
- **Rename a table** [run]. Create the new table, copy, `drop table` the old one, and then create the indexes: an index name is free only after the old table is gone.
- **Rename a column by adding one** [run]. `add column new text`, then `update t set new = old`. The old column stays. If it is `not null` without a default, an insert that leaves it out fails with `NOT NULL constraint failed: rc.old`, so this fits only a nullable old column or one with a default.
- **Drop a column by leaving it** fits under the same condition.

A copying rewrite puts every row in one commit object, which has the limit of 5 GiB. Splitting it over transactions shows the application the state in between.

## 3. What other engines do

### Fill at read, or rewrite

| Engine | Rows written before | What fills them | Source |
| --- | --- | --- | --- |
| SQLite | Stay short | The default in the schema, constants only | [fileformat2](https://sqlite.org/fileformat2.html) [doc], `sqlite3.c` [code] |
| PostgreSQL 11 and later | Stay short | `attmissingval`: the default "evaluated at the time of the statement and the result stored in the table's metadata". A volatile default rewrites the table and its indexes | [ALTER TABLE](https://www.postgresql.org/docs/current/sql-altertable.html), [pg_attribute](https://www.postgresql.org/docs/current/catalog-pg-attribute.html) [doc] |
| MySQL 8 | Stay, with a row version in the record header | The table's metadata turns a row of an older version into the newest. At most 64 versions, 255 since 9.1 | [blog](https://dev.mysql.com/blog-archive/mysql-8-0-instant-add-and-drop-columns/), [manual](https://dev.mysql.com/doc/refman/8.4/en/innodb-online-ddl-operations.html) [doc] |
| Iceberg | Files stay | `initial-default`, always a literal, which "must be set when a field is added and cannot change". `write-default` is for later rows and may change. Columns are found by field ID | [spec](https://github.com/apache/iceberg/blob/main/format/spec.md) [doc] |
| Delta Lake | Files stay | Missing columns read as `null`. `add column ... default 42` in one command is not allowed | [PROTOCOL.md](https://github.com/delta-io/delta/blob/master/PROTOCOL.md) [doc] |
| DuckDB | Other columns stay | It writes a full new column, by computing the default for every row | [`RowGroup::AddColumn`](https://github.com/duckdb/duckdb/blob/main/src/storage/table/row_group.cpp) [code] |
| Turso | Stay short, for a constant default | The same rule as SQLite, written again in Rust | [alter.rs](https://github.com/tursodatabase/turso/blob/main/core/translate/alter.rs) [code] |
| CockroachDB | Rewritten in the background | A backfill, while old and new schema are both in use | [online schema changes](https://docs.cockroachlabs.com/docs/stable/online-schema-changes) [doc] |
| Spanner | Not stated | "New non-key columns cannot be NOT NULL" | [schema updates](https://cloud.google.com/spanner/docs/schema-updates) [doc] |

The engines that fill at read agree on two rules. The filling value is a constant, fixed when the column is added. A default that may change later is kept apart from it.

### Schema changes beside writes

- **F1** lets servers move to a new schema at different times. Its abstract says "many common schema changes can cause anomalies and database corruption", and that a sequence of steps avoids them "so long as all servers are no more than one schema version behind at any time" [[abstract](https://research.google/pubs/online-asynchronous-schema-change-in-f1/), doc]. The steps between absent and public are delete-only and write-only. A writer on the old schema would otherwise leave index entries that nobody removes [search].
- **TiDB** uses the same states: "absent -> delete only -> write only -> write reorg -> public" [[DDL introduction](https://docs.pingcap.com/best-practices/ddl-introduction/), doc].
- **Delta Lake** fails the writer: `MetadataChangedException` "occurs when a concurrent transaction updates the metadata of a Delta table" [[concurrency control](https://docs.delta.io/latest/concurrency-control.html), doc].
- **LiteFS** ships changed pages, so an `alter table` should need nothing special there. **rqlite** ships the statement, and each node runs it. Neither project's own documentation of `alter table` was found [search, inferred].

s4ql does not have F1's problem. At most one instance writes, each write transaction reads the schema that it commits under, and the swap refuses every other. It needs no states in between.

### Bugs worth learning from

- **MySQL 8.0.29:** Percona says that the new redo log format "introduced a design flaw that can cause data corruption for tables with INSTANT ADD/DROP COLUMNS", seen in crash recovery [[Percona](https://www.percona.com/blog/percona-xtrabackup-8-0-29-and-instant-add-drop-columns/), doc]. [Bug #107941](https://bugs.mysql.com/bug.php?id=107941) reports corruption and failed recoveries, and was closed as resolved in 8.0.31. *Lesson: recovery must know the row's shape. Test replay across the change.*
- **CockroachDB [A-81448](https://docs.cockroachlabs.com/docs/advisories/a81448):** a `not null` column with a volatile default got different values in the primary and in the secondary index. *Lesson: never compute a value for old rows twice.*
- **CockroachDB [A-99796](https://docs.cockroachlabs.com/docs/advisories/a99796):** an `add column` beside an `update` or `insert`, then rolled back, could corrupt the primary index. *Lesson: test the change that fails.*
- **CockroachDB [A-93398](https://docs.cockroachlabs.com/docs/advisories/a93398):** a default of another type was backfilled without a cast. *s4ql refuses such a default.*
- **DuckDB [#21490](https://github.com/duckdb/duckdb/issues/21490) and [#18259](https://github.com/duckdb/duckdb/issues/18259):** the replay of an `add column` with a function as its default failed, and the database did not open. *Lesson: replay must compute nothing.*
- **DuckDB [#23209](https://github.com/duckdb/duckdb/issues/23209):** `add column if not exists ... default` on a column that existed overwrote every row. *s4ql does not have the form, as SQLite does not.*
- **Turso [#5640](https://github.com/tursodatabase/turso/issues/5640):** changes recorded by position were read with the current schema after a drop and an add, and values went to the wrong columns. *Lesson: read a position with the schema of its point in the log. s4ql does.*
- **Turso [#12948](https://github.com/tursodatabase/turso/issues/12948):** an `add column` that was legal on an empty local table failed on a remote one with rows, and the push hid the error. *This is the trap of section 4 in another form.*
- **Turso [#11000](https://github.com/tursodatabase/turso/issues/11000):** old rows got another value than SQLite's for defaults such as `text default .5`. *A second implementation of the padding is where answers differ.*
- **PostgreSQL:** a default that came from a domain was missed, and old rows read NULL [[thread](https://www.postgresql.org/message-id/3664075.1741018726@sss.pgh.pa.us), search].
- **SQLite:** an assertion fault when updating the NULL at the end of such a row (fixed in 3.8.7.1), and the pre-update hook that did not know a default other than NULL (fixed in 3.47.0) [[changes](https://sqlite.org/changes.html), doc]. s4ql uses neither hook nor session.

## 4. Proposed design

### What the commit records

- **A. One change, `AddColumn`, with the table and a `Column` (recommended).** The rule in the schema's comment: every row that the table holds at this point has the value of the column's default, a literal, or NULL without one. It says one thing in one place.
- **B. `AddColumn` and an `UpsertRows` of every row.** The log then lists what every row holds. But a large table is written again in full for one integer, with no snapshots to drop the old copies. It would allow what SQLite refuses, a computed default for old rows, which s4ql may not give anyway.
- **C. A drop, a create, and every row.** The costs of B, and it loses which column is new.
- **D. `AddColumn` with a separate value for old rows,** as Iceberg and PostgreSQL have. It is needed only once a default can change, for which SQLite has no form. Until then it is a second copy that can disagree.

A rests on one invariant, to be written in `commit.proto`: **the default of a column never changes after the column is added.** A later form that changes a default must first bring D.

No column IDs and no schema versions on rows are needed. Columns are only appended, so no position ever moves, and the log is always read in order. Dropping or reordering columns would reopen this.

### Existing rows and the cache

- **A. SQLite's `alter table ... add column` on the cache (recommended),** in the live transaction and at replay, through `conn.changeSchema`.
- **B. Create a new cache table and copy the rows.** It avoids short rows, and writes the whole table and its indexes, at each replay too.
- **C. Pad in the engine when it reads.** Every scan, filter, sort, and index runs inside SQLite, so the padding would have to be in all of them.

**When A gives exactly the right rows:**

- The default is a literal alone, or absent. The core declares it as it declares one in a create.
- The table is empty, for every other definition. No row is ever short for an expression default, so SQLite never computes the text behind which the cache hides a tree. SQLite accepted that text on an empty table and refused it on one with rows [run].
- The core writes the new column in exactly the form of `createSQL`. SQLite puts `, ` and the definition after the last column and before a table constraint. The text then equals that of a table created with all its columns, also for `primary key ("b", "a")` and for `unique ("k", "v")` at the end [run].

**Checked on the real engine** [run]: a table made by s4ql was altered through a second connection, in the core's form. s4ql then read the padded rows, inserted, updated, built an index on the new column, and found the old rows by it, and a statement prepared before gave the new columns. An `alter` in another spelling, `N2` without quotes, stopped the instance, as the check of `conn.load` should. A log without the change was refused at replay: "it upserts column 2 of the table "t", which has 2 columns".

**When A does not:** in the case of the next section, and if SQLite changes the text that it writes. The check of `conn.load` finds the second at once, but by stopping the instance, so an upgrade of SQLite needs a test for it.

The change costs one read of the table in the cache, at the statement and at each replay of it. `Conn.Exec` cannot be interrupted by a context, as for a `create index`.

### The trap: a table that the transaction emptied

A definition is conditional if SQLite takes it only on an empty table: `not null` without a default other than NULL, or a default that is an expression.

For `delete from t`, a conditional `add column`, and `insert into t values (1, 3)` in one transaction, the net effect is `AddColumn` and one upserted row. At replay the old row 1 is still there, and SQLite refuses the `alter`. The commit is acknowledged and can never be replayed. An implementation that follows the present order of `spoolCommit` has this fault, and no test that only looks at the live instance finds it.

- **A. Refuse it (recommended).** If the transaction deleted a row that existed when it began, a conditional `add column` is "not supported", and the message names the rewrite: commit the delete first, or drop the table and create it with the column. Both are legal in s4ql, and the second ran [run]. The core knows the case: its temporary table of keys that existed is not empty.
- **B. Write deletes of all those keys first, then `AddColumn`, then the rows.** It takes what SQLite takes, but a key can then appear twice for one table, and the rule of the net effect that the model and the planted bug `keyTwice` rest on becomes weaker.
- **C. Write it as a drop and a create.** Right for an empty table, but the commit must then also create the table's indexes again, in their order.

With A, `AddColumn` can always come before the rows of its table. The order of a commit becomes: dropped indexes; then for each table its drop, its create or its `AddColumn`s in order, and its rows; then created indexes. A column that is added to a table created in the same transaction goes into its `CreateTable`.

The core must check all this itself: at replay, a conditional `AddColumn` on a table with rows is a broken log.

### Defaults that read the clock or draw

- **On a table with rows:** SQLite's `Cannot add a column with non-constant default`. Everything else would be an answer that SQLite does not give.
- **On an empty table:** accepted, stored as a tree, and computed by each later insert as today.

So the common `created_at text not null default current_timestamp` fails on a table with rows, as in SQLite. The way round it: add the column without a default, `update t set created_at = current_timestamp`, and give the value in each insert. A default for later inserts needs a copy of the table. The message is SQLite's, so it cannot say this; [the agent skill](../todo/agent-skill.md) can.

### Writers and readers beside the change

- **A writer that waits** begins after the `alter` has committed and is checked against the new schema. `insert into t values (...)` without a column list can then fail with SQLite's own error.
- **A writer on another instance** that began before a takeover fails as a whole at its swap. It is never padded, merged, or retried by s4ql.
- **An open read** goes on with its snapshot and the old columns. The next read has the new ones.
- **A prepared statement** has no plan to go stale.
- **An `alter` whose outcome is unknown** needs nothing new: the cache rolls back, and the catch-up replays the `AddColumn` if the swap landed.

### The format

- `AddColumn add_column = 7` in `Change`, with `string table = 1` and `Column column = 2`.
- The version stays 0, as for every new kind. An older s4ql refuses the log as of a newer version, so a deploy cannot be rolled back past the first `add column`.
- The cache's layout stays at version 5: an altered table cannot be told from a created one by its text, and SQLite handles the short rows. [inferred]
- The reader checks the column as in a create table, and refuses a missing table name. That the name is free, the 2,000 columns, and the empty table for a conditional definition need the table, so the core checks them.

### With `unique` and keys of several columns

Compared with [unique-2026-12-23.md](unique-2026-12-23.md), as it stood when this was finished. The designs fit.

- **Positions stay valid.** A key, a unique set, and an index hold positions, and a column is only appended.
- **The text of the table matches.** That study leaves open whether SQLite's text after `add column` equals what the core would write for a table with constraints. It does, with `unique` sets before and after the key, if the core writes every constraint after all columns, as `, unique ("c", "b")` [run]. A constraint written on its column would stay in place too.
- **The layout version** rises to 6 for `unique`, not for this.
- **The order within a table.** That study puts deletes before upserts. `AddColumn` goes before both, so that every batch has the new width. Its rule that a batch "lists every column" then holds. Deletes first do not remove the trap, since a key that is deleted and inserted again is only an upsert in the net effect.
- **`unique` on an added column is always refused by SQLite.** The rewrite is `add column` and then `create unique index`. In one transaction this replays in the right order, because created indexes come last.
- **A unique index on an added column with a default other than NULL fails** once the table has two rows. Without a default it succeeds, since NULLs are distinct.
- **The common edits:** both change `createSQL` or its callers, `load`, and `spoolCommit`. Whichever lands second must run the other's profile, and test an added column on a table with constraints.

### What is refused, and what the message says

- **`rename to`, `rename column`, `drop column`, and the constraint forms:** by their own names in place of `ALTER TABLE`, each with its rewrite of section 2. A test runs each rewrite.
- **`add column ... unique`:** s4ql's refusal, "add the column, then `create unique index`". The spec allows its own refusal where SQLite would give an error. Before unique indexes are built, SQLite's error is the better answer.
- **`add column ... primary key`:** s4ql's refusal: create a new table and copy.
- **`references`, `check`, `generated`, `collate`, other types, and defaults of another type:** as in `create table`, by the same code of the pass (`recognizer.column`).
- **The conditional definition on an emptied table:** above.

SQLite's errors in SQLite's order hold for the rest. `too many columns on sqlite_altertab_t` is copied as it is.

### What checks it

- **The oracle:** both sides run the same `alter table`, and the results and errors are compared. This cannot find a fault that SQLite's padding has on both sides.
- **An independent model:** the core's model in Go (`internal/core/model_test.go`) appends the default to each row itself.
- **A twin:** a table created with all its columns, whose rows are inserted with the default written out, must equal the altered table for every query, by index and by scan.
- **Replay:** after each sequence, an empty cache built from the log must have the same rows and the same schema text as the live one.
- **A profile of its own,** in a slot that the lead reserves. It draws each type, nullability, and default, literal and expression, on tables that are empty, full, and emptied in the transaction; added columns in `where`, `set`, `order by`, joins, indexes, upserts, and `returning`; several columns in one transaction; and roll backs to a savepoint and in full.
- **The workload `turns`** adds a column to `relay` on one instance, so that the other learns it after a takeover.
- **Races in the simulation:** a read that is open across the `alter`; a writer that waits for it; a crash between the swap and the commit of the cache; an unknown outcome; and a delayed swap of an `alter` after a takeover, which must fail.
- **An upgrade test for SQLite:** the text after `alter table` equals `createSQL`, over generated tables.

**Planted bugs worth having:**

| Bug | What it does | Found by |
| --- | --- | --- |
| `addColumnLost` | The commit leaves out the change | Replay, also where no later row shows it |
| `addColumnLate` | The change comes after the rows | Replay |
| `addColumnNull` | Replay adds the column without its default | Old rows after a restart |
| `addColumnEmptied` | The refusal of the trap is missing | Replay of an acknowledged commit |
| `addColumnCreated` | A table created in the transaction is written without the column | Replay |
| `addColumnKept` | A roll back to a savepoint keeps the change in the commit | Replay against the live rows |
| `addColumnNullable` | `not null` is lost at replay | A NULL that is accepted after a restart |
| `tableKept`, `columnsKept`, `defaultKept` | They exist; their list of schema changes gains the new plan | `turns` |

### Telemetry

`statement.kind` gains `alter_table`, with `statement.table`. A new attribute with the name of the column is optional; names of tables and indexes are in events already. The commit counts the change as one, as it does a create index. The duration is in the statement's span.

### The order of the steps

1. **The format:** `AddColumn`, its checks, samples, and fuzz tests.
2. **The core:** `Tx.AddColumn`, the order of the commit, replay, savepoints, the emptied table, the model, and the core's planted bugs and simulation. The trap is closed here, before any SQL can reach it.
3. **The statement pass:** `add column` with the column rules of `create table`, and the named refusals of the other forms.
4. **The engine and the driver:** SQLite's errors in order, a read-only transaction, texts of several statements, and tests against SQLite.
5. **The generated checks:** the profile, the twin, `turns`, the races, and the engine's planted bugs, at the nightly's sizes.
6. **The rewrites:** the messages and the tests that run them. `unique` names `create unique index` once that is built.

### Where the spec needs wording, or is silent

- **"the rows a commit inserted or changed [...] and its schema changes, as the net effect of the commit".** An `AddColumn` gives every existing row a value that no commit lists. The spec should say whether a schema change may do that. Nothing in it does today.
- **"Where the database stores an expression to compute later, such as the default of a column".** The default of an added column also says what older rows hold. The spec is silent on whether a default can change once its column exists; the design needs that it cannot.
- **"One write transaction at a time" and "Each read transaction sees one consistent state of the cache".** Both cover schema changes, but the spec never says that a schema change is transactional like any other write.
- **"Replaying the log applies these results and does not run SQL."** Replay runs an `alter table` of the core's own on the cache, as it runs a `create index`. The sentence means the application's SQL. A clarification at most.
- **"It holds the same tables and rows as the database".** True of what a read gives, not of the bytes. No change needed.
- **Named rewrites.** That a refusal says what to write instead is in `AGENTS.md`, not in the spec.

The [roadmap](../roadmap.md#schema) also needs a change when it is built: it lists `alter table` as undecided.

## What was not verified

- **No prototype of `AddColumn` was built.** The cache's side ran on the real engine; the order of the commit and the failure of the trap at replay follow from the code and from SQLite's measured refusal.
- **The browser's build of SQLite,** which the simulator uses, was not run. It needs `pragma_quick_check` as a table.
- **The speed** was measured once, on a loaded machine, and not for tables larger than about 70 MB.
- **F1's paper** was read only as its abstract. The reason for its states is from summaries. The states of a plain `add column` in TiDB were not found.
- **SQLite's forum and tickets** refuse automated readers. A ticket on `insert ... select` between tables with short rows, and a post on 3.32.2 where a second added column took the default of the first, were seen only as search results. In 3.54.1 several added columns each read their own default [run].
- **LiteFS and rqlite** on `alter table`: no source of their own found.
- **PostgreSQL's fix** for defaults of domains: the release was not found.

## Sources

Code: `sqlite3AlterFinishAddColumn` and `sqlite3AlterBeginAddColumn` in `internal/sqlite/c/sqlite3.c`, and the files of s4ql named above. SQLite: [ALTER TABLE](https://sqlite.org/lang_altertable.html), [file format](https://sqlite.org/fileformat2.html), [changes](https://sqlite.org/changes.html). PostgreSQL also: [a volatile default that writes, 2025](https://www.postgresql.org/message-id/bf4d04eecf4fe9830ce2674c3644b405ad978aa0.camel%40j-davis.com), [fast defaults in 11](https://brandur.org/postgres-default). Every other source is linked where it is used.
