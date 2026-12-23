# Diary: `count(distinct x)`

`count(distinct x)` is refused today, with a rewrite in two steps that no `group by` can use. This task builds it with SQLite's equality, bounded by the statement's budget, and gives it generated checks, planted bugs, and refusals for the other aggregates with `distinct`.

## Step 1: The brief

**Author:** count-distinct builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-distinct/brief.md and carry it out.

The brief:

> # Brief: `count(distinct x)`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/count-distinct`, on the branch `count-distinct`, new from `main` at 47927bd0. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/count-distinct/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/distinct.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`countdistinct`) and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: `count(distinct x)`
>
> `select distinct` landed in #378 (read its commits, `docs/todo/distinct.md`, the roadmap's rule for it, and `docs/research/distinct-2026-12-22.md`, whose section on `count(distinct x)` is your main input). `count(distinct x)` is refused today with the rewrite "select the values with SELECT DISTINCT where they are not NULL, and count the rows", which is two steps for the caller and impossible inside a `group by`. The lead decided on 2026-12-23 that it is built next, without `sum(distinct x)` and `avg(distinct x)`.
>
> 1. **`count(distinct x)`** wherever `count(x)` may stand today: alone, beside other aggregates, with `group by` and `having` (in the list and in `having`), over a join of two tables (inner and left), in a scalar subquery, and in `order by` where aggregates are allowed there. `x` is whatever `count(x)` takes today (a column, an expression). Several `count(distinct ...)` of different arguments in one statement: support it if the design gives it without a second mechanism, else refuse the second with the rewrite and say why.
> 2. **Semantics are SQLite's:** NULLs are not counted; equality is that of `distinct` (1 and 1.0 are one value, text and blob differ, collation as SQLite applies it to the column); the result does not depend on the order of rows, so no drawn direction changes it. Errors of `x` come for every row, duplicates included, as SQLite computes them, in s4ql's written order.
> 3. **Memory.** The aggregate must remember the values seen per group. Bound it by the statement's budget (`Options.SpoolLimit`, `ErrSpoolLimit`), with the existing machinery: either sort the group's input by `x` after the grouping key, so that equal values are adjacent and nothing is remembered (the grouping operator already orders its input through the spool), or keep a set in memory first and spill, like the memory buffer in front of the spool (`internal/core/spoolbuffer.go`). Choose by what is exact and what the existing code gives; say what a count over many rows with few values costs, and with many values, and test the limit. The spool's telemetry holds.
> 4. **Stays refused, each with a rewrite that runs and a test that follows it:** `sum(distinct x)`, `avg(distinct x)`, `total(distinct x)`, `group_concat(distinct x)`, `min`/`max(distinct x)` (for these two the rewrite is to leave `distinct` out: same value), `count(distinct *)` and `count(distinct a, b)` as SQLite's own errors where it has them.
> 5. **`select distinct` together with `count(distinct x)`** follows the existing refusal of `distinct` with aggregates.
> 6. **Planted bugs** include: NULL counted; 1 and 1.0 counted twice; text and blob of the same bytes counted once; duplicates counted when they are not adjacent in the input; the set kept across groups; the set reset within a group at a spool boundary or at the move from memory to the spool; the count of the first group given for all; values not charged to the budget; a second `count(distinct)` sharing the first's set.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `countdistinct` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/distinct.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-distinct/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** count different values per group with the machinery that exists, whatever the order of the input, and charge what is remembered to the budget. Check it by hand-written tests, a search against SQLite, a generated profile with a model, planted bugs, and broken oracles.

**Inferred intent:** `count(distinct x)` is common, and no single statement replaces it. Its published faults come from a set that outlives its group or run, and from memory without a bound.
