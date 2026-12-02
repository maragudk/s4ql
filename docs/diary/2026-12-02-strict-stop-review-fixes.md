# Diary: fixes after the review of the strict stop (#269)

A small round of changes on pull request #269 (branch `strict-stop`), after an independent review (`/Volumes/990/s4ql/strict-stop-review-2026-12-01.md`) and two decisions of Markus: the spec's new sentence "A statement that committed before the stop is still reported as committed, and the rows it returns are still given", and that preparing a statement and opening a connection fail after a failure stop.

## Step 1: merge main, tests of the exemption, strict Prepare and Connect, the principle pinned, the notes

**Author:** builder (strict-stop review fixes)

### Prompt Context

**Verbatim prompt:** You make a small round of changes on pull request #269 of `maragudk/s4ql` (branch `strict-stop`) after an independent review and a decision of the product owner. Do not merge the pull request. You never edit `docs/spec.md`. [...] 1. Must fix from the review: the exemption has no test through the driver. [...] 2. My decision: preparing a statement and opening a connection fail after a failure stop, with an error that matches `ErrStopped` and carries the cause, so that they are no exception to "every later call". [...] 3. Pin the rest of the principle where no test does [...] 4. Record in the table and as decided or open [...] 5. Low findings of another review, in the same todo file [...] 6. Doc comments, the package doc in `s4ql.go`, and `internal/engine/README.md` where they describe what changes here. Refresh the pull request's description so it says what ships.

**Interpretation:** six numbered changes on top of `origin/strict-stop` merged with `origin/main`, each driver/engine behaviour proven by a planted fault, pushed to `strict-stop` without merging the pull request.

**Inferred intent:** close the review's one real gap, make the strict rule hold for every call but the closes, and leave the notes saying exactly what ships and what is decided.

### What I did

- Merged `origin/main` into `strict-stop-fixes` (from `origin/strict-stop`). One conflict, in `/docs/todo/storage-core-tests.md`, in the list "Open after the review of the change on 2026-12-01": the branch had the item "A variant 'disk with idlers' ... is not built", which main has built since (#268), and main had three items of its own. I kept main's first two, dropped the branch's item (built), and dropped main's third ("The engine's `Conn.Rollback` during a loop over rows of the transaction returns nil after a stop"), which the strict stop replaces (it now gives the stop; the strict section's table says so). Merge commit `aef42932`.
- Point 1: a subtest of `TestTx_instance` in `/tx_test.go`: an insert with RETURNING through `db.QueryContext` before the stop gives its row, `Err` nil and `Close` nil after it; an insert with RETURNING in a `Tx` gives the stop from `Err` and from `Commit`; after a reopen the table holds 1 and 10, not 3.
- Point 2: `connector.failed` in `/conn.go` (nil before a stop and after a stop by `DB.Close`, else the public stop), used by `connector.Connect`, `conn.PrepareContext` (after the text check), and `prepared.Close`. `Prepare` now calls `PrepareContext`, so the context reaches the log. A subtest of `TestTx_instance` covers `Conn.PrepareContext`, a syntax error still answered as before, `Tx.PrepareContext`, `DB.PrepareContext`, then, after `db.SetMaxIdleConns(0)`, `DB.Conn`, `DB.PrepareContext`, the lazy re-prepare of a `DB` statement, and `DB.Ping`, each through `Connect`; none matches `driver.ErrBadConn`; `Conn.Close` and `DB.Close` stay nil. `TestClose` prepares on a held `sql.Conn` after `DB.Close` and succeeds. `TestStop` expected `DB.PrepareContext` to succeed after the stop and now expects the stop.
- Point 3: a field `stopAtCommit` on the engine's fake (`/internal/engine/operator_internal_test.go`), which a successful commit copies into `stop`. `TestEngine_write` "should report a statement whose commit got through before the stop as committed" checks `Conn.Exec`, the empty rows of an insert run through `Query` (Close nil), and `Conn.Commit` of a write transaction. The same function now also checks that a statement that does nothing gives the stop when its read transaction ends without an error (the review's fault 6). The close of a statement whose insert committed gives the stop: pinned in the subtest of point 2.
- Points 4 to 6: the strict section of `/docs/todo/storage-core-tests.md` (table rows, decisions, open items), the reworded sentence on the 2 seeds of `rollbackIgnoresStop`, two new open items on the idler; `/s4ql.go` package doc, `ErrStopped` in `/errors.go`, the doc of `Conn.Query` in `/internal/engine/engine.go`, `/internal/engine/README.md`.

### Why

The exemption existed only in the engine's tests, so two faults that break `QueryRow("insert ... returning").Scan` for a committed insert survived every root test. Markus decided that Prepare and Connect are no exception to "every later call".

### What worked

Planted faults, each removed afterwards, each caught by the named test:
- the exemption removed in the engine (`r.free` dropped from `Rows.stopped`): new RETURNING subtest, `tx_test.go:860` (`committed.Err()`).
- driver `rows.Close` returning `db.Err()` for every rows: same line.
- `Connect` without its check: new prepare subtest, at `db.Conn` after `SetMaxIdleConns(0)`.
- `PrepareContext` without its check: new prepare subtest, at `conn.PrepareContext`.
- `Conn.write` giving `first(commit, e.failed())`: `TestEngine_write` new subtest (Exec).
- `Conn.commit` giving `first(commit, c.e.failed())`: same subtest (Commit).
- `nothingToWrite` without `c.e.failed()` (review fault 6): `TestEngine_write`, the subtest of the end of the read transaction.

database/sql with a failing `Connect` (Go's `sql.go`, `DB.conn` and `openNewConnection`): it decrements `numOpen`, returns the error to the caller unchanged (no retry: only `driver.ErrBadConn` is retried), and the background opener hands the error to one waiting request and opens again only for further waiting requests, so it does not spin. `DB.Prepare` takes an idle connection if one exists, and calls the driver's `Prepare`; else it opens one through `Connect`; a `DB` statement prepares lazily on each further connection the same way. Either error reaches the caller of `Prepare` or of the statement.

### What didn't work

My first version of the RETURNING subtest began the write transaction before the insert outside it. The insert waits for the place of the writer, so `go test -short -count=1 -run 'TestTx_instance' .` hung past the 120 s tool timeout and I stopped it. Running the insert outside the transaction first fixed it.

The planted fault in `Conn.write` was first run in one shell line with `git checkout -q internal/engine/` as the restore, while the new engine test was still uncommitted; the permission classifier refused it ("Destructive or Unwanted Actions"), rightly, because the checkout would have discarded the test. I committed the test first and restored with `git restore <file>` per fault.

`make lint` failed once: `internal/engine/engine_internal_test.go:638:3: Error return value of rows.All is not checked (errcheck)` for `for range rows.All()`; fixed by ranging over `row, err`.

The engine fake's statements do not look at `stop`, so an assertion "the next Exec gives the stop" on the fake failed (`engine_internal_test.go:652: Not true`); I removed it, since the real core gives that and other tests cover it.

### What I learned

`database/sql` reuses idle connections first, so a test of `Connect` must empty the pool (`SetMaxIdleConns(0)` closes the idle ones at once) while the connections that a `sql.Conn` and a `Tx` hold stay open.

### What was tricky

Keeping the order "text check, then stop" in `PrepareContext`, so that "what the text alone decides is answered as before" stays true.

### What warrants review

- `/conn.go`: `connector.failed`, `Connect`, `PrepareContext`, `prepared.Close`.
- The merge resolution in `/docs/todo/storage-core-tests.md` (one item of main dropped as superseded).
- The new subtests of `TestTx_instance` and `TestEngine_write`.

### Future work

The two open items on the idler of "disk with idlers" (`KeysBy`, the minimum "transactions abandoned").

## Step 2: self-review and checks

**Author:** builder (strict-stop review fixes)

### Prompt Context

**Verbatim prompt:** (as step 1; the brief's "Checks before you push")
**Interpretation:** review the diff after the merge, then lint and tests.
**Inferred intent:** hand back a branch whose checks pass.

### What I did

Ran the `code-review` skill at low effort over `aef42932..HEAD`. It found no correctness bug in the code; its one assumption, that `publicError(nil)` is nil so that `Connect` and `Prepare` succeed before a stop, is shown by every root test passing. Then `make lint` (clean after the errcheck fix), `go test -count=1 ./internal/engine/` (161 s) and `go test -short -count=1 .` (5 s), both ok; the four new or changed root tests and `TestEngine_write` at `-count=30`, plain and under `-race`, all ok; `GOOS=js GOARCH=wasm go build -tags s4ql_browser ./internal/simulator ./internal/simulator/engine` and `go test -count=1 -tags s4ql_browser ./internal/simulator/...`, ok. I did not touch the core, so its tests were not run.

### Why

The brief's checks before the push.

### What worked

Everything passed on the first run after the lint fix.

### What didn't work

Nothing in this step. One trap: `-run '^(A/b|C/d)'` does not work, because `go test` splits the pattern at each slash; I ran each subtest pattern on its own and counted the passes with `-v`.

### What I learned

See above on `-run` and slashes.

### What was tricky

Nothing beyond step 1.

### What warrants review

Nothing new beyond step 1.

### Future work

None from the review.
