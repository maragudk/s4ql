# The cost of a statement

The first baseline of the benchmark suite, on 2026-12-28, showed that s4ql's time is a cost per statement: 35 to 40 µs for a read by key, and about 280 µs for a small write without the store. [statement-cost-2026-12-28.md](../research/statement-cost-2026-12-28.md) says where that time went, what each cut gave, and what is left. This file has the decisions and what is open.

## The first round (built 2026-12-28)

No cut changes an answer, an error, the order of evaluation, a format, or the public API.

- **A connection of the cache keeps its prepared statements, the tables that it looked up, and its temporary tables of keys from one transaction to the next.** `conn.refresh` reads SQLite's `schema_version` in every transaction, and forgets the statements and the tables where it is not that of the last one.
- **A row is read in one call into C,** `sqlite.Stmt.Row`. Each value stays an allocation of its own: with one for the whole row, a sort of two columns held every other column too, which its limit does not count. A review found that.
- **What a transaction spools, its commit object and its annotations, stays in memory up to 64 KiB each.** A full disk therefore no longer fails such a transaction at its spool; the write of the cache still fails it.
- **The engine keeps the plans of the 256 texts that ran last,** `plannedTexts`. A plan comes from the text alone: the names in it are looked up in each run's transaction, so no change of the schema makes it stale. What a run may not do is change it. `Engine.CheckTexts` reads every kept text again and compares, at the end of every hand test, differential sequence, and simulation. It found one kind of statement that a run finishes, a `group by` of an alias, which `stmt.Statement.Shared` now keeps out.
- **An engine with a planted bug keeps no plans,** because some bugs change the statement or keep state by its plan. The bugs of a stale schema (`tableKept`, `accessKept`, `indexesKept`, `columnsKept`, `schemaStale`, `schemaRolledBack`) plant that state themselves, above the core. For what the core now keeps there are two new ones in its simulation, `schemaKept` and `keysLeft`.
- **A sort of groups, or of the rows that a `group by` groups, holds its rows in Go up to 1 MiB,** as a sort of rows did already. It opened a temporary SQLite database for each statement before. The rows are copies, since the limit counts the values alone, and a value can hold the whole row that it is from: a review found a `group by` that held every document of a table, and `TestEngine_groupedMemory` pins that it does not.
- **The plans are bounded by the bytes that they take,** 4 MiB for an engine and 128 KiB for one, which `bytesLeft` counts by reflection when a plan is kept, in about 1.5 µs. They were first bounded by the bytes of their texts, 256 KiB. That was no bound: a usual plan takes a hundred times the bytes of its text, a chain of CTEs that each read the last one twice a thousand times, and `?32766` eight thousand. The generated test, which holds thousands of closed engines, went from 0.7 GB to more than the machine has. It now also lets go of an instance when its sequence ends, which it did not on `main` either.
- **The other bounds are internal constants too:** 128 statements at rest and 32 sets of keys for a connection, and 64 KiB for a spool.
- **The suite counts two more things:** the statements that the cache's SQLite prepared, and the calls of Go into C. `TestRun` of `bench/` pins both.

## Open

- **Design question: a query that can give one row at most could be read to its end at the first `Next`.** The driver runs the loop over the rows in a task of its own, and each row is two handovers between goroutines, about 2.5 µs for a read by key. Reading the one row and the end at once removes them, but then the read transaction ends, and the event of the statement is logged, before the application has read the row, and an application that closes after one row no longer stops the statement early. The same holds for handing over several rows at a time.
- **Only the columns that a statement uses need to be read.** A scan reads every column of a row, and each costs about 12 ns in SQLite and as much in Go. The engine reads a row by position in more than a hundred places, so it needs one place that knows which columns a plan reads.
- **A `distinct`, and the rows of a body in the order of their arrival, still open a temporary SQLite database for each statement,** about 60 µs. `ReadSpool.Held` and `ReadSpool.Replace` find an equal row by the index of that database, and the buffer in Go has no such index.
- **`buildQuery` resolves the names and chooses the access anew for each run,** about 3 µs for a read by key. Keeping its result would need the version of the schema in the engine, and an operator tree without the state of a run.
- **`Table` of the core builds a new message for each call,** a twelfth of the allocations of a read by key. Its callers could share one, since the engine changes none, but a test pins that a caller may change what it is given.
- **`max` under a prefix of an index still reads every row of the prefix,** and an `or` of ranges the whole table. Both are plan rules, not cost per statement.
- **The commit of the cache is over a third of what is left of a small write,** about 25 µs, and is SQLite's: the write-ahead log and its sync.
