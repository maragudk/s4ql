# Review of PR #238, `core-sim-io-faults`, 2026-12-01

Reviewer: independent review agent. Branch reviewed at 7290a1f0. Read-only towards the project. Every planted fault was taken out again, the worktree is clean, and the scratch directory is deleted.

## Must fix before the merge

Nothing. The fix is right, the excuse holds up against SQLite's source, and the workload catches every planted fault that it can reach.

## Should fix (cheap, not blocking)

1. **The pinned excuse subtest reads through the wrong connection.** `TestTx_readFails`, subtest "should go on after a read of SQLite's rollback that fails ...", in `internal/core/tx_test.go`. After the swallowed read it checks `read(t, d)`. That goes through a reader, and `DB.Reader` opens a connection of its own (`openConn`). The pager that went into `PAGER_ERROR` belongs to the writer connection `d.w`, and the test never reads through it. Fix: after the rollback, also `Begin` a new write transaction and compare `Tables` plus a scan of `t1` and `t2` with their state before. I ran exactly that in a throwaway test: a sweep of the failing read over the rollback (one read position fails, page 1), both as a plain `Tx.Rollback` and as a `Tx.Rollback` from inside a running `Tx.Scan` of `t1`. In both cases the writer connection read the right tables and rows afterwards, and so did a reader. So this only makes the pin stronger; nothing is broken.

## Acceptable for now

- **Q1, the fix in `Tx.Rollback`, is right in every state.**
  - The connection has left the cache's transaction: `Autocommit()` leads to `cacheError("rollback", errTxEnded)`, and `stop` returns the existing `d.stopped`, which wraps `ErrStopped` and the cause.
  - Lost lease: `useToEnd` fails first, so the result is nil, as before.
  - After a failed `Commit`, and when called twice: `ErrTxDone`, unchanged.
  - Closed connection: `useLocked` refuses it, so the result is nil and `Autocommit` is never called on a closed connection.
  - Can autocommit happen without an earlier stop? No. Only `SQLITE_IOERR`, `SQLITE_FULL`, `SQLITE_NOMEM` (all `kindLocal`) and `SQLITE_INTERRUPT` make `sqlite3VdbeHalt` roll back everything. Only scans use `StepContext`, and they go through `conn.harmless`. `Upsert`, `Insert` and `Delete` are not interruptible and go through `tx.fail`.
  - Taking the fix out fails the new subtest of `TestTx_readFails` with "no transaction is active (code 1)". The replay of seed 158 fails with `VIOLATION: rollback: sqlite: cannot rollback - no transaction is active`.
  - **CI's 20 seeds do not fail without the fix.** About 4 rollbacks per 200 seeds reach this branch, so only the unit subtest guards it in CI.
- **"Every later call carries the cause" now holds for `Tx.Rollback` only in the autocommit case.**
  - A `Tx.Rollback` on an instance that stopped for another reason while the cache transaction is intact returns nil.
  - So does `ReadTx.Close` after a stop. `ReadTx.end` drops the `kindOther` error "no transaction is active".
  - When a lease end crosses an I/O error, `Rollback` returns nil.
  - Statements and `Commit` carry the cause, through `tx.failed` or `refused(d.stopped)`.
  - None of this is a fault a caller can act on. Decide one rule for the ending calls (`Rollback`, `ReadTx.Close`) at some point. The engine's doc for `Conn.Rollback` already allows "the error of the roll back in the cache".
- **`Tx.endForLease` logging "no transaction is active"** (outcome `failed`, level warn) is only a misleading log line. An `Autocommit()` check there would remove it.
- **The rollback inside `Tx.Commit`** is unchanged and its error is ignored, which is correct: `Commit` returns `tx.failed`.
  - Belt and braces worth considering: `Commit` has no `Autocommit()` check before `spoolCommit`. If any path ever swallowed a step error after SQLite ended the transaction, a commit with changes would run `setPosition` in autocommit, so the cache would get ahead of S3.
  - No such path exists today. I checked the `_ =` sites; they are only `c.rest` resets.
  - My plant c2 (below) reached the no-changes branch and gave "commit: sqlite: cannot rollback - no transaction is active".
- **Q2, the excuse: the claim about SQLite is true** (pinned SQLite 3.54.1).
  - `sqlite3RollbackAll` is void and drops the result of `sqlite3BtreeRollback`.
  - In WAL mode, `pagerRollbackWal` calls `pagerUndoCallback` for the WAL frames and for the dirty list. That callback rereads, with `readDbPage`, only pages whose refcount is above 1. In practice that is page 1, held by `BtShared.pPage1`, as the comment in `sqlite3WalUndo` says. The sweep found exactly one failing position.
  - On a failed reread, `sqlite3PagerRollback` returns through `pager_error`, which sets `errCode`, `PAGER_ERROR` and the `getPageError` getter. From then on, every page fetch on that connection fails and none serves the stale page.
  - The `btreeGetPage(pBt, 1, ...)` in `sqlite3BtreeRollback` fails too. `btreeEndTransaction` then calls `unlockBtreeIfUnused`, then `releasePageOne`. When the refcount reaches 0, `pagerUnlockIfUnused` calls `pagerUnlockAndRollback` and then `pager_unlock`, which calls `pager_reset` because `errCode` is set. That discards the whole cache and clears the error.
  - Other connections are unaffected. `sqlite3WalUndo` restores the WAL-index header with `memcpy` before its loop and calls `walCleanupHash` whatever the loop returned.
  - The only remaining window: while another statement is still active on the same connection, `btreeEndTransaction` downgrades to `TRANS_READ` and keeps page 1. In that window `sqlite3BtreeGetMeta` reads `pPage1->aData` directly, so the schema cookie can be wrong. That can only lead to `SQLITE_SCHEMA` and a reprepare, whose page reads fail, or to a cursor whose page fetches fail. It is never wrong rows.
  - The core finalises its cached statements in `forget()` before `rollback`, and SQLite trips the scan's cursors (`SQLITE_ABORT_ROLLBACK`, 516). I observed 516 from a scan continued after such a rollback.
  - I could not build a wrong read, and the reasons are the functions above.
- **The excuse is as narrow as its reason.**
  - It applies only around the workload's own `tx.Rollback`, only for an armed `read`, only when the rollback gave no error, and only when the database is current and not stopped.
  - `Tx.Rollback` does not yield to other tasks.
  - An explicit SQL `ROLLBACK` can never report a read error, so the excuse cannot hide an error that the core saw.
  - Plants (c) and c2, a failed scan read reported as the end of the rows in a `ReadTx` and in a `Tx`, are both caught (table below).
  - Latent false alarm: a read that SQLite swallows in the core's own rollbacks (inside `Commit`, `Begin`, `endForLease`) is not excused. The builder records this. No seed has met it.
- **(b) is out of the workload's reach.**
  - With SQLite's 2 MB page cache, a statement never writes: 0 of about 550 write and full-disk failures in 200 seeds reached a statement. They land in the commit of the cache, the checkpoint and catch-up, which stop through their own paths.
  - So "a failed write in a statement does not stop" cannot be caught. Not a fault of the oracle.
  - If wanted: shrink the page cache of some nodes (as `TestTx_readFails` does with `default_cache_size = 1`) so that spills write inside statements. That is a note for the builder of the planted bugs.
- **(f), no release of the lease after a stop, is not checked by the simulation.**
  - At 20 seeds it was caught only by chance, by the floor "event lease/released/failed" (1 against 2). At 200 seeds it survives.
  - `TestDB_stop` ("... stop for good, release the lease once ...") catches it.
  - Outside the workload's direct claim, but a direct check would be cheap if wanted.
- **Q4, determinism.**
  - The 30 seconds are 30 calls of `n.host.Sleep(ctx, time.Second)` on the scheduler's host, inside `synctest`, so simulated time.
  - The free-running mode (`TestFree`) does not run the disk workload, so the atomic `faultsAtOpen` is only hygiene.
  - There is no map iteration: `ioFault` only indexes a map literal, and `spoolFaults` only does lookups.
  - Spool errors no longer carry paths. Each run of a pair uses its own temp dir, so a path in a trace would have shown as a differing pair. I reran the 20 seeds: same hash (`43fed489…`), 0 pairs differed.
- **Q5, floors.**
  - The seeds are fixed (0 to 19) and traces are deterministic, so 20 reruns would give identical counts. I ran it twice, with the same hash, instead of 20 times.
  - A floor can fail only when a code change moves the traces, never by chance on the same code.
  - Margins, from the means per 20 seeds at 200 seeds: failed reads 11.4, writes 13.7, full-disk writes 13.8, syncs 13.0, spool reads 10.4, spool writes 10.9. Stops and opens per kind are about the same.
  - Against floors of 3 to 4, a shift of seeds would fail with probability around 0.1 to 0.3% (Poisson).
  - Spool read's floor of 1 (the first 20 seeds give 5) only guards against the kind vanishing. That is still worth having.
  - None is so low that it guards nothing.
- **Q6.** `TestSimulation_plantedBugs` passes at the default size (60 s) and with `-short` (62 s): all 27 bugs are found, with 0 found without the bug or without what they need. `ignoreCheckpointError` is found by its own symptom: "4 of 7 seeds ... by symptom: syncs, and the instance did not stop for it 4".
- The driver tests that use `faultvfs` (`TestConn_Raw`, `TestOpen_sync`, `TestOptions_Logger`, `TestStop`, `TestTx_instance` in the root package) pass with the change.

## Planted faults

Each fault was planted in the production core one at a time and removed afterwards. Every row ran at 20 seeds (the default) first; the last column says what ran at 200 seeds.

| Fault | 20 seeds (default) | 200 seeds |
|---|---|---|
| (a) `classify` drops `SQLITE_FULL` | Caught, 4 seeds: "failed 1 full-disk writes, and the instance did not stop" | Not needed |
| (b) a failed cache write in a statement fails the statement without a stop | Survives | Survives: never reached, 0 hits of the plant |
| b2: an `errTxEnded` in `tx.fail` returns without a stop | Survives (0 hits) | Caught, seed 37 (2 hits) |
| b3: `errTxEnded` returned as `ErrLocal` without a stop, so the stop comes later at `Rollback` | Not run | Caught, 16 seeds: read errors not wrapped in the stop, failed read without a stop |
| (c) a failed read in a `ReadTx` scan reported as the end of the rows | Caught, 2 seeds: the model sees the wrong state, and "failed 1 reads, and the instance did not stop" | Not needed |
| c2: the same in a `Tx` scan | Survives (0 hits) | Caught, seed 37 (the only hit): scan result against the model, and the commit error |
| (d) a spool read error swallowed (`spoolReader.Read` returns EOF) | Caught, 5 seeds, plus the floors of spool reads | Not needed |
| (e) `Begin` skips its first serving check after a stop | Survives: the second check, `usableLocked`, in `Begin` still refuses, so this is not a fault | Not run |
| e2: `Begin` skips both checks | Caught, 19 seeds: "began a write transaction after it stopped" | Not needed |
| (f) no release of the lease after a local stop | Caught only by the floor "event lease/released/failed" | Survives. `TestDB_stop` catches it |
| (g) the first catch-up after a stop is skipped, position not recorded | Caught, 19 seeds: the core stops itself for the mismatched position | Not needed |
| g2: the same, but the stale position is recorded as caught up | Caught, 16 seeds: "a read missed commit N, which was acknowledged", commits refused | Not needed |
| The fix removed | Survives | Seed 158 replay caught; the subtest of `TestTx_readFails` fails |

## Not looked at

- `internal/simulator` (needs `-tags s4ql_browser`; its `disk.go` uses `faultvfs`). CI covers it.
- The full `go test ./...` and `-race` runs, which the builder did and which I did not repeat.
- The nightly's 1,000-seed run of the workload.
- Rollback to a savepoint under faults, beyond reading that its errors propagate (`OP_Savepoint` goes to `abort_due_to_error`).
- Spool faults of kind `annotations` on read: the workload arms reads of `commit` spools only.

## Cost

Test time was about 12 minutes:

- 13 runs of the disk subtest at 20 seeds, about 10 s each.
- 8 runs at 200 seeds, 30 to 50 s each, including 2 probes that log only, to see which operations the faults land in.
- `TestSimulation_plantedBugs` twice, about 60 s each.
- The first build, about 90 s.
