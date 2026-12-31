# Diary: the pages and keys of a small write

## Step 1: Measure what remains after the fourth round

**Author:** core-writes

### Prompt Context

**Verbatim prompt:**

> # Brief: what a small write still costs in the core
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/core-writes`, on the branch `core-writes`, new from `main` at 4cb708de. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/core-writes/` only; delete only that. Two other builders work on this machine (one in the SQL engine's rules for reals, one in the core's opening from a snapshot (`DB.catchUp`, the load in `snapshot.go`): keep out of both; your ground is the write path of `internal/core` (`Tx`, the commit, replay, the cache's own tables)): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours, your own planted bugs at 1,000 seeds, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite (`TestSeedReplays`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you what fails; that is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`).
>
> Read `AGENTS.md` first; its Memory section binds you (strict and refuse; a refusal names the form only; formats and the cache's layout break freely, with the version raised and no upgrade; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `docs/todo/statement-cost.md` in full (four rounds of cuts, and "Open", with "From the profiles of 2026-12-29"); `docs/research/profiles-2026-12-29.md`; `bench/README.md` (the suite, its counters, `make bench`, `make bench-profile PROFILEOUT=<dir>`: profiles are taken on Linux in a container, since macOS profiles are unusable for shares); the README of `internal/core`; pull request #463 (`gh pr view 463`), which held touched rows in memory and proved by hashes that no commit object changed.
>
> ## The four open items, each to be explained first and cut where a cut is sound
>
> 1. **Every commit writes the page of `s4ql_cache`,** the position of the cache: one page of each small write beside the 1 to 9 that SQLite writes. Find out whether the position can move with the commit without a page of its own (in a page the commit writes anyway, or in SQLite's header fields, or by another layout), keeping what the row guarantees: the position and the rows change in one transaction of the cache, also in replay, and a crash at any point leaves a cache that knows where it is. If no layout saves the page without weakening that, say so with the reason and leave it.
> 2. **A replay of a table with an index that is not unique uses `insert or replace`,** and so writes every index entry of a row again. Replay knows from the commit object what changed; make it write what changed, as #463 did for the update of a transaction, with the same bound on the number of statement shapes.
> 3. **The keys that a statement collects before it changes their rows still go through a temporary table,** `Tx.Keys`. Hold them in memory up to a bound, then the temporary table, as #463 did for touched rows; the order in which the keys come back must not change.
> 4. **A read reads pages again after each commit, because it has another connection than the write** (4.33 against 1.00 page misses for a read by key). #463's builder confirmed it and stopped: reads on the writing connection would block writes. Study what else serves: SQLite's shared cache is not it (deprecated, and it changes locking); look at what the page cache of a WAL reader keeps across a new snapshot of the log, at a larger or shared `mmap`, and at whether the misses are the WAL index or the pages themselves. Measure before designing. If the remedy changes how connections are held or what a reader can see, stop and put it to the lead as a question with the measurement; do not build it.
>
> ## What must hold, and how it is shown
>
> - **No commit object changes by a byte,** shown as #463 showed it: hashes of the commit objects of the savepoint, differential, and simulation tests before and after, with the count compared; and the cache after replay holds the same content (compare as `internal/snapshotcheck` compares).
> - **Each cut has planted bugs of its own** (a key forgotten, keys in another order, the position left behind by one commit, a replayed row that keeps a stale index entry or loses one), found at 1,000 seeds of the core's simulation and of the engine's by more than one in twenty, by their own violation, controls clean. Crash points: the core's simulation cuts a write off at every file operation; say that it reaches the new code.
> - **Counters before and after** for every operation of the suite that writes (`make bench BENCHFLAGS='-scale small'` prints statements prepared, calls into C, objects, file writes, pages): times are not comparable on a loaded machine, counters are. Profiles for the shares, once before and once after.
> - The cache's layout may change: raise its version, and let an old cache be refused with the error that is there for it. No upgrade.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first; a finding about state that no writer produces is recorded as left. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-core-writes/report.md`, under 400 words: for each of the four items: what the cost was (measured), what was cut or why not, and the counters before and after; the proof that no commit object changed (counts); the planted bugs with rates; what the study of item 4 found and, if it needs a decision, the question with its measurement; the review by family with model and commit; open points; commits.

**Interpretation:** Measure each cost separately. Keep the position atomic with the rows and keep the bytes of every commit. Leave a change to the use of connections for a design decision.

**Inferred intent:** A statement that touches few rows should do little more local work than its writes require.

### What I did

I took the small counters and the medium Linux profiles of the four workloads with writes at `4cb708de`. I counted reads in a scratch build of the pinned SQLite and frames with its WAL hook. I changed `/internal/core/replay.go` to let SQLite leave unchanged index columns alone and `/internal/core/tx.go` to keep small sets of primary keys in memory. The sets share 256 KiB per transaction and spill independently. A set ordered by other columns still uses its two temporary tables.

### Why

An update to one leaf need never touch another particular page. Even a header change wrote an extra frame. The two application fields in the header would hold eight bytes together, where the head alone takes 32 in binary. The position and rows still commit together. The layout and its version stay as they were.

### What worked

With two unchanged indexes, replay now wrote two frames for one row and its position, three when one index changed and four for an insert. The test compares the snapshot name after each commit with the name from the writing instance. The two new paths also run in the cases in `/internal/core/index_test.go` that fail one file operation at a time.

### What didn't work

The small run of `make bench` first gave `bench: the directory for the result, /Users/maragubot/scratch/s4ql/core-writes/before, does not exist`. I created it and repeated the run. The first compilation of the header probe with `cc -Iinternal/sqlite -O1 "$S/position.c" -o "$S/position"` gave `fatal error: 'sqlite3.c' file not found`. Adding `-Iinternal/sqlite/c` found the pinned source. Before the changes, the replay test counted four frames where it wanted two, and the small set made one temporary table where it wanted none.

### What I learned

In the read probe a transaction read the position, the schema version and key 5000 of 10000. A warm reader had no misses until another connection committed. With a write to key 10 and the position before each of 100 reads, 400 misses came from the database, including 100 of page one, and 100 from the WAL. When the writer changed key 5000 instead, 300 came from the database and 200 from the WAL. A 64 MiB page cache gave the same counts as 2 MiB. A scratch build with a 256 MiB mapping fetched 300 and 200 pages through the mapping respectively, leaving the WAL and page one. The writer itself stayed warm. The wal-index tells SQLite when to discard pages. The misses count page reads.

### What was tricky

A set can change while it yields its keys. Each read searches for the first key greater than the last, including after a spill. Copies on entry and exit keep a caller's changes to a blob out of the set. A key close to SQLite's length limit still goes through SQLite.

### What warrants review

Check the memory accounting across nested sets, the transition to the temporary table during a scan, and the reuse of the bounded update shapes of a live write in replay.

### Future work

A reader borrowing the writer could wait for itself if the application writes before it closes the reader. A change to how the connections are held needs a decision.

## Step 2: Check the contents, order, and cost

**Author:** core-writes

### Prompt Context

**Verbatim prompt:** “No commit object changes by a byte,” and “Each cut has planted bugs of its own” from the brief above.

**Interpretation:** Compare hashes with their multiplicities. Check both the rows and the position after replay. The model or SQLite must report the effect of each planted bug.

**Inferred intent:** The bounds on memory and statement shapes are implementation choices. Neither should change the log or the state that it describes.

### What I did

For the before and after runs I used `go test -overlay` with a scratch copy of `/internal/format/writer.go`. At the close of each commit writer I recorded its complete hash and the SHA-256 of the bytes after the header, as in the fourth round. I ran `TestTx_Savepoint`, `TestTx_Savepoint_random` and `TestSimulation` in the core, and `TestDifferential` and `TestSimulation` in the engine with `S4QL_PROFILES=changes,keys,indexes,returning,uniqueorder,transactions`. For each run I compared the two multisets of hashes, including duplicates. The benchmark also drops the cache after its counted pass, replays the store and checks the tables against SQLite.

### Why

An instance that writes a transaction can have a different history of updates from the instance that replays it. Only the last row for each key survives in the commit. So replay compares that row with the row in its own cache. The existing limit of 16 shapes still applies.

### What worked

All 60,279 bodies matched. The savepoint tests wrote 1,202, the differential test 31,552, the core simulation 17,688 and the engine simulation 9,837. Both simulations also matched to the byte with their headers. The core simulation caught a lost key at spill on 253 seeds, reversed order on 445 and an old indexed value on 749, each out of 1,000, in 126 seconds together under load. It reported no fault in any control. The checks of an interrupted write and replay in `TestTx_Commit_indexFaults` and `TestReplay_indexFaults` passed without `-short`, including a statement that collects two keys and changes one indexed and one unindexed value.

### What didn't work

With only ordinary catch-ups, the first 100 seeds of the core workload found an old index entry twice. A preference for changing existing keys found it three times. The final replay into an empty cache normally has all planted bugs switched off. For this one workload I put the same options on that replay and compared it with the independent model.

The first run with `S4QL_ENGINE_SIM_SEEDS=1000 go test ./internal/engine -run '^TestSimulation_plantedBugs$/^(setDropped|setReversed|replayIndexKept|control_(changes|returning)_default|control_indexes_hammer)$' -count=1 -timeout=40m -v` gave `seed 6243 finds the bug by another violation` and six more. I extracted the wrong argument from its replay commands at first, giving `strconv.ParseUint: parsing "-replay": invalid syntax`. I reran each as `go test -run '^TestSimulation$' -v ./internal/engine/ -replay 6243 -workload default -bug setDropped -once=true`, with its own seed, workload and bug. Seed 6243 left key −1 for a later read. In 21187 the missed row let an update escape `UNIQUE constraint failed: DETACH.natural`. With `-workload hammer -bug replayIndexKept`, 484, 3812, 13956, 16228 and 22180 showed old values in a read or a row missing from it. In 13956 the read gave −1.5 where SQLite gave −0. Only these observed kinds of disagreement were added.

### What I learned

The simulation that compares reads with SQLite sees a stale entry even when a later write repairs the row before the final comparison. Comparing the final state alone misses that case.

### What was tricky

A reversed in-memory set becomes ordered again when it spills. The core model checks the exact sequence of distinct keys before the statement changes any rows. It gives the set the keys of the table backwards and compares the output with its own order.

### What warrants review

OpenAI `gpt-6.3-astra` and Claude `claude-opus-5-6` reviewed `f06950e8` independently, one prompt on the keys and one on replay. Both found stale descriptions of the old temporary tables and replay. I corrected them, including the separate bounds on keys and touched rows. Astra also pointed out that changing a yielded key can change the next lower bound. That holds for the old temporary table too. I documented the lifetime of the cursor key. Neither reviewer found a change to the result for a commit that a writer can produce.

### Future work

The reader question remains in [the open items](../todo/statement-cost.md). The lead runs CI and the premerge sizes on the tree that will land.
