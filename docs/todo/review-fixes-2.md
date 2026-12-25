# Findings of the review by codex

A review of the engine and the storage core by codex on 2026-12-25 gave seven findings. This file has what was decided for three of them, and what is open.

## The writer lock, the errors of a cast, and the advice that differs (2026-12-25)

### Decisions

- **One side gives back the writer lock.** `Tx.leave` lowered the number of calls in a transaction, and looked in a second critical section at whether the lease had ended it. An end for the lease (`DB.endForLease`) that came between the two saw no call, and `leave` saw an end that was not its own, so neither gave the lock back, and the instance refused every write until it closed. `Tx.leave` now decides in the one critical section that lowers the number. `Tx.end` and `ReadTx.leave` had the same shape, and count and decide in one section too. `DB.unuse` is split for this into `unuse` and `unuseLocked`.
- **The rule:** who lowers a count to zero decides, under the same lock, who does the work of the last one. The planted bug `leaveInTwoLooks` puts the two sections back with a yield between them, and `idling` finds it.
- **A row of an `insert` with a `cast` is not in SQLite's coroutine.** SQLite computes the rows of `values` in a coroutine, and compares their numbers of values while it parses. Where the first row of such a coroutine has a value that is a `cast`, outside any other expression, it does not join the next row to it but writes a `union all`, whose numbers it compares after it has looked up the table and the names of the columns. `stmt.partsOf` splits the rows so, and `stmt.RowsError` and `stmt.NamesError` give the errors in that order. The finding named one statement, `insert into t (nope) values (cast(1 as int)), (2, 3)`; the rule covers all.
- **The advice of a refusal says where its rewrite differs.** `replace into` and `insert or replace` with `on conflict` delete a row that another unique value meets, and give a `not null` column its default. `or ignore` also skips a row with `null` in a `not null` column. `or fail` keeps the rows before the one that fails, but not after an error of a foreign key. Each message now names the condition under which the advice gives the same rows. `on update restrict`, `on update set default`, and `on update set null` name the steps that do.
- **The event of a statement has no new attribute.** A failed insert has SQLite's codes and message, and a lost transaction has its event already.

### Known differences from SQLite

None is new. `cast(1 as int /* c */)` in a row is read as a `cast` like any other.

### What codex's blocked run left open

One of its blocked runs said, without a statement or a cause, that the lease and the path of a commit may fail where a store applies writes, answers reads, and loses the answer to every write. It does not: `Commit` returns `ErrOutcomeUnknown`, no read or write is served meanwhile, and the commit is there once, after the store answers again. A subtest of `TestTx_Commit_unknownOutcome` runs it.

### Open

- Nothing checks that every place that gives up a lock after a count decides under the lock. A linter could not; the planted bug covers the one place that failed.
