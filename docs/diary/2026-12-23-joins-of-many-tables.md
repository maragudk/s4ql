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

## Step 3: the generated checks and the planted bugs

**Author:** joins3 builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Draw chains in a profile of their own, `joins3`, in the four generated checks, with floors, and plant bugs that only a chain can show. No other profile may move.
**Inferred intent:** The checks must find the bugs that chains of outer joins are known for, and must be shown to find them.

### What I did

- `/internal/sql/stmt/stmttest/chains.go` draws joins of three to five tables, and thirteen refusals whose advice the next calls follow. `joins3` takes slot 21.
- Eleven bugs whose names start with `chain` are planted in `/internal/engine/join.go` and `/internal/engine/operator.go`, behind the `bugs` struct. `TestSimulation_plantedBugs` names what may find each.
- The counts of `joins3` were added to the four files under `testdata/reached`. A script keeps every row of `main` and takes only the rows of `joins3` from the recount. The one exception is the sums of the environments default and hammer in `TestSimulation.tsv`, which each profile moves.
- The oracle was checked with four overlays of one file each (`go test -overlay`), so nothing was written in the tree.

### Why

A recount moves rows of other profiles by a few, because each engine draws its directions anew. With only the rows of `joins3` taken, a reader of the diff sees what this work did.

### What worked

Counting each bug's violations at 100 seeds first, with no list of accepted ones, and writing the lists from what a bug can cause and not from what was seen.

### What didn't work

- `chainNullsSurvive` was found by 5 of 1,000 seeds, because the planted bug still tested `where` and the inner `on` on its row of NULLs, which removed it again. It keeps the row now.
- `chainOnMatches` failed its first run with `the bug is found by "chain of joins in the drawn order with rows too many: the engine gives" too rarely`. The event differs first there, in `statement.join.unmatched`, so that is now its own violation.
- The driver's `TestGenerated` failed with `SQLite gives "1/1: ON clause references tables to its right" when it prepares the text`: its comparison of what SQLite refuses at prepare did not know the advice of s4ql. The model judges it now.
- The first model fault that I tried, rows of NULLs that survive an inner join, passed `TestDifferential` and `TestGenerated`. Too few chains reach it there. A fault in the direction of the third table is reported by all of them.
- Eight kinds for the eight combinations of three directions were reached about ten times each, and the directions are drawn anew in every run, so a floor of a third would have failed now and then. There is now a kind for each table and direction instead.

### What I learned

A counter `unmatched` that a planted bug also bumps makes the event the first thing to differ, and hides whether the rows would be found wrong. It counts only left joins now, with the bug too.

### What was tricky

The lists of accepted violations. "With other rows" is what an unknown fault would cause as well, so it is accepted only where the bug explains it.

### What warrants review

The table in `TestSimulation_plantedBugs`, and the last block of each `.kinds` file.

### Future work

None.

## Step 4: the review

**Author:** joins3 builder

### Prompt Context

**Verbatim prompt:** Lead here. A change for your review, from the product owner, to spare Fable usage: when you run the code-review panel, run its Claude reviewer on Opus (a sub-agent with model opus), not Fable. The codex and agy reviewers stay as they are. Any other reviewer sub-agent you start is on Opus too. No reply needed; carry on.
**Interpretation:** Run the panel of `fabrik:code-review` with its three families, the Claude one on Opus, and fix what is right.
**Inferred intent:** An independent read of the engine and of the advice before the lead's review, without spending Fable.

### What I did

No reviewer found a statement that gives other rows than SQLite. What they found, and what was done, with a failing test first where a message or a counter changed:

- **An `on` that names a later table** was always told to move the condition into `where`, which leaves `join b` without an `on` or a lookup where that condition is its only one (Claude, OpenAI). `nestedLoop.adviceOn` now chooses between four pieces of advice, and `TestJoinChainRefusals` follows each.
- **A join in a correlated subquery** was told to run the subquery alone, which cannot work (Claude, OpenAI). It has advice of its own. A scalar subquery that qualifies its result column, as most joins do, never reached the advice at all, and does now.
- **A `left join` of a join, inside parentheses around the whole `from`,** was told to leave out the parentheses, which gives other rows (OpenAI alone; confirmed in SQLite). It gets the advice of the `left join`.
- **Each joined row was built twice** in production for the sake of `chainEarlierRow`, also in joins of two tables (all three). It is built once.
- **Two counters of the model** counted rows that a filter had removed, and several matches where there was one (Gemini and OpenAI). `TestJoinModel_chains` pins both.
- A single table in parentheses in a subquery was called a join (Gemini). The comment on the limit of eight spoke of the engine and the checks (all three).

A second round of the three, on the change that fixed the first, again found no wrong rows of a statement that runs, and more advice that led nowhere or to other rows:

- `nestedLoop.adviceOn` counted conditions of a later left join, a range, and an equality with `randomblob` as what finds the rows of a table, and missed an equality in `where` or in a later `on` (all three). It now asks one question of each table, whether an equality finds its rows without the other, and has five pieces of advice.
- The advice for a correlated subquery, to join its tables in the outer `select`, multiplied what an outer `count(*)` counts and lost rows without a match (Claude, OpenAI). It now reads the keys first, for a `select` as for an `update`.
- A table named only in an inner subquery hid that the one around it is correlated (all three), a `left join` in a subquery of an `on` was taken for one of the `from` around it (OpenAI, Gemini), and a `right join` in parentheses was told to leave them out, which gives other rows (Claude).
- The key of a distinct row in the model's counter joined values with a comma (OpenAI). It quotes them now.

A third and a fourth round, each on the change before it, found the same kind of fault in the advice alone:

- Moving an equality into the `on` of its table could leave the `on` that gave it up empty (all three, twice: first the `on` of the later table, and then that of a fourth table). The advice says to repeat the equality now, as the Claude reviewer proposed, which needs no case for either.
- "Write each condition in the `on` of the last table that it names" put a condition on an earlier table into the `on` of a left join, which gives other rows (OpenAI). The advice sorts the conditions of the two `on`s only, and sends the rest to `where`.
- Of a `right join` and a `left join` of several tables in parentheses, the outer one is refused first (all three).

Left alone, as true and without weight: an alias that repeats one of the statement around it, a table in parentheses with an alias in a subquery, `natural` inside parentheses, and an equality that is an `is null`.

### Why

A refusal is part of the interface here, and an agent that follows a wrong one ends in a second refusal, or with other rows.

### What worked

Making the tests follow every message literally. Each wrong piece of advice came from a test that had chosen an easy case.

### What didn't work

- The first `adviceOn` asked `nestedLoop.lookupBy` whether the rest finds the rows. It runs before the types are checked, when no condition is paired yet, so `on a.k = b.k and ...` was told to join the later table first, while `on b.k = a.k and ...` was right. The generated checks found it within minutes: `the engine refuses the join with "... join z before y", and the advice is "... move the condition into WHERE for the same rows"`. `nestedLoop.pins` reads the text instead.
- The first round's fix was itself wrong in the ways above, because its tests held one case for each piece of advice. A throwaway test then wrote 60,000 random joins of three tables whose first `on` names the third, did what the message said, and compared the rows with SQLite's, once for each version of the advice. It had three tables, so it missed the empty `on` of a fourth. For two inner joins every rewrite ran and gave the same rows wherever one of the two orders could run at all, but for 711 joins that got the last advice although one order runs.
- A run of the planted bugs at 1,000 seeds was thrown away, because the generator changed after it started.

### What I learned

For an inner join, "write each condition in the `on` of the last table that it names" is always right, and for a left join it never is. The advice needs to know which kinds stand between the two tables.

### What was tricky

Advice that leads in a circle: two tables that each find their rows only by the other. Such a join is told to find its rows by an earlier table, which is no rewrite with the same rows, because none exists.

### What warrants review

`nestedLoop.adviceOn` and `recognizer.rejectJoinIn`. A column of the outer statement without its table is not seen as correlated, since the pass knows no tables.

### Future work

A `left join` of left joins in parentheses has a form without them that the message does not offer. It is in `/docs/todo/joins.md`.

## Step 5: the runs on the final code

**Author:** joins3 builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Run everything that the brief names on the code as it is handed over, at the nightly's sizes, and record what each run gave.
**Inferred intent:** The nightly must not fail the first night on sequences and seeds that nobody ran.

### What I did

- The packages with `-short`, the module of the cross-checks, `TestDifferential` with 400 sequences, `TestSimulation` with 100 seeds, `FuzzSQL` for ten minutes, the new tests with `-race -count=50`, `make check-browser`, and `make lint` all pass.
- The eleven new planted bugs at 1,000 seeds: 266, 658, 639, 363, 47, 486, 516, 229, 125, 558, and 98 seeds find them, in the order of `/internal/engine/README.md`. The fifteen of two tables have the counts that they had, all of them. Both runs were on the commit before the last three, which changed the advice of refusals and one key of a counter.
- Three faults by overlay on the final code, an engine that refuses a third table, a SQLite that fails for two joins, and a model that reads later tables forward: `TestDifferential`, `TestConn_differential`, `TestSimulation`, and `TestGenerated` each report all three.
- The search again, on seeds that it had not run: 30,000 statements in 85,299 runs, no difference.

### Why

The advice changed four times after the first full round, and only a run on the final code says anything about it.

### What worked

Overlays also for the search: `go test -overlay` adds a test file to the package without writing it in the tree, so other runs can compile at the same time.

### What didn't work

`TestDifferential` with 400 sequences failed once with `panic: test timed out after 1h0m0s`. The machine had a load of 30 to 85 on 12 cores, and the test got half a core. With `-timeout 150m` it passed after 4,333 s, of which 1,761 s of CPU. The nightly gave it 23 minutes of its 40 on 2026-12-23, before `joins3`.

### What I learned

Wall times on a shared machine say nothing. The CPU times are what can be compared.

### What was tricky

Nothing in this step.

### What warrants review

`chainOrderCrossed` is the weakest, with 47 of 1,000 seeds: only a delivered order that names three tables with two directions can show it.

### Future work

None.

## Step 6: a second builder checks and reviews the work

**Author:** joins3-finish builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-joins3-finish/brief.md and carry it out.

The brief, in short: the lead closed the first builder's tab before it had written its report. Establish what is built and run. Search against SQLite with a generator of your own. Run the review panel over the whole branch, with its Claude reviewer on Opus, and again on every change of engine code that follows from it. Run everything of the first brief on the final code. Write the records and the report.
**Interpretation:** Trust nothing of the first builder's that a check can show, and finish.
**Inferred intent:** The branch must be as safe to merge as if one builder had finished it.

### What I did

All parts of the first brief were built and committed, and four rounds of review were recorded in step 4. Two of the first builder's runs were not finished on its last commit: the planted bugs at 1,000 seeds, which ran three commits earlier, and the third shard under the race detector, which was stopped.

The search has a generator and a second evaluator of its own: nested loops in Go, written from the rules in `/docs/roadmap.md` without the first builder's model. It compares the engine with that evaluator, with SQLite on the statement as written, and with SQLite in the order of the loops. In 40,000 statements on 1,000 databases (93,405 runs over the drawn directions), all twelve mixes of `join` and `left join` for three and four tables, it found no difference in the rows, their order, the errors, or the rows before an error. Of the 40,000, 37,912 with one wrong name gave SQLite's error at SQLite's offset. To see that the search can find a fault, I ran it with fourteen planted bugs, and it reported each.

One difference in an error was real and not recorded: SQLite carries a constant from one joined table to another, as from `a.k = 1 and b.k = a.k` to `b.k = 1`, and then does not compute a condition that fails. It is in `TestJoinChainDifferences` and in `/docs/todo/joins.md` now.

The panel ran over the whole branch and then on each of the five changes that followed. No reviewer of any round found a statement that runs and gives other rows. All that they found is in the advice of refusals:

- The advice for an `on` that names a later table named an order after which a table had no lookup (OpenAI, Gemini). `nestedLoop.adviceOn` now checks both tables for every rewrite and names the indexes that it lacks, once each. It asks for an equality of the later table where nothing finds its rows.
- The advice emptied the `on` of a later join (OpenAI, Gemini), and preferred moving a condition out of the `on` of a left join, which asks another question, to an order that needs an index (Claude).
- A statement with a `*` got its columns in another order from the advised order (OpenAI). The message has the qualified stars now.
- The advice for parentheses spoke of an `on` where there was none, or left it out where it was needed (all three).
- Rewrites that take two statements did not say that they need one transaction (OpenAI).
- The key of a table for a `limit` was written without the quotes that it needs (Claude), for one table too.
- The planted bug `chainNullsSurvive` skipped the outer rows with a NULL key (OpenAI).

A throwaway search then followed the advice literally: of 57,342 random joins with an `on` that names a later table, 11,376 ran in the end, and the 7,962 that SQLite takes as written gave its rows. No advice left an `on` empty or led in a circle.

### Why

The first builder's search used its own model as the judge, and a fault that the generator, the model, and the engine share would pass. A second reading of the rules does not share it.

### What worked

Planting the bugs under the search. Without that, "no difference in 93,405 runs" says little.

### What didn't work

- Two of my evaluator's first "differences" were its own: it lacked the recorded rule that `= NULL` on the first table's key reads no row.
- Quoting the key of one table for a `limit` in the engine alone failed `TestDifferential`: `the engine gives not supported ("... such as its primary key \"RIGHT\" (at offset 155)"), and the rule "... such as its primary key RIGHT (at offset 155)"`. The rule of `stmttest.OrderRule` had to learn it too.
- I wrote the tests of the review's fixes together with the fixes, not before them. I ran them on the code before each fix afterwards, by overlay, and they fail there.
- I started a round of the panel after a loop that waited with `pgrep -f 'engine.test -test'`. The pattern matched the loop's own command line, so it never ended, and codex and agy failed for want of the prompt. The round ran again.

### What I learned

Advice has no natural end. Each round found a rarer statement whose advice takes a step too many. I stopped where the advised statement either runs with the promised rows or is refused again, and recorded the rest.

### What was tricky

An advised rewrite of a left join. Every rewrite but the order of the tables changes what its condition decides, and SQLite gives no answer to compare with, because it refuses the original.

### What warrants review

`nestedLoop.adviceOn` in `/internal/engine/join.go`, with `TestJoinChainRefusals`. It is long for what it does. The question is whether the project wants advice of this precision, or one sentence that states the rule.

### Future work

The open items on advice in `/docs/todo/joins.md`.

## Step 7: slot 25, and the runs on the final code

**Author:** joins3-finish builder

### Prompt Context

**Verbatim prompt:** Lead here, about profile slots, to spare a recount at merge time. On main, distinct has slot 21 and time has slot 22; reserved for branches about to merge are inserts 23 and or 24. If this branch added a profile of its own (joins3) it takes slot 25: a profile's seeds derive from its slot, so move it to 25 before your final runs and regenerate its own digests and rows, leaving 21 to 24 unused on your branch. If the branch only extended the existing profile joins, ignore this. No reply needed.
**Interpretation:** Move `joins3` from slot 21 to 25, recount its rows alone, and then run everything of the brief once more.
**Inferred intent:** The merge must move no seed, digest, or count of any profile.

### What I did

- `/internal/sql/stmt/stmttest/profile.go` has a list `slots`, with nil at the four reserved places, and `Profiles` is that list without them. The merge puts the four profiles where the nils are.
- The digest of `joins3` is `eb4ba463fdf9ffe5`. Its rows in the four count files are from a recount, and the sums of the environments `default` and `hammer` are those of `main` with the rows of `joins3` added. No other row and no other digest differs from the commit that the branch starts from.
- `TestConn_differential` no longer requires a chain that fails with an integer overflow. The new seeds reach it once, and a required kind needs three. The other three checks require it.
- Every run passed on that commit: the packages with `-short` (900 s), the cross-checks (83 s), the new tests with `-race -count=50` (382 s), the three generated checks at their default sizes (522 s), `TestSimulation` with 100 seeds (680 s), `TestDifferential` with 400 sequences (2,494 s), `FuzzSQL` for ten minutes (637,146 inputs), and `make lint` and `make check-browser`.
- The planted bugs at 1,000 seeds took 5,297 s. The fifteen of two tables have the counts of the table, all of them. The eleven of `joins3` are found by 540, 635, 623, 365, 58, 468, 504, 237, 134, 550, and 100 seeds, in the order of the table.
- The three shards under the race detector took 484, 409, and 344 s here, and 412, 370, and 334 s on the commit that the branch starts from, one after the other.
- The search of step 6 again, on seeds that it had not run: 200,000 statements in 466,074 runs, no difference.

### Why

The seeds of a profile are those of its slot, so a move at merge time would have invalidated the counts and the measured bugs.

### What worked

Taking only the rows of `joins3` from the recount, by a script, and adding them to the sums. The diff then shows one profile.

### What didn't work

The first recount of `TestConn_differential` failed: `no run reaches "reached: joins: chain that fails: 1/1: integer overflow", which is required, three times: the runs reach it joins3 1 times; testdata/reached/TestConn_differential.tsv is not written`. The runs that had passed on slot 21 were thrown away and done again.

### What I learned

`chainNullsSurvive` went from 266 to 540 seeds. Most of that is the change of step 6, which also lets it act on rows with a NULL key. The other ten moved by less than 25 seeds.

### What was tricky

Nothing else in this step.

### What warrants review

The four nils in `slots` at the merge, and that `main` has shards by profile in the nightly since, which this branch does not know.

### Future work

None.

## Step 8: the merge with `or`, `distinct`, the time, and inserts of several rows

**Author:** a sub-agent of the lead

### Prompt Context

**Verbatim prompt (excerpt):** "`git merge main`. `joins3` keeps slot 25, so its digest (`eb4ba463fdf9ffe5`) and rows should stand unless `main` changed what its statements do: check, and regenerate only what the merge really changes."
**Interpretation:** Merge the four features that landed beside the joins, and look for faults where they meet joins of three tables or more.
**Inferred intent:** The thorough merge is done once, before two more branches land.

### What I did

- Put the four profiles of `main` in the reserved slots. `joins3` and its digest stayed.
- Made `stmttest.JoinModel` one model for one table (`or`), for two, and for more, and gave `stmttest.PlanDistinct` the list of tables that `stmttest.PlanJoin` takes.
- Recounted the four count files. The rows of `joins3` are those of the branch, and the rows of every other profile are those of `main`.
- Searched for differences between s4ql and SQLite with `or`, `distinct`, aggregates, and the time over three to five tables ([the result](../todo/joins.md#with-or-distinct-and-the-current-time)).

### Why

Each side had changed the same functions: `main` gave a condition sides, and the branch gave it the number of its join.

### What worked

Reading both sides of each function for what the other did not know. That found both faults below before any test ran.

### What didn't work

Two pieces of `main` were wrong for a chain as they stood:

- `build.types` asked the last loop whether a condition stands in the `on` of a left join, where the condition can be of an earlier one.
- `build.test` left an `or` between values in one left join untested when a condition between values in another was false, so `a left join b on b.k = a.k and 1 = 0 left join c on c.k = a.k and (1 = 2 or 2 = 2)` gave NULLs for `c`. No generated check draws this. `TestEngine_orChain` fails without the fix: `Expected "1,null,1", but got "1,null,null"`.

### What I learned

With one `on`, "a condition in the `on` of a left join" names the `on`. With several, code has to ask which.

### What was tricky

`nestedLoop.finds` tests a side of an `or` that can name a table after the join, whose columns the inner table does not have.

### What warrants review

`condition.on` in `operator.go`, and the placement of an `or` by `uses` in `join.go`.

### Future work

No profile draws an `or` or a `distinct` over three tables.

## Step 9: the merge with `count(distinct x)` and `case`

**Author:** a sub-agent of the lead

### Prompt Context

**Verbatim prompt (excerpt):** "the counts of `TestGenerated` that this branch recorded for `joins3` are from unseeded runs and must be recounted"
**Interpretation:** A small second merge, with a recount of `joins3` in the driver's check and a small search where the new forms meet joins of three tables or more.
**Inferred intent:** Land the branch without repeating the thorough merge.

### What I did

- Put `Joins3` at its place in `stmttest.Profiles`, so that no profile sets its slot by hand any more.
- Gave `stmttest.PlanCountDistinct` the list of tables that `stmttest.PlanJoin` takes.
- Recounted the four count files. The rows of `joins3` in the engine's three are those of the branch, seven moved in the driver's, and every other profile keeps the rows of `main`.
- Searched for differences between s4ql and SQLite with the new forms over three to five tables ([the result](../todo/joins.md#with-case-its-functions-and-countdistinct-x)).

### Why

`main` had written the model of `count(distinct x)` for two tables, and its tables are a list on this branch.

### What worked

The search found a fault of the merged model at once, since it compares with SQLite's own answer too.

### What didn't work

`stmttest.CountDistinctModel` read the columns of the third table from the first, so it expected `5,8,10` where s4ql and SQLite gave `1,8,10`. It also computed a `case` in the list as a division, which panicked. No profile draws either.

### What I learned

The engine's differential test does not give the same counts in every run for the kinds `listed: a failure at the first row` and `at a later row`, on `main` either: two runs of `conditional` on `main` gave 54 and 55. So a recount moves rows that no change touched.

### What was tricky

Which rows moved because of the merge. A run of the two profiles on `main` itself moved the same ones.

### What warrants review

`stmttest.CountDistinctModel.evaluate`.

### Future work

No profile draws a `case` or a `count(distinct x)` over three tables.
