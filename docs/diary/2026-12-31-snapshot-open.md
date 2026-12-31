# Diary: an instance with an empty cache opens from a snapshot

Step 5 of `docs/todo/snapshots.md`: `DB.catchUp` starts an empty cache from the snapshot that the manifest names, and the log takes the place of a snapshot that cannot be used.

## Step 1: The load in a catch-up, and the fallback

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: an instance with an empty cache opens from a snapshot (step 5 of snapshots)
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snapshot-open`, on the branch `snapshot-open`, new from `main` at 4cb708de. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/snapshot-open/` only; delete only that. Two other builders work on this machine (one in the SQL engine's rules for reals, one in the core's write path (how a transaction holds keys, the row of the cache's position, replay of indexed tables): keep out of `Tx`'s write path and of the engine beyond what this brief names): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours, your own planted bugs at 1,000 seeds, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite (`TestSeedReplays`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you what fails; that is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`).
>
> Read `AGENTS.md` first; its Memory section binds you (strict and refuse; a refusal names the form only; formats and the cache's layout break freely, with the version raised and no upgrade; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `docs/todo/snapshots.md` in full: it is the design, agreed with Markus, and your list ("Opening from a snapshot", "When the snapshot cannot be used", "Trust by testing", "Telemetry", "Steps", and what steps 1 to 4 decided while building); `docs/spec.md`; the README of `internal/core`; `internal/core/snapshot.go` and its tests; `internal/snapshotcheck`.
>
> ## Build: step 5 as the notes describe it
>
> - **`DB.catchUp` on an empty cache starts from the snapshot** that the manifest names, when it names one, and then replays the commits after it; an instance with a cache opens as before. Parts are streamed into the transaction, each in a savepoint, with a second download where one breaks off or does not match its name; the lease is renewed on the way; the checkpoint follows the load. Everything under "Opening from a snapshot" that step 2 left for "opening": the second download, the savepoint per part, the renewal during a load.
> - **The fallback** ("When the snapshot cannot be used"): the log takes its place, with the event the notes name, and the instance does not stop as it does for a damaged commit. A snapshot of a newer format version than this build reads is refused with the error that is there for it; build nothing else for snapshots that no writer of s4ql produces.
> - **Telemetry** as the notes' section says: the events and spans of a load and of a fallback, with their attributes, tested in `TestSpans` and the events' tests.
> - **The default stays none** (step 6 turns snapshots on, later). `Options.SnapshotCommits` is unchanged.
>
> ## Checks, as the notes list them for step 5
>
> - Invariants a and f in every run of the core's simulation; the rest of the planted bugs of the load and of `TestSnapshot_faults`; the engine's share (the profile `snapshots` opens instances from snapshots, and its planted bugs are found). Each new planted bug: found at 1,000 seeds by more than one in twenty, by its own violation; controls clean.
> - **The equivalence that carries the trust:** for generated logs (the core's and the engine's simulation workloads, with every schema change the engine has: added, dropped, and renamed columns, indexes created and dropped, unique sets, foreign keys with cascades, tables dropped and created again under the same name), an instance opened from a snapshot plus the commits after it and one opened from the log alone hold the same cache, compared by content as `snapshotcheck` compares, at every commit where a snapshot was named. Run it as a search of your own beyond the tests: 20,000 generated logs, and say how many held each kind of schema change.
> - **Measurements** (build them as benchmarks or a small tool; run them once for orientation and say that the machine was not idle; the lead repeats them idle): an open of 2,000 commits with a store that takes 10 ms a round trip, by the log (the study measured 20 s) and from a snapshot; an open of a database of 1 GB from a snapshot, with the peak of the disk and of the write-ahead log; what 64 MiB parts and 1,000 commits mean for both. Record them in the notes under the step, and say whether "twice the disk during a load" matters.
> - The real-bucket tests (`TestOpen_realBucket` and that of `snapshotcheck`) fail on this machine for missing credentials and run in CI: extend them so that CI opens an instance from a snapshot on the real store and compares.
>
> Update `docs/todo/snapshots.md` (step 5 built, what was decided while building, what was measured), the README of `internal/core`, and `docs/roadmap.md` where it names snapshots. Leave `README.md` and `site/` alone.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first; a finding about state that no writer produces is recorded as left. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snapshot-open/report.md`, under 400 words: what a caller sees; how the load and the fallback work in three lines each; the invariants and planted bugs with rates; the search's numbers by kind of schema change; the measurements (machine not idle); what was decided while building; the review by family with model and commit; open points; commits.

**Interpretation:** Build step 5 as the notes describe it, and give most of the weight to the comparison of an open from a snapshot with one by the log.

**Inferred intent:** A cold open should no longer cost a round trip for each commit of the log, and Markus must be able to trust a cache that came from a snapshot as he trusts a replay.

### What I did

`DB.catchUp` in `/internal/core/catchup.go` fetches the head of the snapshot, walks the log back to its commit, loads the parts, checkpoints, and applies the commits after it. The head, the load, the fallback, and the event `snapshot_unusable` are in `/internal/core/snapshot_open.go`, and `snapshotLoad` in `/internal/core/snapshot.go` puts each part in a savepoint. `readHead` of the holder shares `DB.fetchObject` with it.

The core's simulation starts instances again on an empty cache, damages downloads of snapshots, and holds the invariants a and f. The engine's profile `snapshots` opens instances from the snapshots that its instances name. `coretest.LogAlone` is a store whose manifest names no snapshot, so that a test can open the same database by the log. `loadThenAll`, `loadPartTwice`, and `fallbackFromCommit` are planted.

I wrote a search outside the tests, which is not committed, and two benchmarks, which are. The write-ahead log now has a limit of 64 MiB after a checkpoint (`openConn` in `/internal/core/cache.go`).

### Why

The notes give the order and the fallback. The limit of the write-ahead log is mine: the benchmark showed that a load leaves the log at the size of the database, and SQLite keeps it there until the last connection closes.

### What worked

The invariant that a snapshot is never unusable without an injected fault found each planted bug of the load by a narrow symptom, and the clean seeds found nothing. The search compared 199,350 opens over 20,000 logs, and none differed from a replay.

### What didn't work

- The first run of the search was wrong and looked right. It printed "20000 logs (12816 with a named snapshot)" and "0 unlike", but only 81 logs renamed a column. My harness ran each text through `Conn.ExecNamed`, which refuses a text of several statements with "not supported: second statement (at offset 281)", so the profiles `snapshots` and `alterdrop`, whose openings are such texts, made empty logs. With `Conn.ExecAllNamed`, 19,932 of 20,000 logs name a snapshot. The counts by kind of change showed it, not the result.
- `coretest.LogAlone` at first wrote the manifest back without the name, so the instance after it failed with "the manifest names no snapshot". It puts the name back in each swap now.
- Three planted bugs had seeds with a symptom that was not listed, at 1,000 seeds and not at 60: `loadPartTwice` in seed 61, where a transaction scanned a row whose key the damage had changed; `loadThenAll` in seed 34, "the log is broken: it creates the index"; and `fallbackFromCommit` in seed 66, where the snapshot was of the head, so that nothing was left to apply and the cache stayed empty. In the engine, two seeds each of `snapshotPartCut` and `loadCommitsEarly`. Each is what its bug does, and its symptom is listed with the seed.
- `TestSimulation_plantedBugs/walkKept` failed with "seed 0 found something else: [a catch-up found the cache at another position than its own": the new invariant catches an old bug earlier. Its symptoms have it now.
- "the longest of the 5 shards of the job simulation-core of Nightly takes 44 minutes by testdata/costs.tsv, and 64 on a slow runner": three planted bugs more need a sixth shard, in `/.github/workflows/nightly.yml`.

### What I learned

SQLite truncates its write-ahead log only when told to, and with `journal_size_limit` only at the first commit after the log starts again. An open costs a round trip for each commit after the snapshot, about 11 ms each at 10 ms a round trip, so the number of commits between two snapshots decides the time of an open of a small database, and the size of the parts does not.

### What was tricky

An error during the load can be one of the store, of the bytes, or of the cache, and each has another answer: again, the fallback, or a stop. A rollback to a savepoint is wrong after a local failure, since SQLite may have rolled the whole transaction back, so `snapshotLoad.part` looks at the class of the error and at `Autocommit` first.

### What warrants review

`snapshotStart.usable` and `unusable`, which decide what falls back; `snapshotLoad.part`; and `walkBack` in `DB.catchUp`, where a log that does not hold the commit of the snapshot stops the instance. `BenchmarkDB_catchUp_snapshot` and `BenchmarkDB_catchUp_large` need a run on an idle machine.

### Future work

Step 6, snapshots by default, and the numbers that it needs from an idle machine. An instance that is never written to after a load keeps the large write-ahead log.

## Step 2: Self-review, and what it changed

**Author:** builder (Opus)

### Prompt Context

**Verbatim prompt:** "Review with fabrik's `code-review` skill (`fabrik:code-review`), two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first; a finding about state that no writer produces is recorded as left."
**Interpretation:** One round of review over the whole branch, then fixes for what matters in practice.
**Inferred intent:** A fault that the generated checks cannot show, because they share an assumption with the code, should be found by a reader.

### What I did

A Claude reviewer on Opus read the whole diff, and codex on `gpt-6.3-astra` read it three times: the load, the fallback and the walk, and the checks. Neither found a way to commit a part of a snapshot, or a fault in the order of the walk.

### Why

The simulation and the fake stores damage bytes and leave the checksum of the store out, so no run could show what a real store reports.

### What worked

Narrow prompts. The most serious finding came from the prompt on the fallback alone: on a real store a damaged object fails its read with the SDK's "checksum did not match", and not with `format.ErrNameMismatch`, so the fallback would never have run, and the open would have tried forever. `s3store` gives `store.ErrChecksum` for it now, and the core counts it as damage.

### What didn't work

- An instance that a renewal stopped during the load, for a manifest of a newer version, logged `snapshot_unusable`, since its error wraps `format.ErrNewerVersion`. The test for it failed for the wrong reason twice, because a canceled download ended the load first; it needs a store whose content keeps coming after the stop.
- `Options.SnapshotCommits` of the engine's simulation was `1 + seed%4`, and the seeds of a profile are 32 apart, so it was 3 in every run. It varies now, and the counts of the profile were taken again.
- I put a kind in a `.kinds` file with the prefix `reached: ` both there and in the call that counts it, which adds the prefix itself: "reach "reached: snapshots: open from the snapshot that the manifest names, of the last commit" 0 times together in their files".
- At 1,000 seeds two more symptoms showed that were not listed: `loadPartTwice` in seed 835, "does not hold what the log does", where the row with the damaged key went into the next snapshot, and `fallbackFromCommit` in seed 298, where every commit of an instance with an empty cache was refused. Both are listed now. The rates after the merge with `main` are 989, 196, and 445 of 1,000.
- `go test ./...` in `/bench` failed with "Expected "        "prepared": 30,", but got "        "prepared": 31,"": the pragma that limits the write-ahead log is a statement more when the cache is opened. The counts were taken again.
- CI failed in `TestJobs`: "the longest go test of the job asan-core takes 5m18.55s, and up to 7m41.8975s on a slow runner, which is more than half of its limit of 15m0s". The three new bugs of this branch and the three of `main` each fit alone, at 449.6 of 450 seconds, and not together. I had run `TestJobs` after the merge in `/internal/core` and `/internal/engine`, which have no such test, and go test says "ok" for that; it is in `/internal/testshard/shardtest`.
- The checks had gaps that could hide a fault: an excuse for a damaged object lasted for later opens, and nothing required that the instance compared with the replay had started from the snapshot. Both are closed.

### What I learned

A fake store that damages content must also say so as the real one does, or the code behind the real error is never run.

### What was tricky

The error of the AWS SDK for a wrong checksum has no type. `s3store` tells it by a read that has given the whole content and then fails with another error than `io.EOF`, while the context lives.

### What warrants review

`body.Read` in `/internal/store/s3store/content.go`, and `unusable` and `damagedObject` in `/internal/core/snapshot_open.go`.

### Future work

`DB.download` of a commit object has the same gap as the snapshot had: it stops for damage by the name alone. It is an open point in `/docs/todo/snapshots.md`. Left on purpose is the write lock that a load holds on a cache that two instances share.
