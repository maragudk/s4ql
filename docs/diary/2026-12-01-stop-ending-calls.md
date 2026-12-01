# Diary: the calls that end a transaction after a stop

The spec says of an instance that a local I/O failure has stopped: "Running reads and waiting writes fail, and every later call returns an error that carries the cause." Two reviews on 2026-12-01 found that the calls that end a transaction do not follow it in every state: `Tx.Rollback` returned nil when the cache's transaction was intact or the lease task had ended the transaction, `ReadTx.Close` returned nil, and `Tx.endForLease` logged SQLite's "no transaction is active" as a failed rollback. This task brings the core, the engine, and the driver in line.

## Step 1: Map what each call returns after a stop

**Author:** builder (stop-ending-calls)

### Prompt Context

**Verbatim prompt:** (the Goal of the lead's brief) "Bring the code in line with the spec: **after the instance has stopped, every call on a transaction, the ending ones included, returns an error that carries the cause of the stop** (it matches the stop's error with `errors.Is`, and `errors.As` finds the cause, in the way that `Begin` and a statement after a stop do today). The transaction is still ended and its resources freed: an ending call that returns this error has ended the transaction, and a second call returns what a second call returns today (`ErrTxDone` or nil; keep that)." The brief goes on with seven requirements: map every exported call first and commit the map; change the core so that each call that returns nil or an error without the cause after a stop returns the stop, with a lost lease alone still giving a nil `Rollback` and the stop winning where both come; decide `DB.Close`; decide what the engine and the driver show through `database/sql`, with the rule that the ending calls carry the cause and closing rows or a statement does not start to fail; fix the log line of `Tx.endForLease`; hand-written tests and a check in `run.stopped`; four planted faults that the tests must find.

**Interpretation:** A change of return values of existing calls, in three layers, with a map first, tests that fail before the change, and the simulation's `run.stopped` extended to the ending calls of the transactions that were open at a stop.

**Inferred intent:** One rule for every call after a stop, so that an application learns of the stop from whatever call it makes, also from a deferred `Rollback`.

### What I did

Read `Tx.Rollback`, `Tx.end`, `Tx.endForLease`, `Tx.state`, `Tx.check`, `Tx.checkOpen`, `Tx.Release`, `Tx.RollbackTo`, `Tx.Commit`, `Tx.keys`, `Tx.dropKeys`, the `KeySet` calls, `ReadTx.Close`, `ReadTx.end`, `Reader.Close`, `DB.stop`, `DB.Close`, and `DB.endForLease` in `/internal/core`; then the engine's `Conn.Close`, `Conn.Commit`, `Conn.Rollback`, `Rows.end`, and the driver's `tx.Commit`, `tx.Rollback`, `conn.Close`, `rows.Close`. Wrote the map as a table under the new heading "The calls of a transaction after a stop (2026-12-01)" in `/docs/todo/storage-core-tests.md` and committed it alone.

### Why

The brief asks for the map before the code, so that the change is checked against a list and not against memory.

### What worked

Every call of a write transaction goes through `Tx.state` (via `Tx.check` or `Tx.checkOpen`) or `Tx.useToEnd`, so a stop that wins in `Tx.state` and a final check in the ending calls cover the whole of `Tx`.

### What didn't work

Nothing failed in this step.

### What I learned

`DB.Close` is itself a stop, with the cause `ErrClosed`, and the core, the engine, and the driver all document that a `Rollback` after it returns nil. `Tx.Release` and `Tx.RollbackTo` still ran SQLite on an instance that had stopped and was not closed, and could give SQLite's "no such savepoint" without the cause. The driver's `tx.Rollback` dropped every `ErrStopped`, and its read-only `Commit` was documented to return nil on a stopped instance.

### What was tricky

Deciding what "a stop" means for the ending calls: the spec's rule is in the entry on local I/O failures, and a stop by `DB.Close` is the application's own act.

### What warrants review

The table's "Today" column, against the code at `b825200f`.

### Future work

The change of the core, the layers above, and the tests: the next steps.

## Step 2: The core, the engine, and the driver

**Author:** builder (stop-ending-calls)

### Prompt Context

**Verbatim prompt:** (requirements 2 to 6 of the lead's brief, in short) each call of the map that returns nil or an error without the cause after a stop returns the stop; a lost lease alone keeps a nil `Rollback`, and the stop wins where both come; decide `DB.Close`; decide every path of the engine and the driver through `database/sql`; fix the log line of `Tx.endForLease`; tests that fail before the change, the ending calls in the simulation's `run.stopped`, and four planted faults.

**Interpretation:** Make the stop win in the one place every call of a write transaction passes (`Tx.state`), add a final check to the two ending calls that can return nil (`Tx.Rollback`, `ReadTx.Close`), and keep the closes of rows and connections quiet in the engine.

**Inferred intent:** The application learns of the stop from whatever call it makes on a transaction, without new failures from the calls that only free things.

### What I did

In `/internal/core/core.go`, `DB.endError` gives the stop for the two ending calls, but after a stop by `DB.Close`. In `/internal/core/tx.go`, `Tx.state` checks the stop before the lease and `Tx.failed` (keeping a `Tx.failed` that wraps the stop itself), `Tx.aborted` checks the stop before the lease mark, `Tx.Commit` gives the stop before the lease and `Tx.failed`, `Tx.Rollback` passes every return through `endError`, `Tx.dropKeys` reports the stop, `Tx.Release` and `Tx.RollbackTo` no longer run on a stopped instance, and `Tx.endForLease` takes a connection that left its transaction for `errTxEnded` and logs `rolled_back`. `ReadTx.Close` in `/internal/core/read.go` passes through `endError`. In the engine (`/internal/engine/engine.go`), `Conn.Close` drops the stop of its rollback and `Rows.Close` drops the stop of its end (`quiet`). In the driver (`/tx.go`), `tx.Rollback` drops only a lost lease alone now; docs in `/s4ql.go` and `/internal/engine/tx.go` follow.

Tests that failed before the change: two subtests of `TestTx_readFails` (`/internal/core/tx_test.go`: a write transaction whose cache transaction is intact and a read transaction, ended after another connection's read stopped the instance, with `Keys`, `Release`, `RollbackTo`, `Rollback`, `ReadTx.Close` and their second calls; a transaction that had failed for another reason, whose calls and commit give the stop), three subtests of `TestLease_openTx` (`/internal/core/lease_test.go`: the stop wins over the end for the lease, by rollback and by commit; the log line), two subtests of `TestConn_stop` (`/internal/engine/tx_test.go`), and a subtest of `TestTx_instance` (`/tx_test.go`) for `sql.Tx.Rollback`, `sql.Rows.Close` of rows closed early, and `sql.Rows.Err` of rows read to their end after the stop. Four existing tests pinned the old returns and changed: `TestTx_Keys`, `TestDB_Reader`, `TestReader_Close`, and the driver's `TestTx_instance` subtest of a read-only commit and rollback after a stop. In `/internal/core/simulation_test.go`, `run.endsWithStop` checks the ending calls of the workload's callers.

### Why

`Tx.state` is behind `Tx.check` and `Tx.checkOpen`, so every statement, `KeySet` call, savepoint call, and `Serving` gets the stop from one change.

### What worked

The red/green order held for every new test. The planted faults, each put in and taken out with a `python3` edit and `git checkout -- internal/core`:

- `Tx.Rollback` returns nil with the cache's transaction intact (`return tx.rollback(ctx)`): `TestTx_readFails` "should end a write transaction whose transaction of the cache is intact..." fails at `tx_test.go:2854` ("Expected "the instance has stopped" ... but got "<nil>""). `TestSimulation` at 20 and at 200 seeds does not find it.
- `ReadTx.Close` returns nil after a stop: six hand tests fail, and `TestSimulation` finds it in seeds 5, 10, 14, and 18 ("the close of a read after a stop gave <nil>...").
- The stop without its cause (`endError` returns `ErrStopped`): eight hand tests fail, and `TestSimulation` finds it in seeds 0, 2, and 3.
- A rollback after a lost lease alone returns the lease error: `TestLease_openTx` "should return nil from the rollback of a transaction that it ended" and the three subtests of rows open at the loss fail; the simulation does not find it (`expected` takes `ErrNoLease`).

### What didn't work

The first version of the log-line test expected the scan to end with the lease error after `LoseCacheTx`. It failed with `lease_test.go:1107: Expected "no valid lease" (type *errors.errorString), but got "the instance has stopped: local I/O failure: scan: the transaction of the cache has ended, after the error of a step: sqlite: abort due to ROLLBACK (code 516)"`: the scan's next step meets the ended transaction first and stops the instance, which is the real order, and the test now expects the stop.

A helper script on `/Volumes/990` for the planted faults failed with `command not found: python3` and `git` for every command, also with `#!/usr/bin/env zsh`; the commands ran inline instead.

The first full run of `./internal/core/...` after the change failed four existing tests that pinned the old returns (above), and `TestScanIndex_context` for the message "can only be rolled back", which `Tx.state` now keeps when `Tx.failed` wraps the stop.

### What I learned

SQLite rolls the whole transaction back for any I/O error of a statement in a write transaction (read or write), so a write transaction of the workload whose own statement failed always reaches the `Autocommit` branch of `Tx.Rollback`, and the branch with the cache's transaction intact needs a stop from elsewhere while the transaction is idle, which the simulation's seeds do not make.

### What was tricky

The rows of a query outside a transaction: the brief's rule keeps closes quiet, and their read transaction ends in their close or after their last row. The engine now separates the two: `Rows.Close` is quiet, and the end after the last row is the last error of the loop.

### What warrants review

`Tx.state`'s case for `Tx.failed` that wraps the stop (pointer identity of `DB.stopped` through `errors.Is`); `DB.endError`'s exemption for `ErrClosed`; that the engine's `quiet` drops only `core.ErrStopped`.

### Future work

The simulation does not reach a rollback with the cache's transaction intact after a stop: a workload step that stops the instance through a reader while a write transaction sits idle would.

## Step 3: Self-review and the fixes after it

**Author:** builder (stop-ending-calls)

### Prompt Context

**Verbatim prompt:** (the builder's standing instruction) "Use the code-review skill for the first phase -- invoke it rather than reviewing inline; it dispatches competing reviewers over your diff. Address what you find, then report a summary of your review and any follow-up work back to the lead."

**Interpretation:** Two competing reviewers over `git diff origin/main...HEAD`, then fix what both found and what is serious.

**Inferred intent:** Catch what the builder's own reading missed before the lead sees the branch.

### What I did

Ran two reviewers on the most capable model. Neither found a serious defect. Fixed what both found:

- `DB.endError` returned the `ErrClosed` stop itself where `cacheError` gave it (a rollback that met a lost cache transaction after a close): it now returns nil then, as the docs promise.
- `Tx.dropKeys` read the stop after `Tx.checkOpen`, and could return the lease error if the stop came in between; it now returns the stop whenever there is one.
- Stale docs of the old rule: the type `Tx`, `ErrTxLeaseLost`, `DB.endForLease`, the engine's `writeTx.lost`, the driver's `ErrStopped`, `rows.Close`, `s4ql.go`, and both READMEs of `internal/core` and `internal/engine`.
- The driver's concurrent test in `TestTx_instance` said "A roll back is quiet, also after the end of the instance" and allowed only `sql.ErrTxDone`; it now accepts `ErrStopped` in the variant `stop`.
- `Conn.Rollback`'s doc named the wrong order of the stop and the loss of the lease, and now says that a roll back whose end is left to rows a loop reads returns nil and those rows do not give the stop (reachable only through the engine and the driver's own interfaces, since `database/sql` closes a transaction's rows before it ends the transaction).
- `endError`'s comment mentioned "the caller"; the dead `&& !errors.Is(err, core.ErrStopped)` in the driver's `tx.Rollback` is gone; `Conn.Close` uses `quiet`; ragged comment lines are rewrapped; the todo's status no longer names the branch.
- New tests for the two paths that no test covered: a stop, then `DB.Close`, then `Tx.Rollback` and `ReadTx.Close` give the first stop (`TestTx_readFails`); rows of a query that are never read close without the stop, and a loop over the one row of a query whose body stops the instance gives the stop as its last error (`TestConn_stop`). Taking `quiet` out of the last line of `Rows.Close` fails the new engine test at `tx_test.go:1211`.

### Why

Both reviewers named each of these; each is a doc that would mislead or a path without a test.

### What worked

The reviewers agreed on the core's return paths, the lock use, and that `run.endsWithStop` raises no false alarm by reading.

### What didn't work

The first run of the extended engine test failed with `tx_test.go:1182: Expected "rows", but got "rows 0"`, because the table now has a committed row before the read-only transactions begin; the expectation was updated.

### What I learned

`database/sql`'s `Row.Scan` ends with `rows.Close()`, which stays quiet, while `Rows.Next` up to its end gives the stop as `Rows.Err` when the read transaction ends after the stop: the same query can succeed or fail by how the application reads it. Reviewer B raised this; it is a design point for the lead.

### What was tricky

Keeping `Reader.Close` as it was: its error can still be the stop for a local failure in the close of the connection itself, as before, so the engine's `Conn.Close` is quiet only about the stop that its roll back meets, and the docs now say exactly that.

### What warrants review

Left as they are, by judgement: the engine's events still log a roll back or rows closed early after a stop with the outcome of the stop (`refused`), which is true of what the instance did; the simulation does not hold `Tx.Commit` after a close to the stop, which hand tests and `TestConn_stop` do.

### Future work

None beyond the open points in the report: the simulation's reach of a rollback with the cache's transaction intact, and the `Rows.Err` point above.
