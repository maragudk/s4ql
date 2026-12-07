# Review of PR #268, branch `disk-idlers` (the workload variant "disk with idlers")

Reviewer: independent sub-agent, 2026-12-01. Reviewed at `411c4a6e` (`origin/disk-idlers`), against `origin/main`. Nothing was fixed, pushed, or commented.

## Verdict

Merge as is. No finding must be fixed before merging. The four low findings below can be recorded as open items or fixed in passing.

## What changed

- Production code (`internal/core/core.go`, `tx.go`, `bugs.go`): only the four planted bugs, each behind its own `bugs` flag. Unplanted, they cost one boolean check (once per row in `Tx.aborted`, once in `Tx.Rollback` and in `Tx.Commit`'s failure path). `DB.endError` reads `d.closing` only when `closeHidesStop` is planted. No change in behaviour.
- Test code: `diskIdleWorkload`, `run.diskIdler`, `run.idleTx`, `run.metStop`, `run.swallowed` (moved out of `run.write` with no change), `node.arming`, the markers, `diskIdleReaches`, and four entries in `plantedBugs`.
- Docs: the diary and `docs/todo/storage-core-tests.md`.
- The branch is two commits behind `origin/main` (`ac4efa0c`, `24c77bce`). Both are docs only (`docs/spec.md`, `AGENTS.md`), and they do not conflict with it.

## A. Are the checks right and tight?

**`run.metStop` and `run.endsWithStop`.** If `cause` is nil there is no check, which is by design: `cause` is read just before the call, and `stopped()` treats `ErrClosed` as nil. Otherwise the check is strict: `errors.Is(err, cause)` against the `d.stopped` value itself, so nil fails, and so does any error that does not wrap that exact stop. Neither function has a branch that accepts nil or accepts any error. `cause` is nil on about half of the transactions (no stop is armed), but those transactions are counted as `rollback` and not as calls after a stop. So no count of "idle X after a stop" includes a call that was never checked.

**`run.idleTx`.**
- Every path of `run.statement` (create, drop, create and drop index, the NULL upsert, upsert, delete, get, and both scans) passes the core's error back wrapped by `abandon`. So "statement after a stop" checks the statement call itself, not `Tx.Serving`.
- Suspended scan: the scan yields after its first row, `idle()` runs in the loop body, and the next step goes through `Tx.aborted`. That is the branch that `scanLeaseOverStop` plants, and it is checked.
- Keys at their end: `f` sits idle, returns nil, and `dropKeys` gives the stop. Planted fault 2 shows that this is checked.
- The idle read transaction is checked twice. Its read is checked after a stop by another task (`!own`), and its close after every stop. Requiring nil from `Reader.Close` after a stop agrees with the spec sentence now on `main` ("closing a connection or the database is the exception"): `Reader.Close` closes the reader's connection. `ReadTx.Close` ends a transaction, and holding it to the stop agrees with the spec too. No check in the variant contradicts the spec sentence or the strict closes of rows and statements on the other branch.

**Can a check fail when the core is right?**
- *Two legal orders.* Once a stop has come before a call, `Tx.state`, `Tx.Rollback` (through `endError`), `Tx.Commit`, `Tx.aborted`, and `dropKeys` all give the stop first, also when the lease task ended the transaction before or after the stop. So the order of lease end and stop does not matter to the expected result.
- *A fault armed by the idler that another actor meets first.* Under `node.arming`, the idler arms only after `run.disk` has disarmed and released the flag, and it disarms before releasing the flag again. Between arming and the read, `dump(rt)` does not yield to the scheduler. Even if another task did meet the fault first, `own` would only change the count, not the check. Tasks that arm faults without the flag: only the `syncFaults` task, which `diskWorkload` does not enable.
- *A crash while the flag is held.* `run.disk` releases the flag on a failed `Sleep` (fixed in step 3). The idler holds the flag only across code that does not yield, so a crash cannot happen while it holds it.
- *Real time.* None: every wait goes through `n.host` (`Sleep`, `WithTimeout`, `CutOff`).

**Does `node.arming` leave the plain `disk` workload unchanged?** Yes. I ran `TestSimulation` at its default seeds on `origin/main` (exported with `git archive`) and on the branch. The hash of all traces is identical for all six existing workloads, including `disk` (`8a4dc4f0…c4c5`), `idle`, `full`, `hammer`, `late`, and `single`.

## B. Planted bugs

`TestSimulation_plantedBugs` at default size: all 36 subtests passed in 58 s wall time. Every bug was found four times, and every control and clean run found nothing. `-short` changes nothing in the simulation: no `testing.Short` is read in `simulation_test.go` or `workloads_test.go`, and the seeds are fixed. So the `-short` run is the same run, and I did not repeat it.

| Bug | First finding seeds (default) | Message of the first finding | Right reason? |
|---|---|---|---|
| `rollbackIgnoresStop` | 1, 2, 3, 4 (of 5) | seed 1: "the rollback of an idle write transaction after a stop gave <nil>", stop by the idle read's scan | Yes. A rollback after the idler's own stop, with the cache's transaction intact. |
| `commitLeaseOverStop` | 29, 32, 41, 45 (of 46) | seed 29: "the commit of an idle write transaction after a stop gave no valid lease: … not_holder" | Yes. The lease ended the transaction, then the idler's read stopped the instance. |
| `scanLeaseOverStop` | 8, 11, 30, 35 (of 36) | seed 8: "the suspended scan … after a stop gave no valid lease: … not_holder" | Yes. A scan suspended through both the lease end and the stop. |
| `closeHidesStop` | 0, 1, 2, 11 (of 12) | seed 0: "the close of an idle read after a stop gave <nil>" | Yes. It goes through `ReadTx.Close`, the other half of `endError`. Its symptom "after a stop gave <nil>" is broad, but the clean runs rule out another cause. |

My planted faults, each in production code, one at a time, removed with `git checkout`, and run on the variant at its default 20 seeds:

| # | Fault | Result |
|---|---|---|
| 1 | `Tx.Release` without `checkOpen`'s look at the stop (only `tx.done` and `tx.use()`) | **Caught**, in seeds 8, 10, 12: "the release of an idle write transaction after a stop gave <nil>". 3 of 20 seeds is a thin margin in CI. The nightly has about 100 such calls. |
| 2 | `dropKeys` returns nil, not the stop, when the instance stopped before the drop of the set | **Caught**, in 8 of 20 seeds (1, 5, 6, 8, 9, 12, 14, 18): "the keys at their end … gave <nil>". |
| 3 | `Tx.KeysBy` returns nil without running on a stopped instance | **Missed**, as the builder said it would be: the trace hash was the same as the clean run's (`c7f88741…`). It matters little, because `KeysBy` and `Keys` share `Tx.keys`, but the engine's UPDATE does call `KeysBy`. Adding it is cheap: a "keys by" entry in `idleCalls` that calls `KeysBy` with the table's primary-key columns as `by`. That moves the draws, so `diskIdleReaches` would need recomputing. |

## C. Minimums and flakiness

- **No minimum can fail by chance.** The seeds are fixed and the simulation is deterministic in each build (`-short` and `-race` do not change the traces), so a minimum can only fail after a change that moves the draws. That holds for every minimum in the file.
- **Margins in the native build.** Every kind is at least 2x+1 its minimum, except "idle suspended scan after its own stop": 2 reached, minimum 1.
- **Margins in the browser build.** I ran `make test-browser BROWSERPKGS=./internal/core/ BROWSERFLAGS='-v -run ^TestSimulation$$/sit_idle_while_a_disk'`, which passed in 12 s with trace hash `179f6370…`. The tightest kinds are "idle scan after the lease and a stop" (2, minimum 1), "failed spool reads" and "opens after a failed spool read" (2, minimum 1), "stops for a failed spool read" (4, minimum 2), and "event lease/released/failed" (8, minimum 5). These are brittle under a change that moves the draws, but not flaky.
- **Planted bugs that must be found 4 times in 200 seeds.** At 107 and 85 per 1,000, 200 seeds give about 21 and 17 findings on average. After a change that moves the draws, P(fewer than 4) is about 1e-5 or less. At the current seeds they are found within 46 seeds (36 in the native build; 47 and 70 in the browser build, from the diary).
- **The dropped "transactions abandoned" minimum.** Dropping it is justified. It counts writers of `run.write` that give up after a statement failed for the disk, which only a small page cache makes happen. It says nothing about the idle calls, and `diskReaches` does not require it either. The browser build reached 0. It does hide something, but only the disk workload's own reach, not what the variant checks. It is dropped in both builds, though, where the guard that "failed writes in a statement" uses (`!pageCachePragma`) would have kept it in the native build. Optional.

## D. A read swallowed by SQLite's rollback inside `Tx.endForLease`

The core's own code makes this very unlikely, and probably impossible. `TestTx_readFails` (tx_test.go:2737) shows that SQLite's rollback reads again only pages that the transaction changed *and that a cursor still holds*. `Tx.endForLease` runs in two ways:

- from the lease task, when no call uses the connection, so no statement is active;
- from `Tx.leave`, at the end of a call. For a scan ended by `Tx.aborted`, `readScan` returns, and `scanIndex`'s deferred `c.rest` puts the statement to rest before the deferred `tx.leave` runs the rollback.

`KeySet` statements are at rest inside `f`. The pager pins page 1 throughout, so page 1 is never spilled to the write-ahead log, and so it is not among the pages that the rollback undoes. The failed-read count of the variant over 1,000 seeds is consistent with this.

If it ever happens, it would look like this:

- The violation at the instance's close: "the cache of nX failed 1 reads, and the instance did not stop for it: <nil>" (or "failed 2 …" if a later stop came first).
- In the trace: `run.disk` arms a read while an idle transaction sits through a cut-off; then an event `transaction_ended` with outcome `rolled_back` (reason: the lease); then "the disk of nX failed a read" with no stop and no line "the rollback of SQLite swallowed the failed read" for it.
- The likeliest window: reads refused after the lease ran out by the clock, so no reader uses up the armed fault before the lease task's rollback.

Do not widen the excuse unless a seed shows exactly this.

## E. Cost

- **CI, `TestSimulation` of the core at default seeds, run alone on this machine.** The variant takes about 3 s for its 40 runs, the same as `disk` (3.4 s). The whole `TestSimulation` went from 12.7 s to 14.6 s wall time (about +15%). The job under `-race` should grow in proportion.
- **CI, `TestSimulation_plantedBugs` at default size.** The four new bugs need about 200 simulations together (5, 46, 36, and 12 runs with the bug, 40 control runs, about 48 clean runs, and reruns), roughly 15 s of CPU.
- **Browser shard 3.** About +8 s for the variant.
- **Nightly, `TestSimulation` at 1,000 seeds.** The builder measured 9 min 40 s against the 8 min that the workflow's comment gives, so about +1.5 to 2 min wall time on the developer's machine.
- **Nightly, the four bugs at 1,000 seeds** (bug, control, and clean): 7.8 min on the developer's machine, spread over the four shards. The longest shard took 18.5 min on 2026-12-01.
- **Is it warranted?** Yes. The variant is the only generated check that reaches a stop with the cache's transaction intact. It found `closeHidesStop` (the review's fault 5), which `disk` missed at 200 seeds. It caught two of my three faults within the 20 seeds of CI.
- **Optional saving.** The four controls each run the plain `disk` workload 1,000 times in the nightly, which repeats the same trajectories. One shared control, or controls at a smaller size in the nightly, would save about 4 × 1,000 runs of `disk`. That is a change to the harness, not to this PR.

## Findings, by severity

None high or medium.

1. **Low. The calls not made: `KeysBy`, `Savepoint` after a stop, `KeySet.Add`, `KeySet.All`, `Serving`, `Annotate`** (`run.idleTx`, `idleCalls`). Shown by planted fault 3, missed. Record as open (the todo already lists them). "keys by" is the cheapest to add, and the engine depends on it.
2. **Low. Minimums of 1 at a count of 2** (`diskIdleReaches`): "idle suspended scan after its own stop" (native build), and "idle scan after the lease and a stop" plus the spool-read kinds (browser build). Deterministic, so not flaky, but they may break on an unrelated change that moves the draws. Can be recorded. It is the same practice as in `diskReaches`.
3. **Low, docs only. Ambiguous wording in `docs/todo/storage-core-tests.md`, "What the simulation reaches":** "A write transaction of the workload `disk` meets a stop … (2 of 1,000 seeds of `rollbackIgnoresStop` found it in `run.write` …)". It reads as if the control (`disk` with the bug) found the bug in 2 of 1,000 seeds, which would fail the nightly's control. The diary says the controls found 0 of 1,000, and the 2 seeds were `run.write` inside the variant's workload. Say "of the workload `disk-idle` with the bug". Fix in passing. I did not rerun 1,000 seeds to confirm it.
4. **Low, optional. "transactions abandoned"** could keep its minimum of 1 in the native build behind `!pageCachePragma`, as "failed writes in a statement" does.
5. **Info. Thin detection of `Release` in CI** (3 of 20 seeds, as planted fault 1 showed). Acceptable, because the nightly reaches about 100 such calls.

## What I ran (cost)

- `TestSimulation` at its default seeds, once on `main` and once on the branch.
- The `disk` subtest once on each.
- `TestSimulation_plantedBugs` at default size once (58 s wall).
- The variant at 20 seeds three times, once per planted fault (about 3 s each).
- The variant once in the browser build (12 s).

No run at 1,000 seeds. The scratch directory `/Volumes/990/s4ql/disk-idlers-review/` is deleted.
