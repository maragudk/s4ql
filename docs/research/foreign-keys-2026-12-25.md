# Foreign keys: a design study

Date: 2026-12-25. **Question:** how s4ql should record, enforce, and replay foreign keys. It feeds the design that goes to Markus before a builder starts ([todo/schema.md](../todo/schema.md)). **Decided before this study:** they come after `unique` and composite keys, and they are always enforced, with no `pragma foreign_keys = off`. **Studied:** s4ql at `51e2c50d`; SQLite 3.54.1, the pinned source, built as a shell and a library with `internal/sqlite/options.h`; 24 applications' repositories; other engines' documentation and issue trackers on this date.

**Marks:** [run] measured here with that SQLite; [code] read in s4ql, SQLite, or the named source; [doc] documentation; [issue] a report in an issue tracker, not reproduced here; [inferred] a conclusion of this note. No part of the design was built in s4ql.

## Summary

- **A check inside the write transaction is enough.** s4ql has one writer, and a commit is refused unless its parent is the head. The log needs no order across tables and no trace of the check.
- **Recommended:** the cache declares each foreign key in its tables, deferred and *without its action*. SQLite counts violations. s4ql reads that count after each statement, and gives SQLite's error 787 if any is open. s4ql carries out the actions itself, so that every child row it changes is in the commit.
- **Replay runs with SQLite's enforcement off, and runs no action.** In a model of 9,000 random valid commits, this was always right. With enforcement on, as every cache connection has it today, and with the actions declared, replay gave wrong rows silently in 11% of them.
- **The end of the statement is SQLite's own moment for this check,** so unlike `unique`, s4ql fails where SQLite fails, whatever the row order.
- **First:** `no action`, `on delete cascade`, and `on delete set null`, with composite and self-referencing keys. **Refused first:** `restrict`, `set default`, `on update` actions, deferred constraints, and `match`.
- **Strongest argument against:** SQLite's counter would judge both s4ql and the oracle, so a fault in it, or in how the cache declares the key, agrees with itself. And with enforcement off, replay accepts an invalid commit silently (all 1,696 in the model). The design therefore stands on an independent check in the tests, described in section 7.

## 1. How s4ql works today

| Fact | Where [code] |
| --- | --- |
| One write transaction at a time: `Begin` takes the writer lock, then `begin immediate` | `internal/core/tx.go:135` |
| The manifest swap comes first, and the cache commits after it (`publish`, then `commitCache`) | `tx.go:1987`, `tx.go:2135` |
| **SQLite's enforcement is already on for every cache connection, also in replay** | `internal/sqlite/options.h:27`, `sqlite_browser.go:67` |
| A commit is spooled as: dropped indexes; then each table in the order first changed (drop, create with all rows, or added columns, deletes, upserts in key order); then created indexes | `tx.go:1391` |
| A transaction records the keys it touched. A row that SQLite's own cascade changed would not be recorded | `tx.go:637` |
| Replay applies a commit in one cache transaction, and tracks rows displaced by a unique constraint | `internal/core/replay.go:64`, `:214` |
| A table without a unique constraint is written with `insert or replace`, because "the table has no triggers and no foreign keys" | `internal/core/cache.go:1304` |
| An update that changes the primary key deletes the old row and inserts the new one | `internal/engine/operator.go:1922` |
| A delete stops with an internal error if a row it found is gone | `operator.go:2029`, `:2037` |
| A cache table must match, text for text, what the core writes, so a foreign key in it is refused today | `cache.go:1097`, layout version 6 at `:26` |
| `CreateTable` has fields 1 to 5. An unknown field makes an older reader refuse the commit | `proto/s4ql/v1/commit.proto` |

**What follows for enforcement** [inferred]. A transaction reads the head's state, and nothing else can commit in between. So a statement that leaves no violation in the cache leaves none in the log. Turso shows the alternative: two concurrent transactions, one deleting a parent and one adding a child, both commit ([issue 5955](https://github.com/tursodatabase/turso/issues/5955)).

**The check must not wait for the cache's commit.** That comes after the manifest swap, so a failure there would leave the log with a commit that the caller was told had failed.

`unique` set the precedent for a list of constraints in `CreateTable`, for errors that carry advice beside SQLite's message, and for replay by net effect. `add column` set the one for a column that arrives later.

## 2. What SQLite does

All on `strict, without rowid` tables unless noted. [run] unless marked.

### Declaring

- Inline `references p (k)`, table-level `foreign key (a, b) references p (x, y)`, a `constraint` name, and self-references all work. `references p` alone means the primary key. The name never appears in an error.
- The parent key must be the primary key, a `unique` constraint, or a full unique index, in any column order. A partial index or one with another collation does not count.
- **A wrong parent is accepted at `create table`** and fails later: `no such table: main.p`, or `foreign key mismatch - "c" referencing "p"` (code 1), on statements that never touch the key. Only faults visible in the child alone fail at once, such as `unknown column "zz" in foreign key definition`.
- `match` is parsed and ignored ([doc](https://sqlite.org/foreignkeys.html)). Any NULL in a composite child key passes.
- Types need not agree: an integer child 7 matches the text parent `'7'`. Which side's affinity decides was not even consistent up to 3.54; 3.55 changes it ([Turso issue 14053](https://github.com/tursodatabase/turso/issues/14053), citing SQLite's check-in `feb6d3a3016d`) [issue].

### Checking

- **An immediate key is checked at the end of the statement** ([doc](https://sqlite.org/foreignkeys.html)). `update p set k = k - 1` with children, a child inserted before its parent in one statement, and a row that references itself all succeed.
- The error is `FOREIGN KEY constraint failed`, 787. It names no table or constraint. Any row's own error (`unique`, `not null`, overflow) wins over it. `returning` gives no row.
- `restrict` fails at once for each row, also when the final state is valid.
- Deferred keys are checked at `commit`, which fails with 787 and leaves the transaction open.
- With enforcement off, nothing is checked and no action runs. **An orphan already present can hide a new violation:** inserting one orphan and deleting the old one brings the counter back to zero, and the commit succeeds.

### Actions

- `changes()` and `returning` cover only the rows of the statement itself. If a cascade takes a row before the statement reaches it, that row is neither counted nor returned.
- `set null` sets all columns of the key. On a `not null` column it fails with the `NOT NULL` error.
- A cascade of 1,000 levels works. 1,001 fails with `triggers nested too deep`.
- `update p set k = k + 1` can fail on the parent's own uniqueness, cascade or not.
- **Two results depend on the order in which the tables were created:**
  - With `restrict` on one side of a diamond and `cascade` on the other, the delete fails or succeeds.
  - With two keys that share a child column, one `cascade` and one `set null`, the child row is deleted, or stays with NULLs. This is the common tenant schema: `foreign key (t) … on delete cascade` beside `foreign key (t, a) … on delete set null`.

### Changing the schema

- `drop table` of a parent first deletes its rows. Under no action or `restrict` it fails if children exist. **Under `cascade` it silently deletes the children**, also with `pragma defer_foreign_keys = on`.
- `drop index` of the parent key's unique index is allowed. Later statements fail with the mismatch.
- `add column q int references p (k)` works. With a default that is not NULL and rows present: `Cannot add a REFERENCES column with non-NULL default value`.

### Cost

| Case, 100,000 children | Without an index on the child column | With one |
| --- | --- | --- |
| Delete one parent | about 1.7 ms | negligible |
| Delete 2,000 parents | 3.6 s of processor time | 16 ms |
| `insert or replace` of an existing parent | about 3.4 ms | negligible |

Inserting is cheap either way: 100,000 children took 156 ms with enforcement and 137 without. `pragma foreign_key_check` of the whole table took 12.6 ms.

## 3. What other engines do

| Engine | Actions | When checked | Index on the child |
| --- | --- | --- | --- |
| PostgreSQL ([doc](https://www.postgresql.org/docs/current/ddl-constraints.html)) | All, and `set null (column)` | `no action` against the state after; `restrict` at once; can be deferred | Not created; advised |
| MySQL, InnoDB ([doc](https://dev.mysql.com/doc/refman/9.6/en/create-table-foreign-keys.html)) | `cascade`, `set null`, `restrict`; `set default` refused | At once; `no action` means `restrict` | Required, created if missing |
| CockroachDB ([doc](https://docs.cockroachlabs.com/docs/stable/foreign-key)) | All; `restrict` behaves as `no action` | End of the statement | Advised |
| DuckDB ([doc](https://duckdb.org/docs/2.0/sql/statements/create_table.html)) | None; `cascade` not supported | Too early in some cases | Created |
| Turso | All, after SQLite | After SQLite | Not required |
| Delta on Databricks ([doc](https://docs.databricks.com/aws/en/tables/constraints)) | None | Never: "informational only" | None |

Iceberg was not studied. Cloudflare's D1 is the closest to the decision taken for s4ql: enforcement is on, and queries cannot turn it off. It warns that deferring does not stop a cascade when a table is rebuilt ([doc](https://developers.cloudflare.com/d1/sql-api/foreign-keys/)).

### Replication: who applies the cascade

- **MySQL changed its mind.** Before 9.6, InnoDB cascaded below the SQL layer, and the child rows were missing from the row-based log. Replicas cascaded again on their own. Since 9.6 the child changes are row events, written before the parent's, and the replica skips checks and cascades for them ([doc](https://dev.mysql.com/doc/refman/9.7/en/replication-features-foreign-keys.html)).
- **PostgreSQL's** subscriber applies changes with `session_replication_role = replica`, where triggers do not fire by default ([doc](https://www.postgresql.org/docs/18/logical-replication-architecture.html)). Its foreign keys are triggers, so they are not checked there [inferred].
- **SQLite's session extension** has a flag to apply a changeset with every action treated as `no action` (`SQLITE_CHANGESETAPPLY_FKNOACTION`) [code].

All three arrive at the rule proposed here: the log holds the results of actions, and the reader does not run them.

### Bugs worth learning from

All but the last two are Turso's, which rebuilds SQLite's behaviour, as s4ql does. [issue]

| Fault | Lesson |
| --- | --- |
| A key that names the parent's columns in another order fails ([14199](https://github.com/tursodatabase/turso/issues/14199)) | Generate permuted column lists |
| A parent can be deleted once the child's index is dropped, when types differ ([8708](https://github.com/tursodatabase/turso/issues/8708)) | Equal types; with and without an index |
| A failed statement leaves its violation counted ([13043](https://github.com/tursodatabase/turso/issues/13043)) | Failed statement, then a good one, then `commit` |
| Dropping a child table does not clear its violations ([13617](https://github.com/tursodatabase/turso/issues/13617)) | Schema changes in the profile |
| Preparing chains of cascades takes exponential time ([13933](https://github.com/tursodatabase/turso/issues/13933)) | A worklist, not nested programs |
| DuckDB: an update run as delete and insert reports a false violation ([doc](https://duckdb.org/docs/2.0/sql/indexes.html)) | s4ql's key change does the same. Check at the end |
| CockroachDB: a commit could be applied in part, breaking references ([C20261118-3](https://docs.cockroachlabs.com/docs/advisories/c20261118-3)) | Not a fault of the check: compare whole states |

## 4. What applications use

The sources are the 24 repositories of [next-forms-2026-12-23.md](next-forms-2026-12-23.md). **15 declare foreign keys.** For 13 of them the schema was run in SQLite and the keys counted, 163 in all. Uptime Kuma and llm build theirs in code and were read by hand.

| | Of 163 keys | Applications |
| --- | --- | --- |
| `on delete cascade` | 138 | 12 of 13, and Uptime Kuma |
| `on delete set null` | 13 | karakeep, yarr, Signal, and Uptime Kuma |
| `on delete restrict` | 8 | authelia |
| `set default` | 0 | none |
| `on update cascade` | 32 | authelia, navidrome, reader, Signal, and Uptime Kuma |
| Composite | 4 | karakeep, reader |
| Self-reference | 1 | karakeep, and Uptime Kuma, llm |
| Deferrable | 0 | none |
| Parent key is the primary key | 134 | |
| Child without a usable index | 39 | 7 |

- **`on update cascade` is mostly habit.** Of the applications read, only `reader` was seen to change a parent key, the address of a feed.
- **Tables are declared before their parent** in karakeep (12) and actual (2).
- **Two applications have real type mismatches** that SQLite hides: ntfy (`owner_user_id INT` to a `TEXT` key) and actual.
- **At least six switch enforcement off to rebuild tables.** s4ql will not offer that, so its rebuild must work without it.
- **wtf** looks up the parent by hand after a 787, because "SQLite provides poor FOREIGN KEY error descriptions".

## 5. Proposed design

### What is recorded

- **Log:** a repeated `ForeignKey` in `CreateTable` (field 6), and the same on `AddColumn`: child column positions, parent table, parent columns written out, and the action on delete. Rows changed by an action are ordinary `UpsertRows` and `DeleteRows`. The format's version stays 0, and an older reader refuses the unknown field.
- **Cache:** the table's text declares each key with no action, `deferrable initially deferred`. The actions go in a small table of the cache's own, beside `s4ql_cache`. A key without its row there is refused. The layout becomes 7.

**Why not declare the action in the cache too.** SQLite would then run it, and the commit would lack the child rows. SQLite 3.54.1 can treat every action as `no action` (`SQLITE_TESTCTRL_FK_NO_ACTION`), and it worked here [run]. But it is a test control, and forgetting it on one connection loses rows silently. With the bare text there is no action to run.

### Enforcement

1. A statement runs as today, and writes its rows.
2. After each deleted parent row, the engine carries out the actions on its children at once, depth first, through the core, so that the keys are recorded.
3. When all rows are done, and before the statement returns anything, the core asks SQLite whether violations are open (`sqlite3_db_status` with `SQLITE_DBSTATUS_DEFERRED_FKS`). If so, the statement fails with 787 and is undone.
4. Before a commit is spooled, the core asserts that none is open. This can only be a fault of s4ql's own.

A model ran this against SQLite's own immediate keys and actions: 280,000 random statements, no difference in errors, rows, or counts [run]. It covers `no action`, `cascade`, and `set null` on delete, and a key change as delete and insert.

**Beside `unique`.** Uniqueness is checked row by row in the written order, and may fail where SQLite succeeds. A foreign key is checked at the end, as in SQLite, so it adds no new difference. When both fail, the row's error wins, as in SQLite.

**A key change must not fire `on delete`.** It is a delete and an insert inside s4ql, but an update to the caller. In the first step it is `no action` on update: an error if children are left behind.

**The message** stays SQLite's. The advice names the child table, its columns, and the parent, which answers wtf's complaint.

### Actions

- Only the statement's own rows are counted and returned. The rows changed by actions are reported in telemetry.
- A row that a cascade removed before the delete reached it is skipped, and not counted. s4ql's order is the primary key's. In the four cases tried, SQLite's was the same.
- The depth limit is SQLite's: 1,000 levels, with its error.
- A cascade's rows are part of the transaction, and count towards the commit's limits as any changed row does. The core's sets of touched keys were not seen to be charged to `SpoolLimit`; a cascade makes large ones easier to reach, so the builder should settle that.

### Reads

Nothing changes. A foreign key gives a reader no new plan and no new result.

### What is refused, and what to write

| Form | What the message says |
| --- | --- |
| `on delete restrict` | Leave it out: a delete that leaves children fails anyway. It differs only when the same statement also removes the children |
| `on update cascade`, `on update set null` | Leave it out if the key never changes. Otherwise insert the new parent row, update the children, delete the old row, in one transaction |
| `set default` | In one transaction, update the children, then delete the parent |
| `deferrable initially deferred` | Leave it out, and insert the parent first. For a cycle, insert NULL and update it after |
| `match …` | Leave it out |
| Child and parent of different types | Give both the same type |
| The parent does not exist, or its columns are not a key | Create the parent first, or add a `unique` constraint or unique index |
| Two tables that reference each other, in `create table` | Create one without the key, then `add column … references` |
| `add column … references` with a default that is not NULL | Add it without a default, then update |
| `drop table` of a table that another references | Drop the named child tables first |
| `drop index` of the index that is a parent key | Drop the named child tables first |
| Two keys that share a child column, with different actions | Give both the same action |
| `set null` where a child column is `not null` | Use `cascade`, or allow NULL |

`deferrable` without `initially deferred` acts as immediate in SQLite, and can be accepted or refused as a detail.

The rewrite for `on update cascade` gave the same rows as SQLite in the one case run. It fails if the parent has another unique column, because old and new row exist together; the message must then say to set that column aside first [inferred].

**Is `on delete cascade` itself replaceable by a rewrite?** Deleting the children first, then the parent, in one transaction gave the same rows and count in 1,997 random cases, and the matching rewrite for `set null` in 2,003 [run]. It is exact only if:

- the `where` gives the same answer twice, so no `randomblob` or time;
- the depth is known, because a self-reference needs a loop;
- every statement that deletes a parent does it.

The last is the point of declaring it, and 13 of 15 applications do. So it should be built, not refused.

### Rebuilding a table

s4ql's advice for `rename column` and `drop column` is to read the rows, drop the table, create it, and insert again. **For a parent with children that no longer works** once foreign keys exist. The advice must then say to rebuild the children too: read both, drop the child, drop the parent, create the parent, create the child, insert in that order. Karakeep, Uptime Kuma, and others rebuild tables in their migrations, so this will be met early. Supporting `rename column` directly would remove most of the need.

### The index on the child

Do not require one: 39 of 163 keys lack it, and SQLite's answer does not depend on it. Say in the documentation that it is needed for deletes from large parents, and count the rows that a check reads in telemetry where that can be known.

## 6. Replay

A commit holds the net effect, so the order of the statements is gone. A model built random valid transactions over a self-reference, a cycle of two tables, a unique parent key, and cascades. It replayed each commit with the tables in a random order, using s4ql's rule for displaced rows. It then broke some commits by removing one change. [run]

| Cache during replay | 9,000 valid commits | 1,696 invalid commits |
| --- | --- | --- |
| Immediate, with actions | 11% **silently wrong**, 35% refused | 35% accepted |
| Immediate, no actions | 43% refused | all refused |
| Deferred, with actions | 18% **silently wrong**, 17% refused | 44% accepted |
| Deferred, no actions | all right | all refused |
| **Off, no actions** | all right | all accepted |

These are three runs, of seeds 3, 11, and 21. A fourth was stopped unfinished and gave no result.

The cases the brief names all fall under this: parent and child in one commit, a parent deleted with its children, a swap of parent keys, a self-reference, and a cycle.

**Off, or deferred?** Both are right for rows. Deferred fails for schema changes and for speed [run]:

- A commit that creates the child before the parent, that creates the parent key's index last, or that drops an old parent without the key, fails with `no such table` or a mismatch. s4ql spools tables in the order first changed and indexes last, so all three can happen.
- A self-referencing table without an index on the child column replays in quadratic time, because its rows come in key order: 2.5 s for 16,000 rows against 24 ms with enforcement off.

**Recommended: off.** `pragma foreign_keys = off` is set before the cache transaction of a replay and on again after it. SQLite ignores the pragma inside a transaction, so the core must read it back both times. Replay then needs no order and scans nothing.

**What it gives up** is a second guard. For `unique`, the cache's index refuses a bad commit. Here nothing would, and an orphan can hide a later violation from the counter. Markus's answer for `unique` was not to build handling for a log that cannot arise yet, and the same argument holds. `pragma foreign_key_check` at the open would find it, at a cost that grows with the tables. This is question 3 below.

### Changes the core needs

- **`insert or replace` of an existing parent row must become an update.** With a bare key it is right but scans the children, and with a declared action it deletes them.
- **An update must not name parent key columns that did not change.** Setting one to itself scans the children too (3.6 ms each at 100,000).
- **Both SQLite bindings must expose `sqlite3_db_status`.** Whether the browser's build has this counter was not checked. If it does not, the simulator adapts.

## 7. What checks it

- **The oracle** is SQLite with `pragma foreign_keys = on`, the actions declared, and immediate keys. It is not the cache's own form, so a fault in the translation shows.
- **An independent model in Go.** After each commit and each replay, look for every child without a parent by plain comparison of rows. This is what answers the strongest argument against the design. `pragma foreign_key_check` runs beside it in `cacheDump`.
- **A generated profile** of its own, on a free slot: self-references, cycles, composite and permuted keys, shared columns, unique parent keys, NULLs, few key values, with and without child indexes, several statements in a transaction, failed statements between good ones, and rebuilds of tables.
- **Hand-written searches** of a few hundred statements against SQLite, as the brief of a builder already asks.
- **A search for commits that do not replay:** random valid transactions, replayed on a fresh cache with tables in random order, and compared row by row with the writer's cache.

Planted bugs, each of which must be found:

| Where | Bug |
| --- | --- |
| Check | Skipped; made after each row; made only at commit; a failed statement not undone |
| Key | Only the first column compared; NULL treated as a value; permuted columns matched by position |
| Actions | Children deleted but not recorded; only one level; wrong column set to NULL; a key change fires `on delete`; cascaded rows counted or returned |
| Replay | Enforcement left on; not turned on again after; an action run |
| Schema | A referenced table can be dropped; a parent key's index can be dropped; the key of an added column not recorded |

## 8. Order of steps

1. **Core, format, and cache:** the record, the bare declaration, the table of actions, layout 7, `insert or replace`, the counter in the bindings, and replay with enforcement off. The model and the search for commits that do not replay come here, before any SQL can reach it.
2. **`no action`:** `create table`, the check at the end of a statement, the advice, and the refusals for `drop table` and `drop index`.
3. **`on delete cascade` and `on delete set null`.**
4. **`add column … references`,** and with it cycles.
5. **The advice for rebuilding a table,** with tests that run it.
6. **`on update cascade`,** if question 1 says so.

`docs/todo/update-order.md` rests on there being no foreign keys, and must be read again in step 2. The roadmap still lists foreign keys as undecided.

## 9. Where the spec needs wording

- **It says nothing about constraints:** not that keys, `unique`, and foreign keys hold in every committed state, nor when each is checked.
- **"Replaying the log applies these results and does not run SQL."** It should also say that a commit holds the rows changed by an action, and that replay runs no action and does not check constraints between tables.
- **"SQLite's answer or an error."** Refusing `drop table` of a parent and a child declared before its parent fits this rule, since both are errors. It is still a visible difference.
- **Always enforced** is in the roadmap, not in the spec.

### Questions for Markus

1. **Which actions come first?** (a) `no action`, `on delete cascade`, and `on delete set null`, with the rest refused with a rewrite. (b) Also `on update cascade`, which 5 of 15 applications declare and few seem to use. *Recommended: (a), then (b) as its own step.*
2. **Should a wrong or dangling parent be impossible?** (a) Yes: the parent must exist with a matching key and equal types, and a referenced table cannot be dropped. (b) As SQLite: accept it, and fail later. *Recommended: (a). It prevents `drop table` from silently deleting children. The cost is that schemas must create parents first, and rebuilding a parent means rebuilding its children.*
3. **Does replay trust the log?** (a) Yes, with the independent check in tests only. (b) Also check every table when a database is opened. (c) Check in replay, which needs an order in the log and an index on self-references. *Recommended: (a), as decided for `unique`.*
4. **Are deferred constraints refused?** (a) Yes, with the rewrite. (b) Build them, so that `commit` can fail with 787. *Recommended: (a). None of the applications uses them.*
5. **What does the spec say about constraints?** Proposed for discussion: "Constraints hold in every committed state. Uniqueness is checked as each row is written, and foreign keys at the end of each statement. Foreign keys are always enforced." *Recommended: agree on wording before step 2.*

## What was not verified

- **No prototype in s4ql.** The design was modelled in Python on the pinned SQLite, and s4ql's behaviour was read, not run.
- **The statement model** does not cover `on update` actions, composite keys, or keys that share a column.
- **Timings** are from one loaded machine, and are good for proportions only.
- **Other engines** were read in documentation, not run. Turso's faults are as reported. Turso's own list of supported actions was inferred from its issues. No CockroachDB advisory about the foreign key check itself was found.
- **The applications' counts** are from the text of their schemas at one commit each; what they do at run time was only sampled.

The scripts are in `~/scratch/s4ql/fk-study/`: `t1.sh` to `t10.sh` (behaviour), `m1.py` (statements), `m2.py` (replay), `rw.py` (rewrites), `perf.py`, and `apps.py`.
