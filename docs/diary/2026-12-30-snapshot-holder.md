# Diary: the holder writes snapshots, and the check of a real log

Steps 3 and 4 of `docs/todo/snapshots.md`: the holder of the lease writes snapshots in the background and names the newest in the manifest, and a command checks a snapshot in a bucket against its log.

## Step 1: The task, the simulation of it, and `internal/snapshotcheck`

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: the holder writes snapshots and names them, and the check of a real log (steps 3 and 4)
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snapshot-holder`, on the branch `snapshot-holder`, new from `main` at 18dfc6f6. Work only there. Commit; push; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/snapshot-holder/` only; delete only that. Five other builders work at the same time on this machine, all in the SQL engine, its driver loop, and the core's write path (`write-cuts` holds touched keys in memory and looks at checkpoints and at which connection reads); you work in the storage side of the core, the format, and the simulation of the core. At most two test processes at once.
>
> **How the heavy checks run:** you run your hand tests, `make lint`, the core's simulation and its planted bugs for what you changed at CI's sizes, and your own new planted bugs at 1,000 seeds. Nothing more at the nightly's sizes. When the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and the line "ready for premerge", and wait in your tab: the lead runs `premerge` in CI and sends you its failures, which are part of this task. Start no workflow. After merging `main`, follow `TestJobs` where it fails (`make test-costs`); raise no time limit.
>
> Read `AGENTS.md` first; its Memory section binds you (formats break freely: no upgrade or migration, raise the version and let the old be refused; nothing for state no writer produces, so no handling of a corrupt manifest or snapshot beyond the refusals the design names; no test depends on timing or skips itself; JSON through `encoding/json/v2`; tests against a real bucket fail without credentials and skip only under `-short`). Then `docs/spec.md` (what it says on snapshots, the lease, and the log), `docs/todo/snapshots.md` in full: **it is your requirements** ("Decided with Markus", "The format", "Writing a snapshot", "Naming it", "Failures", "Trust by testing", "Telemetry", and "Steps": steps 1 and 2 are built, you build 3 and 4 exactly as written there, with the checks each step names), `docs/todo/storage-core.md`, `internal/core/README.md`, and the research the snapshots file links. Use fabrik's `go`, `git`, `observability`, and `diary` skills; write the first step of the diary from this brief.
>
> ## Scope
>
> - **Step 3, the holder writes and names:** as the document says, with `Manifest.Snapshot`, the task through `host.Go`, when a snapshot is due, the failures, and the telemetry the document lists. A snapshot is trusted because s4ql wrote it (the owner: "We need to trust the snapshot because our engine wrote it. But obviously, we need to test it very thoroughly"), so the weight is on the invariants and planted bugs of "Trust by testing": every one the document names for writing and naming, each found by the simulation at 1,000 seeds by a narrow symptom, more than one seed in twenty.
> - **Step 4, the check of a real log:** `internal/snapshotcheck`, as written, with its checks against logs with each planted bug of the content and a clean one.
> - **Not in this branch:** step 5 (opening from a snapshot in production) and step 6 (on by default); a standby that follows the log; discarding commits before a snapshot (every commit is kept). Writing snapshots stays off unless the option the document names turns it on.
> - The thresholds the document gives (1,000 commits, 64 MiB) and the growth of the write-ahead log while a snapshot's read transaction is open "need measuring": measure what you can without a clock on this loaded machine (pages of the log, bytes, counts) and write down what a run on an idle machine must measure; do not tune them.
> - Where the document leaves a detail open, decide it by its rules and SQLite's and record it in the document under a heading for this step; where it leaves a question of design open that changes the format or what a caller sees, ask.
>
> ## Review and report
>
> fabrik's `code-review` skill, two reviewers: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt: "can a snapshot be named in the manifest before all its parts are stored", "can a snapshot hold a state that no commit of the log gives", "can the task outlive `Close`"). Fix what matters, each with a test that fails first.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snapshot-holder/report.md`, first line `STATUS: question` with "ready for premerge" (or a real question), under 450 words: what is built against each sentence of steps 3 and 4; the details you decided; the invariants and planted bugs with rates; what the check of a real log found on the logs it ran; the telemetry; what must be measured on an idle machine; what a caller sees (an option; nothing by default); the review by family with model and commit; open points; commits.

**Interpretation:** Build steps 3 and 4 as the document says, with writing off by default, and give most of the weight to the invariants and the planted bugs of naming.

**Inferred intent:** A fault in the writing of a snapshot should be found while nothing depends on snapshots, before step 5 lets an instance open from one.

### What I did

I gave `Manifest` in `/internal/format/manifest.go` the optional field `snapshot`, moved the upload of an object that is named by its content to `/internal/core/upload.go`, which commits and snapshots share, and wrote the task in `/internal/core/snapshot_task.go`. A renewal of the lease carries the name of a snapshot, by a change of `newFlight` in `/internal/core/lease.go`. `s4ql.Options.SnapshotCommits` turns it on.

`/internal/core/scratch.go` is a cache without an instance. The simulation uses it to replay the log to each snapshot that a manifest ever named, and `/internal/snapshotcheck` uses it on a bucket. The simulation got three cells with snapshots, and the three planted bugs that waited for this step.

### Why

The document gives the order: snapshots are written and compared before any instance opens from one.

### What worked

The traces of the seven older workloads kept their hashes with the task in the code, which shows that nothing changes while the option is off. Reading a named snapshot back with a decoder that shares no code with the writer found the planted bugs by narrow symptoms.

### What didn't work

- `DB.Snapshot` returned "context canceled" when the instance had stopped. It returns the error of the stop now.
- The first run of `snapshotUnpinned` panicked with "sqlite: connection is closed" in `unpin`, which used a connection that a stop had closed.
- `namedOverOther` was found by 1 of 200 seeds in the first workload. Two holders must write at once, with the lease going away and coming back. A workload in which one node alone stalls for three minutes, with leases of 20 seconds, found it with 36 of 200.
- The planted bug `commitsMiscounted` was not found by `internal/snapshotcheck` at first, because the cache that wrote the snapshot of the test had never replayed a commit. The log of the test now has both.
- `make lint` failed in the new command with `Error return value of fmt.Fprintf is not checked (errcheck)`, and `simlint` refused `context.Background`, `host.New`, and `iter.Pull2` in it. The command writes with a `log.Logger` now, and is in the list of exempt commands.

### What I learned

SQLite starts its write-ahead log from the front only when no reader is open at a commit. Snapshots that follow each other without a pause therefore let the log grow as one long snapshot does: 10,699 frames after 5,000 commits, against 1,048 without a snapshot.

### What was tricky

The naming. A renewal of unknown outcome from before the snapshot is sent again without the name, so the task looks at the manifest and repeats. A lease that is lost while the name waits clears it, but one that is lost and won back during the uploads does no harm if the base is still named.

### What warrants review

`snapshotWork.publish` and `newFlight`, which decide what a manifest names, and `run.verifyHistory`, which checks it. The rule of when a snapshot is due is in bytes, and `TestSnapshotDue` holds its edges.

### Future work

Opening from a snapshot is step 5, and the default of 1,000 commits is step 6. `docs/todo/snapshots.md` lists what an idle machine must measure. The check has not run on a real log.

## Step 2: Self-review

**Author:** builder

### Prompt Context

**Verbatim prompt:** The section "Review" of the brief in step 1.

**Interpretation:** Two reviewers, Claude on Opus and codex on `gpt-6.3-astra`, each with three narrow topics: a snapshot named before its parts are stored, a snapshot of a state that no commit gives, and a task that outlives `Close`.

**Inferred intent:** Reasoning over the paths that the simulation reaches only by chance, from two model families.

### What I did

I ran both on each topic over the diff at 14ce82947. Neither found a fault on the first two topics. On the third I fixed three things: the error of a superseded snapshot is `core.ErrSuperseded` and documented, a call with a context that is done starts no task, and the gate of `BenchmarkDB_Snapshot` ends with its context.

### Why

An error that the doc comment does not name cannot be told from an unknown failure.

### What worked

One topic for each prompt. The reports follow the paths and say why each is safe, which can be checked.

### What didn't work

The first test for a context that is done passed without the fix, because it looked for an event, and a task that ends that early leaves a span alone. With the span it failed: `outcome="failed"`, `exception.message="context canceled"`.

### What I learned

A renewal of an earlier `DB.Snapshot` whose answer was lost can be found applied during the next one. The next one is then dropped although it is newer. The manifest is right, and the next due snapshot replaces the older one.

### What was tricky

Three findings of codex are true and left. A snapshot whose context ended can still be named until the call returns, and is then reported as failed. The name is of a whole snapshot, and the caller learns that its context ended. A stop that comes after the name is in the manifest is not reported by the call, as with a commit.

### What warrants review

Those three, in `DB.Snapshot` and `snapshotWork.renew`.

### Future work

None from the review.

## Step 3: The failures of CI

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> Lead here. Pull request #461 on your head 89871f05: CI failed four jobs (asan-core (1), asan-core (2), test-core (1), sql-engine (4)) and premerge run 52749493241 failed one, whole (counts-simulation). Read their logs with gh (gh pr checks 461; gh run view --job <id> --log-failed, filtered: never print a whole log; premerge: gh run view 52749493241 --json jobs), find each cause, fix it with the cause shown, and say which were yours and which were there before you (compare with main's last run if in doubt). A count that changed because your snapshots profile draws more is recounted with make recount PROFILES=<name>, not edited. Keep to one test process on GOMAXPROCS=3. Then push, update the report with a section on these failures, and wait again with STATUS: question, ready for premerge.

**Interpretation:** Show the cause of each failure before changing anything, and recount only what a recount explains.

**Inferred intent:** The branch lands without a test that fails by chance.

### What I did

Three tests of `/internal/core` looked for the task that writes a snapshot before the lease task had started it. They wait with `synctest.Wait` now. The counts of the profile `snapshots` in `/internal/engine/testdata/reached/TestSimulation` were taken again with `make recount PROFILES=snapshots`.

### Why

The lease task calls `DB.considerSnapshot` after it has said that the instance serves, so `DB.Wait` can return before the task exists. `ReadTx.writeSnapshot` yields before each table, and the engine's simulation writes its snapshots through it.

### What worked

A delay in real time before `considerSnapshot`, made with `syscall.Select`, gave CI's failures at every run. A recount without the yield left every file as it was on `main`, which shows that the yield alone moved the counts.

### What didn't work

A delay on the fake clock made `TestSnapshot_faults` fail with "the close waited for the store", which was the delay's own doing. `TestOptions_SnapshotCommits` did not fail with the delay at first, since its first snapshot held the fifth commit and not the fourth. With the fourth awaited it failed as in CI: `Expected "5", but got "4"`.

A run of 20 rounds under the race detector ended with `panic: test timed out after 10m0s`: `TestSnapshot_replay` takes 45 seconds in each.

### What I learned

A goroutine in a system call does not count as blocked in a bubble of `synctest`, so a delay by a system call widens a race without moving the fake clock.

### What was tricky

The local runs had passed each time, because on this machine the lease task always came first.

### What warrants review

The changed counts. `order: random: ok` is no longer reached by the profile in the default environment.

### Future work

None.
