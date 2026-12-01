# Diary: fix the review of the planted bugs of the disk (PR #264)

The review of pull request #264 (branch `core-disk-planted-bugs`) found one thing to fix before the merge, three planted bugs that passed in the browser build without checking anything, and a few smaller points. This step fixes them and lands the pull request.

## Step 1: Fix the review's findings

**Author:** builder (land-264)

### Prompt Context

**Verbatim prompt:** You fix the findings of a review on pull request #264 (branch `core-disk-planted-bugs`) in the repository `maragudk/s4ql` (Go) and then land it. [...] Fixes: 1. In the browser build, three planted bugs pass without checking anything. [...] 2. Same build: `run.start` writes "has a small page cache" when the pragma is missing [...] 3. Nit: `Tx.fail` calls `errors.AsType` before it tests the planted bug's boolean [...] 4. Harden excuse (1) [...] 5. Check `run.reopen` [...] 6. Record as open in `docs/todo/storage-core-tests.md`, under item 2 [...]
**Interpretation:** Make the six changes of the brief, run the named checks one at a time, and merge the pull request locally, since it changes a workflow file.
**Inferred intent:** Land the planted bugs of the disk with no subtest that passes without work, and with the review's cheap hardening in.

### What I did

- `TestSimulation_plantedBugs` in `/internal/core/workloads_test.go` leaves out a bug with `smallCache` in a build without `pageCachePragma`, by a `continue` before `t.Run`, with a comment that says why. The early return that logged "NOT CHECKED" and passed is gone.
- `run.start` in `/internal/core/simulation_test.go` writes "has a small page cache" only when the PRAGMA gave one, and "would have a small page cache, which this build of SQLite cannot give" otherwise. `TestSimulation` leaves the minimum "nodes with a small page cache" unchecked in that build, logged as NOT CHECKED beside the one for statement writes. The entry was also moved into its sorted place in `diskReaches`.
- `Tx.fail` in `/internal/core/tx.go` tests `tx.d.bugs.writeFailsTxOnly` first, then `isWriteFailure`, a new helper in `/internal/core/errors.go` beside `isTooBig` and `isLocked`.
- The restart excuse in `workload.run` records `r.model.head()` right after the crash and requires the recovered commit to be at or before it.
- `run.reopen` requires `localFault`, not `ioFault`.
- Three open items under item 2 of `/docs/todo/storage-core-tests.md`, and the hardened excuse in the paragraph that describes it.

### Why

A subtest that passes having checked nothing looks like one that ran, which the rule on skipping forbids. The trace line made the browser meet a minimum for nodes that had no small page cache. The head at the crash closes the review's one gap in excuse (1): `model.at` reads the manifest at check time, so a swap of the crashed instance that landed after the crash would have counted.

### What worked

Every check passed on the first run. The planted bugs at default size and under `-short` were found by the same seeds as in the review (4 of 4, 4 of 5, 4 of 23, 4 of 90, 4 of 91), each by its own symptom. The browser run of `TestSimulation_plantedBugs` had 29 subtests, none for the three bugs, and the fastest took 0.89 s. Seed 750 of `disk` still takes the excuse, with the log's head recorded at the crash.

### What didn't work

Nothing failed.

### What I learned

`core.Open` runs no replay: it opens the write connection, runs `setUp`, and starts the lease task, whose catch-up runs replay after `Open` returns. Every error of `Open` but `ErrCacheVersion` and `ErrCacheDatabase` goes through `openError`, which wraps `ErrLocal`, and neither of those wraps an error of SQLite. So the gap that the review suspected in `run.reopen` does not exist. Requiring `localFault` there is still right and cheap, since it is what `Open` promises, so I made the change, and the 200 seeds of `TestSimulation` passed with it.

### What was tricky

The `-run` pattern `'^TestSimulation$$/disk'` matches through "with_a_disk" in the subtest's description, which is the `disk` workload. The planted bugs have 32 subtests natively, not the review's 31, so the browser has 29.

### What warrants review

The new trace line in `run.start` must not contain "has a small page cache", or the tally would count it again. "would have a small page cache" does not. The draw of `intn` is unchanged, so the traces of the cgo build are unchanged.

### Future work

The items now recorded as open in `/docs/todo/storage-core-tests.md`: narrowing the commit excuse to commits with no reader of the node open, a guard for the full-disk path of `run.wentOn` on its own, and the sixth planted bug.
