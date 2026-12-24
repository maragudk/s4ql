# Diary: Correlated subqueries

A subquery of s4ql names no column of the statement around it. This task builds the ones that do: which forms run, when each is evaluated, how names resolve, and what is refused with a rewrite, with generated checks and planted bugs.

## Step 1: The brief and the design

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-correlated/brief.md and carry it out.

The brief:

> # Brief: correlated subqueries
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/correlated`, on the branch `correlated`, new from `main` at f231dc9f. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/correlated/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/subqueries.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`correlated`) **in slot 39 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: correlated subqueries
>
> Markus decided the order of the next statement features on 2026-12-23 (`docs/todo/next-forms.md`, with the study `docs/research/next-forms-2026-12-23.md`: read both first, and what is recorded for subqueries in `docs/todo/`): after `in (select ...)` and `like`, which have landed (#394, #392), come **correlated subqueries**: a subquery that names a column of the outer statement.
>
> 1. **The forms,** measured against the pinned SQLite 3.54.1 before deciding each: `exists (select ... where inner.c = outer.c)` and `not exists (...)` in `where`, `on`, and `having`; a correlated scalar subquery as a value in `where` and in the select list (`(select count(*) from p where p.owner = u.id)`, `(select max(...) ...)`, a single column with `limit 1` and an `order by`); correlated `x [not] in (select ... where ...)`. Uncorrelated `exists`, scalar subqueries, and `in (select ...)` run today: find how, and build on it. Decide from the study and the uses it counted which of these run and which are refused with a rewrite that runs (a correlated subquery often has a join or a grouped left join as its rewrite: where the rewrite is exact for every row, NULLs and duplicates included, refusing with it is a full answer, by the memory entry "Prefer one supported form and a refusal that names the rewrite"; where it is not exact, as for `not exists` against a left join with NULLs or for a scalar subquery that may see several rows, build it). The existing refusal's advice for a correlated `not exists` is known to be wrong: fix it or replace it by the form running.
> 2. **The rule of evaluation,** written into the roadmap beside the others: when the subquery runs (once per outer row, in the outer statement's written order), what it reads (the same snapshot; in a write transaction its own writes), which errors come when (an evaluation error in the subquery for an outer row that a previous condition already removed: by the written order of conditions), what a scalar subquery of no rows gives (NULL) and of several rows (SQLite takes the first; decide: SQLite's answer needs its order, so refuse without `limit 1` and a total order, or require an aggregate), and what counts against `SpoolLimit`.
> 3. **Names:** an inner name that is also an outer name resolves to the inner table, as in SQLite; an outer column needs no qualifier when it is unambiguous; ambiguity and unknown names give SQLite's errors in s4ql's order of name errors (#391). Nesting: one level of correlation at first, to the directly enclosing statement; deeper is refused with the reason, unless it falls out for free and SQLite's answer is certain.
> 4. **In writes:** `update t set n = (select count(*) from p where p.owner = t.k)`, `delete from t where not exists (select 1 from p where p.owner = t.k)`, and in `returning`: decide by what reads the table being written (the rule for uncorrelated subqueries in writes exists: follow it), measure SQLite, and refuse with a rewrite what cannot be made certain.
> 5. **Access:** the inner statement uses the key or an index for the correlated equality as a plain statement with that value as a parameter would; show the order of rows stays the written one and that a missing index costs a scan per outer row, which is charged or bounded as the roadmap's limits say.
> 6. **Checks:** a profile `correlated` in every generated check; planted bugs include: the subquery evaluated once for all rows; the outer value of the previous row; NULL outer value matching; `not exists` true for a NULL comparison; the scalar subquery's first row by another order; inner name resolved outward; the subquery not seeing the transaction's own writes; uncharged spool. A search of your own beyond the tests: 3,000 statements, with joins of three tables, left joins, keys of several columns, CTE bodies as the outer or inner table, `like`, `case`, `group by` by alias.
> 7. **Telemetry:** decide with the observability skill; keep it small.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `correlated` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/subqueries.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-correlated/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Measure each form against SQLite 3.54.1, decide which run and which are refused with a rewrite that runs, write the rule of evaluation, build it, and check it by hand-written tests, a search of my own, a generated profile in slot 39 with a model, planted bugs, and overlays.

**Inferred intent:** Applications ask "which rows have none of these" and "how many of these does each row have" with correlated subqueries, and the answer has to be SQLite's or an error.

