# Diary: planted bugs for the disk faults of the core's simulation

The workload `disk` of `TestSimulation` in `/internal/core` fails reads, writes, and syncs of the cache, fills its disk, and fails reads and writes of spool files, and its first 1,000 seeds found a fault in `Tx.Rollback`. It has no planted bug yet, and the review of it found two things that it cannot reach: a failed write inside a statement, and a stopped instance that does not try to release the lease. This work plants bugs against it, makes it reach statement writes with a small page cache on some nodes, and adds the core's `TestSimulation` to the nightly run. It is item 2 of "More kinds of disk failure in the simulation" in `/docs/todo/storage-core-tests.md`.

## Step 1: Requirements

**Author:** builder (core-disk-planted-bugs)

### Prompt Context

**Verbatim prompt:** "A simulation is only as good as the bugs it is shown to find. `TestSimulation_plantedBugs` of `internal/core` holds planted bugs, each found by a symptom of its own; the `disk` workload has none yet, and the review found two things it cannot reach." (the brief continues with six requirements: planted bugs for a local failure in replay reported as `ErrLogBroken`, a failed statement write that does not stop, `SQLITE_FULL` not local in `classify`, a failed scan read in a write transaction taken for the end of the rows, no try to release the lease after a stop, and a lost transaction under a progress period of 1 that is ignored; a small page cache on some nodes so that statements write, with a floor; each bug found by its own symptom and nothing found without it; a real fault reduced to a scenario test; `TestSimulation` of the core in the nightly at 1,000 seeds; no production changes but the planted bugs.)

**Interpretation:** add one field of `bugs` per planted bug at the place where the right decision is made, a `plantedBug` entry per bug on the `disk` workload narrowed to the fault kinds the bug needs, a direct check in the workload for each symptom that the existing checks find only by chance, a control without the needed fault or ability, and a nightly step.

**Inferred intent:** show that the `disk` workload finds each wrong handling of a local failure that it claims to find, by a violation that names it, so that a later change that weakens a check is noticed.

### What I did

Read `AGENTS.md`, the record of the workload (`/docs/diary/2026-12-01-core-sim-io-faults.md`, its review diary, and the review file), item 2 of the to-do list, `bugs.go`, `Options.Plant`, `plantedBugs` and `TestSimulation_plantedBugs`, and the production sites of each bug: `replay`, `Tx.fail`, `classify`, `readScan`, `DB.leaseLoop`, and `conn.harmless` with the binding's `StepContext`.

### Why

To plant each bug at the one place where its decision is made, as the comment on `bugs` asks, and to know which check of the workload each bug reaches.

### What worked

Nothing run yet.

### What didn't work

Nothing yet.

### What I learned

The planted bug of a lost transaction (the sixth) is masked by the binding: `sqlite.Stmt.StepContext` gives the error of the context only when the statement still runs and the transaction of the connection is intact, so a step that failed with an I/O error keeps that error, and `conn.harmless` without its `Autocommit` check still returns it, which `Tx.fail` stops the instance for. See step 2 onwards.

### What was tricky

`classify` is a function without the instance, so its planted bug needs the instance's `bugs` at the two places whose decision depends on a local failure.

### What warrants review

Nothing yet.

### Future work

None yet.
