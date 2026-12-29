# Diary: a sum of reals takes its order from the query

A `sum` of reals followed the order in which SQLite's plan reads the rows, and the checks took the last bits of any plan. Decided by the owner on 2026-12-28: a `sum`, `avg`, or `total` whose argument can be a real needs an `order by` in its call that makes the order of its rows total. This piece of work builds that on the branch `ordered-sums`.

## Step 1: Requirements, and what SQLite does

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-ordered-sums/brief.md and carry it out.
**Interpretation:** The brief asks for eight things: verify that SQLite 3.55.0 adds in the order of the call under every plan; build the inner `order by`; require it for reals, by the test of an ordered `limit`; give sums of integers exactly or fail where any order overflows; say what windows do; remove the excuse and the models that followed SQLite's order; generated checks with planted bugs; and proof, documents, and a review.
**Inferred intent:** An answer of s4ql should depend on what the query says, never on the way SQLite or s4ql happens to read the rows.

### What I did

Read the brief, the spec, the two research notes on order, and SQLite's source of `sumStep`, its `Finalize` functions, and `updateAccumulator`. Wrote a program in scratch that draws tables, indexes, and queries, and compares each sum of SQLite with an own writing of the step fed in the written order, under random indexes, hints, and pragmas. The result is `/docs/research/aggregate-order-by-2026-12-28.md`.

### Why

The brief makes the verification a condition: a form in which SQLite does not keep the order is to be refused, and a failure of the plain form would have stopped the work.

### What worked

Two runs compared about 17 million sums with no difference. Values that cancel (±1e100, ±1e60, 1.0, 3.0) made the order show in one to three sums of a hundred.

### What didn't work

The first pool of values showed another order in 0.5 % of the sums only, so a fault in a rare form could have hidden. The first build of the program failed on names of the binding, `sqlite.Integer` for `sqlite.TypeInteger`.

### What I learned

`sum(distinct x order by y)` is the one form that SQLite takes and whose order follows its plan. `order by` in the call of a window function is an error of SQLite. `order by 1` in a call is a constant.

### What was tricky

SQLite evaluates the terms before the argument, and puts a row with its terms in a record that has the length limit. Both show: in which error comes first, and in `string or blob too big`.

### What warrants review

The proof that `sum(x order by x)` is settled although `0.0` and `-0.0` tie, at the top of `/internal/engine/callorder.go`.

### Future work

None from this step.

## Step 2: The engine takes the order from the call

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.
**Interpretation:** Parse `order by` in `sum`, `avg`, and `total`, sort the values of each group by it, and refuse a sum that can meet a real where rows can tie.
**Inferred intent:** No sum of reals should run whose last bits depend on a plan.

### What I did

`/internal/sql/stmt` reads the clause and `total`. `/internal/engine/callorder.go` binds the terms, asks whether the rows of a group can be added in one way only (`addsOneWay`), and holds the values of a group in a spool that it sorts (`orderedSums`). `/internal/engine/sum.go` gives an integer sum exactly, or fails where the values of one sign overflow alone. The rules that followed SQLite's path for a sum went out of `/internal/engine/bodyorder.go`, `/internal/engine/joinedbody.go`, and the registry in `/internal/sql/stmt/stmttest/differences.go`; those for the zeros of `min`, `max`, `distinct`, `group by`, and `union` stay.

### Why

The test of an ordered `limit` already says when rows can tie, so a sum takes the same one and refuses in the same places.

### What worked

A proof for ordering by the argument itself: tied reals are the same bits but for the two zeros, and neither zero changes a running sum that began at `0.0`.

### What didn't work

A correlated subquery first ignored the order of its call, and a sum in the `set` of an update panicked in a read-only transaction. Both were found by running statements, and have tests in `/internal/engine/callorder_test.go`.

### What I learned

SQLite's sum is compensated, so the order shows only where values of three or more magnitudes cancel. A check with ordinary prices finds nothing.

### What was tricky

An integer sum has two rules: SQLite's for an order that settles the rows, and any order's where it does not. Every check that compares with SQLite needs to know which of them a call has.

### What warrants review

`addsOneWay` and `readsBeside` in `/internal/engine/callorder.go`: an error there lets a sum run whose rows tie.

### Future work

Leave out the sort where the scan already gives the order.

## Step 3: The checks, their review, and what they had relied on

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.
**Interpretation:** Every profile that draws a sum of reals draws an order in its call, a profile of its own holds the planted bugs, and two reviewers read the result.
**Inferred intent:** The checks should fail when the rule is broken, and never excuse a difference.

### What I did

Wrote the profile `orderedsums` in slot 69 and the rules of `/internal/sql/stmt/stmttest/callorders.go`, planted nine bugs of the order of a call, and ran a search of 600,000 statements of its own on three plans of SQLite. An Opus sub-agent and codex on `gpt-6.3-astra` reviewed the branch at `50d51613`.

### Why

The rules that judge a sum are written anew from the text, not taken from the engine, so that one mistake does not hide the other.

### What worked

The search found no other answer. The review by codex found that a merged body lost the proof of its order: `select sum(v * 1.0 order by v) from (select n + 1 as v from t)` was refused, since the term is `n + 1` after the merge. A part of the argument that is a term now counts as settled.

### What didn't work

Codex's filter stopped the prompt about the engine, and a reworded one ran. Several older planted bugs had shown their order by an integer sum that overflows in one order alone, and no longer did: `distinctOrders` in 0 and `groupsReadForward` in 1 of 1,000 seeds. The first has no other effect than zeros that a plan of SQLite's gives too, so it is retired. The second shows through a `min` or a `max` of zeros now.

Two seeds of the run with 400 sequences failed in the checks and not in the engine. One had `SQLite does not have the row "2,real 9.007199254740996e+15" there`: the text took the type of a sum from its largest value, which was an integer beside a real. The other had `with another error: the engine gives the error "s4ql: real result that is not finite in sum (at offset 10)"`: two groups failed, and the model took them in another order than s4ql reads them. Both have a test.

### What I learned

An overflow of integers had been the easiest way to make an order visible, and many checks leaned on it without saying so. Zeros of both signs do the same work.

### What was tricky

The text that a check gives SQLite has to keep a sum's own order, and `AnyOrder` must not touch the sums that a check adds itself. Those have their names in brackets.

### What warrants review

The retired bug `distinctOrders`, and the kinds that are gone from the files in `/internal/engine/testdata/reached/`.

### Future work

What the review found in the checks and is left is in `/docs/todo/oracle.md`.

## Step 4: Counts, the merge with `main`, and the last runs

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.
**Interpretation:** Count again what the checks reach, give a reason for every floor that falls, merge `origin/main`, and run the checks of the change on the final tree.
**Inferred intent:** A kind that no longer comes up should be gone on purpose.

### What I did

Counted with `S4QL_RECOUNT=1` in `/internal/engine` and `/internal/sqlite/crosscheck/drivercheck`, took out the kinds that a sum had shown, and wrote the reason and the date beside each. Merged `main` with its new rule for a `limit` beside a subquery, and counted again.

### Why

The floors are what tells a later reader that a check still does its work.

### What worked

The recount showed a loss that no test had: the profile `forward` reached `UNION ALL and UNION as a body` 26 times where it had been 62. A statement there has several sums, and each had left its order open one time in seven or more, so many statements were refused. With fewer open orders the profile reaches what it did.

### What didn't work

Seventeen sequences of the profile `aggregates` failed with `an argument of type float32 for SQLite`: the new rules passed the arguments on as Go has them, not as SQLite binds them.

`TestErrNotSupported` failed with `Expected "GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain", but got "… compared with …"`: the example of that refusal was a sum of integers, which no order changes any more. The example reads a zero now.

### What I learned

A refusal that a change makes unnecessary can still be the example of a form in `/docs/dialect.md`.

### What was tricky

`total.go` had a change on both sides in the same place. The order of the sums of a subquery is asked first, and then the column around the subquery stands in for its rows.

### What warrants review

The notes "Left out on 2026-12-28" in the four `.kinds` files.

### Future work

None beyond `/docs/todo/aggregates.md` and `/docs/todo/oracle.md`.

## Step 5: The runs of a night, before it lands

**Author:** builder

### Prompt Context

**Verbatim prompt:** Lead here. Good work. Before it lands, on the final tree (merge origin/main first if it moved): (1) TestDifferential -sequences 400 in full, since your full run was before the last fixes; (2) your eleven planted bugs at 1,000 seeds; (3) the planted bugs of every profile whose draws you changed (every profile that draws a sum of reals, aggregates first) at 1,000 seeds, both workloads: a change of the draws moves what those bugs show, and a merge today went red at night for exactly that. For a bug that fails: replay the seed with and without the bug; widen a symptom only where the bug causes exactly it; if your change put a bug out of reach, give it a draw that reaches it. At most two test processes at once; another builder is running tests. Append the results under "Final runs" in your report (per run: pass or fail, duration; per failing bug what you did), push, and end your turn.
**Interpretation:** Run what a night runs, for all that the branch changes, and settle each failure by its cause.
**Inferred intent:** The night after the merge passes.

### What I did

Compared the sequences of 100 seeds of every profile on `main` and on the branch. Ten profiles differ: `aggregates`, `orderedsums`, `forward`, `union`, `unionorder`, `insertorder`, `bodychains`, `crossed`, `time`, and `conditional`. Ran their 177 planted bugs at 1,000 seeds, and their controls without a bug.

### Why

The digests in `/internal/sql/stmt/stmttest/profile_internal_test.go` read three seeds of a profile, too few to say that no other profile changed.

### What worked

Six bugs failed, and none was out of reach. Replaying each seed without the bug passed every time.

`main` moved while the runs went on, and gave each instance of the tests another size of the spool in memory. That reaches every sum with an order in its call, so all of the runs were done again on the merged tree, and all passed: the differential test with 400 sequences, the 177 bugs, and the controls.

### What didn't work

Four failures were symptoms that the bug causes and that no seed had shown: `countBeforeFilter`, `avgCountsNull`, `ifnullTurned`, and `unionTurned`. Each has the one text more in `/internal/engine/simulation_test.go`.

The other two, `groupScalarOutside` and `aggSubqueryOutsideTx`, failed on one seed with `SQLite does not have the row "real 0,real 0,0,9223372036854775807" there`, and the row was SQLite's own. The bug had only moved the simulation to another state of the tables. The check did not know `"TOTAL"` in quotes as an aggregate, so it said that the argument `1e308 * 10.0` fails over no row. `aggregateOf` in `/internal/sql/stmt/stmttest/raised.go` reads quoted names now, and the symptoms of those two bugs stay as they were.

### What I learned

A seed that passes without a bug does not show that the bug causes what the seed finds. A bug that changes how long a read takes changes what every later statement sees.

### What was tricky

Telling a symptom from a fault of the check took the text that the check gave to SQLite, not the replay.

### What warrants review

The four texts in the table of `TestSimulation_plantedBugs`.

### Future work

None.

## Step 6: An expression no larger than on `main`

**Author:** builder

### Prompt Context

**Verbatim prompt:** CI fails 2 of 61 checks on the head: lint (`QF1001: could apply De Morgan's law`), and asan, "conditions of NOT EXISTS: 20795 bytes each, more than 20000". Find what the branch added to the allocation of a condition of `not exists` (compare with `main`: measure the same figure there and here, without the sanitizer too), and why a condition costs about 20 KB at all. If the branch's new analysis allocates per condition what it could compute once or not at all for a subquery without an aggregate, remove that: the bound is there to catch exactly this. Raise the bound only if the growth is necessary.
**Interpretation:** Find the growth, remove it, and leave the bound.
**Inferred intent:** The branch passes CI, and other statements do not pay for the order of a sum.

### What I did

Measured `TestCheck/should_allocate_for_a_long_statement...` on `main` and on the branch, and profiled the allocations of the `not exists` statement on both.

| Bytes per part, plain / under the sanitizer | `main` | Branch before | Branch after | Bound |
|---|---|---|---|---|
| rows | 1041 / 1214 | 1073 / 1246 | 1041 / 1214 | 1450 |
| columns | 1342 / 1763 | 1366 / 1787 | 1342 / 1763 | 1850 |
| values of an IN | 945 / 1107 | 969 / 1131 | 945 / 1107 | 1300 |
| values of an IN in the select list | 1289 / 1451 | 1337 / 1499 | 1289 / 1451 | 1700 |
| conditions of NOT EXISTS | 14788 / 18424 | 17007 / 20795 | 14788 / 18424 | 20000 |

### Why

No analysis allocated anything. The new field `Descending []bool` made every `stmt.Expression` 24 bytes larger, 368 bytes for 344. A `stmt.Condition` holds its expressions by value, so it grew from 1288 to 1360 bytes, and a `stmt.Select` from 1368 to 1416. `stmt.Window` had a field of the same meaning in every expression already, so `stmt.Expression.Descending` now serves both, and `stmt.Window` has none.

### What worked

The sizes, and with them all ten figures, are those of `main` again.

### What didn't work

Nothing failed.

### What I learned

A condition of `not exists` costs 15 KB because of its size and of slices that grow without a known length. Each is a select and two conditions of over 1 KB, and as the list of the subqueries and that of the conditions grow to 900, `append` allocates three to four times what they hold in the end.

### What was tricky

`stmt.Expression.CallOrder` read a nil `Descending` as "no order in the call". It asks for an aggregate now, since a window has the field too.

The review by Claude Opus and codex `gpt-6.3-astra` found no fault in the code. Both found that `/internal/sql/stmt/README.md` still gave `Descending` to `Window`, and that no test held `CallOrder` to an aggregate. Both are fixed.

### What warrants review

Every reader of `stmt.Expression.Descending`.

### Future work

The bound is 9 % above what the sanitizer gives on `main`, so the next field of an expression can pass it. A count of the conditions before they are read would save the copies.
