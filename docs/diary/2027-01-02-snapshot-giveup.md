# Diary: give up a snapshot that takes too long

An upload had five minutes for all of it, so a part of a snapshot on a slow link was cut off and sent again for ever, while its read transaction kept the write-ahead log of the cache growing until the disk was full. The goal was to show that, and then to bound it without stopping the instance or slowing commits.

## Step 1: bound the upload by progress, and the snapshot by the log

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: a snapshot whose upload cannot finish is given up
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snapshot-giveup`, on the branch `snapshot-giveup`, new from `main` at aaed258e. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/snapshot-giveup/` only; delete only that. One other builder works on this machine (`rare-bugs-2`, on the generated checks of the engine; nothing of yours): one test process at a time, with `GOMAXPROCS=4`. No full run at the nightly's sizes locally, and no mutation round.
>
> Read `AGENTS.md` first (its Memory binds you: **no test depends on timing**; no test skips itself except under `-short`; nothing for state that no writer produces; formats and the public API break freely; `docs/spec.md` is never edited by a builder), then `docs/spec.md`, `docs/todo/snapshots.md` in full (the holder that writes snapshots, step 3; what happens on a full disk: "try again after another tenth of the option"; the telemetry of a snapshot), and the code: `internal/core/snapshot_task.go`, `snapshot.go`, and `DB.upload` with `ObjectTimeout`.
>
> ## The fault
>
> Found by a review on the branch `snapshots-default` (held, not merged; it turns snapshots on by default, and you do not build on it), read in the code and **not run**: an upload has `ObjectTimeout`, 5 minutes, so a part of 64 MiB needs 1.8 Mbit/s for itself alone. Below that, each upload of the part is cut off and sent again from its start, since `DB.upload` ends only when the instance stops or loses the lease. Small commits go on meanwhile. So the link stays full, the snapshot's read transaction stays open, and the write-ahead log grows by about 8.4 KiB for each commit until the disk is full, which stops the instance. Each cut-off request is logged at Warn. It needs `Options.SnapshotCommits` set (today) and a table larger than what the link sends in 5 minutes.
>
> ## The task
>
> 1. **Show it first,** with a fake store and simulated time (the core's tests have both: no real sleeping, no real clock): an upload slower than the timeout, commits going on, the read transaction held, the log's size growing, and no end. The test fails on `main` for the right reason and passes after.
> 2. **Fix it where the cause is.** Candidates, to judge by correctness and by what a caller sees, not assumed:
>    - A snapshot is **given up** after its uploads have failed or been cut off for long enough (a number of attempts of one object, or a time for the whole snapshot: say which and why), releasing the read transaction, and tried again later, as after a full disk: after another tenth of the option. What is already uploaded stays in the bucket (parts are named by their checksum, so the next try stores each once).
>    - An upload's time limit that follows the object's size, or that measures progress (no byte accepted for some time) instead of a fixed total, so that a slow link that does make progress finishes. Check what the store interface and `s3store` can observe; a limit on the whole of a large object that a slow link can never meet is the cause here.
>    - Commit objects go through the same upload: say whether a large commit on a slow link has the same fault (a commit of 64 MiB at under 1.8 Mbit/s), what happens today (the commit cannot be acknowledged: for how long does the caller wait, and is that the right answer), and change it only if the same remedy is clearly right there; otherwise write it up under "Open" and say so at the top of the report.
>    Whatever you choose: the read transaction of a snapshot must not be held without bound while the log grows; a snapshot that cannot be written must never stop the instance or slow commits forever; and the telemetry says it (an event for a snapshot given up, with its reason, at Warn once, not a Warn for each cut-off request without end).
> 3. **The write-ahead log after a snapshot is given up** shrinks again as the notes say it does after any snapshot (the checkpoint and `journal_size_limit`): show it.
>
> ## Checks
>
> Hand tests with simulated time for: a link below the limit (given up, retried later, instance serving throughout), a link just above it (finishes), a link that stalls in the middle and recovers, a lease lost during it, `Close` during it, a full disk during it (the existing rule still holds). A planted bug that never gives a snapshot up, found by the core's simulation by its own violation (a read transaction or a log that grows without bound) by more than one in ten of 1,000 seeds, if the simulation's store can be made slow without real time; if it cannot, say why and what covers it instead. The existing planted bugs of snapshots at CI's size; `TestSnapshot_faults`; the hand tests of `internal/core`, `internal/store/...`, `internal/snapshotcheck`, root; every new test under `-race -count=50` and with the machine loaded, since time is involved; `TestJobs`; lint. Record it in `docs/todo/snapshots.md` under a heading of your branch (another branch edits the list "Open, for the lead" there: add your section and leave that list alone).
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording), and have fixes after the review looked at again by one of the two. Write the first step of the diary with the diary skill. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snapshot-giveup/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 300 words: the fault shown (what the test saw on `main`), the remedy and why that one, what a caller sees, commits on a slow link, the planted bug's finds, the review by family with model, commits. Then wait in your tab. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** The brief asked for a test that shows the fault with a fake store and simulated time, a remedy where the cause is, word on whether a large commit has the same fault, one Warn for a snapshot that is given up, proof that the write-ahead log shrinks again, and a planted bug that the core's simulation finds by a violation of its own.
**Inferred intent:** A snapshot is an optimisation, so it must never be the reason that an instance stops.

### What I did

I wrote the test first, in `/internal/core/snapshot_task_test.go`: a store that takes an object at 1 KiB/s, a row of a mebibyte, and a commit a minute for a day. Then I changed `DB.upload` in `/internal/core/upload.go` to an idle timeout that each read of the content starts again, and added `DB.boundSnapshot` in `/internal/core/snapshot_task.go`, which `DB.checkpoint` calls after each commit. A snapshot also ends after ten uploads in a row without an answer, remembers what it has stored, and is tried again a tenth of the option after the commits at its end. The simulation has a workload `slowSnapshots`, a check of the length of the log, and the planted bug `snapshotKept`.

### Why

The two halves of the fault have two causes. The cut-off comes from a timeout that measures size against bandwidth, and the growth from a read transaction with no bound. Only the second remedy bounds the harm, and only the first lets a slow link ever have a snapshot.

### What worked

The fault showed at once on the code of `main`: 288 uploads, 287 cut off, one read transaction throughout, and 743 frames after four hours against 3,219 after a day. The commit had the same cause, and the same change fixed it. The planted bug is found by 578 of 1,000 seeds, with nothing in the control.

### What didn't work

The first limit for the planted bug's check was 400 frames, which no seed reached: with the bug most logs ended between 100 and 300. Without it, 1,000 seeds stayed below 140, so the check is at 200.

The cell of the simulation with stalled snapshots then failed: `the workload reached "event snapshot/superseded" 0 times, and must reach it 1 times at least`. Over 300 seeds the event had gone from 76 seeds on `main` to 48, because an instance that is cut off for up to a minute now gives its snapshot up before it can learn of another one. I shortened the longest cut-off of that workload to 40 seconds, and ran its planted bug `namedOverOther` again: 167 of 1,000 seeds, where it was 162.

### What I learned

The store reads the content only as the connection takes it, so progress can be seen without a change of the store interface. A test of `s3store` with a server that takes one byte and then looks shows it: most of 64 MiB is still unread at that moment.

The size of the file of the log is not its number of live frames, so the tests read `checkpoint.log_frames` from the event.

### What was tricky

The retry had counted from the log at the start of the failed snapshot. When thousands of commits come during a slow upload, that made the next snapshot due at the next commit, so the log would never have started again. It counts from the last commit now.

The request that the give-up itself cuts off is logged as a failed request by `s3store`, which is one more Warn. I left it.

### What warrants review

The choice of the limit: the log may grow by 64 MiB or by the size of the database, whichever is more. The state that `DB.boundSnapshot` and the task share is under `d.mu`. Ten uploads that fail at once take 6.5 seconds, so a short loss of the network gives a snapshot up with a Warn, and the next one is tried a tenth of the option later and sends only what is missing.

### Future work

The last mebibytes of an upload are in the buffers of the connection, out of sight of the timer. That is under "Open" in the section of this branch in `/docs/todo/snapshots.md`.

## Step 2: the review, and what it changed

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of step 1, whose part on the review asks for the skill `fabrik:code-review` with a Claude reviewer on Opus and codex on `gpt-6.3-astra`, and for a second look at the fixes by one of the two.
**Interpretation:** Two reviewers on the whole branch, then codex on the fixes.
**Inferred intent:** The limit has to hold on every path, and not only on the one that the first test took.

### What I did

- The limit is now on all of the write-ahead log, and not on what it grew by since the snapshot began. Both reviewers showed that growth can add up over snapshots that follow each other, and codex that a restart of the log hid its first transaction.
- `DB.boundSnapshot` reads the weight of the log itself before it cancels, so the next snapshot always counts from that commit.
- An upload counts as moving only while the instance serves. Otherwise a spare that took over on the same cache had its log held back for as long as the upload took.
- A snapshot ends after 40 failed requests and not after ten. Ten that fail at once take 6.5 seconds, which a short outage reaches. 40 take 36.5, and an instance that reaches nothing loses a lease of 30 seconds first. The `reason` is `upload_failed`, since a refusal is an answer.
- Two tests raced a commit with the task, and wait for it now.

### Why

Before this branch, each upload ended after five minutes, and with it a snapshot whose instance had lost the lease. An upload without a total lost that bound, so it needed one of its own.

### What worked

With 40 requests, the cell with stalls reached `superseded` again with its old cut-offs, so the change of step 1 to that workload went away. `namedOverOther` is found by 213 of 1,000 seeds, and `snapshotKept` by 512.

### What didn't work

I first ended a snapshot as soon as the lease was lost. `TestDB_Snapshot_lease` failed in "should name the snapshot when the lease was lost and won back while its parts were written" and "should drop the snapshot when another instance has named a newer one", both with `no valid lease: not_holder`. The first is a decision of an earlier step, so I kept it and bounded the upload instead.

The new test of `s3store` broke another one, in about one of 300 runs under `-race`: `TestClient_content/should_write_and_read_a_large_object_with_a_small_heap` with `18 MiB more on the heap at its peak`. My test held 64 MiB in memory, which raised the goal of the garbage collector for the test after it. It now makes the bytes as they are read, and six times 50 runs passed.

### What I learned

A test that measures the heap depends on what the tests before it allocated, also after `runtime.GC`.

### What was tricky

A spare on the same cache is a supported case that no test of snapshots had, and it is the only one where the log that grows is not the log that the writing instance looks at.

### What warrants review

`upload.go`, where the reads start the timer only while the instance serves, and the test with the holder on the cache `a` and on `b`.

### Future work

Left as they are, and listed under "Open" in `/docs/todo/snapshots.md`: a spare that took over while the instance before it reaches the snapshots and not the manifest, a download that verifies a stored object and moves slowly, and the names of stored objects that are kept until a snapshot is written.
