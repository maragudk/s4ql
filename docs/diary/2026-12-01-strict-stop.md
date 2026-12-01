# Diary: the strict reading of a stop

Markus agreed a new last sentence for the spec's entry "A local I/O failure stops the instance": "Closing a connection or the database is the exception: it does not fail because of the stop." He chose the strict reading on purpose: after a stop for a failure nothing succeeds but those two closes. Pull request #266 had made a read that delivered every row, a close of rows, and a statement of IF NOT EXISTS or IF EXISTS that did nothing end quietly; this work takes that back and makes the closes of rows and statements return the stop.

## Step 1: the table of calls

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "You bring s4ql's code in line with a sentence that Markus (the product owner) just agreed for the spec." The brief quoted the spec's entry, listed what returns the stop and what stays quiet (reads that end after the stop, closes of rows and statements return it; closes of a connection or the database stay quiet; unchanged rules for `DB.Close` and a lost lease), and asked for the table of calls first, then the code, the engine's open case of `Conn.Rollback` during a loop, tests, planted faults, and docs.
**Interpretation:** write the map of every call of core, engine, driver, and the `database/sql` paths after a failure stop, committed before any code.
**Inferred intent:** one rule that is easy to reason about, with no path through `database/sql` that hides the stop.

### What I did

Read `database/sql` of Go 1.27.4 for each path: `Rows.close` takes the driver's close error for `Err` when `Next` gave `io.EOF` (`lasterrOrErrLocked`), so a stop that only the close meets still shows in `Rows.Err`; `Row.Scan` returns the close's error after a scanned row; `Stmt.Close` of a statement of `DB.Prepare` goes through `removeDep` and `finalClose`, which return nil, and closes the driver's statements later through `noteUnusedDriverStatement`, dropping the error; a statement of `Conn.PrepareContext` or `Tx.Prepare` returns `driverStmt.Close`'s error. Wrote the section "The calls after a stop, strict reading (2026-12-01)" in `/docs/todo/storage-core-tests.md`, replaced the engine and driver decisions of the section before it with a pointer, and removed the open item of `Conn.Rollback` during a loop, which this work fixes.

### Why

The brief asked for the map first, so that the change is checked against it.

### What worked

The core needs no change: `ReadTx.Close` and `Tx.Rollback` already return the stop, and `Reader.Close` and `DB.Close` are already quiet.

### What didn't work

Nothing failed in this step.

### What I learned

The driver promises that the rows of a RETURNING outside a transaction come "without an error from then on", and `ErrOutcomeUnknown`'s doc says it is the one error of a statement that does not mean "not committed". A strict close of those rows would make `QueryRow("insert ... returning ...").Scan` report a committed insert as failed.

### What was tricky

Deciding what "closing rows returns the stop" means for rows that ended before the stop. I chose by state (`Rows.Close` returns the stop whenever the instance has stopped for a failure), which is the literal reading of "every later call", over by end (only when its own end meets the stop).

### What warrants review

The decision that the rows of a committed statement (RETURNING outside a transaction, and the empty rows of a statement that is no query) stay quiet: it deviates from the literal rule, and the spec is silent. A proposed sentence is in the todo file.

### Future work

None from this step.

## Step 2: the code, the tests, and the planted faults

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** (same brief as step 1) "Change the code. Check what `database/sql` does with the errors ... Tests: change the tests that pin the lenient behaviour ... Prove each change with a planted fault, one at a time, removed afterwards".
**Interpretation:** make the engine and the driver follow the table, fix the engine's open case of an end left to rows, and show each change with a test that a planted fault breaks.
**Inferred intent:** no call but the close of a connection or of the database succeeds after a failure stop, and no path through `database/sql` hides the stop.

### What I did

- `/internal/engine/storage.go`: the interface `database` has `stopped()`, `core.DB.Err` for the core; the fakes `memory` and `fake` have it too (`fake.stop`).
- `/internal/engine/engine.go`: `Engine.failed` is the stop unless it matches `core.ErrClosed`. `Rows.stopped` is `failed`, but nil for free rows (RETURNING outside a transaction). `Rows.read` ends with `first(r.end(stop), stop)`, so the end of every loop, in a transaction too, gives the stop, and the query event records it. `Rows.Close` returns `endErr`, else `first(r.end(stop), stop)`, and `r.stopped()` during a loop. `Conn.nothingToWrite` returns `rt.end(ctx)`. `quiet` is left only in `Conn.Close`, now also over the close of the reader.
- `/internal/engine/tx.go`: `Conn.commit` and `Conn.rollback` return `c.e.failed()` where `leaveEnd` takes the end (was nil).
- `/conn.go`: `prepared.Close` returns the stop unless the database was closed. `/rows.go`: doc of `rows.Close` and `noRows`.
- Docs: `/s4ql.go` package doc, `/errors.go` `ErrStopped`, `/internal/engine/README.md` (three bullets, one of which said that a read-only transaction's commit returns nil after a stop, stale since #266), `/internal/core/README.md` and `Reader.Close`'s doc comment in `/internal/core/read.go` (comment only).
- Tests: engine `TestEngine_write` (the statement that does nothing gives the stop), `TestEngine_query` (a loop read to its end and an empty one end with the stop; new subtest for `Close` by state, during a loop, after the end, and nil after a close of the database), `TestConn_stop` ("rows read" and "rows unread" now give the stop; new subtest with four connections whose loops over rows of a transaction are suspended with `iter.Pull2`: `Rollback` and the read-only `Commit` give the stop, the loop ends with `ErrTxDone`, `Rows.Close` gives the stop, a loop of a read-only transaction ends with the stop, and each connection closes with nil). Root `TestTx_instance` (early `Rows.Close`, `Rows.Err` after a loop, `Ping`, a statement of a `sql.Conn` gives the stop, a statement of the `sql.DB` and `sql.Conn.Close` return nil) and `TestClose` (a statement of a connection and the connection close with nil after `DB.Close`).

### Why

The strict reading in the spec, and the brief's rule that one query must not succeed or fail by whether it is read with `QueryRow` or a loop.

### What worked

Planted faults, each removed afterwards by copying back the file:
- `quiet` back in `Rows.read`: engine `TestEngine_query` (`engine_internal_test.go:893`) and `TestConn_stop` (`tx_test.go:1210`, `:1291`). Root tests pass: through `database/sql` the state-based `Rows.Close` gives the stop all the same, from the close that `database/sql` makes at `io.EOF`.
- `quiet` back in `nothingToWrite`: `TestEngine_write` (`engine_internal_test.go:606`).
- `Rows.Close` quiet on all three paths: `TestEngine_query` (`:920`), `TestConn_stop` (`:1211`, `:1285`), root `TestTx_instance` (`tx_test.go:801`). Quiet on its last path alone: the two engine tests only.
- `prepared.Close` always nil: root `TestTx_instance` (`tx_test.go:814`).
- `Conn.Close` without `quiet` on its roll back: `TestConn_stop` (`tx_test.go:1220`, `:1319`).
- `connector.Close` returning a failure stop: root `TestStop` (`conn_test.go:4301`, `:4332`) and `TestTx_instance`.
- `Conn.rollback` returning nil where the end is left to rows: `TestConn_stop` (`tx_test.go:1276`).

Runs: `make lint`; `go test -count=1 ./internal/engine/` (227 s, with its `TestSimulation`) and `go test -short -count=1 .`; the changed tests with `-count=30`, plain and under `-race`; `go test -tags s4ql_browser ./internal/simulator/...`.

### What didn't work

My new engine subtest first hung: it began two write transactions on two connections (`hold((*engine.Conn).Begin)` twice), and the second `Begin` waits for the place of the writer without an end. Killed it, and made the fourth a read-only transaction. Then `readToEnd.c.Close` failed with `a call uses the reader`: after `next()` gave the last error, the pulled iterator was still suspended in `yield`, so the loop counted as running; one more `next()` that returns false ends it.

### What I learned

`Rows.Err` of `database/sql` gives the error of the driver's close when `Next` gave `io.EOF`, so a stop that only the close of the rows sees still reaches the application. `Stmt.Close` of a statement of `DB.Prepare` never returns the driver's error.

### What was tricky

The worktree guard refuses shell loops that contain git commands, so the planted faults were restored by copying back saved files.

### What warrants review

That `Rows.Close` gives the stop by state, also for rows that ended before the stop; and the quiet rows of a committed statement.

### Future work

`Stmt.Close` of `DB.Prepare` cannot give the stop: recorded as open in `/docs/todo/storage-core-tests.md`.

## Step 3: self-review and its fixes

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** (same brief) "Self-review with the `fabrik:code-review` skill before the pull request."
**Interpretation:** two competing reviewers over `origin/main...HEAD`, then fix what they agree on and what is serious.
**Inferred intent:** catch what I missed before the lead reads the branch.

### What I did

Two reviewers (fable) found nothing serious. Both found, and I fixed:
- A statement of IF NOT EXISTS or IF EXISTS that does nothing in its own write transaction (when `nothingToWrite` could not tell, such as when its read fails or another writer made the table meanwhile) returned nil, and its deferred roll back dropped the stop. It now ends the transaction itself and returns `first(tx.rollback(ctx), e.failed())`. `nothingToWrite` returns `first(rt.end(ctx), c.e.failed())`, so it does not rely on an unstated contract of `readTx.end`. New subtest of `TestEngine_write`.
- No test of the RETURNING exception: new subtest of `TestEngine_query` (outside a transaction the rows come and close without the stop; in a transaction the loop and `Close` give it).
- No test of `quiet` over the close of the reader in `Conn.Close`: new subtest of `TestConn`.
- `Conn.Rollback`'s doc said the loop gives the stop; it gives `ErrTxDone`, and `Rows.Close` the stop. Fixed. Also an engine test comment that looked outward to `database/sql`, the root test comment on where `Rows.Err` gets the stop, `Conn.Close`'s overclaim, the package doc on statements of a `Tx` (only before its end; `Tx.Stmt` never), and comment lines left unwrapped.
- Recorded in the table: `Conn.Commit` of a write transaction left to rows gives `ErrRowsOpen` without the cause; `Prepare` and `Connect` succeed after a stop. Recorded as open: the uneven query events, the close of a statement after a committed `Exec`, and the four copies of "stopped and not closed".

Planted faults for the fixes, each removed: `r.free ||` dropped from `Rows.stopped` fails `TestEngine_query` (`engine_internal_test.go:978`); the old `_ = tx.rollback(ctx)` in the branch that does nothing fails `TestEngine_write` (`:623`); `Conn.Close` without `quiet` over the reader's close fails `TestConn` (`:1184`).

### Why

The first finding was a path where the strict rule did not hold; the others were test gaps and docs that said something false.

### What worked

The two reviewers agreed on almost every finding, which made the triage short.

### What didn't work

My first loop of planted faults split each pair at `|`, and the pair `if r.free || r.report == nil {` broke on its `||`, so that fault planted a build error (`FAIL maragu.dev/s4ql/internal/engine [build failed]`). I ran it again by hand.

### What I learned

`sql.Conn.Close` returns nil whatever the driver's close gives, so the root assertions on it pin `database/sql`, not the driver; the engine tests pin the driver's quiet close.

### What was tricky

Nothing beyond the above.

### What warrants review

The change in the write path of a statement that does nothing: it now returns the error of its roll back, which was dropped before.

### Future work

The open items in `/docs/todo/storage-core-tests.md`.
