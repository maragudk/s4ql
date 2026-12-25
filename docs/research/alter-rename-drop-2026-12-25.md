# `rename column`, `rename to`, and `drop column`: a design study

Date: 2026-12-25. **Question:** how s4ql should record, apply, replay, and check `alter table ... rename column`, `rename to`, and `drop column`. **Decided before this study:** all three are built after foreign keys, in that order, each its own step ([gaps-2026-12-25.md](gaps-2026-12-25.md)). **Studied:** s4ql `main` at `c15eca84` and the branch `foreign-keys` at `6d9f83fc`, which lands first; SQLite 3.54.1, the pinned source built with `internal/sqlite/options.h`; other engines' documentation, source, and issue trackers on this date.

**Marks:** [run] measured here; [code] read in source; [doc] read in documentation; [issue] a report in an issue tracker, not reproduced; [search] seen only in a search result; [inferred] concluded. Paths in `internal/` are of `foreign-keys`. Nothing of the design is built in s4ql.

## Summary

- **The log names a table by its name and a column by its position.** A name or a position means what it means at that point of the log, and replay reads the log in order. So a rename needs no history and no id, and a drop shifts later positions from that point on.
- **Three new changes:** `RenameColumn` (table, position, new name), `RenameTable` (table, new name), `DropColumn` (table, position). None lists a row. Logs of before still read, and an older s4ql refuses the new ones.
- **One rule changes: the order inside a commit object.** Today each table's changes stand together. They must become: dropped indexes; then every change of a table's schema, across all tables, **in the order in which the transaction made them**; then the rows; then created indexes.
- **The present order is wrong with renames.** In a model on real SQLite with 36,000 random commits, the executed order replayed every commit exactly. Of 4,500 databases, today's order gave 203 a commit that could not be replayed, and 11 a foreign key with a wrong parent, silently.
- **SQLite's own `alter table` does the work on the cache,** live and at replay. Its text was the core's own text in all 60,368 tables compared. No layout change is needed for renames.
- **SQLite drops a column with a foreign key that is written on the column,** although its documentation says otherwise. That gives s4ql a way to drop two tables that reference each other.
- **Strongest argument against:** SQLite runs the change in s4ql, at replay, and in the oracle, so a fault in it agrees with itself. And one existing leniency turns a lost `DropColumn` into wrong rows without an error (section 5). A model in Go and a stricter replay answer the two.

## 1. How s4ql names things in the log today

| Thing | Named by | Where [code] |
| --- | --- | --- |
| The table of any change | Name | `proto/s4ql/v1/commit.proto` |
| The columns of `UpsertRows` | Positions, once per batch | `UpsertRows.columns` |
| The key of `DeleteRows` | Values in key order, no column | `PrimaryKey` |
| The primary key, `unique`, child columns of a foreign key, columns of an index | Positions | `CreateTable`, `UniqueConstraint`, `ForeignKey.columns`, `IndexColumn` |
| **The parent of a foreign key, and its columns** | **Names** | `ForeignKey.parent`, `parent_columns` |
| An index | Name | `CreateIndex.index`, `DropIndex.index` |

- **`AddColumn` appends.** "The position of no other column changes" is in its comment. The add-column study said that no ids are needed because "no position ever moves", and that "dropping or reordering columns would reopen this". Section 4 closes it again.
- **Replay looks each name and position up in the cache as it is then** (`existingTable`, `applyUpsertRows` in `replay.go`). It applies one commit object after its parent, so the cache always has the schema under which the commit was written.
- **Rows are written from the final state.** A transaction keeps only the keys that it touched, and reads the rows back at the commit (`spoolTouched`, `tx.go`). So rows written before an `alter` in the same transaction come out in the shape after it.

**Shown on the real core** [run]. A test in a scratch copy altered the cache with `Tx.ExecCache`, in the core's quoting, without a change in the log:

| Commit | In the log | The live table |
| --- | --- | --- |
| Create, two rows, index on `b` | `create t(k*0,a,b)`, `upsert t [0 1 2] 1,10,100`, `create index i on t(2)` | |
| Rename `a` to `z`, write row 1 | `upsert t [0 1 2] 1,11,100` | `k, z, b`, accepted by the check of `conn.load` |
| Drop `z`, write row 1 | `upsert t [0 1] 1,111` | `k, b`; the index is now on position 1 |

A new cache built from that log had the old name and the right rows after the rename. **After the drop it had the row `1, 111, 100`: the value of `b` in column `a`, and no error.** That is the fault that a forgotten or misplaced `DropColumn` gives.

**What follows:** a rename is one small change. A drop is one small change if everything after it, and nothing before it, counts positions without the column.

## 2. What SQLite 3.54.1 does

On `strict, without rowid` tables. All [run] unless marked. "Prepare" errors come before the statement runs.

### Errors

| Statement | Answer (code 1) | When |
| --- | --- | --- |
| Any, table missing or the name is an index | `no such table: nosuch` | Prepare |
| Rename or drop a missing column | `no such column: "nosuch"`, with the text as written | Prepare |
| Rename column to a name that the table has | `error in table t after rename: duplicate column name: b` | Step |
| Rename column to itself, or to another case of its letters | Accepted | |
| Rename table to a table or index that exists, **or to itself in any case** | `there is already another table or index with this name: T` | Prepare |
| Rename table to `sqlite_x` | `object name reserved for internal use: sqlite_x` | Prepare |
| Drop a column of the primary key | `cannot drop PRIMARY KEY column: "k"` | Prepare |
| Drop a column with `unique` written on it | `cannot drop UNIQUE column: "s"` | Prepare |
| Drop a column of `unique (c)` after the columns, also of one column | `error in table t after drop column: no such column: c` | Step |
| Drop an indexed column | `error in index i after drop column: no such column: a` | Step |
| Drop a column of a `foreign key (...)` after the columns, also of one column | `error in table c after drop column: unknown column "u" in foreign key definition` | Step |
| **Drop a column with `references` written on it** | **Accepted: the key goes with the column** | |
| Drop a column with its own `check` | Accepted; one in another `check` or a generated column is refused | Step |
| Drop a column that a view or trigger reads | `error in view v after drop column: no such column: z` | Step |
| Drop the last column outside the key | Accepted; the rows stay | |
| Two actions, `if exists`, `rename to main.d` | `near ",": syntax error` and the like | Prepare |

- The documentation lists "The column is used in a foreign key constraint" as a reason to fail ([lang_altertable](https://sqlite.org/lang_altertable.html)) [doc]. That holds only for the form after the columns.
- **A referenced column can never go,** since it is in the key, in a `unique`, or in a unique index, and `drop index` is refused in s4ql while a key needs it.
- Under `pragma query_only`, prepare errors come first, then code 8, before the step errors.
- `changes()` stays as it was.

### What a rename rewrites

- **`rename column`** rewrites the table, its constraints, its indexes, and the `references` of other tables. A default names no column. Views and triggers follow too; s4ql has none.
- **`rename to`** rewrites the table, its indexes, SQLite's `sqlite_autoindex_` names, references of the table to itself, and those of other tables. **It does so with `foreign_keys` off too,** as replay runs. Only `legacy_alter_table = on` stops it, which nothing in s4ql sets.
- The rows and the order of the indexes in `sqlite_schema` do not change.
- **The text.** SQLite keeps the text and replaces only the names, quoted where they were or need to be. For a table that the core wrote, the result is what `table.createSQL` writes, also with composite keys, `unique` before and after the key, foreign keys, the stored form of an expression default, and names with quotes, spaces, and non-ASCII letters: 60,368 of 60,368 tables. `conn.load`, which compares that text, therefore keeps working.

### Transactions, broken schemas, and cost

- Each statement takes part in a transaction, and `rollback to` and `rollback` undo it. After a rename, the old name gives `no such column` or `no such table`. Dropping a column and adding one of the same name gives all rows the new default. A swap through a third name works.
- An unrelated broken view makes every rename and drop fail. The cache has no view.
- **A drop rewrites every row; a rename writes only the schema.** On 300,000 rows of about 80 bytes, at a load of about 40: rename column 1 ms, rename to under 1 ms, add column 148 ms, drop column 613 ms. With 300 tables, `rename to` took 31 ms, since SQLite parses the whole schema.
- Under a lowered length limit, a longer name can fail with `string or blob too big` (18), through the text of the table, **of an index, or of a child table**.

## 3. What other engines do

| Engine | A column's identity | Rename | Drop | Source |
| --- | --- | --- | --- | --- |
| PostgreSQL | `attnum`, never reused | Catalog only | `attisdropped`: "still physically present in the table, but is ignored by the parser" | [pg_attribute](https://www.postgresql.org/docs/current/catalog-pg-attribute.html), [ALTER TABLE](https://www.postgresql.org/docs/current/sql-altertable.html) [doc] |
| MySQL 8.4 | Position, with a version per row | Instant | Instant by default; at most 64 row versions, 255 since 9.1. An instant rename of a referenced column fails | [online DDL](https://dev.mysql.com/doc/refman/8.4/en/innodb-online-ddl-operations.html) [doc] |
| CockroachDB | `ColumnID` in the table's descriptor; foreign keys and indexes hold ids | Descriptor only | Staged across nodes | [structured.proto](https://github.com/cockroachdb/cockroach/blob/master/pkg/sql/catalog/descpb/structured.proto) [code], [online schema changes](https://www.cockroachlabs.com/docs/stable/online-schema-changes) [doc] |
| DuckDB | Names in the logged change (`RenameColumnInfo`, `RemoveColumnInfo`) | Refused while something depends on the table, such as an index | The same | [alter_table_info.hpp](https://github.com/duckdb/duckdb/blob/main/src/include/duckdb/parser/parsed_data/alter_table_info.hpp) [code], [ALTER TABLE](https://duckdb.org/docs/lts/sql/statements/alter_table.html) [search] |
| Iceberg | Field id, new for each added field | "must change the name, but not the field ID" | Removes the field from the schema; files stay | [spec](https://github.com/apache/iceberg/blob/main/format/spec.md) [doc] |
| Delta Lake | Without column mapping, the name; with it, a fixed physical name and an id | Metadata only, with mapping | The same | [PROTOCOL.md](https://github.com/delta-io/delta/blob/master/PROTOCOL.md#column-mapping) [doc] |

**Why Iceberg and Delta need ids, and s4ql does not.** Their readers open an old file with today's schema. Iceberg says it exactly: "Formats that track columns by name can inadvertently un-delete a column if a name is reused", and formats that track by position "cannot delete columns without changing the names that are used for each column" ([evolution](https://iceberg.apache.org/docs/latest/evolution/)) [doc]. s4ql never reads an old commit with a later schema: replay carries the schema along. **This ends if commit objects are ever read out of order,** such as by a reader of one commit alone, or a merge of branches. A snapshot is no such case: it would hold a schema and rows of one point.

### Bugs worth learning from

- **Turso [#5640](https://github.com/tursodatabase/turso/issues/5640):** changes stored by position were read with the client's current schema after a drop and an add, and values went to the wrong columns, silently. *Read a position with the schema of its point in the log.* [issue]
- **Turso [#12554](https://github.com/tursodatabase/turso/issues/12554):** `drop column house` and `rename column wand to house` in one transaction could not be replayed. The log had only the final table, and the replica guessed the steps and ran renames before drops. *Record the steps, in their order.* [issue]
- **Turso [#10151](https://github.com/tursodatabase/turso/issues/10151):** renames recorded nothing in the change log. [issue]
- **DuckDB [#25548](https://github.com/duckdb/duckdb/issues/25548):** a `rename to` that failed or was rolled back left the new name in memory. The next insert was logged under it, and the database did not open. *Test the rename that is undone, and a write after it.* [issue]
- **DuckDB [#20570](https://github.com/duckdb/duckdb/issues/20570):** `update` and then `drop column` in one transaction failed at the commit. [issue]
- **Iceberg [#19287](https://github.com/apache/iceberg/issues/19287):** after two columns swapped names, statistics were computed for the wrong one, because a call used an older schema. [issue]
- **Iceberg [#11650](https://github.com/apache/iceberg/issues/11650):** a renamed column read as NULL from a file without ids, which is matched by name. [issue]
- **Trino on Hive [#6316](https://github.com/trinodb/trino/issues/6316):** after a rename, old Parquet files gave the old values or NULL, depending on a setting that chooses name or position. [issue]

## 4. The proposed design

### The changes of the format

| Change | Number in `Change` | Fields |
| --- | --- | --- |
| `RenameColumn` | 8 | `table`; `column`, a position; `name`, the new one |
| `RenameTable` | 9 | `table`; `name`, the new one |
| `DropColumn` | 10 | `table`; `column`, a position |

- **A position, not the old name,** as for an index: "a position cannot disagree with the table the way a second copy of a name could" (`internal/format/README.md`).
- **What each does to the rest is a rule in its comment.** `RenameColumn` and `RenameTable` change every foreign key that names the column or table, in every table. `DropColumn` takes the foreign keys of that column alone with it, and lowers each later position by one, in the key, the constraints, the indexes, and all that follows in the log.

**Alternatives:**

- **Ids for columns and tables.** They cost a second numbering in every change and in the cache, and logs of before have none. They solve reading out of order, which s4ql does not do. Rejected.
- **A dropped position that stays taken,** as in PostgreSQL. Positions then never move, but every batch, key, and index needs a translation between the log's numbering and the cache's, which is itself a place for silent faults. Rejected.
- **The final schema of each table.** It loses which column became which (Turso #12554). Rejected.
- **A drop, a create, and every row.** Correct, and it is today's rewrite. It writes the table to the log again for one name, and reaches the size limit of a commit object. Rejected.

**Older logs are read:** their order stays valid and nothing changes meaning. Version 0 stays. An s4ql from before refuses a log at its first new change, with the error for a newer version, so a deploy cannot go back past the first rename.

### The order in a commit object

1. Dropped indexes, as today.
2. **Every change of a table's schema, across all tables, in the order in which the transaction made it:** `CreateTable` as the statement created it, `DropTable`, `AddColumn`, `RenameColumn`, `RenameTable`, `DropColumn`.
3. The deleted and then the upserted rows of each table, under its last name and with its last positions.
4. Created indexes, with the last names and positions.

A table that the transaction created and dropped leaves nothing, as today: all its changes are taken out.

**Why it is right.** Replay runs the statements that the live cache ran, in their order, from the same schema, so it gets the same schema. Only three things differ from the live run, and each is safe:

- **Rows arrive later.** Only an `AddColumn` that needs an empty table looks at rows. For a table of before, `ErrTableEmptied` covers it already. A table that the commit creates is empty then.
- **Indexes go earlier and come later.** Fewer indexes and fewer taken names can only allow more. A unique index is built once the rows are there.
- **The enforcement of foreign keys is off,** and SQLite still rewrites the references.

**Why today's order fails:**

- **A name that is not free.** `drop table a; alter table b rename to a` fails at replay if `b` was changed first, since its changes then stand before the drop. So does the usual rebuild: create `t_new`, copy, `drop table t`, rename `t_new` to `t`.
- **A foreign key to the wrong column, silently.** `p` swaps the names of `x` and `y` in three renames, and then `create table c (... references p (y))`. If the create stands first, the renames rewrite it to `p (x)` [run]. The reverse holds for a create that is written with its final text.

**The reader's check:** the three new changes never stand after a row of the same commit object. The reader refuses that as malformed. It also protects `displaced`, which keeps rows by the name of their table.

### The transaction in the core

- **An entry belongs to a table, not to a name.** `Tx.tables` is keyed by the folded name, and one entry holds a drop and a create of the same name. With a rename, the entry moves to the new name, and the old one is free for another table. A dropped table keeps an entry that no name finds.
- **`touched` and `existed` stay right.** They hold key values by their place in the key, and no key column can be dropped.
- **The list of schema changes** replaces `created` and `added` as what is written. `created` stays as a flag. A savepoint keeps the length of the list, and `RollbackTo` cuts it and rebuilds the map.

### The cache

- **`conn.changeSchema` runs SQLite's `alter table`** with quoted names, live and at replay, in the transaction that also sets the cache's position. So a crash leaves the state before or after, never between.
- **The core looks the table up again after it,** as `addColumn` does, and after a rename also every table that references it. That compares the text with `createSQL`.
- **`s4ql_foreign_keys`** holds `child` and `parent` by name. `rename to` updates both, and `drop column` numbers the keys of the table again (`recordForeignKeys`). `loadActions` compares the parent's name and the number of keys, so a forgotten update is found at the next lookup.
- **The length limit.** After a rename, no statement in `sqlite_schema` may be longer than the limit, also of an index or a child. Otherwise roll back to a savepoint and give `ErrTooLongForCache`, as `add column` does.
- **The layout stays at version 7** for the two renames. The drop needs one more fact, below.

### What each does to its surroundings

| | Rename column | Rename to | Drop column |
| --- | --- | --- | --- |
| Rows | None written | None written | None in the log; SQLite rewrites the table in each cache |
| Index, `unique` | Follows | Follows | Refused; drop an index first |
| Primary key | Follows | Follows | Refused for each column of it |
| Default | Goes with the column | Stays | Goes with the column |
| Foreign key of the table | Follows | Follows | On that column alone: goes with it. Otherwise refused |
| Foreign key to the table | Follows | Follows | Cannot arise: a referenced column is in a key or `unique` |

**How a foreign key was written matters.** SQLite takes `drop column` for `a int references p (id)` and refuses it for `foreign key (a) references p (id)`. The log and the cache do not tell the two apart (`newForeignKeys`). s4ql must refuse what SQLite refuses, so `ForeignKey` gets a field that says that the key was written after the columns, `s4ql_foreign_keys` gets a column for it, and the cache's layout rises to 8. A log without the field reads as written on the column. If the branch `foreign-keys` can take the field before it lands, no log lacks it.

**Dropped values stay in the log,** as those of a deleted row do: commit objects are immutable. An application that drops a column to erase data must know this.

### Writers and readers beside the change

- **Another writer waits,** begins after the commit, and sees the new names. A writer on an instance that lost the lease fails at its swap.
- **An open read keeps its snapshot** and the old names. The next one has the new names.
- **A prepared statement is text,** looked up at each run. After a rename it gives `no such column`, as SQLite does.

## 5. Replay: where a silent fault would hurt most

| Sequence | Danger | What the design does |
| --- | --- | --- |
| A row written before and after a rename or drop, in one commit | Two shapes of a row in one commit | Each row is read back once at the commit, in the last shape |
| Drop `a`, add `a` with another type | Old values under the new column | Two changes in their order; old rows get the new default, touched rows list theirs |
| Rename `a` to `b` and `b` to `a`, through a third name | A net effect has no order that works | Three changes in their order; no positions move |
| Drop `a`, rename `b` to `a` | Rename before drop fails (Turso #12554) | The executed order |
| Rename `t` to `u`, create a new `t` | Rows of one table under the other's name | Entries by table; rows come last, under last names |
| Drop `t`, rename `t_new` to `t` | The name is taken | The executed order |
| Add a key to a new table, then rename that table | The key names a table that does not exist | `AddColumn` holds the name of its moment, and the rename follows it |
| Create `c` that references `p`, rename in `p` before or after | The key moves to another column | The same |
| Rename, then `rollback to` | A name that was undone goes into the log (DuckDB #25548) | The savepoint cuts the list and moves the entry back |
| Create a table, rename it, drop it | A drop of a name that is not there | All its changes are taken out |
| A cache that is behind the first change | A commit read with a later schema | The cache is at a position, with the schema of that position |
| A checkpoint in between | None | It moves SQLite's pages and knows no tables |
| An unknown outcome of the swap | The change applied twice or never | The catch-up replays the commit object if it is in the log |

### The model

A Python program (`model.py`, in the scratch directory of this study) drives SQLite 3.54.1. A live database runs random transactions of 1 to 14 steps: rows, creates, drops, both renames, added and dropped columns, indexes, unique constraints, composite keys, and foreign keys. It uses four table names and five column names, so that names are reused all the time. Each commit is written in one of three orders and applied to a second database with foreign keys off. All rows and the whole of `sqlite_schema` must then be equal. A database stops at its first fault.

| Order | Databases of 4,500 with a fault | Of which silently wrong |
| --- | --- | --- |
| Executed order | 0, over all 36,000 commits | 0 |
| Executed order, without tables that were created and dropped | 0, over all 36,000 commits | 0 |
| Per table, as `spoolCommit` does today, with created tables in their final form | 214 | 11, each a foreign key to a wrong name, with the right rows |

The runs made about 15,300 table renames, 23,300 column renames, 10,700 drops of a column, and 9,900 additions. The model does not cover savepoints, expression defaults, the length limit, or a fault that SQLite makes on both sides.

### One change to make first

**Replay should refuse an `UpsertRows` that does not list every column,** which it takes today for a table without unique values (`applyUpsertRows`). Nothing writes one yet ([storage-formats.md](../todo/storage-formats.md)). Because it is taken, the lost drop of section 1 gave wrong rows instead of an error. A refusal turns every error in the number of columns into `the log is broken`. The format can keep the field for the day that a writer uses it, and that writer must then say how many columns it counts from.

## 6. What is refused, and what the message says

SQLite's errors of section 2 come as they are, and where the rewrite helps, s4ql adds it beside the message, as for foreign keys. s4ql's own refusals:

| Case | Rewrite in the message |
| --- | --- |
| Drop a column of the primary key (SQLite's error, with advice) | In one transaction: create a table without the column, read all rows and insert them, drop the old table, rename the new one to the old name, create the indexes again |
| Drop a column in a `unique` constraint. SQLite's text depends on how the constraint was written, which the log does not hold | The same |
| Drop a column of a `unique` or plain index (SQLite's error, with advice) | `drop index i` first, then the drop, then the index again without the column |
| Drop a column of a key written after the columns, or of one of several columns (SQLite's error, with advice) | The rebuild above |
| Rename a table to `s4ql_...` | Another name, as `create table` says |
| Rename to an empty name or one in single quotes, which SQLite takes | As `create table` refuses them |
| Rename a table to another case of its letters (SQLite's error, with advice) | Two renames, through a third name |

- **The rebuild cannot start with `drop table` while another table references it.** The advice keeps the present part for children. SQLite's own recipe, a copy and a rename, has a trap: renaming the *old* table away first takes the children's references with it.
- **Not refused:** dropping the last column outside the key. SQLite takes it, and s4ql has tables with only a key.
- **`drop table` of two tables that reference each other** gets a rewrite for the first time: `alter table a drop column b`, then drop `b`, then `a` [run in SQLite]. Its message should name it.
- The rebuild with a rename at its end ran in SQLite [run]. The builder's test must run each advice in s4ql, as `TestEngine_alterRewrites` does.
- **The messages of the forms that stay refused,** `alter column` and `add check`, can name the shorter rebuild once `rename to` runs.

## 7. What checks it

- **The oracle** compares answers, errors, and codes. SQLite makes the change on both sides, so it cannot find SQLite's own fault.
- **A model in Go,** in the style of `stmttest.RuleOfAdd`, that renames and drops in its own rows. It judges the names in `select *`, the positions, and the values.
- **A twin:** a table created in its last shape and filled again must give the same for every query, by index and by scan.
- **Replay after every commit,** into an empty cache and into one that was warm at an earlier commit. Rows, `sqlite_schema`, and `s4ql_foreign_keys` must be equal.
- **A profile of its own for each step,** in a slot that the lead reserves, with few names so that they collide. Most of its transactions hold several schema changes and rows of the same tables before, between, and after them, with savepoints that are rolled back.
- **A search for commits that do not replay:** a few thousand random transactions at the core, as in the model, with fault, crash, and takeover between the swap and the cache.
- **Old logs continued:** a sample log of before, one with foreign keys, and one with added columns, each continued with the new changes and replayed whole.
- **An upgrade test for SQLite:** its text after each `alter table` equals `createSQL`, over generated tables.
- **The nightly's sizes** for `TestDifferential`, `TestSimulation`, and the planted bugs, since the order in the commit object changes for every transaction with a schema change.

**Planted bugs worth having:**

| Bug | Found by |
| --- | --- |
| The commit leaves out a rename, or a drop | Replay |
| Schema changes per table, as before | Replay, with colliding names |
| Two renames in reverse order | Replay |
| Rows written with the positions before the drop | Replay, the model |
| Replay drops the column after the one that is named | Replay, the model |
| A rename that `rollback to` undid stays in the list | Replay |
| The entry stays under the old name after `rename to` | Replay, with a new table of the old name |
| `s4ql_foreign_keys` keeps the old parent | The next lookup; a `delete` with a cascade |
| The numbers of the keys stay after a drop | The next lookup |
| A drop of a column takes the wrong key's action | A cascade in the model |

## 8. The order of steps

1. **`rename column`.** Needs foreign keys on `main`. It brings the executed order, the list of schema changes, the stricter replay of section 5, and the check of the reader. These come first within the step, as a commit of their own that changes no statement, so that the present suites judge them alone.
2. **`rename to`.** Needs the list of step 1. It brings entries by table, the update of `s4ql_foreign_keys`, and the shorter rebuild in the messages.
3. **`drop column`.** Needs step 1 for the order and step 2 for its advice. It brings shifting positions and the field of the foreign key.

**In parallel:** the recognition of all three forms in the statement pass with their errors, and the models and profiles in `stmttest`, can be written beside step 1. The core and the format cannot: all three steps change `spoolCommit`, `Tx.tables`, and `apply`.

## 9. The spec, and questions for the product owner

The spec does not mention `alter table`, and needs nothing for the statements. Two of its sentences touch the design.

1. **The order of schema changes in a commit.** The spec says that a commit object records rows, deleted keys, "and its schema changes, as the net effect of the commit". With renames, schema changes have no net effect that can be written without an order.
   - (a) Say it: "the rows and keys as the net effect of the commit, and its schema changes in the order in which they were made".
   - (b) Leave the sentence, and read "net effect" loosely.
   - **Recommended: (a).** The order is what makes replay right.
2. **Dropped data stays in the log.** With no snapshots, the values of a dropped column, like those of a deleted row, stay in S3 for as long as the log does.
   - (a) Say so in the spec, for both.
   - (b) Say it only in the documentation for users.
   - (c) Leave it until erasing is designed.
   - **Recommended: (a),** in one sentence. `drop column` looks like erasing, and a reader of the spec should not have to conclude this.

## Not confirmed

- Whether the 24 applications drop columns with a key, an index, or `unique`: the gaps study counts statements, not their columns.
- The behaviour of the engines in section 3 was read, not run.
- The costs were measured on one busy machine, once.
