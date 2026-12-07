# Review of PR #264, `core-disk-planted-bugs` (2026-12-01)

Reviewed at `origin/core-disk-planted-bugs` (6acc2f0f). CI on the PR is green, all jobs.

## Must fix before the merge

Only one, and it is small. I found no fault in the production code, the excuses, or the new checks that needs fixing first.

1. **In the browser build, three planted bugs pass without checking anything.** This is in `TestSimulation_plantedBugs` (`internal/core/workloads_test.go`), at `if bug.smallCache && !pageCachePragma { t.Logf("NOT CHECKED ..."); return }`. To reproduce: `make test-browser BROWSERPKGS=./internal/core BROWSERFLAGS="-count=1 -v -run '^TestSimulation_plantedBugs\$\$/(local_failure_in_replay|in_a_statement_that_fails|scan_of_a_write_transaction)'"` (3.5 s). All three subtests print "NOT CHECKED" and report `--- PASS` after 0.00 s. A subtest that returns early and passes looks exactly like a test that ran and passed, and AGENTS.md forbids that ("a test that cannot run fails. It does not skip"). The cleaner choice is to leave these bugs out of the list in that build, so that the subtests do not exist there. The repo already handles canaries that mean nothing in the browser this way (`BROWSERSKIP` in the Makefile). Fix: `if bug.smallCache && !pageCachePragma { continue }` before `t.Run`, or put the three entries in a slice in `cgo_test.go` and append it to the list. A related detail in the same build: `run.start` writes "has a small page cache" to the trace even when `pageCachePragma` is false, so the browser's run of `TestSimulation` meets the minimum "nodes with a small page cache" (5) for nodes that have no small cache. Write a different line when the PRAGMA is missing.

   Why two of the three need the small page cache at all:
   - `scanEndsAtError`: the writer's connection keeps SQLite's default 2 MB page cache warm, so a scan in a write transaction almost never reads from the file.
   - `localAsBroken`: with the default cache, a read fails inside replay almost only during a catch-up after a reopen, when the cache is cold. The bug's own comment counts 4 of the first 194 seeds, which is at the edge of CI's cap of 200.
   - `writeFailsTxOnly`: with the default cache, a statement never writes.

## Acceptable for now

### Q1. The production code is unchanged when no bug is planted

- `classify` is now `bugs{}.classify(err)`. With `fullNotLocal` off, SQLITE_FULL gives `kindLocal` as before, and every other case is the same.
- `cacheError` uses `d.bugs.classify` only in the case that decides on a local failure. The busy case still calls plain `classify`.
- `replay`: `kind := bugs.classify(err)` equals `classify(err)` when no bug is planted. The rest of the condition is the same.
- `readScan` and `leaseLoop`: each has one new branch behind a boolean.
- `Tx.fail`: also one branch.
- No planted branch can run in a production build. `bugs` is the unexported field of `Options`, set only through `plantable` in `export_test.go`, the same mechanism as `ignoreCheckpointError` and `cacheFirst`.
- Nit: `Tx.fail` calls `errors.AsType[*sqlite.Error](err)` before it tests `tx.d.bugs.writeFailsTxOnly`. This runs only on the error path and changes no behaviour, but the comment in `bugs.go` promises "each behind a test of one boolean". Test the boolean first.

### Q2. The three excuses

**(1) Seed 750 of `disk`: the restart holds the next commit.** Confirmed.
- Replaying with the excuse taken out (`case (at != crashedAt || …)`, then `go test -count=1 -run '^TestSimulation$' ./internal/core/ -replay 750 -workload disk -v`) gives: `VIOLATION: the cache of b2 is at 42fdd14b after the restart, and was at 3babe88e at the crash`.
- The trace, in order:
  - the swap of b/caller-3 is applied;
  - the commit of the cache after the swap fails with 1034 (`SQLITE_IOERR_FSYNC`);
  - the instance stops;
  - `Commit` returns nil, which is correct because the swap succeeded;
  - the lease task releases the lease;
  - the crash comes 0.1 s later.
- In the pinned SQLite, `walFrames` (`sqlite3.c` about line 71166) writes every frame, the commit frame included, and then calls `sqlite3OsSync`. When the sync fails it returns before `walIndexAppend` and before it updates `hdr.mxFrame`. The live connections, and `cacheDump` through the existing shm, therefore do not see the commit. The copy has no shm, so the recovery there reads the WAL file and finds a valid commit frame.
- The excuse is narrow enough. `unsynced` requires all of:
  - the armed kind is a sync, and it fired during this open;
  - the crashed instance has stopped;
  - `ok` (`model.at(at)`), meaning the position is in the chain from the current manifest's head;
  - `commit == crashedCommit+1`.
- After that, the check `show(state) != want.text()` still holds the cache's rows to the log at that commit. So the restart can be at most one commit ahead, and only at a commit of the log with the log's rows. It cannot hide a cache that is ahead of S3.
- The one theoretical gap: `model.at` reads the manifest at check time, not at the crash. A bug that writes the cache while its swap is still in flight, and whose swap lands after the crash, would pass. The correct core writes the cache only after the swap's answer, and under `cacheFirst` a failed sync stops the instance before the swap is sent. Optional hardening: note the number of the log's head before the restart and require `commit <= head at crash`.
- The excuse does not check which sync failed (the WAL's in a commit, or a checkpoint's). The check on the log above makes that unnecessary.

**(2) Seeds 118 and 200: a read swallowed inside `Tx.Commit`.** Confirmed.
- With the call `swallowed(faults)` after `Commit` removed:
  - seed 118 (`-bug scanEndsAtError`) gives `the cache of a2 failed 2 reads, and the instance did not stop for it`. The trace shows an empty commit, a table created and dropped, that rolls the cache back. The disk fault fires inside that rollback.
  - seed 200 (`-bug localAsBroken`) gives `the cache of a failed 1 writes, and the instance did not stop for it: <nil>`. The commit has an unknown outcome after request 43 is lost, and its context runs out at 1m7.485. The disk task's poll at 1m7.252 had not seen the failure yet, so the read failed inside the commit's rollback and not in caller-2's read at 1m5.8. The close names "writes" because a write was armed afterwards.
- In SQLite, `sqlite3RollbackAll` (`sqlite3.c:189867`) is `void` and drops the result of `sqlite3BtreeRollback`. The failed read comes from `readDbPage` in `pagerUndoCallback`, by way of `pagerRollbackWal`.
- I built the case the builder names: `scanEndsAtError` changed to readers only (`!ok`), so that a failed scan of a `ReadTx` ends its rows and stops nothing. I ran it on `S4QL_SIM_SEEDS=200`, with the symptoms widened. The result was 90 of 200 seeds both with and without the commit excuse, with identical lists of seeds. The excuse hid the planted fault in **0 of 200 seeds**. 75 of those seeds catch it by the content check of the read ("a read saw at commit"), and the close's count catches the rest.
- How the window could be narrowed: only `ReadTx` reads the cache while a commit holds the writer. The lease task's catch-up and the checkpoints need the writer, and the excuse already requires that the instance did not stop. So the workload could count its own open readers per node and the reads it starts, and excuse a commit only if no reader of that node was open at any point in the window. That would remove the gap without hooks in the core. It is worth doing, but it is not a blocker at a measured 0 of 200.

**(3) Seed 32: the next `Begin` stops for the swallowed read.** Confirmed with the excuses in place.
- The trace: an empty commit (a scan only) swallows the read at 18.037. The next `Begin` on the writer then fails with 266 and stops the instance, with no new fault in between.
- Subtracting `node.swallowed` only in `run.close` and in the broken-log check does not hide a real failure that stops nothing:
  - a later failed read that is ignored still leaves `failed = faults - atOpen - swallowed = 1` with `d.Err() == nil`, and the close reports it;
  - `run.stopped` still counts swallowed reads, so the stop of seed 32 is explained as "read" and not as an unexplained stop.
- The only way such a failure escapes is the window of (2): a failure in another task gets added to `swallowed`.

### Q3. Every planted bug is found by its own symptom

- `go test -count=1 -run '^TestSimulation_plantedBugs$' ./internal/core/`: PASS in 36 s, 31 subtests. `-short`: PASS in 32 s, with the same seeds. No bug's control or run without the bug found anything.
- At the default size:

  | Bug | Seeds that found it |
  |---|---|
  | `noReleaseAfterStop` | 4 of 4 |
  | `fullNotLocal` | 4 of 5 |
  | `writeFailsTxOnly` | 4 of 23 |
  | `scanEndsAtError` | 4 of 90 |
  | `localAsBroken` | 4 of 91 |

  The diary's numbers from step 2 (41 and 47) are older. At the 1,000-seed rates (5 to 7 percent), a change that only shifts traces has about a 1 percent chance of leaving `scanEndsAtError` short of 4 seeds in CI's 200.
- How specific each symptom is:
  - `wentOn` puts the armed kind in its message, so `writeFailsTxOnly` ("after a failed write:") and `fullNotLocal` ("after a failed full-disk write") cannot match each other.
  - "gave its rows without an error" (`scanEndsAtError`) and "did not try to release it" (`noReleaseAfterStop`) can only come from their own checks.
  - "stopped for a broken log after its disk failed" (`localAsBroken`) could also come from `fullNotLocal` through `replay`. That does no harm: each bug runs alone, and the close check of `fullNotLocal` also fires in such a seed.
  - `fullNotLocal` is found mostly by the close's message, which all missing stops share (4 of 4, against 3 for `wentOn`). Removing the full-disk path of `wentOn` alone would therefore go unnoticed. `writeFailsTxOnly` guards `wentOn` as a whole.

### Q4. The browser build

Confirmed by reading and by running; see the must-fix item. Note that the `-run` pattern in the brief (`/^(localAsBroken|…)$`) matches no subtest, because the subtests are named by their description and not by the bug, so it runs nothing and passes. I matched on parts of the names instead.

### Q5. The release check

- The minute is simulated time. The check runs only when `world` is `*sim.Scheduler`, and `n.host.WithTimeout` is `sim.Instance.WithTimeout`.
- A violation needs all three of: the lease task ended within the minute, no `lease/released/*` event in this open, and `d.Holder()`. I found no way for a correct instance to meet all three:
  - **A stop during `Close`:** no `stopped` call can run beside a `Close`. The supervisor and the restarter take `reopening` with a compare-and-swap, and the closes at the end run after the callers have ended.
  - **An instance that does not hold the lease:** `Holder()` is false.
  - **A store that does not answer:** the failed swap logs `released/failed`, which counts as a try.
  - **A store call that hangs:** the wait times out, which only writes a trace line.
- `releaseOnce` returns without an event only when `acquireManifest` fails, which happens only when its context is cancelled, or when `d.version == ""`. Outside `release` (line 871, in `Close`), `d.version` is cleared only together with `d.holder` (`lose`, `releaseFrom`).

### Q6. Determinism and floors

- `-run '^TestSimulation$/fills_up'`: 20 seeds, each run twice, 0 pairs differed, 20 distinct traces, PASS.
- The 20 seeds now reach "failed writes in a statement" 5 times (the comment says 2), with a minimum of 1. At the 200-seed rate (30 in 200) a change that only shifts traces has about a 5 percent chance of reaching 0. The minimum of "deletes of the key -0.0" was lowered to 1 and is reached exactly once, so it is the more fragile one, about 30 percent. Both follow the project's practice of minimums close to what is reached, raised or lowered with a recorded reason. They are acceptable.

### Q7. The nightly step

The step is right:
- `S4QL_SIM_SEEDS` is the variable that `seeds()` reads.
- `-run '^TestSimulation$'` matches only that test.
- `-timeout 150m` fits inside the job's 180 minutes, beside about 14 minutes of planted bugs.
- `if: !cancelled() && matrix.shard == 4` makes it run even after the planted-bug step fails.
- The job `simulation-core` is in the `needs` of `report`, so a failure opens or comments on the issue of the nightly run like the other jobs.

### Other nits

- In `diskReaches`, "nodes with a small page cache" sits between "lost requests" and "lost responses", out of order.
- The release check and its minute-long wait apply only to stops for the disk, which is enough for this bug.

## Planted faults and what caught each

| Fault | Where | Caught by |
|---|---|---|
| Restart excuse removed (seed 750, `disk`) | `workload.run`, `case !unsynced &&` | "the cache of b2 is at 42fdd14b after the restart, and was at 3babe88e at the crash" |
| Commit excuse removed (seeds 118, 200) | `run.write`, `swallowed(faults)` after `Commit` | close: "failed 2 reads / failed 1 writes, and the instance did not stop for it" |
| Commit excuse removed (seed 32) | same | nothing (the instance stops for the swallowed read itself), as expected |
| `scanEndsAtError` on `ReadTx` only, 200 seeds, with and without the commit excuse | `readScan` | 90 of 200 seeds in both runs: "a read saw at commit" 75, close's "did not stop for it" 88; the excuse hid 0 of 200 seeds |
| The PR's five bugs | as planted | each by its own symptom (Q3) |

Every temporary change was reverted, and the worktree is clean.

## What I did not look at

- The sixth bug, a lost transaction that is ignored, which is left open.
- Runs at 1,000 seeds: none. I relied on the builder's numbers for the nightly sizes.
- How the browser build behaves for `fullNotLocal`, `noReleaseAfterStop`, and the `disk` workload, beyond CI's green browser shards.
- Whether `localAsBroken` could be found in the browser without the small page cache, within 200 seeds.
- Whether `core.Open` runs replay. If it does, `run.reopen` accepting `ioFault` instead of `localFault` would let an open that fails with `ErrLogBroken` around an I/O error pass.
- The diary's prose, beyond the facts I checked.
