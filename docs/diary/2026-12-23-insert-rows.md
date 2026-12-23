# Diary: Several rows per `insert`, and `insert ... select`

An `insert` writes exactly one row today. This task gives it several rows of `values` and the rows of a `select`, with SQLite's order, atomicity, and errors, and the generated checks and planted bugs that a feature needs to count as done.

## Step 1: The brief

**Author:** insert rows builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-insert-rows/brief.md and carry it out.

The brief:

> # Brief: several rows per `insert`, and `insert ... select`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/insert-rows`, on the branch `insert-rows`, new from `main` at 290f7aff. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/insert-rows/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/writing.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`inserts`) and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: several rows per `insert`, and `insert ... select`
>
> Today an `insert` writes exactly one row, and the operators refuse a plan of several. The roadmap's next milestone is "Upserts and batches"; upserts (`on conflict (key) do nothing` and `do update`) are built. The lead decided on 2026-11-24 that these two forms are details built when they are next, and they are next. Read `docs/todo/writing.md`, `docs/todo/upserts.md`, and `docs/todo/default-expressions.md` (its F10: a default computed once per statement instead of once per row cannot be told apart while an insert has one row; your first test of several rows plants it).
>
> 1. **`insert into t (...) values (...), (...), ...`** with everything a one-row insert has: defaults and computed defaults (once per row), type checks, `not null`, parameters, `returning` (rows in the order SQLite gives them), `on conflict do nothing` and `do update` per row, in a transaction and outside one, replay after a conflict.
> 2. **Atomicity and order, as SQLite:** rows are written in the order of the text; a later row sees the earlier ones (a key repeated within the statement conflicts with the statement's own earlier row, and an upsert updates it); a failing row fails the statement and leaves nothing of it, also in a transaction, where the statement's rows are undone and the transaction stays as SQLite leaves it; `returning` rows before the failure are given or not as SQLite does. Write the rule in the roadmap. SQLite's limits apply (terms of a compound select, `SQLITE_MAX_COLUMN`, statement length); find which SQLite enforces for `values` with many rows and match its error.
> 3. **Memory:** the rows of one statement go through the statement's budget (`Options.SpoolLimit`, `ErrSpoolLimit`) where they are buffered, like `returning` and sorts, and the write's size is subject to whatever limit a commit has today. Say what a large batch costs and what limits it, and test the limit.
> 4. **`insert into t (...) select ...`** from another table and from the same table, with every `select` that is supported as a statement today (conditions, `order by`, `limit`, aggregates, `group by`, joins, value lists), with the same atomicity. SQLite reads the select's rows into a temporary table first when it reads the table it writes; s4ql must give the same result: decide how (spool the rows first, through the statement's budget) and whether always or only for the same table, by what is exact. The order in which rows are inserted matters for conflicts, `returning`, and upserts: it is the select's order, so for an order that s4ql draws (no `order by`), the outcome is judged as SQLite's for that order, as everywhere; if that cannot be compared exactly, demand an `order by` that is total when the outcome can depend on it, and refuse with the rewrite otherwise.
> 5. **Stays refused, each with a rewrite that runs:** `insert or ignore`, `insert or replace`, and the other `or` forms (Markus on 2026-12-23: they stay refused; the message for `or ignore` names `on conflict (key) do nothing` and says that it covers conflicts on the key only, since `or ignore` also skips rows that violate `not null`; the message for `or replace` names `on conflict (key) do update set ...` and says that every column must be set, since SQLite deletes and reinserts; measure both differences against SQLite and put the statements in the tests); `insert ... default values` if it is not supported today; `values` as a statement of its own; `with`.
> 6. **The commit format:** if several rows per statement need a change to the commit object or the manifest, change it, raise the version, and let the old one be refused by the existing error; no upgrade. Say so at the top of the report, because the lead tells Markus when logs become unreadable.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `inserts` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 60m ./internal/engine/ -sequences 400`; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/`; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/writing.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-insert-rows/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Build two forms of `insert` through the statement pass, the engine, and the driver, check them against SQLite by hand, by a search, and by a generated profile of their own, and plant bugs that the simulation must find.
**Inferred intent:** Applications write in batches. A batch must be exact and atomic before it is useful.

### What I did

