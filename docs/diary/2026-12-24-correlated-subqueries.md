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

### What I did

I read the brief, the study in `/docs/research/next-forms-2026-12-23.md`, the roadmap, and the notes on `in (select ...)`, `like`, and joins, and measured each form of the brief on SQLite 3.54.1. The design that came out: a correlated subquery is the same subquery with a parameter in place of each column of the statement around it, built again for each row that reaches it.

### Why

The parameter gives the key and the indexes of the inner table to the correlated value without any code for access, and every rule that an uncorrelated subquery follows (types, order, two rows, spools) holds for each run.

### What worked

Everything after the names is the code of the uncorrelated subquery. The refusals come from one build with representative values that are not NULL, so none depends on a row.

### What didn't work

A left join as the rewrite of `not exists` is not exact with duplicates and NULLs, and the refusal's old advice, `(select count(*) ...) = 0`, was refused itself. So `not exists` had to run.

### What I learned

SQLite reads the updated table as changed so far from a correlated subquery of SET, so its answer depends on the order of its scan. That form is refused. In WHERE it sees the table as it was before.

### What was tricky

Deciding where a refusal is enough: a join in `exists` has an exact rewrite as `in`, a scalar subquery with several rows has none.

### What warrants review

The rule in `/docs/roadmap.md` against the statements of `TestEngine_correlated` in `/internal/engine/correlated_test.go`.

### Future work

A second level of correlation, subqueries in RETURNING, and subqueries in an expression.

## Step 2: The statement pass and the engine

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** The same brief as step 1.
**Interpretation:** Recognize the forms, resolve the names, and run the subquery for each row.
**Inferred intent:** The feature itself, with refusals that say what to write.

### What I did

The recognizer in `/internal/sql/stmt/recognize.go` takes `not exists`, a scalar subquery as a result column (`ExprSubquery`) and as a value of SET, and qualified names in a subquery. `WithArguments` writes a parameter for each column outside. The engine has `lateral` in `/internal/engine/correlated.go`, and `core.SpoolUsage` has `Repeated` and `EndRun`, so that the runs share the budget of the statement.

### Why

See step 1.

### What worked

The access, the order, and the errors of each run needed no code of their own.

### What didn't work

`update t set c = (select ...)` in a read-only transaction gave the internal error `the subquery 1 in neither the select list, SET, ...`, because `update.assigned` read what is bound only outside such a transaction. The generated sequence `correlated-163` found it. It was new on this branch.

The first version computed both sides of a comparison always. SQLite does not run a subquery when the other side is NULL: `select k from t where a = (select sum(u.a) from u where u.t = t.n)` with a NULL `a` and an overflow in the sum gave the error in s4ql and no rows in SQLite. No generated check had found it, since the model computed both sides too. I found it by asking which side SQLite computes first, and `condition.beside` now does the same.

### What I learned

SQLite computes the side without the subquery first, whichever side it is on, and of two subqueries the first in the text. `in` runs the subquery also for a NULL, unless its list has one element.

### What was tricky

When a select list with a subquery is computed. In a select of one table that sorts, SQLite computes a column that ORDER BY does not name after the sort, so rows come before its error. In a sorted join it computes the list before the sort.

### What warrants review

`condition.beside` in `/internal/engine/operator.go`, and the charge of the spools in `/internal/core/readspool.go`.

### Future work

None beyond step 1.

## Step 3: The model, the profile, and the tests

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** The same brief as step 1.
**Interpretation:** A profile `correlated` in slot 39 for each generated check, judged by a model that does not trust SQLite's own correlated runs.
**Inferred intent:** Trust in the answers by checks that would find a fault.

### What I did

`/internal/sql/stmt/stmttest/correlated.go` draws the statements, and `/internal/sql/stmt/stmttest/correlatedmodel.go` writes each subquery as a CASE of what it gives for each combination of the outer values. The model says how often the subqueries ran, and the event must agree. `TestSimulation` probes the spool budget. A search of my own, not committed, compares random statements of a wider grammar with SQLite directly.

### Why

SQLite's answer to the text is one oracle, and the CASE is a second that also gives the errors that only s4ql has.

### What worked

The model is a `JoinModel`, so joins, sorts, limits, and access came with it.

### What didn't work

`TestSimulation` failed with `a write without its WHERE` in the model of writes until it took an update without a WHERE. `TestGenerated` judged a select through `Exec` as one with missing rows. The refusals of six kinds counted no advice as followed, since statements over a body and writes return before the count.

### What I learned

A model that shares an assumption with the engine finds nothing about it. The run of a subquery beside a NULL was such an assumption.

### What was tricky

The order in which the direction drawn for each table changes the rows of a statement without a total ORDER BY.

### What warrants review

`JoinModel.write` for a comparison with a subquery, and `lateralEvent`.

### Future work

None.

## Step 4: The planted bugs and the oracles

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** The same brief as step 1.
**Interpretation:** At least eight permanent planted bugs with narrow symptoms, and three overlays that the checks must report.
**Inferred intent:** Evidence that the checks see a fault of this feature.

### What I did

Twelve bugs in `lateralBugs` in `/internal/engine/bugs.go`. Three overlays, of which nothing is in the tree: an engine whose subquery gives 1 for every row, SQLite failing on every statement with one, and a model in which `not in` of no value is NULL. `TestDifferential` and `TestSimulation` failed under each.

### Why

A check that has never failed says little.

### What worked

All twelve are found by more than one seed in twenty.

### What didn't work

`lateralOutward` first gave internal errors in place of wrong rows, because it took qualified names and columns of the key. `lateralKeepsCharge` was not found until a probe sorted within each run.

### What I learned

A bug of the budget needs a probe that sets the budget just above what one run takes.

### What was tricky

Which symptom comes first for `lateralOutward`: the event names another access before any row differs.

### What warrants review

The symptoms of `lateralFinds` in `/internal/engine/simulation_test.go`.

### Future work

None.

## Step 5: The reviews, and advice that holds in every place

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** The same brief as step 1.
**Interpretation:** A panel of one Claude reviewer on Opus and one of codex over the branch, and again over each change of the engine that follows from it.
**Inferred intent:** Independent readers for the rows, and for what a refusal tells its reader to write.

### What I did

Eight rounds, on 3acfb39e, 00d11fb0, 57e1f7f9, 7b73b4b2, ccf8f3ce, 2021c3e4, eccddbf7, and 6c17c312. The first found the internal error of a subquery with `randomblob` in an update that reads its rows again, the aggregate of outer columns in IN, and columns of the statement beside an aggregate. Every later round found faults of advice only: no statement that ran gave other rows than SQLite.

`TestSimulation` of the other profiles then panicked, since a few subqueries of their generators, which the engine refused before, now run as correlated ones. `run.strayed` in `/internal/engine/simulation_test.go` judges those, and counts them.

### Why

The refusals are part of the interface. An agent follows them without a person, so a rewrite that runs and gives other rows is worse than none.

### What worked

Other forms replaced those that needed a list of exceptions. `1 in (select 1 from ...)` and `1 not in (select 1 from ...)` stand for `exists` and `not exists` of a join. `group by u.k = u.k`, over a key, stands for `group by` of an outer column, and keeps `having`, `in`, and the absence of a group for no rows. For a subquery in a subquery, the application reads the rows of the statement and runs the outer subquery for each, whatever the two are.

### What didn't work

The first advice for `exists` of a join, `x in (select c ...)`, was amended three times: for an aggregate and an `offset`, for a left join, and for an `or`. Each round found the next exception, the last one a missing pair of parentheses around `x is null or x not in (...)` beside `and`, with which a `delete` takes rows that it should keep. The advice for `group by` first said to put the `having` into a `case`, which gives a value for no rows with `having count(*) < 2`. The advice for a subquery in a subquery was a join of the two tables, which is wrong under an `or`, beside a group, for an aggregate, and where the joined table hides the one of the statement. Selecting the keys for which the condition holds came next. It fails where the inner subquery names the statement, as relational division does.

`TestSimulation -short` failed with `panic: runtime error: index out of range [-1]` in `subqueryRule`, and later in `WhereRule`. Both look up the column of a subquery in its own table, where a correlated one has none.

### What I learned

When a rewrite needs a second exception, look for another rewrite.

### What was tricky

The judging of the strays: a write in the log, one of a transaction, one refused, and one read only in part each reach the judges by another way.

### What warrants review

The messages of `rejectJoinIn` and `nestedSubquery` in `/internal/sql/stmt`, and the table of rewrites in `/docs/todo/subqueries.md`, whose rows `TestEngine_correlatedRefusals` runs.

### Future work

The eighth round, on 6c17c312, was about the text of the advice for a subquery in a subquery: what to leave out when the rows of the statement are read, and where a `with` stays. The advice now says so, also inside `in`. It does not hold for an aggregate of the statement's columns alone two levels deep, which /docs/todo/subqueries.md names. No ninth round ran, because only texts of the recognizer and tests changed after it.

## Step 6: The final runs

**Author:** correlated subqueries builder

### Prompt Context

**Verbatim prompt:** The same brief as step 1.
**Interpretation:** Every run that the brief names, on the final code, with the counts written down.
**Inferred intent:** Numbers that the lead can check.

### What I did

The recounts of the four generated checks, the twelve planted bugs at 1,000 seeds each, `TestDifferential` at 400 sequences and `TestSimulation` at 100 seeds for the shard of the profile, the search, the race shards, and `FuzzSQL`.

### Why

The panel only reads.

### What worked

The search ran 10,000 statements on 500 databases, and no answer differed.

### What didn't work

`go test -short` failed twice. `TestIn` in `/conn_test.go` still expected the refusal of a correlated IN. `TestSimulation_plantedBugs/lateralFirstTaken` gave `the bug is found by "select of one table in the drawn order with another error: the engine gives" too rarely`, with 3 of 100 seeds: at 1,000 seeds the default workload found it in 49. In the hammer workload 78 of 1,000 find it, 59 by its own violation. `lateralOutward` failed at 1,000 seeds with `finds the bug by another violation`: the bug can take a name from a table that is joined later, which the engine then refuses. That is now one of its symptoms.

The planted bug `existsAgain`, of the profile `selectlist`, failed at 1,000 seeds with `seed 11153 finds something without the bug`: `select of one table in the drawn order with its rows in another order`. The statement names a column outside its EXISTS, so only this branch runs it, and `run.strayed` judged it. The engine had read the table backward and said so in its event. The handler of the simulation keeps the event of a statement only for the profiles whose judges read it, and `selectlist` is none, so the judge took the rows for forward. The handler now keeps it for `run.strayed` in every profile. No run at 100 seeds had found this. The profiles `selectlist`, `subquery`, and `aggregates`, whose generators write such statements, then ran 1,000 seeds without a bug. `aggregates` found three more gaps in what judges a refusal: `text in avg`, a correlated EXISTS beside an aggregate, and the same in a statement that SQLite refuses for another reason (seeds 9609747, 9610899, and 9627795 of the hammer workload). `run.strayed` now asks of a refusal only that it comes before any row, because the profile `correlated` judges by the model which refusal a statement gets. After that the three profiles passed at 1,000 seeds, and `aggregates` at 2,000.

One of those seeds, 3222545 in the default workload, fails with `gives not supported ("s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset 473)"), and the rules []`. It fails in the same way on main.

`TestDifferential` at 400 sequences, for the profiles `subquery`, `selectlist`, `aggregates`, and `insubquery`, found one more gap of this branch. For seed 54675 the engine gives SQLite's `misuse of aliased aggregate n`, and `prepareRefusals` expected the refusal of an outer aggregate before it. The rule now leaves that error to SQLite, with a test. The same runs fail on main for `selectlist` (`the engine chooses a scan of every row, sorted, and the model a scan of every row`) and for `insubquery` (seed 4611686018427409728, where SQLite fails with `string or blob too big` and the engine gives the rows).

`TestSimulation` at 100 seeds of every profile fails for seed 12801490 of the workload `turns` with `the engine says no direction of its rows`. It fails in the same way on main at f231dc9f.

### What I learned

A bug that few seeds find needs its count at the size of the short run too. A form that starts to run also reaches the judges of the profiles that used to see it refused, and 100 seeds are too few to show it.

### What was tricky

Which rows of other profiles in the count files may move. A script kept each row of main but for exact counts and for kinds that came or went.

### What warrants review

The rows of other profiles that moved in `/internal/engine/testdata/reached`. They are kinds of refusals that no longer come, and counts of statements that now run.

### Future work

`FuzzSQL` first stopped at `seleCt Count(0)from t1 hAving Count(0)in(0)` with `the engine gives the rows [], and the rules, in their order, [2]`. SQLite gives no row either, and main fails on the same input, so the rules of the test are wrong and the engine is right. Seed 12801490 of `turns`, and seed 3222545 of the default workload, fail on main too, and are open. So do the two failures of `TestDifferential` at 400 sequences.

## Step 7: The merge with `main` and a check by a second agent

**Author:** correlated subqueries verifier

### Prompt Context

**Verbatim prompt:** The lead's brief: merge `main`, take out advice that can give other rows, and probe where correlated subqueries meet what they had never met.
**Interpretation:** An independent check before the pull request.
**Inferred intent:** No other rows than SQLite's, neither from a statement nor from the rewrite that its refusal names.

### What I did

Merged `main` with `add column`, `unique`, the text functions, `union`, and the window functions. Ran about 970 written statements over their combinations with correlated subqueries, and followed the advice of 94 refused placements. A codex review read `/internal/sql/stmt/recognize.go` and the code that runs a subquery per row.

### Why

The builder's branch and `main` had each been checked alone.

### What worked

Comparing every probe with SQLite, and running each piece of advice as a statement.

### What didn't work

`select k, count(*) over (), (select max(u.k) from u where u.t = t.n) from t` gave other values than SQLite. A window function makes the engine sort rows that hold only the columns that the select list uses, and `resultList.usedColumns` did not count those that a subquery of the list names. Six probes found it, and no generated check had, because the profile `correlated` writes no window function.

Codex found no statement with other rows. It found six pieces of advice that gave other rows in some shape, and all six were true: a rewrite into a subquery in `from` that left a window function, `distinct`, or `limit 0` in the wrong select, a rewrite in the `on` of a left join that dropped the rows without a match, a value computed in the list of a subquery with groups, an alias read as a column, and a subquery of `returning` over the changed table.

### What I learned

A rewrite is exact only for the clauses that someone thought of. The advice now names the clauses that move with it, or says that no rewrite as one statement is known.

### What was tricky

The names of the kinds in `/internal/engine/testdata/reached` hold the start of a message, so a change of a message renames a kind.

### What warrants review

`recognizer.inLeft` and `noneInLeftOn` in `/internal/sql/stmt/recognize.go`.

### Future work

The profile `correlated` could write window functions and compounds around its subqueries.

## Step 8: The merge with the fixes of the hunt across features

**Author:** correlated subqueries verifier

### Prompt Context

**Verbatim prompt:** The lead's brief: merge `main` with #401, and test where one column in two writings and the advice for bodies beside tables meet correlated subqueries.
**Interpretation:** One merge, with the two rules held for correlated subqueries too.
**Inferred intent:** The pull request can land.

### What I did

Merged `main`, and ran 125 written statements where the two meet.

### Why

Both sides had changed what a name in a subquery means.

### What worked

The allow-list of rewrites refuses any select inside the statement, so a correlated subquery in a body or around it never gets a written statement.

### What didn't work

`select k, (select max(u.k) from u where u.t = t.n group by t, u.t) from t` ran, with SQLite's rows, where every other place refuses a column named twice. The scalar subquery with groups now has the same check, `checkResolvedKeys`.

### What I learned

`main` had never let a subquery write the name of its own table, so none of its checks of two writings had run in one.

### What was tricky

Tests of `main` that expect a refusal of a correlated subquery, in `TestEngine_rewrites`, `TestHunt`, and `TestEngine_besidesForms`. They now compare the rows.

### What warrants review

`subqueries.itsNames` of a grouped scalar subquery in `/internal/engine/subquery.go`.

### Future work

None.
