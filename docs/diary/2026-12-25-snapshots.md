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
