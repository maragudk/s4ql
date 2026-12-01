# Diary: random I/O faults of the cache in the core's simulation

`TestSimulation` in `/internal/core` failed the cache only at syncs (in the cell of one planted bug) and at the buggify point of `Tx.commitCache`. This work makes it inject random I/O errors of the cache on reads, writes, and syncs, and `SQLITE_FULL`, through `faultvfs`, and failures of the core's spool files through `Options.WrapSpools`, judged by the checks that exist and by `run.stopped`. It is item 2 of "More kinds of disk failure in the simulation" in `/docs/todo/storage-core-tests.md`.

## Step 1: Requirements

**Author:** builder (core-sim-io-faults)

### Prompt Context

**Verbatim prompt:** "The deterministic simulation of the storage core, `TestSimulation` in `internal/core`, fails the cache today only at syncs and at one buggify point of the commit (`Tx.commitCache`). Make it also inject **random I/O errors of the cache, on reads and writes as well as syncs, and `SQLITE_FULL`**, through the fault-injecting VFS `faultvfs`, and through `Options.WrapSpools` where the core spools. This is item 2 of the list "More kinds of disk failure in the simulation" in `docs/todo/storage-core-tests.md` [...]" (the brief continues with six requirements: faults drawn from the seed, judged by the spec's rules on local I/O failures and recovery, reached with floors, a real fault reduced to a scenario test and reported rather than excused, no planted bugs or power loss in this step, no telemetry.)

**Interpretation:** add a workload to `TestSimulation` whose nodes open their caches through `faultvfs` and whose spools are wrapped, with a task per node that arms one fault at a time at a random moment drawn from the seed; widen the oracle so that every such failure must stop the instance with a local failure and a reopen must catch up; count each kind of fault, the stop it caused, and the reopen after it, with floors.

**Inferred intent:** the simulation should be able to find a local failure that the core swallows, misreports, or recovers from wrongly, and the next builder should be able to plant bugs against it.

### What I did

Read `AGENTS.md`, the spec's sections "Testing" and "Constraints", the to-do item, and the simulation's `run.stopped`, `run.close`, `run.start`, `tally`, and the planted bug `ignoreCheckpointError`.

### Why

To find where the simulation already uses `faultvfs` and how it judges a stop, so the new faults reuse that oracle.

### What worked

`TestSimulation` already runs every seed twice and compares the hashes of the traces, so faults that are drawn from the host's random numbers and armed by a task of the scheduler are replayed by construction, and the existing check shows requirement 1.

### What didn't work

Nothing yet.

### What I learned

The nightly does not run the core's `TestSimulation`; it runs `TestSimulation_plantedBugs` of the core with `S4QL_SIM_SEEDS=1000`, under which the controls and the clean runs of the planted bugs run every seed. The new workload reaches the nightly only once the next builder plants bugs on it.

### What was tricky

Attributing a stop to the kind of fault that caused it: `faultvfs.VFS.Fail` replaces the armed fault, so the disk task must not arm a second fault before the stop of the first has been handled.

### What warrants review

Nothing yet.

### Future work

None yet.

## Step 2: The workload `disk`, its two findings, and its floors

**Author:** builder (core-sim-io-faults)

### Prompt Context

**Verbatim prompt:** (as in step 1)

**Interpretation:** build the faults, run them at the default size and at the nightly's 1,000 seeds, and treat what they find as results.

**Inferred intent:** a simulation that can tell a swallowed or misreported local failure from a correct stop.

### What I did

In `/internal/core/simulation_test.go`: a field `diskFaults` of the workload; per node a `spoolFaults` (from `/internal/core/spool_test.go`, which got `disarm`) beside its `faultvfs` VFS; `node.faults`, `node.arm`, `node.disarm`, and the kind last armed; `run.disk`, which arms one fault at a time at a random moment and only while the database serves; `run.reopen`, which opens again after an open that a fault failed; `localFault` and `ioFault`, which replace `failedSync`; and in `run.stopped` a trace line for the stop and for the open after it, and a check that a new `Begin` and a new `Reader` fail with the error of the stop. `run.close` checks every kind of failure where it checked only syncs, and its message keeps the words that the symptom of `ignoreCheckpointError` matches ("syncs, and the instance did not stop for it", from the kind "sync"). In `/internal/core/workloads_test.go`: `diskWorkload`, a subtest of `TestSimulation`, `-workload disk` for the replay, markers for each kind fired, stopped for, and opened after, and `diskReaches`. `/internal/core/export_test.go` exports `ErrTxEnded`.

The first 1,000 seeds (`S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$/disk' ./internal/core/ -v`) failed 28 seeds, with two violations:

- 26 seeds: `rollback: sqlite: cannot rollback - no transaction is active (code 1)`. Seed 158: a read of an upsert failed, SQLite rolled the whole transaction back, the core stopped, and the caller's `Tx.Rollback` ran `rollback` on a connection that had no transaction. Reduced to a subtest of `TestTx_readFails`, red before the fix, and fixed in `Tx.Rollback` in `/internal/core/tx.go`: a connection in autocommit is `errTxEnded`, so the rollback gives the error of the stop.
- 2 seeds (315, 324): `the cache of b failed 1 reads, and the instance did not stop for it: <nil>`. A throwaway sweep of the read that fails, over a transaction that creates a table, deletes, and rolls back, put the failure inside the rollback. SQLite's `sqlite3RollbackAll` is void and drops the error of `sqlite3BtreeRollback`, whose `pagerUndoCallback` reads again the pages that a cursor still holds; the pager goes into its error state and resets at the next transaction. Pinned by a second subtest of `TestTx_readFails`, and the simulation's write excuses a read that fails inside a `Tx.Rollback` that gives no error and stops nothing.

The second 1,000 seeds passed, with 0 pairs of traces that differed, in 3m12s.

### Why

The spec's rules ("A local I/O failure stops the instance", "Recovery from a stop is a normal start") are the oracle, so every failure of the disk while a database is open must end in a stop that carries an I/O cause, and the reopen and the checks of the end must hold.

### What worked

Running every seed twice already showed that the faults replay: the first run differed in 13 of 20 seeds, and only because the error of a failed spool file named its random temporary path; naming it by its kind made all pairs equal. The simulation is fast: 20 seeds, twice each, in about 3 seconds.

### What didn't work

The first fix put the autocommit check into `tx.rollback`, which `Tx.Commit` also calls after the cache's own `commit` under the planted bug `cacheFirst`; it would have stopped the instance there and changed the bug. Moved to `Tx.Rollback`. A first pinning test on the 4,000 rows of `TestTx_readFails`'s set-up did not read in the rollback (`Expected "1", but got "0"`), and the set-up of the sweep did.

### What I learned

SQLite does not report a failed read during the rollback of a WAL transaction; a spec rule about failures the instance cannot see needs that caveat in the simulation's oracle, not in the core.

### What was tricky

Attributing a stop to a kind of fault, and the shell guard of the worktree refusing compound commands with `git` in some forms.

### What warrants review

The narrowness of the excuse in the closure `rollback` of `run.write`, and whether `Tx.Rollback` should give the error of the stop (chosen, by "every later call returns an error that carries the cause") or nil, as it does when SQLite still had the transaction.

### Future work

The planted bugs of item 2; a read that fails inside the rollback of `Tx.Commit`, which is not excused and no seed has met.

## Step 3: Self-review

**Author:** builder (core-sim-io-faults)

### Prompt Context

**Verbatim prompt:** (as in step 1: "Once the implementation is done, self-review before handing back to the lead.")

**Interpretation:** run the code-review skill over the branch, act on what matters, and run the checks the brief names.

**Inferred intent:** hand back a branch whose checks are no weaker than before and whose new ones do not raise false alarms.

### What I did

Ran the `code-review` skill (medium) over the branch. It reported seven possible problems, none blocking. Acted on two:

- The check of a stop had become looser than before also for the cell with syncs of `ignoreCheckpointError`: any I/O error explained a stop where only `SQLITE_IOERR_FSYNC` did. `ioFault` now takes the kind that was armed and wants the error of that operation (266, 778, 13, 1034, or the spool's `EIO`), or `errTxEnded`. 1,000 seeds pass with it (0 pairs differed, 4m2s).
- `node.faultsAtOpen` is written by a caller's rollback as well as by the open, so it is an `atomic.Int64` now; the scheduler never runs two tasks at once, but the free-running mode could.

Left as they are, with reasons: a fault that fires inside a successful `core.Open` (the scenario test of the open already holds that every read that fails fails the open, so such a run would be a finding); a read swallowed by the rollback inside `Tx.Commit` (not excused on purpose, recorded in the to-do file, no seed met one); `Tx.Rollback` stopping on any connection in autocommit (every way SQLite ends the transaction under the core already stops it, by `conn.harmless`); the same "no transaction is active" in `Tx.endForLease` (existed before, logs only, recorded); and two nits on wording of a message and a tally.

Checks: `TestSimulation_plantedBugs` at default size and with `-short` pass, before and after the review change; `go test ./internal/core/...` plain (132s) and with `-race` (462s) pass; `TestTx_readFails` with `-race -count=20` and the disk subtest with `-count=20`; `make lint`.

### Why

A review that changes the strictness of a planted bug's check matters more than wording.

### What worked

The stricter match held on all 1,000 seeds without a new excuse.

### What didn't work

Nothing failed in this step.

### What I learned

Every stop for a fault of the disk carried exactly the extended code of the operation that failed, or `errTxEnded`; SQLite turned none of them into another code.

### What was tricky

Nothing beyond step 2.

### What warrants review

`ioFault` in `/internal/core/simulation_test.go`.

### Future work

The planted bugs of item 2, by the next builder.
