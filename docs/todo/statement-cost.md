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

## Open

- **Design question: a query that can give one row at most could be read to its end at the first `Next`.** The driver runs the loop over the rows in a task of its own, and each row is two handovers between goroutines, about 2.5 µs for a read by key. Reading the one row and the end at once removes them, but then the read transaction ends, and the event of the statement is logged, before the application has read the row, and an application that closes after one row no longer stops the statement early. The same holds for handing over several rows at a time.
- **Only the columns that a statement uses need to be read.** A scan reads every column of a row, and each costs about 12 ns in SQLite and as much in Go. The engine reads a row by position in more than a hundred places, so it needs one place that knows which columns a plan reads.
- **A `distinct`, and the rows of a body in the order of their arrival, still open a temporary SQLite database for each statement,** about 60 µs. `ReadSpool.Held` and `ReadSpool.Replace` find an equal row by the index of that database, and the buffer in Go has no such index.
- **`max` under a prefix of an index still reads every row of the prefix,** and an `or` of ranges the whole table. Both are plan rules, not cost per statement.
- **The commit of the cache is over a third of what is left of a small write,** about 25 µs, and is SQLite's: the write-ahead log and its sync.
- **A run of a statement with a subquery, a CTE, a subquery in FROM, a compound, a `distinct`, a window function, or an `insert ... select` resolves its names and chooses its access anew.** Each part of such a statement is built on its own, and changes parts of what it was built from.
- **The types and constants of the expressions are checked at each run,** `expr.Check` and `bindExpression`. They depend on the text, the table, and the types of the arguments, as the choices do, but the check also computes with the values, in an order that decides which error comes first.

### From the profiles of 2026-12-29

[profiles-2026-12-29.md](../research/profiles-2026-12-29.md) has the evidence for each, and ranks them together with the items above. The shares are of the CPU time of an operation at the scale medium, without the store.

- **An index that holds every column that a statement uses could answer it alone.** A scan by an index reads `select *`, so SQLite looks up the row of each entry by its key: nearly all of the 59 % of `ranges/last-night` that goes to searching trees, with 93 pages read where SQLite reads one. This is more than the cost of a column that the item above names.
- **The goroutine of each query also grows its stack,** 6 to 12 % of short reads, on top of the hand-over. The growth shows up under whatever function happens to call deep first. It belongs to the design question above: a query without a goroutine of its own has neither.
- **A read reads pages again after each commit.** The probable cause is that the read connection has a page cache of its own, which a commit by the write connection empties: `cloakroom/find` reads 4.3 pages where SQLite on one connection reads 1.0, 14 % of its time, and `ladders/around` 15.3 against 5.7, 21 %. The position of the cache, read from its table at each begin, is 11 %.
- **The commit object is checked for unknown fields in messages that s4ql has just built,** `format.checkKnownAt`: 3 to 7 % of a write and up to 18 % of its allocations. Whether it can go is a question of trust in the format.
- **The keys that a write touches go through temporary tables and are read back for the commit object:** 13 % of a small write, 29 % of `rabbits/rehouse`.

### A query without a goroutine: why there is one, and a design (2026-12-30, for the lead to decide)

**There is one reason for the goroutine: the engine pushes its rows, and `database/sql` pulls them.** Every operator is an `iter.Seq2`, so the state of a query between two rows is a stack of suspended loops, and a suspended stack needs a goroutine or a coroutine. `iter.Pull2` was built first (17a8492f) and replaced by a task of the host (c9bc7037), because the Go runtime ends the process when a coroutine is resumed under another thread lock than its creator's, and `database/sql` closes rows from a goroutine of its own. What the goroutine might seem to give comes from elsewhere:

| What | Where it comes from | Without the goroutine |
|---|---|---|
| Cancellation while SQLite steps | `sqlite.Stmt.StepContext`: SQLite's progress handler reads `ctx.Err()` every 10,000 instructions, on the goroutine of the step. No other goroutine interrupts it. | The same |
| `Close` beside a running `Next` | `rows.mu` in the driver, and `closemu` in `database/sql`: the close waits for the row. | The same |
| The end of the read when the caller stops early | `Rows.end`, after the loops have unwound through their defers. | The close of a cursor does what the defers do, inner first, and then `Rows.end` runs. |
| One thread for the calls into C | Nothing: `Query` already runs on the caller's goroutine and the loop on another. | Not needed |
| A panic raised on the goroutine of `Next`, and logged with its stack | `recover` in the task. | `recover` in `rows.Next` and `rows.close` |

**Without a goroutine for any query, every operator changes:** 26 `rows` functions of the engine that a query can run, 10 planted ones in `bugs.go`, and the scans of the core. The large ones are the aggregate, the nested loops, the windows, and `distinct`. So nothing is built yet.

**The smallest sound design is a cursor beside the loops,** with `next(ctx)` and `close(ctx)`, for part of the operators:

1. **The scan.** The core gets a cursor over a scan, and its `iter.Seq2` becomes a loop over that cursor, so the core has one implementation. The scan of the engine, by key or by ranges, does the same.
2. **What passes rows on:** `project`, `resultRows`, `filter`, `limit`, and `named`. These have both forms while an operator that only pushes can be below them. The work on a row is in one function that both call.
3. **What reads all its input before its first row:** the sorts (`spooledRows`, `spooledGroups`, `shuffledRows`) and an aggregate without `group by`. Their first `next` runs the loops below them to the end, inside that one call, and the rows then come from the spool. So **any** operator can be below them, joins included, and stays as it is. The rows of a `returning` come from their spool or slice in the same way, and a select without `from` has one row.

**The rule:** a query has a cursor if, from the top, it is made of the operators of 2 down to one of 1 or 3. One function of the engine decides it from the built operators. Every other query keeps the goroutine: a `group by`, a join, a window, a `distinct`, or a compound that gives rows as it reads, a body that is not sorted, and any query whose operators a planted bug wraps. Each can move later, alone, by getting a cursor of its own.

**What it covers.** The operators were printed for each query of a run of the benchmark suite. Every statement has a cursor except the three with `group by` whose groups come straight from the scan (`by-pier`, `by-pier-and-weather`, and a check of `ladders`). `find`, `player`, `post`, and `around` are all `project(filter(scan))`. In a quarter of the driver's `TestGenerated` (60,595 queries), about 66 % have one, 33 % are such a `group by`, and 2 % are joins and windows that give rows as they read.

**The generated checks of the engine must run it too.** They range over `Rows.All` and never use the driver, so `Rows.All` becomes a loop over the cursor where there is one. A cursor that only the driver used would be checked by the driver's tests alone.

**What must be kept, and is easy to lose:**

- `Rows.reading` stays set from the first `next` to the end of the rows, and not only during a call. `Conn.Commit`, `Conn.Rollback`, `Conn.Close`, and the loss of the lease read it to leave the end of a transaction to its open rows.
- `Query` gives the errors of the begin, of the names, and of the values that are computed once. The first `Next` gives the first error of the scan or of a row. After an error, `Next` gives `io.EOF`, and the read and its span end at that call or at the close. After the last row, they end at the `Next` that gives `io.EOF`.
- A `limit` closes its source at the `Next` after its last row, and a scan with a sort then counts the rows that it read and did not give, before the transaction ends, so that `rows read` in the event stays.
- The core's cursor holds its use of the connection and its budget for temporary files from its first row to its close, as the suspended loop does now. The budgets are a stack, so cursors must close in reverse order. With one scan in a cursor at a time, they do.
- Rows that are never closed hold what they held: the read transaction, the connection, the statement of SQLite, and the spools, until the context of the query ends or the database is closed. Only the goroutine is gone.

**Smaller:** without 3, only the scans have a cursor. That covers the short reads that pay most, but not the joins of `trails`, whose rows are sorted. **Other ways that were left out:** reading a query of one row to its end at the first `Next`, or handing over several rows at a time, changes when the read and its span end, which a caller can see.
