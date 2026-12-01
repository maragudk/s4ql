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
