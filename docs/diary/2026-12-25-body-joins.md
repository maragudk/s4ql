# Diary: a CTE or subquery as a table of a join

A common table expression or a subquery in `from`, a *body*, runs only alone in `from` until now. This work makes it a table of a join.

## Step 1: The task

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-body-joins/brief.md and carry it out.
**Interpretation:** The brief asks for one or more bodies as tables of an inner, cross, or left join, on either side, with real tables and with each other: bodies that group, aggregate, use `distinct`, `limit` with a total order, `union`, and window functions, and a CTE read twice in one statement. It asks for a rule in the roadmap that says when a body is merged into the join and when it is computed once and joined as rows, for refusals whose advice runs, and for the same checks as the joins of #374 got: hand-written tests, a search against SQLite, a profile in slot 42, at least eight planted bugs, and overlays that check the oracle.
**Inferred intent:** `with x as (...) select ... from t join x on ...` is what applications write constantly, for a report per group joined back to its rows, and for the latest row per group joined to its parent. #401's search had 15,189 of 40,000 such joins answered with "run two statements". The refusal should become the exception, without a wrong row anywhere.

### What I did

I read the spec, the roadmap, `/docs/todo/cte.md`, `/docs/todo/joins.md`, the engine's `/internal/engine/body.go`, `/internal/engine/join.go`, `/internal/engine/operator.go`, and the statement pass, and measured SQLite 3.54.1 on when it computes a body of a join and when the error of one comes.

### Why

The rule for when a body is computed decides everything else: the order of the rows, the limit that they are charged to, and which error comes first.

### What worked

A small scratch shell over the vendored SQLite answered each question about order and errors with a statement.

### What didn't work

Nothing failed in this step.

### What I learned

SQLite computes the first body of a `from` as a coroutine, and each later one before the loop of the join, into a table with an automatic index. A CTE read twice is computed once. The error of such a body comes also where the outer table is empty, but not under `1 = 0` or `limit 0`. A `t.k` inside a body beside `t` is SQLite's own `no such column`.

### What was tricky

The names of a body come before those of the select around it, and the tables are looked up item by item in the order of `from`, with those of a body in the place of the body.

### What warrants review

Nothing yet.

### Future work

All of the brief.

## Step 2: The statement pass, the engine, and the table of held rows

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-body-joins/brief.md and carry it out.
**Interpretation:** Build it: a body merges into the join, streams as its first item, or is computed once and held.
**Inferred intent:** One rule that the text alone decides, with SQLite's rows, its order of errors, and one computation of each body.

### What I did

Commit 1942ac23. The statement pass takes a body for any item of a join, and `/internal/sql/stmt/merge.go` got `Select.MergeItem`, which writes a plain body into the join. `/internal/engine/joinedbody.go` decides how each body runs, and `/internal/core/rowtable.go` is the new table of held rows: in Go up to the limit of a sort, then in a temporary file, looked up by the columns that the join compares with `=`. The allow-list and the rewriter of #401, `/internal/sql/stmt/rewrite.go`, went away with its tests, because the engine does what its message said. The event got `materialized`, `statement.bodies.held_rows`, and `statement.bodies.spilled`.

### Why

SQLite streams the first item and computes the later ones before the loops. The same three ways give its order of errors without a plan that depends on statistics.

### What worked

Deciding from the text alone. No statement changes its way of running with an index, so a refusal and an order hold for a statement as it is written.

### What didn't work

Merging a common table expression that computes a value into each place that reads it computed the value once for each place, and `randomblob` would have given two values. Such a one is held now. A merged body with a computed value on the right of a left join gave `0` for `coalesce(n, 0)` in a row without a match, where SQLite gives NULL. It is held too.

### What I learned

SQLite computes a common table expression that two places read even under `where 1 = 0`, and one that a single place reads not at all.

### What was tricky

The names. SQLite resolves the names of every body before those of the join, and gives the errors in that order. Two items without an alias have no name to tell them apart, so the engine gives them one of bytes that no text can hold, and must keep it out of messages and events.

### What warrants review

`Body.mergesInto` and `level.mergeItems` in `/internal/engine/joinedbody.go`: every condition there was a wrong answer before it was a rule.

### Future work

A body that is a join is never merged, and a condition around a held body does not go into it.

## Step 3: The checks

**Author:** builder

### Prompt Context

**Verbatim prompt:** the same as in step 1.
**Interpretation:** A profile in slot 42 for the four generated checks, a model, planted bugs, seeds for `FuzzSQL`, and a search of my own.
**Inferred intent:** The checks must find a fault that nobody thought of, and must be shown to do so.

### What I did

Commits bc9d5a09, 52db28df, and 485361f4. The profile is a new one, `bodyjoins`, so that no count of `cte` moves but for its refusals that no longer exist. `stmttest.BodyJoinModel` has SQLite run each body that is not merged alone, and joins the rows as literal rows through `JoinModel`. Thirteen bugs are planted. My own search draws joins over four tables with another generator and compares six draws of directions of each with SQLite's answer to the text.

### Why

SQLite never sees a body beside a table in the model, so a fault in how SQLite moves conditions cannot excuse one in s4ql, and the text as written is compared too.

### What worked

The planted bugs measured the profile. `joinedTurned` was found by 2 of 100 seeds and `joinedWindowLate` by 14, because an `order by` of the join hid the order of the held rows. `children`, a draw that joins the rows of a body to their parents and leaves their order to the body, brought them to 13 and 36 of 60.

### What didn't work

`joinedNullsMatch` at first gave other lookups and no other row, since the condition of the join was still tested on what the lookup found. The bug now lets the condition pass too. `BodyJoinModel` panicked on a statement of `FuzzSQL` with fewer arguments than parameters, so a body outside the profile is judged by `pair.checkBody`.

A sweep of odd forms found two faults that no generator draws. `select * from x join x on x.g = x.g` gave `ambiguous column name: main.x.g`, where SQLite gives `*.x.g`, and `select *` over a table and a body of one name gave that error where SQLite gives rows. The second is refused now, with the advice to give each an alias. The writer of the READMEs saw that `statement.join.table` held the internal name of a subquery without an alias:

```
joinedbody_test.go:293: Expected ",", but got "\xff\xff,\xff\xff\xff"
```

### What I learned

The last search of 60,000 statements left four where SQLite gives `integer overflow` and s4ql no row. Three are conditions that SQLite computes early, as in a join of tables. In the fourth, SQLite writes the join once for each arm of a `union all`, which reads the other body twice, so a `where 1 = 0` does not keep it from being computed.

### What was tricky

`statement.rows_read` is what tells a body that is computed for each row of the join from one that is computed once, since both give the same rows. The model bounds it by the rows of the tables of the bodies.

### What warrants review

What the model does not hold, in the list in `/internal/sql/stmt/stmttest/README.md`. Those statements are compared with SQLite's rows alone.

### Future work

Mutation testing in CI.

## Step 4: The reviews

**Author:** builder

### Prompt Context

**Verbatim prompt:** the same as in step 1.
**Interpretation:** Run the `code-review` skill with one Claude reviewer on Opus and one codex reviewer, fix what is right with a test that fails first, and run the panel again on each change of the engine after it.
**Inferred intent:** The reviewers must see the code that is merged, not the code before their own findings.

### What I did

Six rounds on the branch alone. The first read the branch up to 485361f4, and each later one the diff since the one before it: fedc52b2, fea0d0fe, 04e9616d, 1e78faf9, and e368a62b. The last commit, 10b1cddf, changes one `break` that codex had read in the tree, the wording of a message, and the generator.

### Why

Each round found a fault in the fixes of the round before it. The first two found wrong rows and orders, the third a panic that only a caller of `core.RowTable` could cause, and the later ones mostly advice that gave another answer when it was followed.

### What worked

Each reviewer found faults that the other did not, those with wrong rows among them. What both found, such as the name `one` that another table of the join has already, was right every time.

### What didn't work

Neither the profile nor my search had drawn a join inside a body, or `distinct` with `order by` and `limit` over a join, and both held faults. The profile draws them now. With the rule for the tie of a group of NULL and a row without a match switched off, 300 sequences still find nothing, so a written test alone holds that rule.

One fault was older than this branch. `with u as (select 1 as a union all select 1), x as (select a, row_number() over (order by a) as rn from u) select a, rn from x order by a limit 1` ran on `main`, although the two rows tie. The new case in `TestEngine_bodyRefusals` fails there with:

```
body_test.go:811: Expected "not supported", but got "" (type string)
```

The advice to add a column `one` took four rounds. It named the common table expression where the join has an alias, then a name that a column or an alias had already, then a column that a `*` would show, and then left a `*` replaced by columns whose names an `order by` no longer took first.

### What I learned

A refusal that names a rewrite is as easy to get wrong as an answer. Whether the rewrite gives the same rows depends on every other name in the statement, so `withoutLookup` now looks at the levels as the text has them, before any is merged.

### What was tricky

`TestSimulation_plantedBugs` runs one seed after another, and under a load of over 100 on twelve cores a run of thirteen bugs at 1,000 seeds takes hours.

### What warrants review

`level.describe` in `/internal/engine/body.go`, which decides what a `limit` over a body must order by, and `distinct.total` in `/internal/engine/distinct.go`.

### Future work

`with x as (select distinct k from g) select count(*) from x join x on 1 = 1` gets advice whose `x.one` is ambiguous, since both items have one name. That is the limit that `/docs/todo/joins.md` records for a table joined with itself.

## Step 5: Merging `main`, with correlated subqueries

**Author:** builder

### Prompt Context

**Verbatim prompt:** "From now on: locally run only the tests your change touches (single tests, your own profile shard, your planted bugs at default size), one process at a time. For everything whole (the -short suites, the full-size differential and simulation, race shards, asan, nightly sizes) use CI instead of this machine: you may now push your branch and open a DRAFT pull request (gh pr create --draft; title starting with "Draft:"), read its 42 checks with gh pr checks, and fix what fails; name the pull request in your report. Do not merge it. Stop any long local run you have going that CI would cover."
**Interpretation:** Stop the long runs, push the branch, and let CI do the whole suites. GitHub runs no checks on a pull request with conflicts, so `main` had to be merged into the branch first.
**Inferred intent:** Ten builders share twelve cores, and CI has room.

### What I did

Pull request #405 and #404 had come to `main` since the branch began, the second with correlated subqueries, and twelve files conflicted. `Query.streamed` in `/internal/engine/names.go` now also looks at the levels of a join and of its bodies: where a correlated subquery names a column of an item, or a body has one of its own, no body of that kind is merged. The counts in `testdata/reached` are the sum of both sides, since each profile counts for itself. The draft is pull request #412.

A seventh review read the merge and the commits since the sixth round.

### Why

A merge gives the table of a body the name of the body and shows all its columns. A name in a subquery would be missing then, or mean another column.

### What worked

Of the six statements that a test of `main` had refused as bodies beside another table, five ran with SQLite's rows at once, and the sixth has a subquery in `order by`. A search of 30,000 joins of bodies with correlated subqueries found two differences, both of the recorded kind where SQLite computes a condition early and fails.

### What didn't work

The merge made valid statements panic that ran on `main`: `with x as (select exists (select 1 from c) as e) select e from x`, and `select exists (select 1 from c) union all select 0`, with `runtime error: invalid memory address or nil pointer dereference`. A `select` without `from` has no scan, and I had taken out the guard that kept such a level away. Neither my search nor a test had a body without `from` that has a subquery; both reviewers found it by reading. The search draws them now, and `TestEngine_joinedBody` has four.

At 1,000 seeds, seeds found three planted bugs by a symptom that their list lacked: `joinedTwice` by another order of the body, `joinedAcross` by another index or access of the join, and `joinedNullsMatch` by an internal error, since it put an integer in a text column.

### What I learned

A guard whose reason is not written down looks superfluous when the condition around it changes.

### What was tricky

The advice of an `on` that names a later table counted conditions as lookups that find no row of a body: a comparison with a correlated subquery, and `is null`. It also ran before the levels were kept for the name of the constant column.

Two reviews of the fixes found that my first fix of that advice was itself wrong for merged bodies: it treated each body as held, so `x.g is null` counted for nothing where the merge finds the rows by the index `l_g`. A flag for "merged" was wrong again, since it knew neither which column of the table leads a key nor which can be NULL. `nestedLoop.source` now follows a column of the body to the column of its table and asks that table.

Foreign keys (#406) came to `main` in the middle of this, so the branch was merged a second time. GitHub showed "no checks reported" until then, which means a conflict and not a pass. I also ran the new tests 50 times under `-race` while I edited the tests, and the run failed on the half-edited tree. The second time I built the test binary first.

The run at the nightly's sizes in CI found one more, in sequence 35292 of the profile `cte`, which none of my sizes had: the model of a join said that a body with a constant is merged under an `order by` of an alias beside a `*`, and the engine streams it, as it does for a select over one body. The rows were right. `besideStar` in `/internal/sql/stmt/stmttest/bodyjoinmodel.go` has the rule now.

The planted bugs at 1,000 seeds, in the same run, stopped at two seeds that find something without a bug, and both are faults of the checks. Seed 18236 is the rule above. In seed 5756, the generator in `/internal/sql/stmt/stmttest/besides.go` took the first column of a body for an integer and wrote `x.s <= (select max(k) from items)` for a body whose first column is a text. s4ql refuses that, and the model of joins does not know the refusal inside an `or`. The generator takes an integer column now. Each planted bug of `cte` that found one of the two seeds stopped there, so I ran the 1,000 seeds without a bug again on the fixed code.

JSON (#408) came to `main` with a profile of its own, and the branch was merged a third time, with the seeds of `TestSimulation` counted again. `->` and `->>` run in a body of a join and over its columns with no change to either.

An eleventh review read the merge. The Claude reviewer found that `pair.checkBody` took `malformed JSON` of a body that is held whole for a fault, where it is the recorded difference. codex found four statements in which SQLite gives an error of evaluation and s4ql gives rows that never reach it. I ran all four, and all were true, also without JSON. One broke the rule for a join that reads nothing: under a constant `having` that is false, a CTE that several places read was not computed. `aggregate.rows` computes it now. The other three are recorded in `/docs/todo/cte.md`, since following SQLite would cost each such statement its lookup, or compute rows that a `limit` leaves out.

A twelfth, short review read those two commits. Both reviewers found that I had made `pair.checkBody` too lenient: it took `malformed JSON` for a known difference also where SQLite alone gives it, which would have hidden a fault of `->`. It takes it now only from s4ql alone, and only where the text has a `->`.

### What warrants review

`level.correlated` and `Query.resolvedLevel` in `/internal/engine/names.go`, and `nestedLoop.source`, `nestedLoop.pins`, and `nestedLoop.adviceOn` in `/internal/engine/join.go`.

### Future work

No generated check draws a correlated subquery in a join of bodies. The bodies that such a subquery does not name could be merged.
