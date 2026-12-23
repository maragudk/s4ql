# Diary: Generated checks and planted bugs for joins

Inner and left joins of two tables are built and checked by hand-written tests. This task gives the generated checks a profile of joins, an oracle for them, counts with floors, and permanent planted bugs.

## Step 1: The brief and the design

**Author:** join checks builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-join-checks/brief.md and carry it out.

The brief:

> # Brief: generated checks and planted bugs for joins
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/join-checks`, on the branch `join-checks`, new from `main` at f0de8cdb. Work only there. Do not push and open no pull request: the lead does. No attribution lines in commits. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: no skipped tests, no timing, `encoding/json/v2`, the nightly entry, compute is not free, scratch only in a directory of your own, formats break freely), `docs/spec.md`, `docs/roadmap.md` (the sections on joins, on left joins, and "A condition between values"), `docs/todo/joins.md`, `internal/engine/README.md` (the simulation, its environments, profiles, planted bugs, and the table of counts), and `docs/todo/generated-workload.md`. Use fabrik's `go`, `git`, `sql`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> ## Where things stand
>
> Inner joins (#366) and left joins (#372) of two tables are on `main`, each checked by hand-written tests and by searches against SQLite that were not committed (about 180,000 and 270,000 statements). The generated checks do not make a single join yet: `TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated` (`internal/sqlite/crosscheck/drivercheck`), and `FuzzCheck` draw their statements from the profiles in `internal/sql/stmt/stmttest`, and no profile has a join. And no planted bug of `TestSimulation_plantedBugs` is about joins: the faults of the two pull requests were planted by overlay and are gone. That is what a feature needs to count as done, and it is your task.
>
> ## The task
>
> 1. **A profile `joins`** in `internal/sql/stmt/stmttest`, beside the existing ones, whose statements are joins that s4ql supports: inner and left joins of two tables with `on`, aliases and qualified names, self-joins, lookups by key and by index, conditions in `on` and in `where` on either table (for a left join, also `on` conditions that name only the left table, and `where` conditions on the right table that reject or keep the row of NULLs, such as `is null`), value conditions and constants in `on` and `where` (`1 = 0`, `? = ?`, a scalar subquery), `order by` with and without `limit`, aggregates, `group by`, `having`, and the forms that are refused with advice (no lookup, `right join`, `full join`, a condition outside `on` that finds the right table's rows). Tables must be drawn so that joins match no row, one row, and several rows per left row, with NULL keys on both sides, and with a wide row now and then so that the spool and the statement's budget are reached.
>    - A new profile must not move another: every other profile's pinned digest and every cell of another profile in the four `.tsv` files under `testdata/reached` stay byte for byte `main`'s. Show it by script.
> 2. **The oracle.** The rules are in the roadmap and decide what is compared; do not invent others, and do not weaken an existing one:
>    - s4ql reads the tables in written order; without `order by` each table has its own drawn direction, and the oracle orders SQLite's rows by the outer key and then the inner key in those directions. Aggregates and the first error are judged through an ordered subquery with `limit -1`.
>    - A left join always runs as a left join. SQLite rewrites some into inner joins and reads through automatic indexes; the hand-written tests hide that with `coalesce(c, 0)` around `where` conditions, ordered subqueries, and `automatic_index` off. Reuse those helpers; do not write a second set.
>    - Two differences are known and recorded in `docs/todo/joins.md` and the roadmap (an error where SQLite, reading through an index, gives rows beside a false constant in `on`; and no row where SQLite can fail beside an `exists` in `where` that finds nothing). The oracle either forces the order in which SQLite agrees or excuses exactly that case. An excuse is added only when you show, with the statement, that this event causes exactly this symptom, and it is counted as a kind with a ceiling, so that it cannot swallow other failures.
>    - Rows, their order, the error and its code, the rows before an error, and the telemetry that the oracle already judges for one table (`statement.access`, the spool's attributes, and the join's own `statement.join.kind` and `statement.join.unmatched`) are compared.
> 3. **Kinds and floors** in `testdata/reached`: a kind for each thing a join can reach that matters (matched and unmatched left rows, a row of NULLs kept and rejected by `where`, a left-only `on` condition that decides matching, several matches per row, NULL keys, self-join, each lookup kind, each refusal with its advice followed and run, join with `limit` reaching the spool, join under the budget's limit, a value condition in `on` that is false or NULL, both drawn directions of both tables), each with a floor, in every check that can reach it. No existing floor in `.kinds` goes down. Say in the report which per-row minimums in `.tsv` fell and why, with counts at 1,000 seeds where one fell by more than a quarter.
> 4. **Permanent planted bugs** behind the `bugs` struct, as the existing ones are, for the faults that the two pull requests planted by overlay (`docs/todo/joins.md` and the diary entries of #366 and #372 list them: ten for inner joins, eighteen for left joins, eight for value conditions in `on`). Choose those that the generated checks should find and that differ in what they break; at the least: an unmatched left row dropped; a row of NULLs given although a match exists; a left-only `on` condition applied as a filter; a `where` condition on the right table tested before the NULLs are made; a false constant in `on` emptying a left join; the inner table read in the wrong direction; the outer direction applied to the inner table; a match skipped on a NULL key or given for NULL = NULL; the second of several matches dropped; `limit` applied before the join's order; a join's rows not charged to the statement's budget. Each gets its accepted symptoms, as narrow as the existing ones, and a count at 1,000 seeds in the README's table. A bug that fewer than about one seed in twenty finds is a finding about the profile: strengthen the profile, do not lower the bar.
> 5. **Check the oracle itself** by overlay, nothing left in the tree: an engine that returns no join row, one that returns the inner join for every left join, SQLite failing on every join, and the oracle's excuse applied to a statement it is not for. Each must be reported.
> 6. **`FuzzCheck` and `FuzzSQL`**: joins already go to the direct comparison with SQLite since #372; add seeds from your profile if they reach something the ten existing ones do not, and say what.
> 7. **CI's shape.** The Makefile's `RACEGROUPS` and `ASANGROUPS` name tests per shard, and planted bugs are given out by index. Say where your tests and bugs land, measure each shard before and after (`make test-engine-race RACESHARD=i/3`), and rebalance only if a shard grows by more than about a tenth. The nightly's `simulation-engine` shards likewise.
>
> ## If a generated join shows a fault in the engine
>
> That is the point of the task. Stop widening, reduce it to one statement with SQLite's answer and s4ql's, fix it if the fix is small and clearly right by the roadmap's rules, with a hand-written test that fails first, and say so at the top of the report. If the right behaviour is not decided by the roadmap, or the fix changes what a caller sees beyond making a wrong answer right, write it as a question in the report (first line `STATUS: question`) and wait.
>
> ## Runs
>
> The machine is shared: at most two test processes at once. Scratch goes in `~/scratch/s4ql/join-checks/` and nowhere else; delete only that. Before you hand in, on the final code:
>
> - `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`
> - `go test -count=1 -short -timeout 30m . ./internal/engine/ ./internal/core/ ./internal/sql/...`, and `go test -timeout 20m ./...` in `internal/sqlite/crosscheck`
> - the nightly's sizes: `go test -count=1 -run '^TestDifferential$' -timeout 60m ./internal/engine/ -sequences 400`; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/`; and `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -run '^TestSimulation_plantedBugs$' ./internal/engine/` restricted by pattern to your new bugs and to those existing bugs that the profile `joins` can reach (name them and why; do not run all of them)
> - your new tests under `-race -count=50`
> - `make test-engine-race` per shard, timed
> - not the sanitizer and no mutation testing: CI runs the first, and the second is not run on this machine.
>
> ## Review
>
> When it is built, review it with fabrik's `code-review` skill (its full name is `fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini; say in the report that all three ran and on which state. Fix what is right, each fix with a test that fails first. Be wary of findings that are true on paper and do not matter.
>
> ## Records
>
> - `docs/todo/joins.md`, under a heading for this step: what the profile makes, the oracle's rules and excuses, the planted bugs, what is still open. Delete items that this step closes.
> - `internal/engine/README.md`: the profile, the bugs' table with counts.
> - `docs/roadmap.md`: how joins are checked, where the roadmap records that per slice.
> - Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`.
> - The diary, with the diary skill.
>
> ## Report
>
> Write `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-join-checks/report.md`. First line `STATUS: done` or `STATUS: question`. Then, in plain prose and tables: any fault of the engine found; the profile and what a seed draws; kinds with counts and floors; the planted bugs with counts at 1,000 seeds; the checks of the oracle; what moved in other profiles (nothing, shown how); which `.tsv` minimums fell; the cost in CI per shard before and after; every command with result and duration; the review, by family; open points; and the commits. Commit everything; leave nothing uncommitted.

**Interpretation:** Add a profile `joins` in the free slot 20 and one oracle for joins that the four generated checks share. Plant the faults of the two pull requests behind `bugs`, and measure how often each is found.
**Inferred intent:** Joins count as done only when random statements, restarts, faults of the network, and planted bugs have tested them as they test every other feature.

### What I did

Read the roadmap's rules, the engine's join, the four checks, and the hand-written tests. Then chose the shape:

- The generator of joins is an area of its own in `/internal/sql/stmt/stmttest`, off in every other profile, so no other sequence draws from it.
- The oracle writes each join again from its parsed statement, for SQLite: two ordered subqueries with `limit -1`, the conditions of the lookup first, `coalesce(c, 0)` around the conditions of `where`, and a raising expression in place of each operator that s4ql fails and SQLite does not.
- The values of constants and subqueries are computed first, as the roadmap says, and an `exists` that finds nothing becomes a false constant. So neither known difference needs an excuse.

### Why

A judge that only compares multisets of rows would miss the drawn directions, the first error, and the rows before it. Those are what most faults of a nested loop change.

### What worked

Probes of SQLite 3.54.1 showed that `json_extract('{}', 'div')` raises inside a `case` only when its branch runs, and that SQLite sorts once for a permuted `group by` whose `order by` follows it.

### What didn't work

Nothing failed in this step, which only read and probed.

### What I learned

`where` conditions run before those of `on` in an inner join because SQLite appends `on` to `where`. A left join is the other way round for the pair.

### What was tricky

SQLite tests a constant condition before the loops, wherever it stands. s4ql counts a condition with a subquery at its place. The oracle ties such a condition to the outer key, so that SQLite keeps its place too.

### What warrants review

Whether the design keeps every rule of the roadmap's section on the order of rows and expressions.

### Future work

None beyond the steps below.

## Step 2: The profile, its oracle, and the floors

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Generate joins in every check, judge them by one model, and pin what they reach.
**Inferred intent:** A change of the nested loop fails a generated check, whatever it breaks.

### What I did

Added the profile `joins` at slot 20 (`/internal/sql/stmt/stmttest/joins.go`) and the model `stmttest.JoinModel` (`/internal/sql/stmt/stmttest/joinmodel.go`). `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` all judge a join through it. The writer of the two loops, `stmttest.NestedLoops`, also serves the hand-written tests of `/internal/engine/join_test.go`. Added 66 to 78 kinds with floors to each of the four checks, recounted, and compared the rest of the files with `main`'s by script.

Eleven seeds from the profile went into `FuzzSQL`. Its joins of plain columns had been judged by rules for one table, so every `limit` over a join was a false alarm. They now go through `pair.checkValues`, as other joins there did. `FuzzCheck` got no seed: 100 calls of the profile covered no new statement of the pass.

Fuzzing found one fault of the engine: `select a.*, b.* from t` named the first missing table, and SQLite names the last. Fixed with `TestJoinMissingStars`, which failed first.

### Why

One model for four checks keeps them from judging by different rules. Every kind has a floor, so a generator that stops making a shape fails a test.

### What worked

Running 6,000 seeds of the simulation without a bug found the last gaps of the model, which the first few hundred had not.

### What didn't work

Differences that the generated joins reported, all faults of the model:

- `the event of the join has statement.access "none", and the model "index"` (seed 6196). A forced index reads nothing beside a NULL pin, as the rules do.
- `inner join with aggregates with another error` (seed 3226452). An `exists` that finds nothing counts at its place only under a forced full scan, not under a forced index.
- `inner join in the drawn order with another error: ... SQLite the error "s4ql: integer overflow"` (seed 26900). The model read every row of a forced index and the engine only its range. `fitAccess`, taken out of `ChosenAccess`, now gives the range.
- The driver check panicked with `area "arguments" ... off`, because it runs a text again through `Sequence.Like`. The profile turns the parameters on.

Recounting the driver's file twice on one tree gave different rows for `aggregates`: its engines draw their directions anew in each run. The committed file keeps `main`'s rows and adds those of `joins`.

### What I learned

SQLite ends an inner join at the first outer row when the inner table is empty, so an error that a condition on the outer table gives for a later row never comes. The engine tests that condition for every outer row, as the roadmap says. The model writes an inner join as a left join without its rows of NULLs, which only leaves the inner loop.

### What was tricky

The order in which errors come. Each of `where` before `on`, a lookup by NULL, a value condition, and a forced path moves the first error, and only the simulation forces an index path.

### What warrants review

`JoinModel.compute` and `JoinModel.loops`, against the roadmap's rules. The kinds that begin with `joins:` say what each check reaches.

### Future work

`FuzzSQL` still accepts any refusal of a join, since no rule of its judge predicts one.

## Step 3: Fifteen planted bugs, and the oracle by overlay

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Plant the faults of the two pull requests for good, count how many seeds find each, and show that the oracle reports an engine, or an SQLite, that is wrong everywhere.
**Inferred intent:** The generated checks are known to find faults of joins, not only believed to.

### What I did

Planted fifteen bugs behind `bugs` in `/internal/engine/join.go`, `/internal/engine/spool.go`, and `/internal/engine/bugs.go`, and gave each its symptoms in `TestSimulation_plantedBugs`. `JoinModel.Judge` now names how a join differs, such as `left join in sorted order without some rows`, so that a bug's symptoms can be exact. The run's probe of the statement's budget also sorts and groups joins of its table with itself.

Ran four overlays, which leave nothing in the tree: an engine that gives no joined row, an engine that runs every left join as an inner join, an SQLite that fails on every join, and a rule that refuses a `limit` that s4ql supports.

### Why

A generated check that has never found a planted fault may compare nothing.

### What worked

On 1,000 seeds, the rarest bug is found by 275 of them, `joinUncharged`, whose probe runs in one seed of four, and the next rarest by 306, `joinWhereFirst`.

### What didn't work

`joinWhereFirst` was found by 1 seed of 40 at first: no error of `where` stood behind a condition of `on`. The profile now writes a guard and a condition that can fail, one in each clause.

`joinNullEquals` first failed with `internal error: a value of type integer in a column of type text`, a fault of the planted bug, which now takes a value of the column's type. Its first runs also met symptoms that I had not listed: `where y.k is null` and `having count(y.k) = 0` lose the row that the false match replaces.

`joinUncharged` was found by nobody at first, since the probe runs on an engine of its own without the planted bugs. It now plants this one.

### What I learned

A sort of joined rows alone never exceeds the budget through `joinUncharged`, because each spool still has the limit to itself. Only two spools together do, as with `spoolSeparate`.

### What was tricky

Keeping the telemetry right under a bug. A bug that also breaks the event is found by the event in nearly every seed, which says nothing about the comparison of rows.

### What warrants review

The branches on `j.bugs` in `nestedLoop.rows`, which runs in production with every bug off.

### Future work

None.

## Step 4: The review's findings, and false alarms of the fuzz test

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Have the three families review the branch, check each finding against the code, and fix the ones that are right, each with a failing test first.
**Inferred intent:** The oracle is itself judged by somebody who did not write it.

### What I did

The panel read commit 939b5b35: Claude (fable), OpenAI gpt-6.3-astra at effort xhigh, and Gemini. All three found that the model took the drawn directions from the event without checking that the engine should draw them, and that an event which is missing passed. Two found each of a dead counter for a NULL that supplies the lookup of an inner join, and joins in `FuzzSQL` that lost their comparison of rows. Single findings that held when I checked them: the count of columns comes before a missing table of a star, errors were compared without their operator and offset, a refusal after rows passed, two planted bugs did more than their comments said, no constant that fails and no subquery of two rows was drawn, HAVING was computed under LIMIT 0, and a `right join` that ran would have passed in the simulation.

The model now compares all of these. `/internal/engine/join_test.go` has `pair.modelled`, which lets `FuzzSQL` judge by the model each join that it can hold. I narrowed the symptoms of the planted bugs to those that 1,000 seeds gave.

### Why

An oracle that takes part of its answer from the engine cannot find a fault in that part.

### What worked

Routing the joins of `FuzzSQL` to the model. It found several false alarms of the oracle in minutes, each of a statement that the profile does not draw, and none of the engine. The last run of nine minutes was clean.

### What didn't work

Three of the false alarms are older than this branch and fail on `main` too, since the rules of one table read a name with its table as an unknown one: `select 0 from t1 a order by a.v1 limit 0`, `select a.* from t1 a limit 0`, and `select count(*) from t1 a group by a.v1`, the last with `unknown group term {A A.v1 v1 39}`. `OrderRule` and `PlanGroups` now read them, and the texts are seeds.

The driver's check failed now and then, with a division by zero where it had seen rows. A query that is run again draws its directions again, and with a `limit` the direction decides which rows are computed. `TestPair_joins` repeats that until it happens, and `openRows` now judges the second run by its own event.

The first run of the narrowed symptoms at 1,000 seeds failed for `joinOnFilters` ("with its rows in another order") and `joinOuterDirection` ("with another error"). I had counted symptoms on the seeds of another range. Both are effects of the bugs: a filter from `on` can move the outer table to an index, and a direction decides which of two errors comes first.

The same run found a flake of the simulation itself: seed 24500 of hammer gave `statement spool size limit exceeded (13550 bytes)` without any bug. In one seed of four the run has a small budget for its probes, and an ordinary join of `posts` with itself sorted more than that. The rows of the probes are eight times as wide for joins now, which makes the smallest budget 102,400 bytes, where the largest sort of a join in 2,500 seeds each of default and hammer took 15,672.

### What I learned

SQLite takes the alias of a constant in `order by` for nothing at all, and so does the engine: no sort, and the order of the loops. The model drops such a term before it plans.

### What was tricky

The slice of the conditions of `on` in `joinRows`: they come after those of `where`. The planted bug `joinFalseEmpties` took them from the front at first, and was still found by 402 of 1,000 seeds, so the count did not show it.

### What warrants review

`expandStars` in `/internal/engine/join.go`, the one change to the engine outside the planted bugs, and `JoinModel.draws`, against `nestedLoop.delivers`.

### Future work

`FuzzSQL` has one more false alarm that is no join and older than this branch: the refusal "column of type INT in a call of strftime" in a statement with a subquery is not among those that `ArithmeticRefusal` knows.

## Step 5: The fixes of the second review

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-join-checks-fix/brief.md and carry it out."
**Interpretation:** Fix the seven findings of the second review of the branch: a wrong error of the engine, two kinds of false alarm in `FuzzSQL`, and four details of the checks. Each fix comes with a test that failed first.
**Inferred intent:** A check that cries wolf, or that accepts a symptom its bug cannot cause, is no evidence.

### What I did

The engine: `expandStars` in `/internal/engine/join.go` now expands every star and leaves the order of the errors to its caller, which counts the columns, looks at the table of one subquery, and then names the missing table. The names of the select list fail in the order of the text, and an ambiguous star among them at its place. Errors carry SQLite's offsets, which are -1 in `on`. `TestJoinResultErrors` holds the cases.

The checks: `JoinModel` refuses a subquery and an expression that it cannot write, and `pair.unmodelled` judges what the direct comparison leaves open. `ArithmeticRefusal` knows `strftime`. `PlanGroups` reads names with their table. `TestPair_joins` counts the second runs that fail. `joinInnerBackward` and `joinOuterDirection` accept only what a direction causes.

### Why

The model must not judge what it cannot hold, and what it leaves out must not go unjudged.

### What worked

Searches beside the tests. The first one, of 2,640 statements, showed 241 other errors and 372 other offsets than SQLite's, far more than the review's 44 and 49. The same search with more kinds of FROM, 5,280 statements, now shows none. The reviewer's own 1,000 statements all agree.

Showing the red of the narrowed symptoms by an overlay with a second fault beside the planted bug, one that replaces a row: the old lists took it for the bug in 36 and 37 of 60 seeds, and the new ones fail at once.

### What didn't work

I first put the offsets of the stars on `stmt.Select`. That failed 112 subtests of `TestCheck` and many of the generator, which compare whole statements. They are on `stmt.Join` now, set for joins only.

The first run of `FuzzSQL` failed after 66 seconds with `panic: runtime error: index out of range [-1]` in `subqueryRule`, for `seleCt X.k from ts X where X.k=(seleCt k from ts)`: `ColumnOf` did not find a name written with its table. It ignores the table now, and the rules name the alias as the engine does.

The reviewer then found what I had broken: with `x.*` missing, I named the table of the first subquery of the text, where SQLite takes one of `where` before one of `on`. My search had no statement with a subquery in both. It also found that a join which the model no longer holds was hardly judged at all: reversed rows and an invented division by zero passed.

The generator's `TestDifferential` with 200 sequences ran into Go's default timeout of ten minutes, and `go test` without `-v` hid the output of a run that passed, so I measured the largest expression of the profile only on the third try.

### What I learned

SQLite keeps no offset for anything in `on`, except inside a subquery there. SQLite stops an `in` at the first equal element, and the engine computes every one.

### What was tricky

The model's size limit counts the values it writes, not the operators: each operand of `+` appears three times and each of `/` four. Twelve `+ 1` took 2.06 s and take 0.2 ms, since the model leaves them to SQLite. The largest expression that the profile drew in 300 sequences has 8 values, and the limit is 1,000.

### What warrants review

`build.firstSubqueryTable` in `/internal/engine/results.go`, and `pair.unmodelled` in `/internal/engine/join_test.go`: an error of evaluation there needs only an operator in the text that can fail.

### Future work

Judge an evaluation error of a join that no model holds by the rows that give it. `docs/todo/joins.md` has it.
