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
