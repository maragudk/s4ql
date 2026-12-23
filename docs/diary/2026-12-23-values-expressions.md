# Diary: Expressions in `values`

`values` takes only literals and parameters today. This task gives it the expressions that the `set` of an `update` takes and that name no column, the current time and random bytes among them, with the checks and planted bugs that a feature needs to count as done.

## Step 1: The brief

**Author:** values expressions builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-values-exprs/brief.md and carry it out.

The brief:

> # Brief: expressions in `values`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/values-exprs`, on the branch `values-exprs`, new from `main` at 40f0cdd7. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/values-exprs/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/writing.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`valuesexprs`) **in slot 29 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: expressions in `values`
>
> Today `values` takes only literals and parameters; every expression there is refused, the current time among them (`values (current_timestamp)` names a default or a parameter as the rewrite). Applications write `insert into t (id, created, name) values (?, unixepoch(), lower(?))` constantly, so this is built now. Read `docs/todo/expressions.md` (the current time, and the list of what `values` refuses), `docs/todo/writing.md`, `docs/todo/upserts.md`, and `docs/todo/default-expressions.md` first.
>
> 1. **In `values` of `insert`, with one row or several, with and without `on conflict`:** every expression that is supported in a `set` of an `update` on `main` and that names no column: arithmetic, `||`, the text functions, `strftime` and the time forms (`current_timestamp`, `unixepoch()`, `date('now')` and the rest), `randomblob`/`random` forms as far as `set` has them, comparisons as values where `set` has them, a scalar subquery if `set` allows one (same rules, same refusals), and parameters inside them. If `coalesce`/`case` are on `main` when you start or merge, they are included by the same rule. A column name in `values` stays SQLite's error.
> 2. **Rules,** judged against SQLite 3.54.1: expressions of a row are computed in the order of the text, rows in the order of the text; a statement reads the clock once, for every row and for defaults too (the rule of the time on `main`); a value drawn per evaluation is drawn per row and per place; an error of evaluation in row n fails the statement and nothing of it stays, also in a transaction; the stored value goes through the column's type check exactly as a literal of that value would. `excluded.c` in `do update` sees the computed value.
> 3. **The log:** decide from `docs/todo/expressions.md` (the agreed rule of 2026-11-26 on what the annotation records) and from how `set` with the time is logged and replayed today what a commit records, so that a replay gives the same rows without reading the clock or drawing again. Use what exists; if the commit format must change, say so at the top of the report (formats break freely; no migration; raise the version where one exists).
> 4. **`returning` stays as it is** (its expressions are a step of their own); the messages that named "a default or a parameter" as the rewrite for the time in `values` go, and every remaining refusal in `values` names a rewrite that a test follows.
> 5. **Planted bugs** include: the clock read per row; the clock read again for a default; a drawn value shared by the rows; rows computed before an earlier row's error is reported (wrong error or rows kept); the value stored without the column's type check; `excluded` seeing the uncomputed text; a replay that computes again.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `valuesexprs` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/writing.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-values-exprs/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Let `values` hold every expression that `set` holds without a column, computed row by row, stored and logged as its value, and check it as the inserts of several rows were checked.
**Inferred intent:** Applications write `values (?, unixepoch(), lower(?))` all the time, and should not have to compute those values themselves.
