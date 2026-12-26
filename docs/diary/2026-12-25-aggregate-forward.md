# Diary: An aggregate reads its body forward

An aggregate over a body that is streamed, such as a `union` or a `distinct` in `from`, took its rows in a drawn direction, so one statement on unchanged data gave different answers on different runs. This work decides the order wherever a result depends on it, and adds the check that would have seen the fault.

## Step 1: The brief, and a first look

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-aggregate-forward/brief.md and carry it out.

**Interpretation:** Make every aggregate read forward at every level. Find every place where the engine draws a direction, and decide the order where a result depends on it. Add a check that runs each generated statement again under other draws and wants one answer. Give the profiles that aggregate reals whose sums depend on the order, and narrow the excuse for a result that is not finite.

**Inferred intent:** Markus decided on 2026-12-18 that an aggregate reads forward, so that no error comes on one run and not on the next. Streamed bodies broke that, and the records had accepted it.

### What I did

I read the brief, the study of real sums, and the code that draws. `Engine.reading` in `/internal/engine/engine.go` draws one bit, and every level of a query asks it for its own. A level that streams, such as a body with a `distinct`, asked for one too, and nothing around it had a say. I wrote `TestEngine_forward` with the three statements of the study and 40 seeds each, and saw it fail.

The fix is in `Engine.queryReading`. It draws as before, and then takes back what decides more than an order: `Query.settles` names the levels, and `reading.settle` turns what they read forward. I listed every place that draws, with what takes its rows, in `/docs/todo/aggregates.md`.

### Why

Taking draws back, in place of not making them, leaves the sequence of the draws as it was. A seed gives the statements after such a query the same directions as before, so no other test moved.

### What worked

Asking of each place "what takes these rows, and can their order change more than an order?" found more than sums and zeros: a `limit` leaves out rows before their values are computed, so a draw decided whether a division failed, and a `row_number()` over a `union all` numbered equal rows by the draw.

### What didn't work

Turning the arms of a compound forward under a `row_number()` is not enough: its rows without an `order by` would then always come in one order, against the spec. So the draw of the first arm goes to the level around it (`Engine.queryReading`), and a test asks for both orders.

### What I learned

SQLite's own planner reads forward and backward by the same rules on each run, so a result there is stable, and an index is what changes it.

### What was tricky

A window function, a `distinct`, and an aggregate each read forward for a reason of their own, in code of their own. The rule had to go above them all, at the level, and not into each.

### What warrants review

`Query.settles` and `Query.repeats` in `/internal/engine/engine.go`. A form of query that is added later has to be weighed there.

### Future work

None from this step.

## Step 2: The profile, and a run in each direction

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Step 1's, whose brief asks for a check of determinism in every profile and for reals whose sums depend on the order in each profile that aggregates.

**Interpretation:** Run each generated select again under other draws, compare every bit, and make sure that the profiles write statements that would show the fault.

**Inferred intent:** The generated checks had run such statements for weeks. The records excused what they saw.

### What I did

`pair.determined` in `/internal/engine/differential_test.go` runs each select twice more, with every direction forward and with every one backward. `run.determined` does the same at the end of a simulation. Three runs decide what many draws would only make likely, so the check costs two runs and no luck. The profile `forward` in `/internal/sql/stmt/stmttest/forward.go`, in slot 51, writes the forms over reals that drift.

### Why

The brief asks for drifting reals in the profiles `cte`, `union`, `windows`, `correlated`, `joins`, and `joins3`, and also that no other profile moves. The two cannot both hold, so the forms of all six went into one new profile.

### What worked

With the rule switched off by an overlay, the check found the fault in five profiles that already existed, `correlated`, `like`, `or`, `textfns`, and `union`, beside `forward`.

### What didn't work

`sumPlain`, the planted bug that drops the correction of a sum, was found by none of 100 seeds in `windows`, `aggregates`, `joins`, and `joins3`, whose reals hardly drift. I dropped those rows. `sumPlain of forward` finds it through the same forms.

The driver's check failed on `float64:-0` against `real -0`, since its rows and those of the models wrote reals in two ways. `joinTexts` writes them as the models do now.

### What I learned

`statement.bodies.direction` is a check of its own: a planted bug that turned a body under an aggregate was reported first because the event named a direction where the model had none.

### What was tricky

A sum that overflows in one order alone has two right answers, one for each path. The model has s4ql's order, and SQLite is asked again on every other path to the tables.

### What warrants review

The words of the excuses in `/internal/engine/body_test.go`: `otherZero`, `ordersOtherwise`, and `pathAnswers`.

### Future work

None.

## Step 3: The sign of a zero, and the last arm of a union

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Decided by Markus ("yes"): s4ql matches SQLite on which of equal rows survives. In union the LAST arm holding the row wins (SQLite: fixed rule, 6,000 compounds, section 1 of the negative-zero study); s4ql keeps the first today: change it, with a test that fails first, and the planted bug unionFirstArm. [...] The oracle check then compares bits, and excuses a differing zero only where SQLite forced onto s4ql reading order gives exactly s4ql answer, or where no order can be forced and the model matches and the deciding arm holds both signs; each excuse counted; the blanket rule that takes -0.0 for 0.0 in every column (the audit names it: unsigned, in the differential check) goes.

**Interpretation:** Replace the row of an earlier arm by an equal one of a later arm, and compare zeros with their sign everywhere.

**Inferred intent:** An answer of s4ql is SQLite's, to the bit, or an error.

### What I did

A row of a `union` with a zero of a real carries the number of its arm in the spool (`distinctRows.put` in `/internal/engine/distinct.go`), and a later arm replaces it through `ReadSpool.Replace` in `/internal/core/readspool.go`. `lastArms` in `/internal/sql/stmt/stmttest/compoundmodel.go` is the same rule in the model. `unsigned` is gone from the tests.

### Why

Without the number, a second row of the same arm could not be told from one of a later arm. Two rows that are equal can differ in a zero alone, so only such rows pay for it.

### What worked

`pathAnswers` has SQLite run a statement by every index and in both directions. A zero passes only if one of these runs gives s4ql's answer to the bit. I had expected to need the second excuse of the lead's message, for a compound whose order cannot be forced, and nothing needed it.

### What didn't work

A search of my own reported a `distinct` over a `distinct` as a fault: s4ql gave 0.0 and SQLite -0.0 on every path. SQLite with `order by 1, 2, 3, 4 limit 100000` in the body gave s4ql's answer. `pathAnswers` had the sort of a body, but looked for the bodies under the arms of the innermost compound and missed those around it.

`update … set body = ?N … where … = ?` in `ReadSpool.Replace` bound the wrong values, since SQLite numbers a bare `?` after the largest number before it. Every parameter has a number now.

### What I learned

`BodyModel` grouped the two zeros apart, and so did a row split at its commas with `-0` read as an integer. The rule that took one sign for the other had hidden both.

### What was tricky

The operators group from the left, so in `a union all b union c` the rows of `c` replace those of both, and those of `b` do not replace those of `a`.

### What warrants review

`distinctRows.put`, and the claim that two values which are equal differ in nothing but the sign of a zero. `TestEngine_compoundSurvivor` has the statements that s4ql refuses to keep it true.

### Future work

None.

## Step 4: The key of a group over a body, and CI

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** (b) A new fault your branch does not fix: a group over a body shows the first row key where SQLite shows the key of the min/max row. [...] fix it so the grouping column comes from the row SQLite takes it from (one min or max beside it: that row; measure what SQLite does with both a min and a max, or two of them, and where that is a quirk, refuse a body whose grouping column can hold both zeros rather than give another answer), with tests against SQLite.

**Interpretation:** Show a grouping column of a body as the row of the last `min` or `max` has it, and refuse what follows SQLite's plan.

**Inferred intent:** No statement gives a zero of another sign than SQLite's.

### What I did

A column of a body takes the value of the row that the last `min` or `max` selects (`bindAggregate` in `/internal/engine/results.go`). Where s4ql cannot know that row, `resultList.checkZeros` refuses a grouping term that is a computed real, before the statement runs. The models in `/internal/sql/stmt/stmttest` take that error, and ask for it where they know the form. I also merged `main` three times, counted again what the tests reach after the last merge, and used the draft pull request #418 for the whole suites, on the lead's order.

### Why

The first two designs failed at run time, for a group that had zeros of both signs, so as to refuse as little as possible. `ErrNotSupported` promises that the statement was not run, and an error of an arm came after the rows of the arm before it. So the third design refuses the form when the statement is planned.

### What worked

A search of 40,000 grouped statements over bodies, arms, and windows, compared with SQLite by their rows with the sign of each zero. It ended with no difference in 23,373 statements that both ran, and a second search over other bodies with none in 14,001. After the last review I widened that one to bodies of groups, of `union all`, and of columns given twice, and it found none in another 42,003.

### What didn't work

The first form of the error compared the key of the first row with that of the row s4ql had chosen. The codex reviewer found three statements in which SQLite chooses a third row, such as `select z, z * 1.0, min(k), max(k), min(k2) from (select k, k as k2, r * 0.0 as z, 1 as one from t) group by z`. SQLite merges the body, takes `min(k2)` for `min(k)`, and so ends with `max(k)`. The second form counted any row of the group. The Opus reviewer broke that one with `select z * r, max(k), count(*) over () from (select k, r, r * 0.0 as z from t) group by z, z * r`: SQLite reads `z` from one row and `r` from another, and shows a `-0.0` that no row of the group has.

The refusal at planning time first took the position of a body's column for one of the table. Both reviewers found that a `max(r * 0.0) as z` in an inner body then passed as a stored column. `level.signed` in `/internal/engine/body.go` reads the text of the expression in place of positions. My two searches had missed it, since neither wrote groups under a body with a constant.

The first advice was to add `0.0` where the body computes the value. Both reviewers found `z * b`, whose zero gets its sign outside the body. The advice names the grouping term now.

CI found what my runs of single shards could not. `TestEngine_aliasSpool`, `TestEngine_aliasSpoolErrors`, and `TestEngine_wideSortLimit` forced a direction under a LIMIT, which now reads forward. `TestPair_joins` waited for a query to fail when it runs again: "no query failed when it ran again". The planted bug `bodyTurned` was dead, since it turned a body only where that drew backward. `joinSecondMatch`, `joinMatchKept`, and `keyLookupUnique` failed with "finds the bug by another violation", because the run of every select in both directions found them first. A planted bug now has that run only if it is there to find it.

The last two reviews found no wrong answer. They found forms refused without need, such as `-(r * 0.0)`, whose zero is never `-0.0`, and gaps in what the model asks for: two terms that become one after a merge were accepted as refused and never asked for.

The recount after the last merge failed at first, with "no run reaches ..., which is required, three times", for 2 kinds of `TestDifferential`, 3 of `TestConn_differential`, 7 of `TestSimulation`, and 4 of the driver's `TestGenerated`. All are kinds of this branch, too rare to be sure of, and the `.kinds` files name each one left out. I wrote a script that made the files of counts from the log of that run, and it pinned two excuses that the test leaves out since they depend on the platform. The files come from `stmttest.Reached` instead, for the two differentials with the counts of that log.

73 rows of the cell `hammer/insubquery` of the simulation moved, which no profile of mine explains. One seed of its 40 does it, 4611686018436988736: a statement under a `limit` drew `backward` and failed with "division by zero" before, reads forward and answers now, and the transactions after it run at other times.

A nightly run on the branch, before the lead asked for none, found a wrong oracle at 400 sequences: seed 4611686018427400371 of `forward`, "the engine gives [...] rows [\"real 0,real -0\"], and SQLite for the text [...] rows [\"real -Inf,real -0\"]". SQLite makes an inner join of a left join whose NULL rows a later condition drops, and then reads the second table first, also before a `cross join`. `keepLeft` in `/internal/engine/body_test.go` gives the comparison the order of the text. The run's other failures are on `main` too: seed 3202412 of `subquery`, an input of `FuzzTypes_core`, and seed 202 of the planted bug `fullNotLocal` of the core.

CI then stopped `test-engine (4)`, `asan-engine (3)`, and `asan-engine (4)` with "panic: test timed out after 20m0s" in the planted bugs. `main` was near that limit already: one shard took 1,199.9 of 1,200 s at c0d1ad09. The run without the bug now leaves out the second direction where the run with it does, and `sumReverse of forward` is found by the overflow that most seeds show, in 8 seeds and not in 77.

The next run passed 40 of 41 jobs. In `asan-engine (3)`, `unionFirstArm` was "found by [...] too rarely", by 1 of 100 seeds, which the timeout had hidden. A simulation under the sanitizer has no crashes (`asanEnabled` in `/internal/engine/simulation_test.go`), so its schedules are others. A build with that constant turned on through an overlay gives the same 1 of 100 without the sanitizer. The bug, `unionArmDrawn`, `forwardOneLevel`, and `groupColumnFirst` run on `forward` under the hammer workload now. 34, 84, 12, and 29 of 100 seeds find them by their own violation there, and 5, 5, 5, and 3 did before. Without crashes, two seeds of the first 2, 2, 21, and 5 do.

### What I learned

SQLite compares the literals of two calls as they are written, so `max(k * 1.0)` and `max(k * 1.00)` are two calls.

### What was tricky

The rule for one term has three parts: whether the body is merged, whether the term is a column, and in which result column it stands last. Every attempt to know SQLite's row in the mixed forms failed on another statement, which is why they fail in s4ql.

### What warrants review

`mergeable` in `/internal/engine/body.go`, which must hold for every body that SQLite merges and s4ql does not, and `BodyModel.merges`, which says the same in the model.

### Future work

The refusal also comes where the zero does not show, as in `select max(a) … group by z`.
