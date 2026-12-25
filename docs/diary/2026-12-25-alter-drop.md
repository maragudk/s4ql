# Diary: `alter table ... drop column`

`alter table t drop column c` is refused today. This task makes it run: in the statement pass and the engine with SQLite's answers and errors, in the commit format as a change that names the table and the position of the column, in the cache, at replay, and in every generated check.

## Step 1: The brief and the design

**Author:** drop column builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alter-drop/brief.md and carry it out.

The brief:

> # Brief: alter table drop column
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/alter-drop`, on the branch `alter-drop`, new from `main` at 3b6b9e33. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/alter-drop/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/schema.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`alterdrop`) **in slot 57 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: `alter table ... drop column`
>
> Markus decided on 2026-12-25 that this runs (and `rename column` / `rename to`, which another builder builds in parallel on the branch `alter-rename`: do not build them). Read `docs/research/alter-rename-drop-2026-12-25.md` in full: it is the design (what SQLite refuses: a column of the primary key, of a unique set, of an index, of a foreign key, referenced by a default or a check; what the commit records; the order of changes in a commit), and check its claims. Foreign keys landed today (#406), and the format records for each key whether it was written on the column or as a table constraint, for exactly this: SQLite treats the two differently on `drop column`; measure and follow, or refuse where it is a quirk (AGENTS.md "When a function or form has quirks, be strict and refuse"), each refusal naming a rewrite that runs (drop the index first, and so on) with a test that follows it.
>
> The spec: "A commit object records results, not statements: the rows a commit inserted or changed and the keys of the rows it deleted, as the net effect of the commit, and its schema changes in the order in which they were made." and "Deleting does not erase. A deleted row, a dropped table, and a dropped column are gone from the database and stay in the log, in the commits that wrote them." and "An added column lists no rows": so the commit of a `drop column` records the drop, not the rows; replay drops the column in the cache (SQLite's own `alter table` as an implementation detail is fine if replay stays exact).
>
> - **Cases:** drop then add a column of the same name with another type or default in one transaction and across commits (rows must read the new default, never old values: the dangerous case; test through replay from empty and a warm cache); drop of an added column whose rows still read the implied default; drop beside row changes of the same table in one commit (the net effect of rows is by the final schema: decide the order and test); the last non-key column; a table left with only its key; reads of one's own writes; prepared statements across a drop (the driver); `select *` after.
> - **Format:** a new schema change in the commit format (formats break freely; older builds refuse by the existing rule; no upgrade code); the cache layout rises if needed. Say what changes for stored data.
> - **Checks:** a generated profile in a slot of your own drawing add/drop sequences with rows between, compared across the live writer, replay from empty, a warm cache, and SQLite; planted bugs: old values resurfacing after drop and add; the drop not replayed; the wrong column dropped (by position instead of name); a default lost on a neighbouring column; an index or unique set left pointing at the column; rows of the same commit applied against the old schema. A search of your own of a few hundred statements against SQLite.
> - **Coordinate:** `alter-rename` changes the same files (the commit format's schema changes, replay, the recognizer for `alter table`). Keep the shared plumbing minimal and say in your report what it is, so that the second branch to land can merge.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `alterdrop` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/schema.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alter-drop/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

While I read the code, the lead added: "the machine is overloaded (load near 80 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report."

**Interpretation:** Build the form end to end by the design study, check the study's claims about SQLite by running them, keep what the branch `alter-rename` also changes small, and leave the long runs to CI.
**Inferred intent:** Applications drop columns in their migrations, and a drop that replays wrongly would give the values of one column under the name of another without an error. So most of the work is in what checks it.
