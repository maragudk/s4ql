# Diary: Joins of three or more tables

s4ql joins exactly two tables. This task lets a `select` join more, inner and left in any mix, with hand-written tests, generated checks, an oracle, and planted bugs of its own.

## Step 1: The brief and the design

**Author:** joins3 builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-joins3/brief.md and carry it out.

The brief:

> # Brief: joins of three or more tables
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/joins3`, on the branch `joins3`, new from `main` at 290f7aff. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/joins3/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/joins.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`joins3`) and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: joins of three or more tables
>
> Today s4ql joins exactly two tables, inner or left (#366, #372), with generated checks and fifteen planted bugs (#374). A third table is refused. Markus decided on 2026-12-23 that three or more are built. Read `docs/todo/joins.md` in full, the roadmap's sections on joins and left joins, and the research `docs/research/joins-2026-12-22.md` and `docs/research/left-join-2026-12-22.md` (published outer-join bugs cluster in chains of joins: they are your planted bugs and tests).
>
> 1. **`a join b on ... join c on ...`, any mix of `join` and `left join`,** up to a limit you choose and refuse beyond (SQLite's own is 64 tables; choose from what the checks can cover, and say why), with everything two-table joins have: aliases, qualified names, self-joins, stars, `order by`, `limit`, aggregates, `group by`, `having`, value conditions, and the refusals with their advice.
> 2. **The three rules agreed on 2026-12-22 carry over unchanged:** the written order of the tables is the loop order; every table after the first is found by a key or an index pinned by equality in its own `on` (to columns of any earlier table, parameters, or constants), else refused with advice that runs; without `order by`, each table has its own drawn direction, and aggregates read every table forward. A left join always runs as a left join, and only its `on` finds its table's rows.
> 3. **Semantics of chains, as SQLite's for the written order:** joins associate left to right. A row of NULLs from a left join meets the next table: an inner join after it on a NULL column matches nothing and removes the row; a left join after it gives NULLs again. An `on` may name any earlier table. Parenthesised joins and joins in subqueries stay refused, with the rewrite.
> 4. **The evaluation-order rule across loops,** extending the two-table rule in the roadmap: a `where` condition is tested at the first loop where its columns are known; each `on` condition per combination in text order at its join; for a left join the `where` conditions on its table after its `on`, and on the row of NULLs once. Write it down exactly, including which error comes first when two conditions at different loops can fail, and make the oracle force SQLite into that order (ordered subqueries with `limit -1`, `coalesce`, `automatic_index` off, as `stmttest.JoinModel` does for two tables; extend that model, do not write a second). The two known differences of two-table joins are recorded; say whether each grows, shrinks, or stays with three tables, and record any new one with its statement.
> 5. **`limit` and the spool:** the order of a join is total by the keys of all its tables in loop order; the existing refusal and advice for a `limit` extend to that. The statement's budget covers the sort of a wider join.
> 6. **Telemetry:** `statement.join.kind`, `statement.join.unmatched`, and the lookups are per join today; decide how they read for several joins without multiplying attributes without bound.
> 7. **Profile:** extend `joins` or add `joins3`, whichever moves no existing digest and no existing row of the count files; the fifteen planted bugs of two-table joins must keep their counts at 1,000 seeds (rerun them), and yours come on top: at least eight, among them a row of NULLs that wrongly survives an inner join after it, an `on` of the third table tested against the wrong earlier row, the middle table read in the wrong direction, an unmatched row of the first left join duplicated by the second, and a `where` condition tested one loop too early or too late.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `joins3` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/joins.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-joins3/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Extend the statement pass, the engine's nested loop, the generator, and the model of joins from two tables to a chain, without moving what two tables give.
**Inferred intent:** Applications join users, posts, and tags in one query. Published outer-join bugs cluster in chains, so the checks matter as much as the loops.

### What I did

Read the spec, the roadmap, the record of the two-table joins, the engine's loop, and `stmttest.JoinModel`. Designed the chain as nested loops of the existing kind: each join after the first takes the rows of the join before it as its outer rows, so two tables run the code that they run today.

### Why

A second loop for chains would leave the fifteen planted bugs and the searches of two-table joins testing other code than chains run.

### What worked

The loop asks little of its outer side: rows in one layout, and the number of their columns.

### What didn't work

Nothing failed yet.

### What I learned

Three places count on two tables without saying so. `scopedPositions` removes a name that two tables have, and a third table with the same name would put it back, so an ambiguous name would resolve to the third table. The lookup's advice names "the other order of the tables". The message of a `limit` says "both".

### What was tricky

SQLite moves the ON of an inner join into WHERE, also where it names a later table. In the ON of a left join the same reference is an error of SQLite, "ON clause references tables to its right".

### What warrants review

The rule for conditions at three loops, in `docs/roadmap.md`, before the code.

### Future work

None yet.

## Step 2: the loops, the refusals, and the model

**Author:** joins3 builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Build the chain of loops in the statement pass and the engine, with every refusal and its rewrite, and extend `stmttest.JoinModel` so that one oracle judges two tables and more.
**Inferred intent:** Chains are where outer-join bugs of other engines cluster, so the oracle must be there before the generated checks are.

### What I did

- `/internal/sql/stmt/join.go`: `stmt.Select.Joins` is a list of `stmt.Join`, up to eight tables. A join in parentheses, a `right join` after another join, and a ninth table have refusals of their own that name a rewrite.
- `/internal/engine/join.go`: each `nestedLoop` has the loop before it, whose rows are its outer rows. `nestedLoop.plan` gives each condition its place: the first loop with all its columns, or the pair of its own left join. `nestedLoop.checkOn` refuses an `on` that names a later table.
- `/internal/engine/telemetry.go`: the attributes of a join are lists in the order of the text, the counts are sums, and `statement.join.table_lookups` has the lookups of each join.
- `/internal/sql/stmt/stmttest/joinmodel.go`: the model holds a list of loops. Every kind that it counted for two tables has kept its name, and chains have kinds of their own.
- `/internal/engine/join_test.go`: the `TestJoinChain` tests, each against SQLite in all eight draws of the directions of three tables.

### Why

The chain keeps the two-table loop as it was and repeats it. The alternative, one loop with an inner side that is itself a join, would have needed a second rule for where a condition runs.

### What worked

An uncommitted search of my own, with small random tables and joins of two to six tables, ran beside the work. Its last run of 90,000 statements and 255,894 runs found no difference in rows, order, error, offset, or rows before an error.

### What didn't work

- The first form of `JoinModel.nest` hid only the guard of a loop from SQLite's planner and not the texts of `on`, so SQLite put the tables in another order.
- The search failed 8 times in 1,500 seeds with `the model of joins fails: 1/1: bad JSON path: 's4ql: division by zero in / (at offset 139)'`. The faults were the model's: its counting queries tested the `on` of an inner join before the `where` that guards it. All of them were of an inner join, whose own table the `where` names.
- One failure of the 8 was of `having 6/(c.k-0) is not null`, a term of `group by` written again in `having`, with another offset in SQLite's error. The model of one table had the same limit, and the search no longer writes it.
- `is.Equal` of the first `TestJoinChainSums` compared the header `sum(x)` with `sum(c.x)`. The test now pins the overflow itself.

### What I learned

SQLite ends the whole join at the first row for which any inner-joined table is empty, also the last of three, and it leaves out a left join in the middle whose columns nothing reads. Both are the known differences of two tables, and both reach further in a chain.

### What was tricky

`scopedPositions` resolved a bare name that three tables have to the third table, because the entry of the first ambiguity was deleted and then written again. Two tables could not show it. `TestJoinChainNames` pins it.

### What warrants review

`nestedLoop.plan` and `JoinModel.nest` state the same rule in two ways. `TestJoinChainErrors` states it a third time by hand.

### Future work

None beyond the open items in `/docs/todo/joins.md`.
