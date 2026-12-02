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

## Step 2: counts over 1,000 seeds, minimums, and a fourth planted bug

**Author:** builder (disk-idlers)

### Prompt Context

**Verbatim prompt:** "Its own `reaches` minimums, chosen from what the seeds really reach (count over 1,000 seeds, set each minimum well below the count so that it does not flake, and record the counts) [...] `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$' ./internal/core/` passes (report the time)."
**Interpretation:** run the whole core simulation at the nightly's size, record the variant's counts, and set the minimums by the file's rule.
**Inferred intent:** make the variant hold in the nightly and make its reach visible.

### What I did

Ran `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$' -timeout 150m -v ./internal/core/` with `GOTMPDIR` and `TMPDIR` on `/Volumes/990/s4ql/disk-idlers/tmp`: all seven workloads passed in 579 s, the variant in 6 minutes of it, no seed found anything. Set `diskIdleReaches` from the 20 default seeds by the rule of the file (a quarter of each kind reached four times), forced by a temporary impossible minimum (`{"stops": 1 << 40}`) so that the test printed "the minimums from this run", plus 1 for the releases and suspended scans after the idler's own stop (3 and 2 in 20 seeds). Ran the three planted bugs at `S4QL_SIM_SEEDS=1000`: found in 868, 107, and 85 of 1,000 seeds, controls and clean runs 0 of 1,000, 271 s for the three.

A trial plant of the review's fault 5 (`DB.endError` returns nil once `DB.Close` has begun) was found by the variant at once (seeds 0, 1, 2, 11), where the workload `disk` and 200 seeds had not found it; so it became a fourth planted bug, `closeHidesStop`, found in 170 of 1,000 seeds, control and clean 0 of 1,000, 195 s.

### Why

The brief asked for the counts and the time; the fourth bug turned an open item of the review into a guarded branch for one more entry in the bug list.

### What worked

The counts over 1,000 seeds are large for every call: 271 (suspended scan) to 477 (scan) calls after a stop, 85 to 119 of each after both an end for the lease and a stop, and 3,197 stops by the idler's own read.

### What didn't work

The default 20 seeds reach no commit after both an end for the lease and a stop, so that kind has no minimum; `commitLeaseOverStop` and `scanLeaseOverStop`, which CI must find four times in 200 seeds, stand in for it. The first monitor that waited for the long run printed the variant's counts from the wrong subtest, because the parallel subtests' log lines interleave; filtering the "in the traces:" line by a nonzero marker of the variant found the right one.

### What I learned

A stop by another task while a transaction sits idle is usually followed by the supervisor's close before the idler wakes, which is exactly the state of fault 5: the variant reaches "a failure stop, then `DB.Close`, then an ending call" without trying.

### What was tricky

Nothing beyond the interleaved log.

### What warrants review

The minimums of 1 for kinds reached 2 and 3 times break the file's rule of four; the brief asked for those kinds, and `diskReaches` keeps minimums of 1 the same way.

### Future work

None beyond the next step.

## Step 3: self-review and fixes

**Author:** builder (disk-idlers)

### Prompt Context

**Verbatim prompt:** "Self-review with the `fabrik:code-review` skill before the pull request."
**Interpretation:** two competing reviewers over `git diff origin/main...HEAD`, act on what both found and on anything serious.
**Inferred intent:** catch what I missed before the lead reviews.

### What I did

Both reviewers found: a read that SQLite's rollback swallows inside `Tx.endForLease` is not excused, and the variant makes such rollbacks routine (recorded as open in `/docs/todo/storage-core-tests.md`, not excused, since no seed of 1,000 shows it); the docs at HEAD lagged the fourth bug (committed); the early exits of `run.idleTx` (a statement of its own failed) counted their rollback as an idle one (now `rollback(idle, own)`, and only idle ones go through `run.metStop`; the 1,000-seed count of idle rollbacks after a stop went from 3,034 to 2,983, the rest unchanged); `run.disk` left `node.arming` set on a failed `Sleep` (reset); the deferred close of the reader ran when a crashed idler unwound (the close moved to `run.diskIdler`, after `run.idleTx`); `DB.endError` read `d.closing` on every call only for the bug (now read only inside the branch, when the bug is planted); the doc of `run.idleTx` said it makes a call where it only rolls back without a stop (fixed, also in the todo); a comment looked outward at the Makefile's browser shard (dropped); a long line and a duplicate comment (fixed). One reviewer alone noted that `rollbackIgnoresStop`'s control can in principle find the bug, since `run.write` met 2 such rollbacks in 1,000 seeds; the todo now says so instead of "never".

The browser build of the variant then failed: "the workload reached "transactions abandoned" 0 times, and must reach it 1 times at least", because without a small page cache no statement fails for the disk. That minimum was dropped. In the browser build (`make test-browser BROWSERPKGS=./internal/core/ BROWSERFLAGS="-v -run ^TestSimulation\$\$/idle_while_a_disk"`, and one call per bug, since a `|` in `BROWSERFLAGS` becomes a pipe in the recipe's shell) the variant and all four bugs pass; the bugs are found by seeds 0-3, 30/41/45/47, 44/47/61/70, and 0/11/13/19.

### Why

The swallowed read is a real but unobserved path; the brief says not to widen an excuse without a seed that shows the cause.

### What worked

The fixes left every other count of the 1,000 seeds as it was, which confirms that only the trace text of the early rollbacks moved.

### What didn't work

My first try at the `arming` reset split `run.disk` into two functions; it was larger than the one-line fix and I reverted it with `git checkout internal/core/simulation_test.go`. The first browser command, with a `|` in `-run`, printed nothing, because the recipe's shell took the `|` for a pipe.

### What I learned

`BROWSERFLAGS` is spliced unquoted into a shell line, so a `-run` pattern with alternatives has to be split into several runs.

### What was tricky

Keeping the counts consistent across the code comment, the todo, and the diary after the recount.

### What warrants review

The open item on swallowed reads inside `Tx.endForLease`: if the nightly ever reports "failed 1 reads, and the instance did not stop for it" in the variant, this is the first suspect.

### Future work

- Excuse a read swallowed by the lease task's rollback, once a seed shows it.
- `Release`, `RollbackTo`, `Keys`, and a scan after an end for the lease alone are not made by the idler.
