# Diary: snapshots on by default

Snapshots were written only where `Options.SnapshotCommits` asked for them. This is step 6 of `/docs/todo/snapshots.md`, which turns them on for everyone, after a log in the real bucket had been checked and the nightly had passed with opens from snapshots.

## Step 1: The default, and what moves with it

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: snapshots on by default (step 6)
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snapshots-default`, on the branch `snapshots-default`, new from `main` at 072bc6e0. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/snapshots-default/` only; delete only that. One other builder works on this machine (`rare-bugs-2`, on the generated checks of the engine in `internal/sql/stmt/stmttest` and the lists of the engine's planted bugs; you own the core, the root package's options, and the documents named below): one test process at a time, with `GOMAXPROCS=4`; hold your runs when the lead asks. No full run at the nightly's sizes locally, and no mutation round.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; nothing for state that no writer produces; **formats and the public API break freely: no upgrade, no migration, no application considered**; the README is lean and only its "Status" is yours; the site in `site/` is not yours; `docs/spec.md` is never edited by a builder: if it needs a change, say so in the report with a proposed sentence), then `docs/spec.md` (the entry "A snapshot shortens opening, and replaces nothing"), and `docs/todo/snapshots.md` in full: the steps, what each decided, `Options.SnapshotCommits` ("1,000 by default once step 6 is in, and negative for none"; "The default is none, and so is a negative number, until step 6"), the rule for when a snapshot is due, and the measurements.
>
> ## What is met
>
> Step 6's conditions, as the notes state them, and what the lead adds:
> - **Step 4 has run on a real log:** on 2027-01-02, run 53315691978 of the nightly's job `snapshot-log` (merged as #492, `TestRealLog` in `internal/snapshotcheck`) wrote a log of a generated workload to the real bucket and passed in 62 minutes: 44 snapshots, each compared with the log; instances that took over after one was closed and one was stopped in the middle of an upload; two instances, one from the newest snapshot and one by the log alone, gave the same answers to 475 statements and held the same after 150 commits more; 3,393 creates, 10,858 reads, and 3,054 swaps of the manifest, 1.9 GB up and 4.1 GB down. The notes planned this run on an application's log; the lead decided on a log of s4ql's own workloads instead. Write this into the notes at step 4.
> - **Step 5 has passed some nights:** the nightlies of 2026-12-31 to 2027-01-02 passed with it.
> - Three mutation rounds over `internal/core/snapshot*.go` (#484, #485, #487): 1,436 mutants, score 96.2 % before the last branch settled its 44 survivors.
> - Measured on an idle machine on 2027-01-01 (in the notes): an open from a snapshot and 1,000 commits takes 12.0 s at 10 ms a round trip against 23.9 s for 2,000 by the log; commits a second are about 19,000 with no snapshot and 12,000 to 13,000 with snapshots written back to back.
>
> ## The task
>
> 1. **The default.** `Options.SnapshotCommits` of zero means 1,000; a negative number means none; in the core and in `s4ql.Options`, with their doc comments. Everything that the notes say changes at step 6 changes: the sentence "there are no snapshots" in the README of the core, the section "Status" of `README.md` (what is built, in its few lines; "snapshots on by default" leaves "Next"; put nothing else there), `docs/roadmap.md` where it lists this, and the notes themselves (step 6 built, with what you decided; take out what is no longer open).
> 2. **What moves.** The simulations, the generated checks, the benchmarks in `bench/`, and every test that opens an instance now run with snapshots unless they say otherwise. For each kind decide and say: does it keep the default (so that snapshots are exercised everywhere), or does it turn them off because it measures or counts something that a snapshot would disturb (a count of requests to the store, of objects, of spans and events, a benchmark that must stay comparable with its earlier results)? The rule: **keep the default wherever the test's subject allows it**, and where a count moves because a snapshot is now written, move the count with the cause shown, not the option. The benchmark suite (`bench/`) keeps its results comparable: say what you did there and why. The simulations' own floors and reached-forms counts: recount with the cause shown (`TestJobs`, `TestReachedFiles`, `make recount` where the core has it).
> 3. **What a caller sees.** With the default, an instance writes a snapshot after its first 1,000 commits (or a MiB of log for each commit's weight, as the rule says) and then as the rule says; the bucket gains the snapshot's objects; an open on an empty cache starts from it. Check the telemetry a caller gets for it (the events and spans of a snapshot's write and of an open from one; levels: nothing above Info for a snapshot that is written as planned) and the log lines at the default level: a caller who changes nothing must see nothing alarming. Check `Close` during a snapshot's write (it was made quiet in #479: still so with the default), and an instance that serves only reads, or commits fewer than 1,000 times: it writes none, and says nothing.
> 4. **Old snapshots.** Say what happens to the objects of snapshots that a newer one supersedes (the notes have the rule, and whether anything removes them). Build nothing new for it; if the default makes a bucket grow without bound in a way the notes did not decide, write it up under "Open" with the numbers (bytes for each 1,000 commits at a database of 1 MiB, 100 MiB, 1 GiB) and say so at the top of the report: the lead decides.
>
> ## Checks
>
> The hand tests of the root package, `internal/core`, `internal/snapshotcheck`, `internal/engine` (they open instances), and the driver check; the core's simulations and all their planted bugs at CI's size **with the default on** (each planted bug of snapshots still found by its own violation by more than one in ten of 1,000 seeds; say the fewest in any 100 in a row), and the other planted bugs of the core at CI's size, since their runs now write snapshots; three engine profiles' shards; a test that an instance with the default writes its first snapshot when the rule says and that one with a negative option never does; `TestJobs`, `TestReachedFiles`, replays, pins, `internal/sql/mutation`, lint. Costs: if CI's jobs get longer because every instance now writes snapshots, measure one shard before and after and say so (the cost table, `testdata/costs.tsv`, is refreshed from CI's runs after the merge).
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording), and have fixes after the review looked at again by one of the two. Write the first step of the diary with the diary skill. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snapshots-default/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 350 words: anything about old snapshots or the spec first; which tests keep the default and which turn it off, with the reason for each kind; the counts that moved and why; what a caller sees; the planted bugs' finds; the cost of a shard before and after; the review by family with model; commits. Then wait in your tab. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** change the meaning of 0 from none to 1,000, find everything that relied on the old meaning, and show that a caller who changes nothing sees nothing alarming.

**Inferred intent:** shorten the open of an empty cache for every database, without a surprise in the log, in the bucket, or in the checks.

### What I did

- `/internal/core/core.go` gives 1,000 for 0. `/internal/core/snapshot_task.go` starts nothing for a negative number.
- Everything that meant "none" by 0 says -1 now: the controls of the planted bugs, the replays at the end of a run in both simulations and in `TestRealLog`, the benchmarks of the core and of the engine, the suite in `/bench`, and the site's simulator.
- `TestOptions_SnapshotCommits` in the core and `TestOpen` in the root package run the default itself: nothing at 999 commits, a snapshot at 1,000, none with -1, and an open from it on an empty cache. `TestOptions_Logger` closes an instance in the middle of its first snapshot by default.
- The documents that the notes named, and a section for step 6 in `/docs/todo/snapshots.md`.

### Why

A log of 1,000 commits is rare in a test, so a test that passes says little about the default. I therefore looked at three things beside the tests: which tests reach it (a probe that wrote the stack whenever a snapshot began by default), what the simulation does when it is reached all the time (a default of 3), and what the bucket gains over 5,200 commits.

### What worked

With a default of 3, every cell of the core's simulation wrote snapshots and opened from them, without a violation. That is better evidence for the default than the runs with 1,000, whose logs have some ten commits.

### What didn't work

- The brief expected the other planted bugs to write snapshots now. They do not: no run of a simulation reaches 1,000 commits. No count moved either.
- With a default of 3, two checks of the simulation failed, neither for a fault: `the workload reached "event catch_up from its spool in part" 0 times, and must reach it 1 times at least`, and `seed 9 found something else: [the snapshot 42ec6ec3... of commit 16 says that the log has 16 commits of 2496 bytes, and it has 2648 bytes ...]` for `spoolSkipped`, which is that bug seen by another check.
- With the default, the suite in `/bench` failed on `Expected "        "prepared": 35,", but got "        "prepared": 36,"`: the read of the counts is one statement more. The suite writes no snapshots, so its count stays.
- The engine's tests ran into the timeout of 10 minutes of `go test` at the first try, on a loaded machine: `FAIL	maragu.dev/s4ql/internal/engine	600.456s`. With `-timeout 50m` they passed in 849 s.
- `TestCursor` failed once under the race detector, in the first shard of `test-core` that I ran with the default. Its message was filtered out of the log, and with the pause below it was `index_test.go:2303: Expected "true", but got "false" (type bool)`: the scan never saw the fault that was set for it. 60 runs of it alone passed. A pause of 100 or 500 µs in the lease task, between the moment when the instance serves and the read of the counts for a snapshot, made it fail again, and one of 1.5 or 20 ms did not, since the scan had ended by then. So the default had brought a read of the cache into every open, after `Wait` had returned. The counts are read before that now, and a test fails each read of an open in turn and requires that an instance that served goes on.

### What I learned

The rule bounds what an open fetches, and not what the bucket keeps. For a database of a GiB or more whose rows change anywhere, it stores about a MiB for each commit, where the commit itself is 300 bytes.

### What was tricky

Nothing failed where a test meant "none" by 0, because 1,000 is never reached there. They had to be found by reading.

### What warrants review

The table of what older snapshots take, under "Open, for the lead" in `/docs/todo/snapshots.md`. It was measured with a store that counts bytes and keeps none, and the program is not in the repository.

The link that is too slow for a part, in the same section. It was read in the code, and nobody ran it.

Two reviewers read the diff: Claude on Opus, and codex on `gpt-6.3-astra` at effort xhigh. What they found:

- **Both: the new check in `TestOpen` depended on timing.** It closed the instance as soon as the manifest named the snapshot, and a close before the answer of that swap cuts the snapshot off and logs it at Info. Claude showed it with a pause of 5 ms between the two. The test waits for the event of the snapshot now.
- **Both: "an instance that only reads writes none" was wrong.** An instance looks when it starts to serve too, so the first open of a log that is long enough writes a snapshot.
- **codex, serious, and true by the code: an upload that times out is sent again forever.** It is in the notes for the lead, since the default brings it to everyone, and the remedy changes what step 3 decided.
- **codex: the brief counts one night too many.** The nightly of 2026-12-31 ran at 4f6df36d, before step 5 landed. Step 5 had passed two nights, and not three.
- codex: the reader of `BenchmarkDB_catchUp_large` still wrote snapshots, and the totals of the run in the real bucket leave out the process that was killed.
- Claude: what commits cost beside a snapshot, and the disk that writing one takes, were missing from what a caller sees.

Claude looked at the fixes twice more, and codex did not. It found that "up to about 65 MiB" of disk was no bound for large rows, which the comment now says, and that the new test of an open passed with the old order of the read in 20 of 20 runs, since it relied on what `Wait` had returned. The test looks at whether the instance had begun to serve now, which a stop does not change, and the old order fails it every time.

### Future work

What becomes of older snapshots is the lead's decision.
