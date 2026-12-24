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

### What I did

Read the brief, the roadmap's rule for `select distinct`, `/docs/todo/distinct.md`, and the section on `count(distinct x)` of `/docs/research/distinct-2026-12-22.md`, and copied the brief into this step.

### Why

The rules, the refusals, and the checks are the brief's, and each later step refers to them.

### What worked

The research already listed the published faults of other engines: a set that outlives its group, two counts that share values, and NULL counted. They became planted bugs.

### What didn't work

Nothing failed in this step.

### What I learned

A bound expression has one type here, so the only two forms of one value that a statement can hold are 0.0 and -0.0. That 1 and 1.0 are one value is a matter for the tests of `/internal/core/valueset.go` alone.

### What was tricky

Nothing yet.

### What warrants review

The choice of the lead that `sum(distinct x)` and `avg(distinct x)` stay refused.

### Future work

None beyond the brief.

## Step 2: The set of values, the operator, and the profile

**Author:** count-distinct builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** the parts of the brief from "Build" to "Checks".

**Inferred intent:** as in step 1.

### What I did

Added `core.ValueSet` in `/internal/core/valueset.go`: a map in Go that moves to a temporary database when it passes the sort buffer, and charges each value to the budget. `/internal/engine/countdistinct.go` gives the aggregate operator one set for each query, keyed by the term's index and the value. The statement pass got `stmt.AggCountDistinct`, and the refusals of DISTINCT in the other aggregates got messages of their own. The profile `countdistinct` and `stmttest.CountDistinctModel` are in `/internal/sql/stmt/stmttest`, and ten planted bugs in the engine and the core.

### Why

A sort of the input would keep every row and serve one argument only. A set holds each different value once, and leaves the scan and the errors of the other aggregates as they are.

### What worked

A search of my own, which is not committed, ran 60,000 statements in three directions and with three sizes of the buffer, 540,000 runs, against SQLite. It found no difference in the engine. The oracle was checked by overlay: an engine that ignores DISTINCT, a failing SQLite, and a model that counts NULL were each reported by all four generated checks.

### What didn't work

The first runs of the search compared the state after a refused write with SQLite's state after the write, which reported differences that were none. The search now skips a write that s4ql refuses.

### What I learned

SQLite makes a record of each value that it compares, so `count(distinct s)` of a text just under the length limit fails with `string or blob too big`, but not where a key leaves one row.

### What was tricky

The model judges the rows before an error too, so it has to compute in the order of the input, which a backward draw reverses, unless the groups are ranked first.

### What warrants review

`aggregation` in `/internal/engine/operator.go`, where the set is emptied, and the budget's arithmetic in `/internal/core/valueset.go`.

### Future work

`/docs/todo/distinct.md` lists what is open.

## Step 3: The review

**Author:** count-distinct builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** run fabrik's `code-review` with an Opus sub-agent, codex, and agy, and fix what is right.

**Inferred intent:** as in step 1.

### What I did

The three reviewed 55141b4b. Fixed with a failing test first: the bytes of a group's values came back only after the group's row had taken room in the sort, so a statement near the limit could fail that fits; and `count(distinct a, b)` gave s4ql's refusal where SQLite has an error of its own. The generator dropped the ORDER BY of an expression over the count, and never drew HAVING or ORDER BY without GROUP BY. The model gave rows before an error where the groups are ranked.

### Why

The first two are what a caller sees. The others left parts of the feature unchecked.

### What worked

Two of the three found the late release of the bytes and the dropped ORDER BY.

### What didn't work

The stronger generator found four faults of the generator and the model on its first runs, and none of the engine. `TestSimulation` failed with `seed 3200598: the count(distinct x) 157 at commit 5: "select /* id 157 */  1 from sales having count(distinct h) = count(g)" … the engine gives the error "1/1: HAVING clause on a non-aggregate query" and the rows [], and the model the error ""`: HAVING needs an aggregate in the list. `seed 9600246: … "select 1 from sales order by count(distinct g)" … s4ql: not supported: ordering term other than a column (at offset 29)` was the same for ORDER BY. `seed 3202454: … the event of the count(distinct x) has statement.access "index", and the model "full_scan"`: a forced path that sorts needs an ORDER BY to apply to, also one that orders a single row. And `TestCheck` failed with `"select count(distinct a, 1+b) from t": sqlite: wrong number of arguments to function count() (code 1)` until `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` knew the error.

### What I learned

SQLite resolves the names in the arguments before it counts them, so an unknown column wins over the wrong number.

### What was tricky

Telling a fault of the model from one of the engine. Each was settled by running the statement on SQLite.

### What warrants review

`resolver` in `/internal/engine/expression.go`, which records the pending error.

### Future work

`count(a, b)` without DISTINCT still gives s4ql's refusal, as does `sum(a, b)`.

## Step 4: The merge of `main`, and slot 27

**Author:** count-distinct builder

### Prompt Context

**Verbatim prompt:** Lead here, about profile slots, to spare a recount at merge time. On main, distinct has slot 21 and time has slot 22; reserved for branches about to merge are inserts 23, or 24, joins3 25, and conditional 26. Your profile countdistinct takes slot 27. A profile's seeds derive from its slot, so use slot 27 from the start and leave 23 to 26 unused on your branch. No reply needed.

**Interpretation:** give the profile the seeds of slot 27, and count everything on those.

**Inferred intent:** the counts of this branch hold after the other branches have merged.

### What I did

Merged `main` at 30ba0edf, which had gained the functions of the current time (#379). Its profile `time` keeps slot 22. `CountDistinct` stands last in `stmttest.Profiles`, and has slot 27, not that of its place. `stmttest.ProfileOf` finds a profile by its slot. Added counts of the time to the hand-written tests, since every row of a statement has one time.

### Why

The seeds of a profile, and so its digest, its floors, and the counts of its bugs, depend on its slot.

### What worked

Merging long table rows word by word left six conflicts in `/internal/engine/README.md` to settle by hand.

### What didn't work

On its new seeds the profile found another fault of the model: `count(distinct x) over groups of a table with another error: the engine gives the error "s4ql: division by zero in / (at offset 79)" and the rows [], and the model the error "s4ql: division by zero in / (at offset 25)"`. Where a sort by an aggregate follows, the engine sorts the rows by their groups forward whatever the draw, and the model turned that sort.

### What I learned

The merge moves a profile's seeds when two branches take the same slot, so every number that was counted before it is lost.

### What was tricky

The shard of `S4QL_TEST_SHARD` goes by the place in the list, so my runs of "my profile" ran `time` until I noticed the name in the log.

### What warrants review

`stmttest.Profiles` and `stmttest.ProfileOf` in `/internal/sql/stmt/stmttest/profile.go`.

### Future work

When slots 23 to 26 are taken, `CountDistinct` stands at its own place, and the line that sets its slot can go.

## Step 5: The second review, and the checks on the merged code

**Author:** count-distinct builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** the engine changed after the first panel, so the panel runs again, and every check runs on the final code.

**Inferred intent:** as in step 1.

### What I did

The three families reviewed the merge, cc1c683f. None found a wrong result, error, or charge. Fixed: the plan's text of `count(distinct a, b)` panicked in `engine.Format`; a blob was copied for each lookup; `count(distinct …)` of more than 1,000 arguments, where SQLite gives `too many arguments on function count`, got the error of the wrong number; the test of `total(distinct x)` took an integer for a real; the model deferred every result equal to a term of ORDER BY, where the engine defers the one that the term names, and it took an infinite product; and `TestSimulation` did not judge the SELECT DISTINCT that the advice leads to.

Then ran the counts again. Of the other profiles, only rows of `distinct` moved.

The panel ran once more on those fixes, cb591f3c without its last lines, and found that the model took any `statement.spool_rows` where a constant HAVING ends the statement, and that a move to the database copied each text once more than it needs. Both are fixed. Gemini said that `m[T{…, string(b)}]` copies a blob. It does not: a repeated blob of 1 MiB allocates nothing.

### Why

`distinct` writes `count(distinct x)` as a refused text, which now runs, so it has fewer refusals, and what runs draws directions.

### What worked

60,000 statements of my own search on the merged code, with HAVING and ORDER BY without GROUP BY and with several arguments, gave no difference. Neither did 4,000 sequences and 1,200 seeds of the profile, nor 2,000 sequences through `database/sql`.

### What didn't work

`TestGenerated` failed with `s4ql gives query, rows left open: rows failed with 1/1: integer overflow, and the model fails: sum that overflows`. The driver's test writes the largest integers through its arguments, and the model did not know the error of a sum. `make lint` failed with `QF1001: could apply De Morgan's law` in the model.

At 1,000 seeds, the planted `valueSetForgotten` failed with `seed 13179 finds the bug by another violation: … count(distinct x) over groups of a table with a lower count`. The bug can only raise a count over the same rows. The statement had a scalar subquery with a count of its own, whose wrong value made WHERE drop another row. The test now accepts a lower count for the four bugs that can do this.

A recount writes only the kinds that the `.kinds` file has, so a new kind goes there first. I had it the other way round once, and lost a recount.

### What I learned

One reviewer's serious finding, that `count(distinct v)` and `count(distinct t.v)` are charged twice, is true and holds for the text of every aggregate here. It costs bytes and gives no wrong answer, so it is written down in `/docs/todo/distinct.md`.

### What was tricky

Keeping the rows of the other profiles as `main` has them while a recount writes them all. A script puts back each row whose floor still holds.

### What warrants review

The rows of `distinct` in `testdata/reached`.

### Future work

None.
