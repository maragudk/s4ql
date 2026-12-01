# Diary: landing the disk faults of the core's simulation after review

Pull request #238 (branch `core-sim-io-faults`) adds the workload `disk` to the core's `TestSimulation` and fixes `Tx.Rollback` after SQLite has rolled back the transaction of the cache. An independent review (`/Volumes/990/s4ql/core-sim-io-faults-review-2026-12-01.md`) found nothing that blocks the merge and proposed one strengthening of a test. This step makes it, records what the review left open, and lands the pull request.

## Step 1: Read the swallowed rollback read through the writer, and record the review's open items

**Author:** builder (land-238)

### Prompt Context

**Verbatim prompt:** "In `internal/core/tx_test.go`, `TestTx_readFails` has a subtest that pins this behaviour of SQLite: a read that fails inside an explicit rollback of a WAL transaction is dropped by SQLite (`sqlite3RollbackAll` is void), and nothing wrong is read afterwards. It checks the result with `read(t, d)`, which reads through a reader, and readers have connections of their own. The connection whose pager went into its error state is the writer's, and the test never reads through it. After the rollback, also `Begin` a new write transaction and compare `Tables` and scans of the tables with their state before the transaction that was rolled back. Add a second variant in which `Rollback` is called from inside a running `Tx.Scan`."
**Interpretation:** extend the pinning subtest so that the connection whose pager failed is the one that reads afterwards, run it once with a plain rollback and once with a rollback from inside a scan, then record six open items of the review in `docs/todo/storage-core-tests.md` and merge #238.
**Inferred intent:** make sure the excuse that the simulation grants ("failed reads that a rollback swallowed") cannot hide a wrong read on the writer, before the excuse lands on `main`.

### What I did

Turned the subtest "should go on after a read of SQLite's rollback that fails ..." of `TestTx_readFails` in `/internal/core/tx_test.go` into a loop over `inScan` (false, true). In the scan variant the fault is armed inside the body of a loop over `tx.Scan(ctx, "t1")`, after the first row, and `tx.Rollback` is called there before the loop breaks. After the rollback both variants compare `read(t, d)` (a reader) and `dump(ctx, next)` of a new write transaction `next` (the writer connection, which covers `Tables`, `Indexes`, and a scan of each table) with the dump from before the rolled-back transaction, and check that exactly one read failed and that the instance did not stop.

Added an entry "Open after the review of the faults on 2026-12-01" under item 2 of "More kinds of disk failure in the simulation" in `/docs/todo/storage-core-tests.md`, with the six items of the brief, and moved the existing sentence about an unexcused read inside the rollback of `Tx.Commit` into the broader last item (`Tx.Commit`, `DB.Begin`, `Tx.endForLease`). The note on the pin now says it reads through both connections and covers a rollback inside a scan.

### Why

`DB.Reader` opens connections of its own, so the old check never touched the pager that went into `PAGER_ERROR`. The claim that SQLite discards the writer's page cache at the next transaction is what makes the excuse safe, and only a read through the writer tests it.

### What worked

Both variants passed at once, as the reviewer had found in a throwaway test: `go test -count=1 -run '^TestTx_readFails$' ./internal/core/` passed, and so did `go test -race -count=20 -run '^TestTx_readFails$' ./internal/core/` (68.8 s). In both variants exactly one read failed, so the rollback inside a scan still rereads page 1.

### What didn't work

CI's `browser-test (4)` failed the subtest in both variants with "tx_test.go:2758: the page cache is not small", as it had at the PR's earlier head 7290a1f0: the browser's build of SQLite lacks `pragma default_cache_size`, so the subtest now calls `shrinkPageCache` without asserting its result, and keeps the check that exactly one read failed, which holds in both builds without the small page cache.

### What I learned

The test helper `dump` takes any `reader` (`Tables`, `Indexes`, `Get`, `Scan`), which `*core.Tx` satisfies, so the state of a write transaction compares directly with `read(t, d)` through `show`. The nightly runs only `TestSimulation_plantedBugs` of the core, not `TestSimulation`, so the workload `disk` runs at CI's 20 seeds only.

### What was tricky

The scan variant must arm the fault after the first row is yielded. Armed before the loop, the first read of the scan itself would fail, and the test would check a failed scan instead of a swallowed rollback read.

### What warrants review

The subtest in `/internal/core/tx_test.go` (search for "in scan: "), and the new open items in `/docs/todo/storage-core-tests.md`, against the review file.

### Future work

The open items in `/docs/todo/storage-core-tests.md`: a smaller page cache on some nodes so that statements write, a direct check of the release of the lease after a stop, a rule for what `Tx.Rollback` and `ReadTx.Close` return after a stop, and the excuse for swallowed reads in the core's own rollbacks.
