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
