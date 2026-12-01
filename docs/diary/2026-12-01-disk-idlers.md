# Diary: a variant of the disk workload whose write transactions sit idle through a stop

The simulation of `internal/core` never had a write transaction whose transaction of the cache was intact when the instance stopped: an I/O error in a statement of the transaction itself makes SQLite roll it back. So the change of #266, by which every call of a transaction after a stop returns the error of the stop, had three branches that only one hand test each guarded, and one (`Tx.aborted`'s order) that nothing guarded. This task adds a workload variant "disk with idlers" and three planted bugs that only it finds.

## Step 1: the variant, its checks, and three planted bugs

**Author:** builder (disk-idlers)

### Prompt Context

**Verbatim prompt:** "You add one variant of a workload to the simulation of s4ql's storage core, with a planted bug that proves it. Repository `maragudk/s4ql`; your worktree starts from `origin/main` [...] 1. A workload variant "disk with idlers" (name it as the others are named) of `TestSimulation` in `internal/core`: the disk workload's faults, plus idle write transactions (and, if it costs little, idle read transactions) that are open when another actor's operation stops the instance. [...] 2. `run.endsWithStop` (or a check beside it) must check, for a transaction that sat idle through the stop, every call the table in `docs/todo/storage-core-tests.md` lists [...] 3. Planted bugs in `TestSimulation_plantedBugs`, each found by the new variant and by nothing weaker: (a) `Tx.Rollback` returns nil after a stop when the cache transaction is intact; (b) `Tx.Commit` returns the lease error instead of the stop when both hold [...]; (c) the stop does not beat the lease mark in `Tx.aborted` during a suspended scan [...]" (the full brief is in the lead's conversation).

**Interpretation:** build `diskIdleWorkload` (replay name `disk-idle`) with a caller that holds write transactions idle through stops, check every call after the stop with the existing oracle of `run.endsWithStop`, and plant three bugs in the core behind the `bugs` struct.

**Inferred intent:** turn the hand-test-only guards of the stop's precedence into simulation-found properties, so that a regression in any of them shows up in CI and the nightly.

### What I did

- `/internal/core/bugs.go`, `/internal/core/export_test.go`, `/internal/core/tx.go`: three planted bugs, `rollbackIgnoresStop` (the last return of `Tx.Rollback` skips `DB.endError`), `commitLeaseOverStop` (`Tx.Commit` returns the error of `useToEnd` without looking at the stop), `scanLeaseOverStop` (`Tx.aborted` looks at the lease mark before the stop).
- `/internal/core/simulation_test.go`: a knob `workload.diskIdlers`, a task `run.diskIdler` per node that runs `ops/2` transactions through `run.idleTx`, and `run.metStop`, which counts each checked call in the trace and holds it to `run.endsWithStop`. `run.swallowed` is the closure of `run.write` lifted out, so that the idler excuses a read that its rollback swallowed as a writer does. `node.arming` makes `run.disk` and the idler arm faults one at a time.
- `run.idleTx`: opens a reader and a read transaction, begins a write transaction, makes 1 to 3 random statements, picks one of `idleCalls` (rollback, commit, statement, scan, suspended scan, release, rollback to, keys, keys at their end), opens a savepoint for release and rollback to, then sits idle: half of the time cut off from the store for 30 to 60 s and idle beyond the cut-off, so that another instance takes the lease and the node ends the transaction. After the idle time, half of the time, it arms a read fault with no reads before it and reads through its idle read transaction, which stops the instance with no other task running in between. A suspended scan sits idle between its first and second row, and keys at their end sit idle inside the function of `Tx.Keys`. A commit is made only after a stop, so that the log never holds a commit that no caller attempted.
- `/internal/core/workloads_test.go`: `diskIdleWorkload`, its entry in `TestSimulation`, the replay name, markers for each call (`idle <call> after a stop`, `... after its own stop`, `... after the lease and a stop`, built in an `init`), and three entries in `plantedBugs`, each with `diskWorkload` with the bug as its control.

### Why

A stop that comes from the idler's own read, with no yield before the calls, is the only way to reach a write transaction whose transaction of the cache is intact before the supervisor closes the database. Leaving it to the random faults of `run.disk` reached it in 2 of 20 seeds in the reviewer's trial; the targeted read reaches it in most seeds. The cut-off gives "lease lost, then stopped", which bugs (b) and (c) need.

### What worked

At the default 20 seeds the variant gave no violation, and every call was met after a stop, most of them after the idler's own stop: e.g. 77 rollbacks after a stop (50 after its own stop, 18 after the lease), 6 commits (0 after the lease), 5 suspended scans (2 after the lease). With the bugs planted at default size, and the same under `-short` (which does not change the seeds): `rollbackIgnoresStop` was found by seeds 1, 2, 3, 4 of 5; `scanLeaseOverStop` by 8, 11, 30, 35 of 36; `commitLeaseOverStop` by 29, 32, 41, 45 of 46. Each control (`diskWorkload` with the bug) found nothing in 10 seeds, and the clean runs found nothing.

### What didn't work

With three transactions per idler the 20 seeds reached no suspended scan after a stop at all, and 3 rollbacks after the lease; raising the rounds to `ops/2` (six) gave 5 and 18. A first sed to change the loop (`sed -i '' 's|	for range 3 {\n...|XX|'`) matched nothing, since sed does not match across lines; I changed the line by its number.

### What I learned

The targeted read of the idle read transaction stops the instance with "local I/O failure: scan: the transaction of the cache has ended, after the error of a step: sqlite: disk I/O error (code 266)": SQLite ends the read transaction for the failed read, and `conn.harmless` turns it into `errTxEnded`, which `ioFault` accepts for the kind "read". A read transaction keeps reading its snapshot after the instance lost its lease (`ReadTx.check` looks only at the stop), which is what lets the idler stop a node that is no longer the holder.

### What was tricky

The idler arms a fault outside `run.disk`, so `run.stopped` must still see the kind of the fault that stopped the instance. `node.arming` is taken by `run.disk` with a CompareAndSwap in the loop where it already waits, so the plain `disk` workload makes the same draws and keeps its traces and minimums, and the idler disarms what is left after its read. The markers must not be substrings of each other: each ends in a colon after the call's name, so "at its rollback:" does not count "at its rollback to:".

### What warrants review

- That `own` (the stop came from the idler's read) really implies "transaction of the cache intact unless lost": nothing between the read and the calls yields to the scheduler (`r.statement` draws numbers but does not yield).
- That committing only after a stop is enough for `verifyHistory`: Commit after a stop never reaches the spool.

### Future work

The counts over 1,000 seeds, the minimums, and a fourth planted bug are in the next steps.
