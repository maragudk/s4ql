# Diary: Snapshots, the format, and writing and loading for tests

Steps 1 and 2 of the plan in `/docs/todo/snapshots.md`: the format of a snapshot, a writer that makes one from a cache at a known commit, and a loader that fills an empty cache from one, both reachable from tests only.

## Step 1: The brief, and what it asks for

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: snapshots: the format, and writing and loading for tests
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snapshots`, on the branch `snapshots`, new from `main` at 6ee3d0d5. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/snapshots/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/snapshots.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`snapshots`) **in slot 62 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: snapshots, steps 1 and 2 of the plan (the format; writing and loading, for tests only)
>
> Read `docs/todo/snapshots.md` in full: it is the build plan, with every decision and the reasons, and its last section holds three points from a review of the formats that belong to the load. Read `docs/research/snapshots-2026-12-25.md` for the background, and `docs/spec.md`: "A snapshot shortens opening, and replaces nothing. A snapshot holds the schema and every row of the database as of one commit, in our own format, and the manifest names it. An instance with an empty cache starts from the newest snapshot and applies the commits after it. An instance that has a cache always catches up by applying commits. A snapshot is written by the instance that holds the lease and is trusted as a commit is. The log stays the truth." Markus's conditions: our own format, never the SQLite file ("We want the SQLite cache to be an implementation detail that can be swapped out if needed, not something we rely on as a format"); no digest of the state ("We need to trust the snapshot because our engine wrote it. But obviously, we need to test it very thoroughly."); names are the SHA-256 of the content and nothing else ("Names are set"); no listing of the store, no extra pointers in commits; every commit is kept.
>
> **Build steps 1 and 2 only:** the snapshot's format (head and parts, as the plan decides them), a writer that makes a snapshot from a cache at a known commit through a consistent read, and a loader that fills an empty cache from one, both reachable from tests only. Nothing in production writes, names, or opens from a snapshot yet: the manifest's pointer, the holder's trigger, and opening are later steps for other builders. Check the plan's claims against the code as you go, and where the plan is wrong or silent decide the detail, record it in `docs/todo/snapshots.md` under a heading for your step, and say so in your report.
>
> **Trust by testing is the point of this step:**
> - **Determinism:** two snapshots of the same commit are the same bytes: one written from the live writer's cache, one from a cache built by replaying the whole log from the first commit, one from a warm cache that caught up in pieces. A generated check over logs that cover every schema feature on `main` (keys of several columns, unique sets and indexes, defaults stored as trees, added columns whose old rows read the implied default, foreign keys with their recorded form, dropped tables and indexes, every type and edge value: whole reals, `-0.0` if a column can hold it, empty text against NULL, blobs with NUL, values at the length limit, tables with no rows, tables larger than one part with the part bound lowered by a test option).
> - **Round trip:** a cache loaded from a snapshot equals the cache it was written from, in schema and rows, compared through s4ql's own reads and through a decoder written for the tests alone (byte equality misses a fault of the shared encoder, the plan says: so the tests also decode a snapshot with an independent decoder and compare with the rows read through SQL).
> - **Then the log goes on:** after a load, applying the commits after the snapshot's commit gives the state of a full replay.
> - **Planted bugs,** each found by the generated check: a table, an index, a unique set, a default, a foreign key, or a column missing or of another type; a row dropped at a part's boundary; rows of an added column not given their default; the position set one commit off; a part accepted with a wrong checksum; parts loaded in the wrong order; batch columns permuted.
> - **Failures:** a part missing, cut short, or damaged gives an error that names it and leaves the cache empty (one cache transaction); a crash during a load leaves nothing half loaded; memory stays bounded while writing and loading (read and write record by record: pin it with a test that does not depend on timing).
> - **Formats break freely** (AGENTS.md): the plan raises the cache layout to 8: say exactly what a consumer sees (the uptime app's cache is rebuilt once; its log stays readable) at the top of your report.
>
> Other builders change `internal/format`, `internal/core` replay, and the commit format now (`alter-rename`, `alter-drop`, `on-update-cascade`, `sqlite-355`, `codex-core`, `review-fixes`): the snapshot's schema messages reuse the commit format's, so expect to merge `origin/main` as they land, and keep your additions in files of their own where you can.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `snapshots` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 120m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/`, each **only for the shard that holds your profile**, with `S4QL_TEST_SHARD=i/n` (see `docs/todo/ci.md` and `internal/engine/README.md`; with n equal to the number of profiles a shard is one profile), since CI and the nightly run the others; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini is cancelled: do not start the agy reviewer. The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex). Say in the report which ran on which commit.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/snapshots.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snapshots/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

The lead added, while the code was being read:

> Lead here: the machine is loaded (about 50 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report.

**Interpretation:** Build the messages, the reader, and the writer of a snapshot in `internal/format`, and a write and a load in `internal/core` that no production code calls. Most of the work is the proof: the same bytes from three histories of a cache, a decoder of the tests' own, and planted faults that the generated checks find.

**Inferred intent:** Markus trusts a snapshot because s4ql's engine wrote it, without a digest of the state in the log. So the trust has to come from tests, before any instance writes or opens from a snapshot.

### What I did

Read the plan, the study, the spec, `/internal/format`, and the cache, replay, columns, foreign keys, indexes, and catch-up of `/internal/core`, and the generated checks of `/internal/engine`. No code yet.

### Why

The plan makes claims about the code that have to be checked before they are built on.

### What worked

The pattern of `/internal/core/internal/testonly`: a function of the core that takes a `testonly.Key` can be called by tests of other packages through `/internal/core/coretest`, and by nothing else.

### What didn't work

Nothing was tried yet.

### What I learned

`table.createIndexes` lists the indexes of the constraints of uniqueness first. A snapshot must leave those out, since `CreateTable.unique` has them.

### What was tricky

A loader that reads the parts of a table in another order gives the same cache, because the table is ordered by its key. A test that compares states cannot see it, so the test has to look at the order of the downloads.

### What warrants review

Nothing yet.

### Future work

Steps 3 to 6 of the plan.

## Step 2: The format

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief in step 1.
**Interpretation:** The head and the parts, with a writer that streams and a reader that reads record by record, sharing the batches and the checks of commit objects.
**Inferred intent:** One encoding of a row and of a schema to trust, not two.

### What I did

Added `/proto/s4ql/v1/snapshot.proto` and `/internal/format/snapshot.go`, with hand-written tests for each rule, samples in `/internal/format/testdata`, and two fuzz tests. In `/internal/format/reader.go`, `CommitReader` now embeds a `recordReader` that the reader of parts uses too, and in `/internal/format/writer.go` the append of a record to a batch is a method of its own.

### Why

`UpsertRows` and its checks were bound to `CommitWriter` and `CommitReader`.

### What worked

Samples written once and pinned as files. `FuzzReadSnapshot` and `FuzzSnapshotPartWriter` ran 40 s each and found nothing.

### What didn't work

The first samples had their tables out of the order of their names, and the new check refused them.

### What I learned

The cache keeps `log_bytes` in an `INTEGER`, so a head with more than 63 bits has to be refused in `format`, or the load would fail with an error that names nothing.

### What was tricky

The order of the refusals. A damaged object must give `ErrNameMismatch` before any other error, also when the damage makes a record malformed, so the reader reads the rest of the object before it gives another error.

### What warrants review

`/internal/format/reader.go`, since every commit object goes through it.

### Future work

`Manifest.Snapshot`, in the step that sets it.

## Step 3: The write, the load, and layout 8

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief in step 1.
**Interpretation:** Two functions in `/internal/core` that only tests can call, and the two counts in the cache that the head says.
**Inferred intent:** A write and a load that are right before anything uses them.

### What I did

Wrote `/internal/core/snapshot.go`, gave `s4ql_cache` the columns `commits` and `log_bytes`, and wrote `/internal/core/snapshot_test.go` and the decoder in `/internal/core/coretest/snapshot.go`. `TestSnapshot_replay` runs 60 seeds: 476 commits, 307 columns added to tables with rows, and up to 82 parts. It finds each of 19 planted bugs.

### Why

The plan's invariants b, c, and d.

### What worked

Checking by reflection that the random logs reach every field of the messages. A form that is added to the commit format later fails the test until the generator draws it.

### What didn't work

`TestOpen_cache_foreign` failed, because it makes the table `s4ql_cache` by hand and lacked the two columns. A canceled context did not stop the write of a small database, because the scan of a few rows ends before it looks, so the writer now looks before each table. `go build` in one command with a commit ran for more than ten minutes at a load of 140, and I stopped it.

### What I learned

The load must see the parts in their order, and no state shows the order. The test compares the order of the downloads.

### What was tricky

What to count when. The position and the counts have to move in one statement, for a commit of the instance's own, for one replayed, and for a commit whose outcome was unknown.

### What warrants review

The end of `loadSnapshot`: `resolveForeignKeys` and the checks of the head against the cache.

### Future work

The savepoint for each part, the second download, and the renewal of the lease in a load, with step 5 of the plan.

## Step 4: SQLite as the judge

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief in step 1.
**Interpretation:** A profile `snapshots` in slot 62, whose sequences write snapshots and go on from loaded caches, in all the generated checks, and planted bugs in the engine's simulation.
**Inferred intent:** The core's check compares s4ql with itself and with the log. SQLite is a judge from outside.

### What I did

Added `/internal/sql/stmt/stmttest/snapshots.go` and `/internal/engine/snapshot_test.go`, and wired them into `TestDifferential`, `TestConn_differential`, `TestSimulation`, and `FuzzSQL_core`. The driver's `TestGenerated` draws the statements and writes no snapshot. The state of a snapshot goes through the decoder of the tests and becomes the text that `oracle.state` writes for SQLite.

### Why

Rows, defaults, and the order of the indexes are compared with a database that s4ql did not make.

### What worked

The first comparison failed at once, on the unique sets: SQLite lists an index for each, and a snapshot does not. The names of these indexes give the place of the set among the constraints, so the text also checks `unique_before_primary_key`.

### What didn't work

Three faults of my own tests, and none of the code. The generator wrote `default (-(7))`, which s4ql refuses with "parentheses; leave them out, which gives the same value". The test that damages a byte shifted a bit by up to 15 and so changed nothing half of the time: "the snapshot … loads although its object … is damaged". And the simulation took "a cannot write a snapshot: no valid lease: not_holder" for a fault, while a read needs the lease.

### What I learned

Only the holder of the lease can write a snapshot, by the rule of every read. The plan has the holder write it anyway.

### What was tricky

`loadReversed` gives the same cache and the same rows, so SQLite cannot see it. It stays a bug of the core's check alone.

### What warrants review

`snapshots.check` and `run.checkSnapshots`.

### Future work

An instance that opens from a snapshot by itself, in place of the test that loads one for it.

## Step 5: The review, and what it found

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief in step 1.
**Interpretation:** One Claude reviewer on Opus and one codex reviewer over the branch, each fix with a test that fails first, and the panel again on the code that changed.
**Inferred intent:** A reader who did not write it looks for what the generated checks cannot reach.

### What I did

Ran the panel on `1c99c263`, fixed what it found in `4b98d6f4`, ran it again on that commit, and fixed the rest in `7a1c0d94`. The changes are in `/internal/core/snapshot.go`, `/internal/format/snapshot.go`, and their tests.

### Why

The generated checks run whole writes and loads. They never end a context in the middle of one, and never fill a disk.

### What worked

Both families found the same fault on their own: a write whose context ended within a table went on to the end and returned a name without an error. The Opus reviewer measured it with a table of 20,000 rows, where 1,570 parts were handed over after the cancel. A load could commit after its context had ended in the same way. The second round found that one more part was still handed over after the cancel, which my first test had allowed with a comment that explained it away.

### What didn't work

- A full disk stopped the instance, where the plan gives up the snapshot. I had used `DB.spoolError` for every failure of the file.
- The test that fails every write and sync of a load took any error of `cacheDump` for a cache that was never made, so it would have accepted a corrupt one. It now makes the empty cache first, and compares the position too.
- The sample objects in `/internal/format/testdata` had foreign keys to tables that they do not hold, so no cache would have taken them.
- The simulation counted the snapshots of the last commit twice, so its floors were a little high.
- In the driver's `TestGenerated`, SQLite counts the rows of a dropped table that references itself: "s4ql gives exec: 3 affected, last insert id 0, and SQLite's count of changes after the text in mattn is 1". `poolAffected` knew this for one statement, and `severalRan` did not for a text of several.

### What I learned

A scan of the core gives its context to SQLite for the first step only. Whatever reads many rows has to look at the context itself.

### What was tricky

A part that is full is handed over while the row after it is already read. The write has to look at the context after that, and not only once for each row.

### What warrants review

`ReadTx.writeSnapshotRows`: where it looks at the context, and `fail`, which decides what stops the instance.

### Future work

The sink gets each part as a reader that gives it once. Step 3 of the plan sends a part again after a failure, and needs one that seeks. A premature end of the spool file is found only by the checksum of the upload, which comes with step 3 too.

## Step 6: The merge, the counts, and the last runs

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it."
**Interpretation:** One merge, one recount, and the seeds that find each planted bug over 1,000.
**Inferred intent:** The machine is shared, and a recount that is repeated costs every other builder.

### What I did

Merged `main` with the profile `json`, recounted the four files in `testdata/reached`, and counted the ten planted bugs of a snapshot. The merge came before the counts were in, since GitHub starts no checks for a pull request that conflicts.

### Why

The profile needs its rows, and a count below 1 in 20 would say that the profile is too weak for the bug.

### What worked

The fewest seeds that find a bug are 524 of 1,000, for `loadCommitsEarly`. A script shows that no row of another profile moved: only the sums of `default` and `hammer` did, each by the new cell.

### What didn't work

Three of the ten failed over 1,000 seeds, where every run with 15 had passed: a seed found the bug by a violation that the table did not accept. `snapshotNoUnique` can give a head that the writer refuses, "snapshot.tables[4].table.unique_before_primary_key is 0 of 2 for a primary key of one INTEGER column". `snapshotSwapped` can break the order of the rows, "row 2 is not after the one before it in the order of the key". `loadPosition` can give the empty log, "it records no commit object, and holds the table \"stock\"". Each is what the bug does, and the table has them now.

In CI, `TestEquivalent` failed with "no such mutant: internal/core/cache.go cacheVersion constant: 7 => 8", since the list of equivalent mutants names the version of the layout.

### What I learned

A pull request without checks can be one with a conflict: `gh pr view --json mergeable` says so.

### What was tricky

The counts took two and a half hours, with a load of 60 to 170 on twelve cores.

### What warrants review

The accepted violations of those three bugs in `/internal/engine/simulation_test.go`.

### Future work

Step 3 of the plan: the holder writes a snapshot and names it in the manifest.
