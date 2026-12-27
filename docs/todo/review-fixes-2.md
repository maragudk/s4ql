# Findings of the review by codex

A review of the engine and the storage core by codex on 2026-12-25 gave seven findings. This file has what was decided for two of them.

## The writer lock and the errors of a cast (2026-12-25)

### Decisions

- **One side gives back the writer lock.** `Tx.leave` looked in one critical section at whether the transaction was ended while its call ran, and lowered the number of calls in a second. An end for the lease (`DB.endForLease`) that came between the two still saw the call, and left the roll back and the lock to it, and the call had looked already. So neither gave the lock back, and the instance refused every write until it closed. `Tx.leave` now looks and lowers the number in one critical section. `ReadTx.leave` had the same shape, and does so too. `DB.unuse` is split for this into `unuse` and `unuseLocked`. `Tx.end` is as it was: it takes the transaction from the lease task in the section in which it looks.
- **The rule:** a call looks for work that was left to it in the critical section in which it lowers the count. The planted bug `leaveInTwoLooks` puts the two sections back with a yield between them, and `idling` finds it.
- **A row of an `insert` with a `cast` is not in SQLite's coroutine.** SQLite computes the rows of `values` in a coroutine, and compares their numbers of values while it parses. Where the first row of such a coroutine has a value that is a `cast`, outside any other expression, it does not join the next row to it but writes a `union all`, whose numbers it compares after it has looked up the table and the names of the columns. `stmt.partsOf` splits the rows so, and `stmt.RowsError` and `stmt.NamesError` give the errors in that order. The finding named one statement, `insert into t (nope) values (cast(1 as int)), (2, 3)`; the rule covers all.
- **The event of a statement has no new attribute.** A failed insert has SQLite's codes and message, and a lost transaction has its event already.

### Known differences from SQLite

None is new.

### What codex's blocked run left open

One of its blocked runs said, without a statement or a cause, that the lease and the path of a commit may fail where a store applies writes, answers reads, and loses the answer to every write. It does not: `Commit` reads the manifest after its second swap without an answer, finds the commit there, and returns no error, and the commit is there once, also after the store answers again. A subtest of `TestTx_Commit_unknownOutcome` runs it.

### Open

- Nothing checks that every place that lowers a count looks for left work under the same lock. The planted bug covers the one place that failed.
