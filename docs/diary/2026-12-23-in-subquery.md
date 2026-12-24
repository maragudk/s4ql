# Diary: `in (select ...)`

Add `x in (select ...)` and `x not in (select ...)`, uncorrelated, to the conditions of `where`, `on`, and `having`, with SQLite's rows and errors. That it is built was decided on 2026-12-23, from [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md).

## Step 1: The requirements

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-in-subquery/brief.md` and carry it out.

**Interpretation:** The subquery of `in` is any uncorrelated select of one column that runs as a scalar subquery or as a statement: with aggregates, `group by`, `distinct`, a join, or `order by` with `limit`, over the same table or another. It works in the `where` of `select`, `update`, and `delete`, in `on`, in `having`, and beside `and` and `or`. It runs once for each statement, before the rows of the statement, where a scalar subquery would run, so a write sees its table as it was. Its values go into a set that is charged to the budget of the statement. NULL, empty sets, and errors are SQLite's, and a comparison of two types is refused. A correlated subquery, `in (select ...)` as a value, a compound select, `in table`, and a row value stay refused, each with a rewrite that runs. The checks are hand-written tests, a search of several thousand statements against SQLite, a profile `insubquery` in slot 32 of every generated check, at least eight planted bugs, and an overlay test of the oracle itself.

**Inferred intent:** Let an application write the condition that 19 of 24 sampled applications use, 11 of them in a write, where no single statement can replace it.

### What I did

I read the agreements, the research, the statement pass, the engine's subqueries, joins, spools, and expressions, and the model of joins that the generated checks use.

### Why

The subquery can be any select that runs as a statement, so where its body is built decides how much of the engine is written twice.

### What worked

Reading how a query is built: every form that a statement supports, a join or a `distinct`, is already behind one function, `build.node`.

### What didn't work

Nothing failed here.

### What I learned

A list of `in` serves no lookup today, so a set has no rule of an access to take over.

### What was tricky

SQLite's order of errors differs between a select, which finds every table before any name, and an `update` or `delete`, which finds the table of a subquery when it reaches it.

### What warrants review

Nothing yet: no code changed.

### Future work

None from this step.

## Step 2: The form in the pass, the evaluator, and the engine

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** build the condition as a filter over a set that is read once.

**Inferred intent:** as in step 1.

### What I did

The statement pass recognizes the form in `/internal/sql/stmt/in.go`, with a refusal and a rewrite for each form around it. `/internal/engine/in.go` builds the body by `build.node`, as a statement, and reads it into a set. `/internal/expr/expr.go` computes it in HAVING through `expr.Env.Set`. The set was a Go map beside a `core.ReadSpool` until `main` got `core.ValueSet` with `count(distinct x)`; after the merge it is that set, which got `core.ValueSet.Has`.

### Why

A body that is built as a statement needs no second implementation of joins, groups, or `distinct`.

### What worked

The merge took code away: the map, the move to the spool, and `core.ReadSpool.Buffered` went.

### What didn't work

`select t.k from t join u on u.k = t.k and t.k = (select k from missing1) where t.k = (select k from missing2)` gave `no such table: missing1`, and SQLite `no such table: missing2`. It is older than this work and held for scalar subqueries and `exists` too. `subqueries.tables` now looks the tables of `on` up last.

### What I learned

SQLite resolves every name of a statement before it counts the columns of a subquery, so an error of the build must wait. `inSet.keep` holds one error of each kind until its turn.

### What was tricky

A write in a read-only transaction: the refusal of the body comes before `attempt to write a readonly database`.

### What warrants review

`subqueries.setNames` and `inSet.keep` in `/internal/engine/in.go`: the order of errors.

### Future work

A correlated subquery in `in`, and lookups by the values together with those of a list.

## Step 3: The generated checks and the planted bugs

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** a profile `insubquery` in slot 32, a model, eleven planted bugs, and a check of the oracle.

**Inferred intent:** as in step 1.

### What I did

`/internal/sql/stmt/stmttest/insubquery.go` draws the statements. `/internal/sql/stmt/stmttest/insubquerymodel.go` plans each body as a statement of its own and writes its values as a list. Slot 32 did not exist, since `stmttest.Slots` is 32 and the slots count from 0, so seeds from 2^40 are now those of the slots 32 to 63. A script compares every row, kind, and digest of the other profiles with `main`: none moved.

Three overlays, outside the tree, each made `TestDifferential` and `TestSimulation` fail within seconds: an engine that takes every condition of the form for true, SQLite failing on each such statement, and a model that forgets a NULL.

### Why

The model must not ask SQLite for the answer to the form itself, and the direct comparison beside it must.

### What worked

A search of my own: 3,000 seeds of 25 statements, in every draw of directions, gave 53,039 equal answers, 15,115 of them with rows, and seven differences, each of a known kind.

### What didn't work

At 1,000 seeds two bugs failed with `finds the bug by another violation`. Seed 1099511641856 of `inEmptyNull` had `the write fails with "s4ql: division by zero in / (at offset 34)", and the rows of its condition the error ""`, and seed 1099511640736 of `inOwnChanges` had `statement.in.values "3", and the model "2"`. Both seeds pass without the bug. The first wrong write there is one whose caller never learned its outcome, of which the simulation compares only the rows that its commit has. What the commit lacks shows in later statements.

### What I learned

A refusal of two types had no rewrite in its message. Reading the brief again found that, not a check.

### What was tricky

Python's `splitlines` splits a line of `testdata/reached` that holds a control character. `split('\n')` does not.

### What warrants review

`laterSeeds` in `/internal/sql/stmt/stmttest/profile.go`, and `setDrift` in `/internal/engine/simulation_test.go`.

### Future work

The simulation could compare the rows that SQLite changes with those of the commit also for a write of unknown outcome. That holds for every profile.

## Step 4: The review, in five rounds

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** run the panel of three model families, fix what is right with a test that fails first, and run the panel again on each change of engine code.

**Inferred intent:** as in step 1.

### What I did

A Claude reviewer on Opus, OpenAI, and Gemini reviewed the whole branch. Later rounds reviewed each round's fixes. Gemini stopped in round 2 with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`, so a second Opus reviewer took its place in round 3, on the diff of rounds 2 and 3 together. Rounds 4 and 5 had Claude and OpenAI alone.

The faults in the engine that they found, and that are fixed:

- A condition of `having` on grouping columns with a subquery was tested on the rows, as one with a list is. SQLite tests it on the finished groups, so its `integer overflow` was lost. The model had the same fault, so no generated check could see it. `inHavingEarly` now plants it.
- An `order by` of a computed alias without a `limit` in the subquery made the engine panic with an index out of range, in `/internal/engine/operator.go`.
- The aliases of a scalar aggregate replaced those of the statement, so a correlated `in` after one gave `no such column`.
- A name with its table before `is null` was counted one level too low for SQLite's limit of depth. That is older than this work, and shows without a subquery.

### Why

The rest of the findings are about advice. A refusal says what to write instead, so advice that gives other rows is a wrong result one step later.

### What worked

A run of each claim through SQLite and the engine before a fix. Some were differences that are already recorded.

### What didn't work

- The first advice for a correlated `not in` was a left join on the equality alone. It gives other rows where either side is NULL.
- Its second form, with `or x is null or c is null`, was refused where a side is no column, where no equality gives a lookup, and where two types meet. Each round found the next such case. I had tested the advice only with `u.k = t.k` and bare columns.
- `TestConn_differential` failed with `distinctmodel.go:801: SQLite does not prepare the model of a join, ... no such column: "x"`. A count of the model of `distinct` took the subquery of an `in` for a scalar one.

### What I learned

A rule for when advice holds is better stated narrowly than corrected case by case. The join is now advised only between columns of one type, and everything else gets the advice to run the subquery for each row.

### What was tricky

For `distinct` with an `order by` outside its list, SQLite's answer follows the row of each value that its scan visits first. No rewrite gives it in general.

### What warrants review

`inner.pairs` and `correlatedSet` in `/internal/engine/in.go`, and `build.atStart`, which gives the error of a long text at the time that SQLite computes it.

### Future work

- In a join, SQLite counts the depth of `having` one higher than the pass does.
- For a list of three constants or more inside an `or`, `textsAtStart` in `/internal/engine/or.go` computes a long text at the start, where SQLite waits. That is older than this work.
