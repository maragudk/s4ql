# Diary: Stop the instance when a rollback leaves the cache's transaction open

Pull request #346, merge commit c47069e7, branch commits 87b0074a and 5bae2ce2. `replay` ignored the error of its rollback. If the rollback could not run at all, as when SQLite cannot prepare it, the transaction of the replay stayed open, every later `begin immediate` failed with "cannot start a transaction within a transaction", the catch-up tried again forever, and the instance kept renewing its lease without serving. Markus decided on 2026-12-18 that such an instance stops with an error, so that another instance can take the lease. The fix is in `/internal/core`. No binding, format, SQL, public API, or spec change.

## Step 1: Ask SQLite whether the transaction is still open

**Author:** rollback-stop

### Prompt Context

**Verbatim prompt:** "After the rollback of a replay, the connection is known to be outside a transaction, or the instance stops with `ErrLocal` and a message that names the rollback. Decide how to know it (SQLite's autocommit state of the connection is the direct answer, if the binding gives it or can be made to), and do not stop where the transaction has ended, whatever the rollback returned."

**Interpretation:** After a failed rollback, check the connection's autocommit state; stop with `ErrLocal` only if the transaction is still open. Apply the same check to the other rollbacks of the core.

**Inferred intent:** An instance must never sit on an open transaction, renewing its lease without serving.

### What I did

After a failed rollback, `conn.rollback` in `/internal/core/cache.go` now checks the binding's existing `Autocommit`. If SQLite ended the transaction, replay keeps the original error. Otherwise the rollback error wraps a new `errRollbackOpen` (in `/internal/core/errors.go`) and SQLite's error, and `DB.cacheError` stops the instance with `ErrLocal`. Replay includes the earlier error as text only, so a failed download, name mismatch, or lease loss cannot trigger a retry or override the local stop. Existing telemetry logs one `local_failure` stop on the failed catch-up span.

The same check covers cleanup after `Begin`, a caller's rollback, commit cleanup, a writer ended on lease loss, retrying a read snapshot, and closing a read. Reader cleanup avoids a second rollback after a failure. Cache setup failures still fail `Open` and close the connection, and a cache commit failure after the swap already stops with `ErrLocal` while acknowledging the commit. `ROLLBACK TO` keeps the outer transaction open by design.

For tests, I substituted the incomplete statement `rollback to` on a single connection: SQLite fails during preparation with `sqlite: incomplete input (code 1)` and cannot end an open transaction. That needs no out-of-memory injection, no global settings, and no real-time waits. The replay test breaks a download after one acknowledged commit has been replayed, then checks the stop, the absence of a retry, the telemetry, the release, a spare taking over before the failed instance closes, and recovery of all three acknowledged commits on the same cache. Further cases cover a caller's rollback, an idle writer ended on lease loss, and a reader with and without an open transaction. I added the planted bug `ignoreRollbackOpen` in `/internal/core/bugs.go`, which restores replay's old mistake. I replaced the open item in `/docs/todo/storage-core-tests.md` and updated `/internal/core/README.md`.

### Why

A successful ROLLBACK ends the transaction. When it fails, only SQLite knows whether the transaction survived, and the autocommit state is the direct answer.

### What worked

- The test fails as intended on the old behavior. `go test -count=1 -run '^(TestReplay|TestTx_Rollback|TestReadTx_Close)$/should_stop_when_the_rollback' ./internal/core/` (12.254 s): replay got `context deadline exceeded`, the read end got nil, the writer got only `sqlite: incomplete input (code 1)`. It passed after the fix (1.965 s).
- With `o.Plant("ignoreRollbackOpen")` temporarily added to the replay test, `go test -count=1 -run '^TestReplay$/should_stop_when_the_rollback' ./internal/core/` failed in 1.719 s: expected "the instance has stopped", got "context deadline exceeded". I removed the activation.
- `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/should_find_a_replay_that_ignores' -timeout 150m -v ./internal/core/` found the planted bug through the liveness check "no instance serves". The report's count for the first version was 4 of 34 seeds at the default size (control 0/10, clean 0/14), and 6m01.04s for the 1,000-seed run.
- `go test -race -count=50 -run '^(TestReplay|TestTx_Rollback|TestReadTx_Close)$/should_stop_when_the_rollback' ./internal/core/` passed (83.49 s). `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$' -timeout 150m ./internal/core/` passed (15m19.44s). `go test -count=1 -timeout 30m $(go list ./... | grep -Ev '^maragu.dev/s4ql(/internal/store/(s3store|s3test))?$')` passed (9m56.42s); `go test -count=1 -timeout 30m -short . ./internal/store/s3store ./internal/store/s3test` passed (8.894 s) because the worktree has no bucket credentials.
- `go build ./...` 4.407 s, `go vet ./...` 85.34 s, `make lint` 29.034 s, `make check-browser` 4.384 s, all passed. The SQLite binding is untouched, so ASAN did not apply.

### What didn't work

- The first run hit the sandbox's Go cache restriction: `operation not permitted` (0.029 s). I reran with escalated permissions.
- `go test -count=1 -run '^TestTx_Commit$/should_report_the_rollback_error' ./internal/core/` first failed to compile because of an assertion typo, in 0.268 s: `in call to is.NotNil, type error of err does not match *T (cannot infer T)`. After fixing it, it failed as expected before the empty-commit fix in 2.287 s: `Not true`, got `<nil>`.
- The native OpenAI reviewer's code-mode host could not launch (`host executable was not found`), so it reviewed the inherited diff and source excerpts. Gemini could not use `git grep` because it did not find the linked git directory, and read the diff and source directly.

### What I learned

A rollback that returns a "no transaction" error is harmless and a rollback that leaves the transaction open is not. Telling them apart takes SQLite's autocommit state, not the error. The self-review panel (Claude `claude-opus-5-5` via `claude --model opus`, 2m14.53s; Gemini via `agy`, 8m54.12s; OpenAI gpt-6.3-astra via a native sub-agent) agreed that a stop should propagate when `Begin` or read cleanup fails, and that the rollback sentinel should be pinned in addition to the message (fixed, with a reader case that forces the same preparation error when SQLite is already out of the transaction). OpenAI noticed a second rollback attempt on the read snapshot retry path (cleanup now tracks whether a rollback is still needed). Gemini flagged a lost empty-commit error; I reproduced it with `LoseCacheTx`, fixed it, and added the regression, and the injection now applies to one attempt only.

### What was tricky

The wording of the brief. "Do not stop where the transaction has ended, whatever the rollback returned" was read, fairly, as covering every error, and the first version of this step used a `conn.discard` that dropped every rollback error unless the transaction stayed open. That went too far, as Step 2 records. The commit's reuse of the primary outcome also needed care: a failed commit keeps its own result, including an unknown one.

### What warrants review

- `conn.rollback` in `/internal/core/cache.go` and its callers in `/internal/core/replay.go`, `/internal/core/tx.go`, `/internal/core/read.go`, and `/internal/core/core.go`.
- The new tests in `/internal/core/replay_test.go`, `/internal/core/tx_test.go`, `/internal/core/read_test.go`, and `/internal/core/lease_test.go`, and the planted bug in `/internal/core/bugs.go`, `/internal/core/workloads_test.go`, and `/internal/core/simulation_test.go`.
- Validate with the commands above, especially the planted-bug run at 1,000 seeds.

### Future work

None implied beyond the gaps recorded in Step 2.

## Step 2: Keep the stop for a local error of a rollback

**Author:** rollback-stop

### Prompt Context

**Verbatim prompt:** "Good work. One thing goes back, and it is my brief's fault: "do not stop where the transaction has ended, whatever the rollback returned" was meant for the errors that say there is nothing to roll back, and you read it, fairly, as every error."

**Interpretation:** Restore the stop on every path where `main` stopped the instance for a local error of a rollback, with the new stop for an open transaction on top. Say for each call site whether its behaviour per kind of error matches `main`.

**Inferred intent:** The new rule adds a stop and must not remove an existing one.

### What I did

Before this branch, `Tx.rollback`, `Tx.endForLease`, and `ReadTx.end` passed the rollback's error through `DB.cacheError`, so an error that `classify` calls local (an I/O error, a full disk, a corrupt file) stopped the instance with `ErrLocal`, also where SQLite had ended the transaction; `ReadTx.end` dropped only `kindOther`. The first version dropped every error unless the transaction stayed open. I removed `conn.discard` and restored `DB.cacheError` on write rollback, on ending a writer after lease loss, and on retrying a read snapshot. The end of a read keeps busy and local errors and ignores `kindOther` only if the transaction ended. Replay is unchanged by the correction. The rule is now the old one plus the new one:

- a rollback that leaves the transaction open stops the instance (new);
- a rollback whose error is local stops the instance, as before, on every path that stopped for it on `main`;
- an error that only says the transaction is gone stops nothing, as before;
- replay keeps what `main` did for its own rollback.

The report's table of call sites against `main` (f8b52703), by what the rollback returned:

| Call site | Local | Busy | Other, including no active transaction | Still open |
|---|---|---|---|---|
| `replay`, with or without the wrapper | Original | Original | Original | Stop with ErrLocal, original as text |
| `DB.Begin`, position or serving check | Original | Original | Original | Stop before releasing the writer |
| `Tx.rollback`, including empty commit and commit cleanup | Stop | ErrBusy | Return raw error | Stop |
| `Tx.endForLease` | Stop | ErrBusy in event | Error in event | Stop |
| `Reader.Read`, snapshot retry | Stop | ErrBusy | Return raw error | Stop, no second rollback |
| `ReadTx.end`, including both close paths and failed Read cleanup | Stop | ErrBusy | Ignore | Stop |
| `conn.setUp` and `conn.wal` | Fail open | Fail open | Fail open | Fail open, close connection |
| After a failed cache commit following the swap | Already stopping | Already stopping | Already stopping | Already stopping, acknowledge commit |

The first three data columns match `main`. "Original" means the triggering error decides as on `main`. The existing pre-checks in `Tx.Rollback` and `Tx.endForLease` still detect a transaction lost before the rollback as `errTxEnded`.

### Why

The brief's sentence was meant for errors that say there is nothing to roll back. Two of the first version's reviewers had also said that it took a stop away.

### What worked

- `go test -count=1 -v -run '^TestRollbackStopProbe$|^TestVFS$/should_meet_no_operation_that_can_fail_in_the_rollback' ./internal/core/ ./internal/sqlite/faultvfs/` passed (8.780 s) with a temporary probe (removed afterwards).
- `go test -race -count=50 -run '^(TestReplay|TestTx_Rollback|TestReadTx_Close|TestTx_Commit|TestLease_openTx)$/should_(stop_when_the_rollback|ignore_a_rollback|report_the_rollback_error)' ./internal/core/` passed, 32.066 s.
- `go test -count=1 -timeout 30m ./internal/core/` passed (3m58.06s).
- `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$' -timeout 150m ./internal/core/` passed (18m17.24s).
- `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/should_find_a_replay_that_ignores' -timeout 150m -v ./internal/core/` passed (9m27.40s). Seed 11 reproduced twice. 209 of 1,000 seeds caught the planted bug with "no instance serves"; 0 of 1,000 control seeds and 0 of 1,000 unplanted seeds found a violation.
- `go vet ./internal/core/` 0.952 s, `golangci-lint run ./internal/core/` zero issues (3.575 s), `make check-browser` 16.261 s, `gofmt -l` no files, `git diff --check` clean.
- One reviewer of another family, `claude --model opus` (claude-opus-5-5, 1m35.02s), read the correction and the full branch diff, verified the call sites against `main`, found no serious issues, and confirmed the VFS limitation. I corrected the read-end comment and the overstated mutation coverage.

### What didn't work

I could not make a local error come back from a rollback after the transaction ended. In a temporary `TestRollbackStopProbe` I armed the fault VFS on all files at the end of a read, a caller's write, and an idle write ended for lease loss. Each ran once with every operation failing, once with only reads failing, and once with every operation except reads failing. Both writes used a small page cache, a delete, and a new table with 2,000 rows. The reader met zero faults. Each writer met one failure with all operations or reads armed, and zero with only non-reads armed. Rollback always returned nil, the lease event reported `rolled_back`, and no instance stopped. The pinned `sqlite3.c` at OP_AutoCommit calls `sqlite3RollbackAll`, which discards the result of `sqlite3BtreeRollback`. The existing `TestVFS` also confirms that the read path has no fallible operation. I removed the probe and did not add a fabricated error or a global memory fault.

### What I learned

SQLite swallows file errors during a rollback, so a local error from a rollback that ended the transaction is unreachable by an honest fault.

### What was tricky

Keeping the three behaviours apart per call site: a stop for a local error, a stop for an open transaction, and no stop for "no transaction". The table above was the way to check them against `main`.

### What warrants review

The restored `DB.cacheError` calls in `/internal/core/tx.go` and `/internal/core/read.go`, and the table above against `main` (f8b52703). Validate with the commands in this step.

### Future work

- Unreached by any test: a local error from a rollback after the transaction has ended, on `Tx.rollback`, `Tx.endForLease`, and `ReadTx.end`. The code path is kept as `main` had it and the mutation gap is documented.
- Reviewer observations left as they are: no dedicated preparation-failure test inside `Begin` or the `Reader.Read` setup, and the original position error is superseded if its cleanup fails.
