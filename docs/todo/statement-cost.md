# The cost of a statement

The first baseline of the benchmark suite, on 2026-12-28, showed that s4ql's time is a cost per statement: 35 to 40 µs for a read by key, and about 280 µs for a small write without the store. [statement-cost-2026-12-28.md](../research/statement-cost-2026-12-28.md) says where that time went, what each cut gave, and what is left. This file has the decisions and what is open.

## The first round (built 2026-12-28)

No cut changes an answer, an error, the order of evaluation, a format, or the public API.

- **A connection of the cache keeps its prepared statements, the tables that it looked up, and its temporary tables of keys from one transaction to the next.** `conn.refresh` reads SQLite's `schema_version` in every transaction, and forgets the statements and the tables where it is not that of the last one.
- **A row is read in one call into C,** `sqlite.Stmt.Row`. Each value stays an allocation of its own: with one for the whole row, a sort of two columns held every other column too, which its limit does not count. A review found that.
- **What a transaction spools, its commit object and its annotations, stays in memory up to 64 KiB each.** A full disk therefore no longer fails such a transaction at its spool; the write of the cache still fails it.
- **The engine keeps the plans of the 256 texts that ran last,** `plannedTexts`. A plan comes from the text alone: the names in it are looked up in each run's transaction, so no change of the schema makes it stale. What a run may not do is change it. `Engine.CheckTexts` reads every kept text again and compares, at the end of every hand test, differential sequence, and simulation. It found one kind of statement that a run finishes, a `group by` of an alias, which `stmt.Statement.Shared` now keeps out.
- **An engine with a planted bug keeps no plans,** because some bugs change the statement or keep state by its plan. The bugs of a stale schema (`tableKept`, `accessKept`, `indexesKept`, `columnsKept`, `schemaStale`, `schemaRolledBack`) plant that state themselves, above the core. For what the core now keeps there are two new ones in its simulation, `schemaKept` and `keysLeft`.
- **What is kept is searched with a few texts that run again and again.** The generated texts rarely repeat, so few of them ran on what another had left. `TestEngine_keptState` runs 16 texts of one statement and 15 changes of the schema on three connections, in an order that a seed gives, with roll backs, statements that fail, rows that end early, and other limits of the sort and of RETURNING between two runs, and compares each answer with SQLite's. 5,000 seeds of 150 steps on 2026-12-28 found no fault; the test runs 40. It finds a `conn.refresh` that trusts the last schema, one that keeps the version of a transaction that was rolled back, and a roll back that leaves `conn.free` as it was.
- **The planted bugs of a spool's order and eviction are in both halves,** its rows in Go and its database. They were in the database alone, which since the sorts of groups moved to Go only a third of the runs always use, so `spoolFirstTerm` fell from 178 of 1,000 seeds to 59.
- **The generated checks draw how much of a transaction's spool stays in memory:** 64 KiB, nothing, or 200 bytes (`coretest.SpoolMemoryOf`). Their commits are far smaller than 64 KiB, so without the draw hardly any would use the file.
- **A sort of groups, or of the rows that a `group by` groups, holds its rows in Go up to 1 MiB,** as a sort of rows did already. It opened a temporary SQLite database for each statement before. The rows are copies, since the limit counts the values alone, and a value can hold the whole row that it is from: a review found a `group by` that held every document of a table, and `TestEngine_groupedMemory` pins that it does not.
- **The plans are bounded by the bytes that they take,** 4 MiB for an engine and 128 KiB for one, which `bytesLeft` counts by reflection when a plan is kept, in about 1.5 µs. They were first bounded by the bytes of their texts, 256 KiB. That was no bound: a usual plan takes a hundred times the bytes of its text, a chain of CTEs that each read the last one twice a thousand times, and `?32766` eight thousand. The generated test, which holds thousands of closed engines, went from 0.7 GB to more than the machine has. It now also lets go of an instance when its sequence ends, which it did not on `main` either.
- **The other bounds are internal constants too:** 128 statements at rest and 32 sets of keys for a connection, and 64 KiB for a spool.
- **The suite counts two more things:** the statements that the cache's SQLite prepared, and the calls of Go into C. `TestRun` of `bench/` pins both.

## The second round (built 2026-12-29)

Four cuts in the core and the binding, from the [profiles](../research/profiles-2026-12-29.md). No cut changes an answer, an error, a format, or the public API.

- **SQLite plans the statements of the cache by their text alone,** `sqlite.Conn.KeepPlans`. It prepared a kept statement again when a parameter that `=` compares was 0 or 1, and also when that value went away. No plan changes: on 2026-12-29, `explain query plan` and `explain` of each statement that the core prepares in its hand tests and simulation, in the engine's hand tests, and in the suite gave the same rows with the setting and without it, for parameters of NULL, 0, 1, 7, -1, 2^40, 0.5, 1.0, a text, and a blob. Of these 7.2 million comparisons, SQLite had prepared 62,700 again without the setting, so they did see the plans that a value makes.
- **The values of a statement at rest are still cleared.** A value can take 1 GB, and a connection keeps 128 statements. To leave them bound would not save the work either: SQLite prepares again where a 0 becomes a 7, and at the first 0.
- **The checkpoint is a call of C,** `sqlite.Conn.Checkpoint`, with the modes and the answer of the pragma. The build for browsers has no such function, and runs the pragma.
- **The text of a kept statement is built in a buffer of the connection, and looked up from there without a copy,** `sqlText`. The key is still the text itself, so it tells apart all that the text told apart, and nothing has to list what a statement depends on. The texts are those of before, byte for byte: of the 82,900 that the tests above prepared before the change, all but those of tests with random seeds were prepared after it too. The buffer is kept up to 8 KiB. The planted bug `scansAlike` finds a scan by its text without its directions and the openness of its bounds, and 109 of 1,000 seeds of the simulation find it.
- **A kept statement after a change of the schema** has the checks of the first round, `schemaKept` and `TestEngine_keptState`.
- **`fromCore` returns at once for no error.**

What they gave at the scale medium, from `make bench-profile` before (8c911cee) and after (38b3fb43). The shares are of the CPU time without the store, and the objects are those that Go allocates for one operation. Preparing a statement again went from 15.0 % of `heaviest` to nothing, and `fromCore` from 7.8 % of `dusk-and-dawn` and 7.5 % of `totals` to 0.3 and less.

| Operation | SQL text | Checkpoint | Objects |
| --- | --- | --- | --- |
| `cloakroom/find` | 1.3 to 0.6 % | | 156 to 140 |
| `cloakroom/move` | 5.5 to 2.7 % | 5.3 to 1.5 % | 478 to 311 |
| `cloakroom/hang` | 3.9 to 3.5 % | 7.7 to 3.6 % | 324 to 245 |
| `trails/inspect` | 6.0 to 1.3 % | 8.1 to 6.6 % | 439 to 294 |
| `trails/repaint` | 7.5 to 3.6 % | 7.3 to 7.5 % | 1,484 to 776 |
| `rabbits/birth` | 4.7 to 2.7 % | 2.1 to 1.5 % | 3,761 to 3,324 |
| `rabbits/heaviest` | 9.3 to 5.3 % | | 267 to 235 |
| `rabbits/rehouse` | 9.4 to 2.7 % | 6.4 to 5.6 % | 5,161 to 2,924 |
| `ranges/by-song` | 10.0 to 9.0 % | | 232 to 210 |

What stays of the text in short reads is mostly the stack of the query's goroutine, which grows under it. What stays of the checkpoint is the checkpoint itself, once the log holds 1,000 frames. In the exact counts of the suite, each small write makes fewer calls into C, such as 8,413 where the 150 operations of the cloakroom made 8,989.

## The third round (built 2026-12-29)

A run of a kept statement no longer works out what its text and the schema decide. No cut changes an answer, an error, a format, or the public API. [What the runs of a text share](../../internal/engine/README.md#what-the-runs-of-a-text-share) says what is kept, on what it depends, and how it is checked. These are the decisions.

- **The core gives one message for one definition of a table or an index,** to all connections of an instance, and nobody may change it. So whether two transactions see the same table is a comparison of pointers, and the engine needs no version of the schema. The definitions are compared when a table is read, which is once for each change of the schema.
- **What is kept is taken by the tables that a run finds, not dropped by a change of the schema.** A version would have to count changes in a transaction and their rollback too. The pointers do that on their own, and also keep what is still right after a change of another table.
- **The types of the arguments choose among what is kept, not their values.** NULL counts as a type. No rule of the access or of the order looks at a value otherwise.
- **A `LIKE` serves no access,** so its pattern does not matter here.
- **The second run of a text leaves what the later ones take.** An application that writes its values into its texts runs most of them once, and would pay for a resolution that nothing uses. A review found that.
- **A text keeps the first four combinations of types that it runs with.** The others are planned at each run. To replace the oldest would cost such a text more than it saves.
- **Two definitions are the same bit by bit.** `proto.Equal` takes a default of 0.0 for one of -0.0, so a table that was created again with the other default gave its rows the old one. Both reviews found that.
- **One select in eight of the generated ones runs three times,** by its text, and its answers are compared. Few generated texts come again on their own. On 2026-12-29 all of them ran three times once, at the size of the hand tests, and gave one answer each.
- **With a planted bug other than those of what is kept, the engine still keeps nothing.**

What it gave at the scale medium, from `make bench-profile` before (42081c89) and after. The shares are of the CPU time without the store: `buildQuery` or `buildSink` with all that they call, and of it what is now kept, the resolving of the names and the test of a total order. The objects and bytes are those that Go allocates for one operation. The exact counts of the suite are the same as before.

| Operation | Build | Names | Total order | Objects | Bytes |
| --- | --- | --- | --- | --- | --- |
| `cloakroom/find` | 22.8 to 10.3 % | 21.5 % to 0 | 5.3 % to 0 | 165 to 88 | 22,741 to 10,202 |
| `trails/post` | 30.2 to 10.1 % | 29.3 % to 0 | 8.5 % to 0 | 163 to 85 | 22,476 to 9,808 |
| `ladders/player` | 24.1 to 9.3 % | 24.1 % to 0 | 9.2 % to 0 | 177 to 86 | 23,016 to 9,776 |
| `ladders/around` | 20.2 to 8.4 % | 19.8 % to 0 | 7.0 % to 0 | 361 to 188 | 35,967 to 14,671 |
| `rabbits/heaviest` | 26.5 to 9.3 % | 26.5 % to 0 | 7.7 % to 0 | 270 to 121 | 27,920 to 12,188 |
| `ranges/by-song` | 27.7 to 8.3 % | 25.3 % to 0 | 1.2 % to 0 | 282 to 129 | 29,093 to 11,730 |
| `trails/trails-at-post` | 37.8 to 9.7 % | 37.2 % to 0 | 5.3 % to 0 | 476 to 206 | 49,479 to 22,329 |
| `cloakroom/hang` | 5.8 to 2.2 % | 3.5 % to 0 | | 245 to 206 | 13,938 to 12,419 |
| `cloakroom/move` | 10.4 to 6.1 % | 3.3 % to 0 | | 311 to 254 | 26,429 to 21,828 |
| `trails/report-fault` | 14.0 to 7.5 % | 4.4 % to 0 | | 350 to 234 | 25,339 to 18,400 |
| `rabbits/birth` | 39.2 to 10.5 % | 33.5 % to 0 | 7.8 % to 0 | 3,654 to 1,746 | 353,670 to 167,193 |
| `ladders/challenge` | 19.5 to 6.9 % | 11.7 % to 0 | 3.4 % to 0 | 1,198 to 790 | 112,041 to 67,822 |

The test of a total order, which #458 added, was 5 to 9 % of the CPU time and 15 to 23 % of the objects of the reads by key, and no sample of it is left.

## The fourth round (built 2026-12-30)

What a small write does beside its work. No cut changes an answer, an error, a format, or the public API, and the commit objects are the same to the byte.

- **A transaction holds the rows that it touched in memory, up to 256 KiB, and writes its commit object from them.** Beyond that, the keys of the table that is written go to temporary tables, as all did before. [The core's README](../../internal/core/README.md) has the rules.
- **The bytes of a row are made at the write and not at the commit,** as the commit object holds them, so a row is encoded once, and what is held does not keep the values of the caller. A key that is written again takes new bytes, which count, so a transaction that writes one row ten thousand times ends in the temporary tables too.
- **A change of the columns of a table moves its keys out of memory.** Its rows are then others than those that are held. This is rare, and the way through the cache is right for it already.
- **An update sets no column of an index or a foreign key whose value stays.** SQLite deletes and inserts the entry of an index for each column that an update names. That was what `trails/repaint` wrote: for each run 9.0 pages of the index `waymarks_post`, whose column the statement does not change, of 11.1 pages in all, where SQLite writes 1.1. A page is two writes to the write-ahead log, its header and itself, so these are 22 of the 28 writes, and the checkpoints are the other 6. `trails/inspect` has no such page: it writes the page of its row and the one of `s4ql_cache`, which are 4 of its 8 writes, and the checkpoints are the rest.
- **The updates of a table leave out 16 different sets of columns at most,** since each set is a statement of its own, and a transaction kept all its statements until it ended, up to 2026-12-31. A review found that eight indexes and rows that change differently made 261. An update with a set beyond those sets every column.
- **A held row of another width than its table fails the commit.** The planted bug `renamedEntryKept`, which leaves what a transaction did to a table under the old name, shows this way where two tables swap names and have different numbers of columns: `upsert row has 5 values for 4 columns`. The width check came with this round. 7 of 1,000 seeds showed only that, and the list of the bug's symptoms did not have it. Before, six of the seven committed, and the replay of the log held other rows than the cache, and in the seventh the commit failed with `no such column`.
- **Two errors at once can come in another order.** SQLite does not look at the index of a column that stays. So where the entry of a row in one index is longer than the length limit, which an added column with a default can make it, and the row also takes the unique value of another, the error is now that of the unique value. A review found it by reading. SQLite gives that error too for an update that does not name the column.
- **The writers of the format do not look for unknown fields in rows, keys, annotations, and the header.** Only the decoder of a message puts one there, and what was decoded and reaches a writer is known already: the values of a row come from SQLite, from the arguments of a statement, from the engine's evaluation, and from a default of the cache, which `format.UnmarshalDefault` checks; a held row is decoded for its key alone; an annotation is read back from the spool that the same transaction wrote; and a replay hands its rows to SQLite. The messages of the schema are still checked, since their trees and enums can be built wrong. Everything that is read is checked as before.

What one operation takes, before and after: the statements prepared and the calls of C are those of the whole run in `bench/testdata/counts.json`, the objects are those of Go on s4ql for one operation at the scale medium, and so are the writes to files. The shares are of the CPU time of the operation without the store, for the commit object ("object") and for the rows written ("rows"). Every read keeps its counts and its objects.

| Operation | Prepared | Calls of C | Objects | Writes | Object, % | Rows, % |
|---|---|---|---|---|---|---|
| `cloakroom/move` | 11, 5 | 2,867, 2,161 | 254, 223 | 5.8, 5.8 | 14.3, 7.0 | 16.5, 12.6 |
| `cloakroom/hang` | 6, 1 | 906, 601 | 206, 174 | 5.5, 5.5 | 16.7, 8.2 | 14.2, 15.8 |
| `cloakroom/hand-back` | 26, 15 | 2,117, 1,575 | 270, 254 | 4.1, 4.1 | 10.3, 6.0 | 12.9, 12.4 |
| `trails/report-fault` | 7, 1 | 4,222, 2,881 | 234, 204 | 4.4, 4.4 | 14.4, 8.2 | 15.6, 16.1 |
| `trails/mend-post` | 26, 10 | 4,214, 3,268 | 286, 251 | 3.5, 3.5 | 15.2, 8.0 | 19.6, 14.6 |
| `trails/inspect` | 24, 11 | 3,049, 2,363 | 248, 217 | 8.3, 4.1 | 12.2, 7.4 | 15.5, 14.8 |
| `trails/repaint` | 34, 21 | 10,369, 7,631 | 696, 556 | 28.1, 8.9 | 13.5, 7.6 | 40.5, 30.4 |
| `ladders/challenge` | 78, 29 | 13,212, 10,369 | 790, 737 | 11.3, 9.8 | 10.2, 5.4 | 22.3, 18.4 |
| `rabbits/birth` | 36, 18 | 9,777, 7,374 | 1,747, 1,527 | 16.1, 16.1 | 13.5, 5.5 | 16.8, 16.8 |
| `rabbits/buy` | 23, 12 | 2,050, 1,423 | 661, 409 | 22.5, 22.5 | 21.5, 7.4 | 24.8, 25.8 |
| `rabbits/rehouse` | 16, 3 | 30,265, 21,355 | 2,816, 2,025 | 81.6, 81.6 | 25.1, 3.8 | 35.7, 43.0 |

The writes include the checkpoints that fell in the runs that were traced, so those of `inspect` before the change are 4 of its own and 4 of a checkpoint, and none after it: its pages are the same.

## The fifth round (built 2026-12-31)

- **The cache keeps its position in `s4ql_cache`.** A one-row update wrote one frame to the write-ahead log on its own and two with the position. Changing `user_version` in the header also took a second frame. An update can touch any leaf page, and the two header fields for the application hold eight bytes between them. The name of the commit object alone takes 32 bytes in binary. The position and the rows still change in one transaction, on replay as on a write.
- **Replay updates rows in place on tables with non-unique indexes too.** As on a write, it leaves out at most 16 different sets of unchanged columns per table. In `TestReplay` the table and each of its two indexes fit on one page apiece. An update that changed neither index went from four frames to two, one for the row and one for the position. Changing one index took three frames and inserting a row took four.
- **The sets of primary keys that a statement collects before it changes rows share 256 KiB per transaction.** A set moves to a temporary table if it runs out of room or a key might exceed SQLite's length limit. A set in index order still uses two temporary tables. In the small run, 276 operations of `trails/repaint` prepared 5 statements against 10 before and made 63,290 calls into C against 94,018. The [diary](../diary/2026-12-31-core-writes.md) has the counts for the other writes.

## The sixth round (built 2026-12-31)

- **A repeated statement keeps the names and access of each part.** This includes subqueries, CTEs, compounds, DISTINCT, windows, and `insert ... select`. A run copies what it changes and publishes the choices together, since a body can first choose its access while reading rows.
- **The choice for a set of argument types keeps the checked expressions.** Each run binds its own values and computes constants in the same order. [What the runs of a text share](../../internal/engine/README.md#what-the-runs-of-a-text-share) gives the keys, limits, and counts for the planted bugs.
- **`TestEngine_keptProfiles` sampled 470 of 3,404 generated calls by checksum.** Of the 331 that left a resolution, 92 took parameters and 326 named tables. The test also ran a parameterized subquery for each of the 65 profiles. A separate search against SQLite found no differences in 909,375 runs of 300,000 texts of 12 forms, including 9,375 runs after a schema change.

## No query has a goroutine (built 2026-12-31)

Every query gives its rows at `Next`, on the goroutine of the caller: [Cursors](../../internal/engine/README.md#cursors) has the rule and how it is checked. Before, the driver read the rows by a loop in a task of its own, and paid two hand-overs for each row and the growth of a stack. The cursors came in three steps, each measured by the profiles before and after (`make bench-profile`, at the scale medium).

- **On 2026-12-30, the first cursors:** waking the thread of the other goroutine went from 20 % of the CPU of `cloakroom/find` to none, and the growth of the stack from 7 % to none. A short read allocates 16 objects fewer, `find` 72 where it had 88, and a scan of 45 rows (`ranges/rest-of-night`) 642 where it had 703.
- **On 2026-12-31, a `group by` and a `distinct` whose rows come as the access gives them, the arms of a `union`, and rows that can tie on both zeros:** the hand-over and the new stack were 16 % of the CPU of `aggregates/by-pier` and 26 % of that of `by-pier-and-weather`, and are none. Their goroutines were woken 19 and 73 times for each run, and are not. The first allocates 4,410 objects where it had 4,444, and the second 8,713 where it had 8,774: nearly all are those of the rows that are read.
- **On 2026-12-31, joins, bodies, `union all`, and windows:** `rabbits/birth` is the one operation of the suite whose join gives its rows as it reads them. Its goroutines were woken 10.3 times for each run and are woken 1.3 times, and it has 7.3 goroutines where it had 11.6. The hand-over went from 1.9 % of its CPU to 0.5 %, which is Go's scheduler for other work. It allocates 1,290 objects where it had 1,401. `trails/open-faults` allocates 2,170 where it had 2,274, and `trails/stretch` 401 where it had 433, since the rows of a join in a sort come from the same code. The machine was loaded during these runs, so their times are not used.

**The push form is still there.** A sort, an aggregate of all rows, a subquery, and a write run what is below them by a loop, inside one call. So every operator keeps its loop, over the same work as its cursor, and the generated checks read one query in four by it and compare (`Options.loops`, `checkForms`). A sort could read its source by the cursor too. That would leave one form, and the checks nothing to compare it with.

**Why there was a goroutine:** the engine pushed its rows and `database/sql` pulls them, and a loop that stands still between two rows needs a stack of its own. `iter.Pull2` was built first (17a8492f) and replaced by a task of the host (c9bc7037), because the Go runtime ends the process when a coroutine is resumed under another thread lock than its creator's, and `database/sql` closes rows from a goroutine of its own. Nothing else hung on it: SQLite's progress handler reads the context on the goroutine of the step, a close beside a running `Next` waits for `rows.mu`, and `rows.next` logs a panic and lets it go on.

**Rows that are never closed** hold what they held: the read transaction, the connection, the statement of SQLite, and the spools, until the context of the query ends or the database is closed. They hold no goroutine.

## The sums and the spools (built 2027-01-01)

No cut changes an answer. On main, `orderedSums.add` took 36.6 % of the CPU of `aggregates/totals` and 20.9 % of that of `by-pier-and-weather`. It cloned the key and the value of each row, computed the size of their encoding, and put both in a read spool, which cost 14 objects and about 560 bytes a row.

- **A sum whose rows come in the order of its call holds nothing.** In `avg(late order by day, number)` the primary key of the scan is that order. `build.comesInOrder` decides it from the key and the direction of the scan, as an ORDER BY is delivered. In both operations the share of `orderedSums.add` is gone.
- **Every other sum holds plain numbers and keys,** in `core.NumberSpool`. A value and its key take no object of their own. The size of the encoding is computed without the encoding, so a statement still meets `SpoolLimit` at the same row. Integers whose sum no order can make overflow are not sorted.
- **A `distinct`, a `union`, and the rows of a body in the order of their arrival stay in Go up to 1 MiB.** They opened a temporary database for each statement, since only its index could find an equal row. The buffer now has an index too, a map by the values of the key, and the database opens at the row that passes the limit.
- **What the event says:** `statement.spool_rows` and `statement.spool_bytes` count held rows, in Go and in a database alike. A sum whose rows come in its order holds none, so it no longer counts its values there, and cannot fail with `ErrSpoolLimit`.

Each operation of the suite over 391 rows or fewer, in the Linux profile at the scale medium, before (c3549db3) and after, both without the lent rows of #480:

| Operation | Objects | KB | Calls into C |
|---|---|---|---|
| `totals` | 4,521, 1,305 | 269, 110 | 573, 573 |
| `by-pier-and-weather` | 7,299, 3,721 | 393, 224 | 1,687, 1,688 |
| `fullest-days` | 2,092, 2,076 | 133, 133 | 551, 551 |

The suite has no operation with a `distinct`, so these statements ran on macOS over 391 rows of the same table, 300 times each after a warm-up:

| Statement | Objects | KB | Calls into C | Statements prepared |
|---|---|---|---|---|
| a `distinct` with 9 different rows | 4,177, 3,707 | 156, 137 | 2,513, 808 | 10, 0 |
| a `distinct` with 391 different rows | 14,906, 12,247 | 544, 511 | 9,839, 808 | 10, 0 |
| a `union` of two arms of 23 rows | 1,202, 1,009 | 90, 89 | 600, 121 | 10, 0 |
| a `count` over a body with a `distinct` | 5,847, 5,233 | 263, 230 | 3,662, 808 | 10, 0 |
| an `avg` in another order than that of the rows | 10,290, 3,658 | 417, 332 | 808, 808 | 0, 0 |

**How it was checked.** The generated checks draw the size of the buffers: 1 MiB, nothing, or 150 bytes. In 60 sequences of each profile, 42 % of the groups with a held sum and 49 % of the spools that looked for an equal row went to a database, and every profile that often has either form had both sides. Six new planted bugs are in [the engine's README](../../internal/engine/README.md#results). A search of its own, not committed, ran 300,000 statements with sums, `distinct`, `union`, bodies, and writes of them, under random indexes, paths, and buffers of six sizes. None differed from SQLite, and the 300,000 answers and errors were the same as before the change, byte for byte.

## Reads by key and of short ranges (built 2027-01-02)

A read by key took 3.4 to 4.0 times as long as on SQLite. No cut changes an answer, a count of rows, or a read. Shares are of the CPU time of `cloakroom/find` in the Linux profile at the scale medium, before (03cd7664) and after:

| Cost | Before | After | What was done |
|---|---|---|---|
| The calls into C: `conn.getColumns`, `conn.rest`, `bind`, `sqlite3_step` | 28 calls | 3 calls | `sqlite.Stmt.Run` binds, steps, reads, and resets in one call, and `Stmt.Start` and `Stmt.StepRow` do so for a scan |
| `begin`, `conn.position`, and the version of the schema | 3 statements | 1 call | `conn.snapshot` runs the three by `sqlite.Conn.RunAll`. The position is still read inside the transaction. |
| `engine.buildQuery` | 16.8 % | 4.6 % | A select of stored columns with simple conditions is [kept whole](../../internal/engine/README.md#what-the-runs-of-a-text-share) (`directPlan`) |
| `runtime.mallocgc` | 7.4 % | 5.6 % | The report of a text is kept with its plan, and the key of a scan with its table. An argument, its error, and the options of a span are made only where they are needed. |

Instructions and objects for each operation at the scale small, on macOS, with the driver:

| Operation | Instructions, before and after | Objects |
|---|---|---|
| `cloakroom/find` | 114,498, 80,759 | 78, 56 |
| `trails/post` | 110,986, 79,282 | 74, 54 |
| `ladders/player` | 102,580, 67,682 | 70, 50 |
| `ladders/around` | 178,521, 146,292 | 155, 125 |
| `ranges/by-song` | 144,753, 109,522 | 112, 83 |
| `ranges/latest-of-microphone` | 201,272, 174,451 | 157, 131 |
| `ranges/rest-of-night` | 467,866, 405,602 | 426, 398 |
| `trails/trails-at-post` (a join) | 200,663, 180,784 | 187, 158 |
| `trails/open-faults` (a join) | 1,827,237, 1,706,133 | 2,368, 1,973 |
| `trails/mend-post` (a write) | 453,850, 452,131 | 350, 334 |

SQLite itself, through its driver, takes 34,289 instructions and 18 objects for `find`. In the runs of the profiles, which alternate s4ql and SQLite but were not made on an idle machine, `find` went from 3.4 to 2.6 times SQLite's time, `post` from 3.9 to 3.0, and `player` from 4.0 to 3.2.

**What is left of `find`, and why.** Half of its time is now in `sqlite3_step`. SQLite reads 4.33 pages for it where the same read on a connection that wrote last takes 1.00, which is the first open item below. Starting the snapshot takes 14 %, `rollback` 7 %, and what is kept is looked up and checked in 3 %. The read inside a small write was 18 % of `mend-post`, nearly all of it SQLite's scan, and the commit takes the rest, so a write gained little beside its calls into C, which halved.

**How it was checked.** `TestEngine_direct` compares each read with SQLite and with the same text read anew. A run of 3,000 of its seeds gave 1,079,000 reads by key and of short ranges, of which 261,000 ran on a kept select and 539,000 were refused for the type of an argument, between 7,400 changes of the schema that stayed and 7,400 that were rolled back. None differed. The seven planted bugs of what is kept are in [the engine's README](../../internal/engine/README.md#what-the-runs-of-a-text-share).

## Short ranges, filters, and joins (built 2027-01-02)

At c44cfc74 short ranges and joins took up to six times as long as on SQLite, at the scale small. No cut changes an answer, the order of the loops, or a count of rows. Shares are of the CPU time of an operation, with what the function calls, in the [Linux profiles](../../bench/results/2027-01-02-c44cfc74-medium-profile-linux-shares-cpu.txt) of c44cfc74 at the scale medium:

| Cost | Share before | What was done |
|---|---|---|
| Starting the lookup of each outer row of a join: `core.(*indexSteps).first`, `core.(*conn).getColumns` | 34.0 % of `open-faults`, 35.2 % of `stretch` | One cursor holds one statement for all the lookups (`Cursor.Hold`, `Cursor.Again`, `heldLookups`). Each lookup binds its values and steps. Before, each found the table, built the text, looked up the prepared statement, and gave it back. A lookup by the whole primary key goes the same way, and no longer by a `get`. |
| A call into C for each row: `sqlite.(*Stmt).StepRow` | 12.9 % of `open-faults`, 33.7 % of `fullest-days` | One call reads up to 32 rows (`sqlite.Batch`), also those after the first of a scan that SQLite sorts. |
| Allocation | 18.5 % of `open-faults`, 13.1 % of `stretch` | The next row overwrites the last one where the operator above folds it, filters it away, or copies it (`lend`). |
| `engine.buildQuery` | 17.5 % of `trails-at-post`, 8.2 % of `stretch` | A join of stored columns with simple conditions is kept whole (`directPlan`), as a select of one table was already. |
| Testing the conditions of a row: `engine.(*filter).holds` | 9.0 % of `fullest-days` | `condition.holds` no longer copies the condition, about 450 bytes, for each condition of each row. |
| Counting the parameters of the statement at each run | about 2 % of a short join | The number is kept with the text. |

How the code works now is in the READMEs of [the engine](../../internal/engine/README.md#cursors), [the core](../../internal/core/README.md#the-interface), and [the binding](../../internal/sqlite/README.md#layout).

**A join still runs two statements.** The brief asked whether one statement of SQLite can give the rows of an index's entries. Within one scan it did already: the scan names its index, and SQLite fetches each row by its key in the same statement, or answers from the index alone. The two steps were those of a join, the outer scan and the lookup for each of its rows. They stay two statements, so the order of the loops, the types, and the errors are those of before.

**No cursor of SQLite is open on a table while a statement changes it.** A write collects its keys first, as before, and a cursor of a transaction that writes neither holds its statement nor reads ahead. `TestCursor` pins that.

Instructions and objects for each operation at the scale small, on macOS, with the driver. One tool took all these counts on 2027-01-02, so they compare with each other and not with the table of the section before:

| Operation | Instructions, before and after | Objects | Instructions of SQLite |
|---|---|---|---|
| `trails/open-faults` (a join) | 2,570,391, 1,299,543 | 1,978, 572 | 399,027 |
| `trails/stretch` (a join) | 586,870, 442,539 | 412, 225 | 122,375 |
| `trails/trails-at-post` (a join) | 263,640, 215,058 | 158, 121 | 59,908 |
| `ranges/faint` | 1,380,262, 757,722 | 1,255, 254 | 275,778 |
| `ranges/rest-of-night` | 540,355, 408,853 | 399, 140 | 266,312 |
| `ranges/dusk-and-dawn` | 716,488, 561,099 | 431, 190 | 391,216 |
| `ranges/last-night` | 167,276, 168,435 | 97, 93 | 35,537 |
| `aggregates/fullest-days` | 2,108,250, 1,753,896 | 1,300, 468 | 395,592 |
| `aggregates/by-pier` | 2,674,792, 2,325,073 | 1,294, 278 | 833,152 |
| `aggregates/totals` | 2,074,927, 1,753,323 | 1,054, 141 | 856,675 |
| `trails/post` (a read by key) | 94,401, 95,078 | 54, 52 | 43,856 |

Single runs differ by about 5 %, so `last-night` and `post` did not change. Wall time is not measured yet: that needs an idle machine.

Two Linux profiles at the scale medium, from before the round (d610793a) and after it (52af7d15), were taken on a loaded machine, and SQLite itself took about half as long again in the second. So only the ratio to SQLite in the same run says something, and not much: `open-faults` went from 3.6 to 2.6 times SQLite, `faint` from 4.2 to 2.7, `fullest-days` from 4.7 to 3.9, `stretch` from 3.1 to 2.7, `by-pier` from 3.0 to 2.5, and `trails-at-post` from 3.7 to 3.4. `last-night` stayed at about 4.

**What is left, and why.** The shares are from the profile after the round.

- **SQLite's own steps,** in the joins: `sqlite3_step` is 44 % of `open-faults` and 41 % of `stretch`. Of `core.(*indexSteps).first`, which is 52 % of `open-faults` now, all but 4 percentage points are inside the one call into C.
- **The fixed cost of a statement,** in `last-night`, `trails-at-post`, and `stretch`. Starting the read transaction and its snapshot (`core.(*Reader).Read`) takes 15.0 % of `trails-at-post` and 6.8 % of `stretch`, and `buildQuery` still 11.6 % and 6.7 %. `last-night`, a `max` of a key column, also builds its aggregate at each run.
- **The work on each row,** in `fullest-days` and `by-pier`. `grouping.row` takes 27.7 % and 19.0 % of them, and much of the rest is SQLite's steps.

**What else changed,** none of it an answer:

- **A failure of the cache comes up to 31 rows earlier.** An I/O error at a row now comes before the rows that were read with it, where it came after them. SQLite can have rolled the read transaction back at the failure, and a lookup made while those rows are given would read a newer state. Such a failure stops the instance. A first fix after the review gave the rows first, and the second review found that fault.
- **A scan that SQLite sorts gives its temporary files back when its last batch is read,** and not when its last row is given. So a statement can need less temporary space than before, and never more.
- **A scan that ends early had read up to a batch more in SQLite than it gave,** below a LIMIT or where the caller stops. [The next section](#a-batch-reads-no-row-past-a-limit-built-2027-01-02) ends that below a LIMIT.

**How it was checked.** The runs below, on the final code, found no difference.

- **`TestEngine_lentRows`** compares generated ranges, reads by an index, joins, and groupings with SQLite, in write transactions, in read transactions, and outside them. In the last two, each `next` first poisons the row that the cursor lent last. 3,000 seeds gave 560,196 reads, of which s4ql refused 66,942. Among the others were 140,089 ranges, 223,136 inner joins, 130,029 left joins, and 64,163 chains of three tables; 121,807 had a LIMIT, 227,974 read backward, 127,562 read by an index, and 193,710 met a NULL. Between them came 5,971 indexes created, 1,952 dropped, 3,958 other changes of the schema, 8,092 writes, and 10,027 transactions rolled back.
- **`TestEngine_direct`** now has joins among its reads. 3,000 seeds gave 1,078,990 reads, of which 194,027 ran on a kept plan, 23,830 of them joins.
- **`TestCursor_Again`** compares each scan of a held cursor with the same scan on a cursor of its own: 160,000 scans in 1,000 seeds.
- **Five planted bugs are new:** [three in the engine](../../internal/engine/README.md#cursors) and [two in the core](../../internal/core/README.md#the-interface).

Two faults came up on the way. `TestEngine_lentRows` found at once that a batch given back to its connection still said that its statement stood at a row, so the first row of a sorted scan came twice; `Batch.Clear` forgets it now. The codex reviewer found that `orderedReader`, through which the tests read, hid the held lookups of joins whose rows stream; it passes them on now.

### A batch reads no row past a LIMIT (built 2027-01-02)

On the idle benchmark at ba42f644, `ranges/latest-of-microphone` was slower than before the batches, at the scale medium. It is a `limit 8` over an index, and each row takes a lookup in the table. The LIMIT bounded only the first batch. The first call read 4 rows and the second 8, so SQLite read 12 rows for the 8 given. The 4 rows that nobody took cost 2.9 pages that were not in SQLite's page cache, about as many as the 8 before them. `rest-of-night`, a `limit 45`, read 9.4 rows too many.

**What is bounded now.** No scan reads a row that it would not read one row at a time, wherever the statement says where it ends: a LIMIT, a key, a unique index, an EXISTS, an IN, the inner side of a join that needs one row, a group under a LIMIT, or the one entry at the end of a key. [The engine's README](../../internal/engine/README.md#cursors) says how each operator passes the bound on. The LIMIT counts down the rows that it takes yet, and every call into SQLite looks at that number.

**The first batch where no bound is known** is one row, and each later one is as many rows as the scan has given and one more, up to 32. So a caller of the driver who stops early has made a scan read fewer rows for nothing than it gave, and none after the first row. What each way costs, in the runs of the operations:

| First batch | Rows read for nothing | Instructions |
|---|---|---|
| 1 row, and then as many as were given and one more | up to 31 after 32 rows, none after 1 | within 3 % of batches of 32 |
| 32 rows | up to 31 after 1 row | the fewest |
| 1 row in every call | none | about 700 more for each row, 13 % of `totals` |

Where every row is read, such as below a sort or an aggregate without GROUP BY, each call reads 32 rows, as before. Rows one at a time remain below a LIMIT over groups, and for the outer rows of a join below a LIMIT whose lookup can find several rows.

Rows read, pages that were not in SQLite's page cache, and instructions for each operation at the scale medium, on macOS: before the batches (2d1336b2), with them (ba42f644), and now. Instructions are the lowest of two or more runs on a machine that did other work. The rows are all that SQLite gave in the operation, about one of them from outside its tables.

| Operation | Rows | Pages | Instructions |
|---|---|---|---|
| `ranges/latest-of-microphone` | 9, 13, 9 | 2.85, 5.79, 2.85 | 178,235, 200,187, 165,907 |
| `ranges/rest-of-night` | 38.5, 47.9, 38.5 | 1.67, 1.85, 1.67 | 444,358, 390,538, 358,177 |
| `ranges/loudest-of-night` | 14, 15, 14 | 3.97, 3.97, 3.97 | 559,552, 533,340, 536,635 |
| `ranges/last-night` | 2, 2, 2 | 0.56, 0.58, 0.56 | 111,555, 110,892, 111,290 |
| `trails/trails-at-post` | 4.9, 4.9, 4.9 | 0.53, 0.53, 0.53 | 157,404, 141,237, 141,546 |
| `trails/stretch` | 19, 19, 19 | 1.42, 1.42, 1.42 | 369,699, 348,812, 349,083 |
| `trails/open-faults` | 111, 111, 111 | 15.63, 15.60, 15.60 | 1,631,764, 1,208,518, 1,224,382 |
| `cloakroom/find` | 1.9, 1.9, 1.9 | 1.05, 1.05, 1.05 | 86,601, 85,313, 85,561 |

Of the other operations of these workloads, `loudest-of-nights` read 15 rows for 14 and reads 14 again, and no other read a row too many.

**What a caller sees of a row that fails.** The case is a `limit 8` whose ninth row the cache fails to read, by an I/O error or by a value over a length limit, which only tests can set.

- **Below the LIMIT** the statement failed with the batches, and the failure stopped the instance. Now the eight rows come, and no error.
- **Without a LIMIT** the failure still comes up to a batch early, and so also to a caller who would have closed the rows before. The statement asked for the row. To give the rows before it first is not safe, as said above: SQLite can have rolled the read transaction back.
- **An overflow in a computed column** of the ninth row never came early. The engine computes a row when it gives it.

**`statement.rows_read` means what it meant before the batches:** the rows that the scans gave. Below a LIMIT it was too low by the rows read for nothing while there were any. It is now what SQLite stepped to. Only the rows that a caller dropped by stopping early without a LIMIT are not in it, and `Cursor.Dropped` counts those for the tests.

**How it was checked.**

- **`TestEngine_readAhead`** pins the rows read for 36 bounded statements, over rows that the cache fails to read right after the last one that is needed. With the batches as they were, 21 of them fail.
- **`TestEngine_lentRows`** fails where a generated query whose rows are all taken has read a row ahead for nothing. Its planted bug `readsPastLimit` is found by 291 of 1,000 seeds, at least 16 of any 100 in a row, each time by that violation.
- **A search against SQLite,** not committed: 422,760 statements with a LIMIT over ranges, reads by an index, and joins, whose list fails for some rows, by an overflow or by a text over the length limit. 346,953 gave the same rows in the same order, of which 21,784 have a row past the LIMIT that fails. Where an error came, a row within the LIMIT failed in 64,262, and a row that only a sort computed in 7,096, in 3,338 of them not on SQLite. In 4,449 only SQLite failed at such a row. On the code before the batches, 29,208 of these statements gave the same counts. s4ql has no OFFSET.

The review found that the first form of this, which doubled the batch, could still drop more rows than it gave where long rows end a batch early, and that a grouping in a body read one row at a time also where every group is read. Both are as described above now.

## The position of a read (built 2027-01-02)

Option 6 of [reader-pages-2027-01-02.md](../research/reader-pages-2027-01-02.md), and no other. Every read read the position of the cache and the version of its schema, two statements and a page. A read connection now keeps both, with the number that [`pragma data_version`](https://sqlite.org/pragma.html#pragma_data_version) gave, and gives them again while the number is the same (`conn.snapshot`). Any other number, and any error, reads both again.

**Why the position is that of the snapshot.**

- The pragma is the first statement after the `begin`. A transaction starts with the first access to the database ([transactions](https://sqlite.org/lang_transaction.html)) and sees the state of its start ([isolation](https://sqlite.org/isolation.html)). So the pragma fixes the state, and its number is that of the state.
- SQLite documents that two numbers of one connection differ if another connection committed to the file in between. A reader commits nothing itself. So an equal number says that it is the state in which the position was read.

**The one step that no document states** is that this pragma accesses the database, and starts the transaction before it takes the number. The page on transactions says that "a few PRAGMA statements" start none, and does not name them. In the source of 3.55.0 the program of the pragma is `OP_Transaction` and then `OP_ReadCookie`. `TestConn_dataVersion` in `internal/sqlite` holds the SQLite that is built in to it, in the modes `wal` and `delete`, and runs with every move of the pin. An order that rests on documents alone needs a `select` before the pragma in every read, and after each commit a second read that reads the position, since a commit could fall between that `select` and the number.

The reverse, asking before anything has fixed the state, would pair an old number with a new state or the other way round. A planted bug does that.

**Why the pragma, and not `SQLITE_FCNTL_DATA_VERSION`.** The file control begins no read, and its documentation does not say when a connection takes notice of a commit. Before the first read of a transaction it gives the old number. So a read would need another statement before it, and the argument would rest on more that only the source says. The pragma fixes the state and gives its number in one statement. In a read after a commit it costs about 1,000 instructions more than the file control would.

**What it gained.** Instructions of one read, the median at the scale small on macOS, the mean of two runs of each build in turn, before (3277b1a3) and after:

| Operation | No commit since the last read | After a commit |
|---|---|---|
| `cloakroom/find` | 86,816, 81,871 (−6 %) | 122,675, 124,770 (+2 %) |
| `trails/post` | 83,823, 78,280 (−7 %) | 116,003, 118,460 (+2 %) |
| `ladders/player` | 81,498, 75,945 (−7 %) | 111,050, 113,622 (+2 %) |
| `ladders/around` | 181,125, 176,226 (−3 %) | 221,866, 223,936 (+1 %) |

SQLite itself takes 38,681 and 47,593 for `find`.

In the Linux profile at the scale medium, the share of `conn.snapshot` in the CPU time of a read, before and after. Its samples are 2 ms of CPU time each, and other work ran on the machine, so only shares are given, and those of `ladders/player` without a commit, of 55 samples, say nothing:

| Operation | No commit since the last read | After a commit |
|---|---|---|
| `cloakroom/find` | 13.9 %, 10.4 % | 29.2 %, 26.1 % |
| `trails/post` | 17.0 %, 8.0 % | 28.9 %, 36.2 % |
| `ladders/player` | 12.7 %, 15.8 % | 35.3 %, 33.5 % |

What is left of it without a commit is the start of the transaction. In the mix of these workloads about half of the reads come after a commit, so the gain over all of them is 2 to 3 % in instructions, which is below the noise of a profile.

**What is unchanged.** The comparison with the position of the write connection, the two checks of the lease, and the use of the schema version are as they were. A write transaction reads both once, when it begins, and its reads use what it has: the number does not change for a connection's own commits, so the argument does not hold there as it stands.

**How it was checked.**

- `TestConn_snapshot` compares each position and version with those of a fresh read, over what another connection can do in between (a commit, a rollback, an open write, a change of the schema, a checkpoint that empties the log), after errors, and over 40 random orders of 200 steps with three readers and two writers. `TestReader_Read` has a second instance on the same cache, a catch-up, deleted files, and a busy read.
- Four planted bugs in the core's simulation, and one of them in the engine's, each over 1,000 seeds, without a find in the same seeds without the bug:

| Bug | Seeds that found it | Fewest in any 100 in a row |
|---|---|---|
| `positionTrusted`: trusts the position without comparing the number | 998 | 99 |
| `numberEarly`: asks for the number before the state is fixed | 246 | 13 |
| `versionKept`: keeps the schema version when the number has changed | 757, and 998 in the engine, 253 of them by its own violation | 64, and 19 by its own violation |
| `errorKept`: keeps the position when the read of a new one fails | 559 | 46 |

These workloads have no crash, so the build without them finds the same seeds.

## Open

- **A join sorts where its ORDER BY leaves out a pinned column,** although the loops deliver the order. Examples are `where w.trail = ? order by w.leg`, and an ORDER BY without the inner key column that the lookup pins. In a trial `nestedLoop.delivers` skipped the pinned columns. With only part of this round's cuts in place, that took `stretch` from 496,000 to 414,000 instructions and from 289 to 206 objects, and `open-faults` from 1,377,000 to 1,109,000 and from 855 to 577; `trails-at-post` gained nothing. The engine's hand tests and the profiles `joins`, `joins3`, and `cte` passed. `TestSeedReplays`, `TestPinnedExamples`, and `TestConn_differential` failed, because the model of joins (`orderedKeys` in `internal/sql/stmt/stmttest/joinmodel.go`) judges the event's `statement.order` and expects `sorted`. So the cut was taken back, and needs the same rule in the model first. It would change no row, only `statement.order`, the error of a sort record longer than the length limit, and the errors of rows that a LIMIT leaves unread.
- **An aggregate without GROUP BY is not kept whole,** nor is a `max` or `min` at the end of a key, such as `last-night`. `buildQuery` builds both at each run: about 40 % of `last-night` in the profile after the round, which has few samples of it.
- **The sets of columns that a transaction reads, fixed on 2026-12-31.** A scan and a read by key ask the cache for the columns that the statement uses, and each set of columns is a text of its own, which the transaction keeps prepared until it ends. 1,000 sets of a table in one transaction prepared 1,002 statements, about 4 KB each: 4 MB, and 34 MB for 8,192. No statement was evicted, and a read took 0.9 µs with 1,000 at rest, against 0.7 with 16. The reads of a transaction now ask for 16 different sets of a table as they are (`conn.readColumns` in the core). After those, a read by an index whose key holds the columns asks for every column of the key, so the index still answers alone, and any other asks for the whole row. The values that were not asked for are left out. A scan that sorts still asks for its columns alone, since its sorter counts against the statement's limit. That left the texts themselves without a bound: 20,000 different texts of a sorted scan held 74 MB in SQLite and 12 MB in Go at the end of the transaction, and 0.8 MB outside one, where 128 statements stay. A connection now keeps fewer than 256 at rest inside a transaction too, those that it used last, at most eight of them longer than 8 KiB (`conn.trim`), which is 2 MB for the same texts. The next transaction starts anew.
- **The commit of the cache is over a third of what is left of a small write,** about 25 µs, and is SQLite's: the write-ahead log and its sync.

### From the profiles of 2026-12-29

[profiles-2026-12-29.md](../research/profiles-2026-12-29.md) ranks the costs together with the items above. The shares are of the CPU time of an operation at the scale medium, without the store.

**Can a reader keep its pages across a commit without holding up writes?** SQLite empties the page cache of a connection when a read transaction begins and another connection has committed since its last one (`pagerBeginReadTransaction`). In WAL mode the wal-index takes the place of the [file change counter](https://www.sqlite.org/fileformat2.html#file_change_counter). The misses count reads of the pages themselves.

On 2026-12-30, with the reads on the write connection, the misses of SQLite's page cache went from 4.33 to 1.00 pages for each `cloakroom/find`, 3.68 to 0.85 for `ladders/player`, 2.95 to 0.68 for `trails/post`, 15.2 to 5.6 for `ladders/around`, 14.5 to 6.7 for `trails/stretch`, 9.4 to 3.5 for `trails/trails-at-post`, and 38.6 to 23.6 for `trails/open-faults`. The gain would be at most the time in `pread64`, 14 % of `find`, 21 % of `around`, 15 % of `open-faults`, 12 % of `stretch`, and 11 % of `trails-at-post`. Reading the position at the start of the transaction took 11 % of `find`. A read on the write connection would hold up every write while its rows are open. An application that writes before closing those rows would wait for itself.

[On 2026-12-31](../diary/2026-12-31-core-writes.md) a warm reader read the position, the schema version, and key 5,000 of 10,000 without a miss until another connection committed. With a write to key 10 and the position before each of 100 reads, the reader fetched 400 pages from the database and 100 from the WAL. When the writer changed key 5,000 instead, the counts were 300 and 200. Raising the page cache from 2 MiB to 64 MiB changed neither count. The writer's page cache stayed warm.

In a separate build, a 256 MiB mapping served all the database reads except those of page one. Writes to key 10 left 200 misses, 100 reads of page one and 100 from the WAL. Writes to key 5,000 left 300 misses, 100 reads of page one and 200 from the WAL. [The binding](../../internal/sqlite/options.h) disables memory mapping of the database because an error reading a mapped page can kill the process with a signal.

One option is to lend the connection that wrote last to a reader and keep another connection available to write. Whether to do so is open.
