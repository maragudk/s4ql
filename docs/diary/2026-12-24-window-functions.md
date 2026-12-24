# Diary: `row_number()` and `count(*) over ()`

Every window function is refused today. This task builds two, `row_number() over (...)` and `count(*) over ()`, in the select list, with SQLite's numbers, an order that never depends on SQLite's plan, and refusals that name a rewrite that runs.

## Step 1: The brief

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-window-functions/brief.md and carry it out.

The brief:

> # Brief: two window functions
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/window-functions`, on the branch `window-functions`, new from `main` at 7ef50937. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/window-functions/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/aggregates.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`windows`) **in slot 35 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: two window functions
>
> Every window function is refused today. Markus decided on 2026-12-23 that two are built, and only these: `row_number() over (...)` and `count(*) over ()` (`docs/todo/next-forms.md`, item 6; `docs/research/next-forms-2026-12-23.md`, row 10: 9 of 24 sampled applications use window functions, `row_number` 7, and `count(*) over ()` for "rows of this page and the total"). Read `docs/todo/aggregates.md`, `docs/todo/limit-order.md`, `docs/todo/distinct.md` (how grouping and sorting use the spool and the statement's budget `Options.SpoolLimit`), and the roadmap's "Order of rows and expressions" first.
>
> 1. **`count(*) over ()`** in the select list of a `select` over one table or a join, beside other columns and expressions, with `where`, `order by`, and `limit`: every returned row carries the number of rows that the statement has before `limit` (after `where`, and after `group by`/`having` if the statement groups: measure SQLite). The rows must be counted before the first is returned: through the spool, charged to the budget. `count(*) over ()` with `distinct`, with aggregates: SQLite's answer or a refusal with the rewrite.
> 2. **`row_number() over (order by ...)`** and **`row_number() over (partition by ... order by ...)`**, in the select list: the number of the row in its partition, in the window's order. SQLite's rules, measured with the pinned 3.54.1: the window's `order by` against the statement's `order by` (independent; the statement's decides the output order; without one, SQLite's output order is the window's sort in practice but not promised: decide by s4ql's rule for a statement without `order by`, and refuse with the rewrite "add ORDER BY" if the row order would otherwise depend on SQLite's plan); ties in the window's order (SQLite numbers them in the order rows arrive: s4ql must require a total order for the window, as `limit` does, by the existing rule that the primary key makes an order total, and refuse with the columns to add otherwise); NULLs in the order; `partition by` an expression; `row_number() over ()` without order (refuse with the rewrite, same reason).
> 3. **Where a window function may stand:** the select list only, as SQLite has it (its error elsewhere: `misuse of window function`). Filtering on it needs a subquery in `from` or a CTE: if those are on `main` when you start or merge (`select * from (select ..., row_number() over (...) as rn from t) where rn = 1`, the "latest row per group" shape that most of the seven applications use), that shape must run and is the main test of the feature; a body with a window function is never merged into the outer statement.
> 4. **Stays refused, each with a rewrite that a test follows:** every other window function (`rank`, `dense_rank`, `lag`, `lead`, `first_value`, `sum(...) over`, `count(x) over (partition ...)`, ...), frames (`rows between`), named windows (`window w as`), `filter`. The rewrites the research gives: latest row per group by `max` with `group by` and a lookup; a running sum in the application.
> 5. **Planted bugs** include: the count taken after `limit`; the count taken before `where`; the number restarting never (partition ignored); restarting at every row; the window's order replaced by the statement's; numbers assigned in output order; the buffered rows not charged to the budget; a window function inside a merged CTE body filtered before numbering.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `windows` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini's quota is spent until 29 December: do not start the agy reviewer; run a second, independent OpenAI reviewer (codex) in its place, with another focus than the first (one on correctness against SQLite, one on the tests and the oracle), and say so in the report.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/aggregates.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-window-functions/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** number rows and count them in the engine, with the statement's spool and budget; demand a total order for the window, as `limit` does; refuse every other window form with advice that runs; and check it by hand-written tests, a search against SQLite, a generated profile, planted bugs, and broken oracles.

**Inferred intent:** the two forms cover most of what sampled applications do with window functions: the total beside a page of rows, and the latest row of each group.
