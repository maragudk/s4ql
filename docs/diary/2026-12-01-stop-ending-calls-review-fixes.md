# Diary: fixes after the review of the ends of transactions after a stop

A small round of changes on pull request #266 (`stop-ending-calls`) after its independent review (`/Volumes/990/s4ql/stop-ending-calls-review-2026-12-01.md`): rows read to their end end quietly, a hand test for the order in `Tx.aborted`, two comments, and two open items.

## Step 1: quiet ends of complete reads, the order in Tx.aborted, comments, open items

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "You make a small round of changes on pull request #266 of `maragudk/s4ql` (branch `stop-ending-calls`) after an independent review. Do not merge the pull request." The brief named four changes: (1) a read that delivered every row ends quietly, in `Rows.read` and `Conn.nothingToWrite`, with planted faults; (2) a hand test in `TestLease_openTx` for the order in `Tx.aborted`, with the old order planted; (3) the comments of `ErrStopped` and `quiet`; (4) two open items in `docs/todo/storage-core-tests.md`.
**Interpretation:** apply the lead's decision C from the review, close the review's finding 1 with a hand test, fix the wording, and record the rest as open.
**Inferred intent:** one rule for reads that meet the stop only at their end, and every branch of the change guarded by at least one test.

### What I did

- `/internal/engine/engine.go`: `Rows.read` ends with `quiet(r.end(nil))`, and `Conn.nothingToWrite` returns `quiet(rt.end(ctx))`. Doc comments of `Rows.All`, `Rows.read`, `Rows.Close`, `nothingToWrite`, and `quiet` state the rule; `quiet`'s now says that it also hides a stop that the end itself caused (true: `ReadTx.end` passes a local failure of its rollback to `cacheError`, which stops the instance and returns the stop).
- Tests: engine `TestConn_stop` now expects no error from the loop (`is.NotError(t, last)`); new internal subtests in `TestEngine_write` (a statement of IF NOT EXISTS / IF EXISTS that does nothing succeeds when the end meets the stop, fails with another error of the end, and begins no write transaction) and `TestEngine_query` (a loop read to its end, and one over an empty result, end without an error when the end meets the stop). Root `TestTx_instance`: rows read to their end give `Err() == nil`, the next query gives the stop, and a `QueryRow` scanned after the stop gives the stop.
- `/internal/core/lease_test.go`: new subtest of `TestLease_openTx`: a scan suspended with `iter.Pull2`, the lease lost, the instance stopped by a failing read of an open `ReadTx` (faultvfs), then the scan's next row gives the stop with its cause and not `ErrTxLeaseLost`.
- Comments rewrapped: `ErrStopped` (`/errors.go`), `Tx` (`/internal/core/tx.go`), the package doc and `rows.Close` (`/s4ql.go`, `/rows.go`). Docs: `/internal/engine/README.md` (two bullets), `/s4ql.go`, and the engine and driver decisions plus a new "Open after the review" list in `/docs/todo/storage-core-tests.md`.

### Why

A read whose every row came from a valid snapshot before the stop is complete; failing it only because its end met the stop made the result depend on how the application read it.

### What worked

Planted faults, each removed afterwards by restoring a copy of the file:
- `quiet` removed from `Rows.read`: engine `TestEngine_query` (new subtest) and `TestConn_stop` (`tx_test.go:1209`), and root `TestTx_instance` (`tx_test.go:796`) fail.
- `quiet` removed from `nothingToWrite`: `TestEngine_write` (new subtest, `engine_internal_test.go:607`) fails.
- `Tx.aborted` with the lease mark checked before the stop: the new `TestLease_openTx` subtest fails at `lease_test.go:1270`: `Expected "the instance has stopped" ..., but got "no valid lease: the transaction was ended because the instance lost its lease: not_holder"`.

Checks: `make lint`; `go test -count=1 ./internal/core/... ./internal/engine/` and `go test -short -count=1 .`; `-race` for the core and the changed engine and root tests; the new and changed tests with `-count=30`, plain and under `-race`; `TestSimulation` of the core at default and `TestSimulation_plantedBugs` with `-short`; `make test-browser BROWSERPKGS=./internal/core/ BROWSERFLAGS="-short -count=1 -v -run ^TestLease_openTx$"`: all pass.

### What didn't work

My first root test expected `sql.ErrNoRows` from a `QueryRow` on an empty result scanned after the stop, and got `s4ql: the instance has stopped: local I/O failure: open a reader: sqlite: unable to open database file (code 14)`. The engine's scan starts only at the first `Next`, so the core's scan meets the stop at its start: an interrupted scan, which by the rule gives the stop. Through `database/sql` a stop cannot be placed between the scan's end and the read's end of a `QueryRow` without a race, so `sql.ErrNoRows` for that case is pinned on the engine (an empty loop that ends without an error, which the driver gives as `io.EOF`) and the root test pins the stop for a scan that starts after it.

### What I learned

`database/sql`'s `QueryRow` runs its scan lazily in `Row.Scan`, so "the answer was complete before the stop" never holds for it unless the stop races the scan.

### What was tricky

The worktree guard refuses compound git commands (`make lint ...; git add -A && git commit ...`); git had to run as plain single commands.

### What warrants review

Self-review: the `code-review` skill at low effort over `origin/stop-ending-calls..HEAD` reported no findings.

The new wording of the rule in `/s4ql.go` and `/internal/engine/README.md`, and that the `QueryRow` case is pinned at two levels as described above.

### Future work

The "disk with idlers" variant and the engine's `Conn.Rollback` during a loop, both recorded as open in `/docs/todo/storage-core-tests.md`.
