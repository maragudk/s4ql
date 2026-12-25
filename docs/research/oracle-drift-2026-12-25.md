# Where s4ql drifts from its test oracle

Date: 2026-12-25. Commit read: `72a5e926` on `main`.

**The question.** SQLite 3.54.1 is the oracle of every generated check, and the spec promises "SQLite's answer or an error". About thirty features landed in four days, each with its own known differences and its own exceptions in the tests. Markus: "I'm worried about drift away from our test oracle. Won't that make testing harder?" and "look for other drifts from the oracle." This note lists every place found where a check does not demand SQLite's exact answer or an error, says how wide each hole is, and proposes what to do. The sum of reals is studied in [real-sums-2026-12-25.md](real-sums-2026-12-25.md) and only named here.

**Marks.** **C** read in the code. **D** read in the documentation only. **M** run for this note on the engine and the pinned SQLite, with a scratch test that is not committed. **I** inferred. Unless a row says otherwise, what differs is D and how the check excuses it is C.

**Files.** In `internal/engine/`: DT `differential_test.go`, EX `expression_test.go`, VT `value_test.go`, JT `join_test.go`, BT `body_test.go`, CT `compound_test.go`, DI `distinct_test.go`, WT `window_test.go`, SL `selectlist_test.go`, OR `or_test.go`, CO `correlated_test.go`, SIM `simulation_test.go`. DC is `internal/sqlite/crosscheck/drivercheck/`. Names such as `union.md` are in `docs/todo/`.

## Summary

1. **There are 66 drifts on `main`:** 31 E (s4ql errors where SQLite answers), 15 A (s4ql answers where SQLite errors), 7 R (another value or state), 4 O (an order that neither promises), 6 M (messages), 3 T (when an error comes). Row 63 is a hole in the checks and no drift of its own. A row is a family of statements with one cause, so the number depends on the grouping.
2. **No fault of s4ql was found behind an excuse.** That is weaker than it sounds: this was reading and about 25 single statements, no search.
3. **The drift in the answers is small, and most of it follows from one sentence of the spec.** Eleven of the 15 A rows and three of the 7 R rows exist because s4ql computes in its written order and SQLite in its planner's. In those A rows, s4ql's rows are what SQLite gives when it computes only what s4ql's order needs (I).
4. **The risk is in the checks, not in the differences.** Two kinds of judge exist side by side.
   - **Exact.** For joins, `distinct`, windows, bodies, compounds, `or`, `like`, `returning`, and `values`, a model in `stmttest` writes the statement again so that SQLite runs it in s4ql's order, and the engine must give exactly that. This is the right design, and it hides next to nothing.
   - **Loose.** A statement that no model holds falls to a second judge (`judgeValues`, `pair.unmodelled`, `checkBody`, `checkDistinct`, `checkWindow`) that takes almost any error, and that does not look at the rows at all where SQLite fails. Given invented answers, `judgeValues` and `pair.unmodelled` together took the rows `999, 999` for a select that has none, a division by zero that no row has, a `string or blob too big` for `select k from t where k = 1`, and an invented refusal (M). For a write, `judgeValues` stands alone and takes any error of evaluation, also without an operator in the text.
5. **Some differences are recorded wrongly, and some are accepted without a count** (M): two documents are out of date, one more example did not reproduce, and an error of SQLite beside rows of s4ql leaves no trace for `or`, joins, and signs of zero.

**Recommendation.** Make the model the only judge. Close the loose fallbacks one at a time: where SQLite fails only for the length limit, compare s4ql's rows with SQLite's without the limit, which `oracle.unlimited` (DT:287) already gives; where no model holds a statement, fail the check unless the statement is on a short list of named forms. Then put every remaining excuse in one registry in code, with a test that fails on an excuse without an entry and on an entry whose difference is not real. Stop widening the surface meanwhile: turn a new A or R into a refusal unless Markus decides otherwise.

**The strongest argument against.** The loose judges mostly see `FuzzSQL` and the statements where two profiles meet, and s4ql's models are written by the same agents as the engine, from the same rules. A model that misreads a rule agrees with an engine that misreads it too. The loose judge at least asks SQLite about the text as written. So the comparison with SQLite's own text must stay beside each model, as it does today, and a registry is bookkeeping that finds no bug by itself. If only one thing is done, it should be the comparison without the limit.

## The table

Class: **E** s4ql errors, SQLite answers. **A** s4ql answers, SQLite errors. **R** another row, value, or state. **O** an order that neither promises. **M** message or code. **T** when the error comes. Width: *exact* means that the check requires s4ql's rule to the letter; *cause* that it checks a predicate for the cause; *loose* that a wrong answer can pass.

### Types, refusals, and forms

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | A value of another type than its column is refused in a comparison, an insert, an assignment: `select k from t where k = '1'` | E | spec, roadmap | Exact message of the rule, `checkType` DT:4551. 3,384 pinned | planted bugs of types | keep |
| 2 | Arithmetic or text functions on another type: `select s + 1 from t` | E | `arithmetic.md` | *cause*: any one of the refusals that the rules list, whichever comes first, EX:176 | `TestPair_arithmetic` | narrow: require the first |
| 3 | A wrong number of arguments, or an argument that no column holds (NaN, an infinity, NUL in a text, a named one) | E | spec, roadmap | Exact, `checkArguments` DT:4469. 2,045 and 693 pinned | exact rule | keep |
| 4 | A `limit` without a total order, or with an argument that is no integer from 0 | E | `limit-order.md`, agreed with Markus 2026-11-30 | Exact, `stmttest.OrderRule` | two bugs planted by hand, `limit-order.md` step 4 | keep |
| 5 | A form that the pass refuses: `select k from t natural join u`, `""` as a name, numbered parameters | E | `internal/sql/stmt/README.md` | *loose* on the message: the pair only requires that SQLite has no syntax error (DT:1750). Hand tests pin the messages | tests of the pass and of the advice | narrow: compare with `stmt.Check` run apart |
| 6 | A scalar subquery with a second row: `where a = (select a from p)` | E | spec, `subquery-rows.md` | Exact by SQLite's rows of the subquery | planted bugs of subqueries | keep |
| 7 | Two errors at once in subqueries: `competing subquery errors in WHERE` | E | `in-list.md`, `slice-15.md` | One of the rules' list, SL:415 | hand tests | keep |
| 8 | A column twice in `order by`, `group by`, `set`, or a key; `set` of the conflict's target | E | `names.md`, `schema.md` | Exact in the models, *loose* in `checkDistinct` | `TestPair_checkDistinct` | keep |
| 9 | `add column` that only an empty table takes, after the transaction emptied it; a default of `cast('12' as int)` | E | `schema.md` | Exact, `RuleOfAdd`. 21 pinned | exact rule | keep |
| 10 | A `real` column through `coalesce` or `case` in `returning` of an insert: SQLite gives the integer 2, s4ql refuses (M) | E | `names.md:17`; `writing.md:97` still says that it answers 2.0 | Exact, `stmttest.WholeRealRule` | exact rule | keep, correct `writing.md` |
| 11 | A subquery in `returning` is refused, and its advice gives another value: `delete from t returning k, (select count(*) from t)` gives 1, 0 in SQLite (M), and the select after it 0 | E | `writing.md:96` | Exact refusal. The advice says so | advice tests | keep |
| 12 | The rewrite for a bare column beside `max()`, or for `distinct` by `count(*) over ()`, takes the least key among ties | E | `aggregates.md:227` | Refusal, advice followed | `TestEngine_distinctAdvice_generated` | keep |
| 13 | A window order that can tie is refused | E | `aggregates.md:229` | Exact in `WindowModel`, any refusal in `checkWindow` | `TestPair_checkWindow` | keep |

### Errors of evaluation

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 14 | Integer overflow, division by zero, a real that is not finite | E | spec, `arithmetic.md` | Selects: *cause*, any due error of an operator that shows the quirk on some row, not the first (`justify` EX:641). Writes: exact first failure (`writeOrder` EX:709), but for the loose cases that it counts. Out of a model: *loose*, row 63 | planted bugs of arithmetic, `TestPair_arithmetic` | narrow: first error for selects too |
| 15 | The same beside NULL: `select null + 1 / 0` | E | `arithmetic.md:47` | As 14 | as 14 | keep |
| 16 | `/ 0` and `randomblob(0)` as literals are refused from the text, also where not taken: `select coalesce(1, 1 / 0)` | E | `expressions.md:120` | One of the rules' list | hand tests | keep |
| 17 | A constant expression or a subquery is computed before any row, also for an empty table or behind a false condition | E | roadmap, `slice-15.md`, `or.md` | Exact, `constantOrder` EX:832; texts by row 24 | planted bugs of order | keep |
| 18 | Every element of `in` is computed, also after an equal one | E | roadmap, `in-list.md` | As 14 | `TestPair_in` | keep |
| 19 | An error in a part that SQLite's plan leaves out: an inner join with an empty table, a left join that nothing reads, a constant carried from one table to the next | E | `joins.md:94` | Exact in `JoinModel`; the text's own answer is then not compared (JT:1480) | `TestJoinChainDifferences` | keep |
| 20 | The same for a body: a condition that SQLite moves in, a column that nothing names, a sort that it leaves out | E | `cte.md:41` to `:47`, `union.md:39` | Exact in `BodyModel` and `CompoundModel` | planted bugs of bodies | keep |
| 21 | `strftime` out of range, `strftime()` | E | `date-functions.md:33` | Exact; `unmodelled` takes none | hand tests | keep |
| 22 | `randomblob` of a length below 1, NULL, or no integer | E | `randomness.md:43` | Exact, or as 14 | hand tests | keep |
| 23 | `cast` and `char` that give bytes that are no UTF-8, a NUL, or an infinity; `abs`, `like`, and `escape` of a constant checked before rows | E | `text-functions.md:320`, `:254` | *cause*, `failsAlways` | planted bugs of `like` | keep |
| 24 | A constant text that is too long fails before any row, where SQLite computes it when a row reaches it: `select k from t where k = 99 and s = lower(? \|\| ?)` | E | `text-functions.md` | *cause*, and only for an empty result: `excusedTextConstant`, `excusedTextSubquery` EX:2527 | `TestPair_text` | keep |
| 25 | A subquery of `in` read although no row needs it; a subquery that SQLite drops with its condition | E | `in-list.md:133`, `:138` | Exact in the model, *loose* outside | planted bugs of `in` | keep |
| 26 | An `update` or `delete` whose test for NULL of a `not null` column SQLite decides while it plans | E | `or.md:52` | Exact in the model of the write, OR:1145 | planted bugs of `or` | keep |

### The length limit

All of these need a text or a record near the limit, a billion bytes by default.

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 27 | A literal over the limit fails wherever it stands | E | `slice-08.md`, `writing.md:95` | Exact but for a literal inside an expression, where any `too big` passes "without SQLite", DT:4588 | `TestPair_*` of literals | keep |
| 28 | A record a few bytes over the limit, which SQLite's allocator lets through | E | `sql-front-end.md:27` | Row by row, `recordSlips` DT:4676. The count is not pinned, since it depends on the platform | `TestRowsSlip` | keep |
| 29 | A row of `distinct`, a window, or a group that could be too long by some plan is refused | E | `distinct.md:60`, `aggregates.md:230` | Groups by a rough upper bound on the row, `groupTooBig` SL:70; `distinct` by any `too big`, DI:790 | `boundaries_test.go` | narrow: the model's own measure |
| 30 | A table whose text in the cache is too long; a row with an added default | E | `slice-04.md:22`, `schema.md:109` | Length checked, DT:2609 | hand tests | keep |
| 31 | `insert ... on conflict` with a literal blob that is too long and meets a conflict | E | `writing.md:52` | Any `too big` that is not early | `TestRowsSlip` | keep |
| 32 | A sort whose record is too long: s4ql gives the rows | A | `slice-13.md:49`, the lead | Exact: SQLite's rows without the limit, in order, DT:2103 | exact | keep |
| 33 | A row of `returning` that is too long: s4ql gives it (M) | A | `slice-14.md:64`, the lead 2026-11-25 | Exact, as 32, DT:2124 | exact | keep |
| 34 | `create index` and `order by` over rows with an added default that is too long | A | `schema.md:111` | None: not generated | **nothing** | keep, add one hand test |
| 35 | Comments in the text make a table too long in SQLite only | A | `schema.md:110` | None: not generated | **nothing** | keep |
| 36 | `string or blob too big` in the middle of a write in a transaction: SQLite keeps the rows that it changed, s4ql changes none (M) | R | `writing.md:92`, `text-functions.md:207`, engine README:1016, open | None: `TestConn_differential` has no lowered limit | **nothing** | keep s4ql's, decide, and generate it with a savepoint in SQLite |

### SQLite's planner computes something that s4ql's order leaves out

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 37 | An `and` whose later condition SQLite tests first: `where k = 99 and s \|\| ? \|\| ? = 'x'` | A | roadmap; `text-functions.md:326` | Old slices: *cause*, five excuses of a text, for an empty result only (EX:2455). Out of a model: *loose*, **the rows are not compared** (VT:812, M) | `TestPair_text`; loose part: nothing | narrow: rows without the limit |
| 38 | The sides of an `or`: `where (select count(*) from u) > 0 or s \|\| ? \|\| ? = 'x'` gives the row, SQLite `too big` (M) | A | `or.md:44` | The model is exact. The text's own error is dropped **silently, without a count** (JT:1530, M) | the model, planted bugs of `or` | keep, count it |
| 39 | `where k = 1 or k = abs(?)` with the smallest integer: s4ql changes the row, SQLite gives `integer overflow` (M). Also `where i = -9223372036854775808 and abs(i) = 5` (M) | A | `or.md:45`, `text-functions.md:327` | **None: the pair fails on both statements** (M), so no generator can draw them | the check itself | narrow: judge by the model as 38 |
| 40 | A constant part of a larger expression: `where h >= 0 or s \|\| (? \|\| ?) = 'x'` (M). `expressions.md:122` has it for `coalesce(s, ? \|\| ?)`, which gave the row on **both** sides here (M) | A | `or.md:49`, `expressions.md:122` | *cause* `excusedTextPart`; in a model as 38 | `TestPair_text` | keep, correct `expressions.md` |
| 41 | A long text in the `on` of a left join whose `where` drops the row of NULLs | A | `or.md:48` | As 38 | `JoinModel` | keep |
| 42 | `like` with a bad `escape` behind a false condition: `where s = 'kiwi' and s like 'a' escape s` | A | `text-functions.md:255` | *cause*, `failsAlways`; the rows by the model | planted bugs of `like` | keep |
| 43 | `randomblob` as the bound of a search on an empty table | A | `generated-workload.md:32`, the lead, from the spec | SQLite's text is rewritten with a unary `+` (`stmttest.Unserved`), so the excuse is gone and the compare exact | exact | keep: the pattern to copy |
| 44 | `select distinct g from t where s \|\| s \|\| s <> 'q' order by g limit 1` stops at its row, SQLite reads the group (M) | A | `distinct.md:58`, the lead 2026-12-24 | Exact in the model. `checkDistinct` does not compare the rows (DI:790) | `DistinctModel` | keep |
| 45 | A `limit` on groups with a `sum` that overflows behind it. The example of `cte.md:40` gave the same rows on both sides with three rows (M) | A | `cte.md:40` | *loose* for the text: any `integer overflow` passes if the statement has a `limit` on groups with a `sum` (`limitsSums` BT:1042), or a `group by` and `sum(` (WT:1262). The model is exact | the models | narrow: run each group alone |
| 46 | A `sum` whose running total overflows only in SQLite's order, or only in s4ql's | A | `cte.md:32`, `aggregates.md:10`, Markus 2026-12-18 | *cause*: another path of SQLite must give the rows (`sumsOtherwise` BT:1057) | `TestPair_checkBodyModel` | keep, or as the study of sums decides |
| 47 | `update t set n = n + 1 where v > 0` with a unique `n` succeeds or fails by the order of the access | A | `schema.md:37`, Markus 2026-12-24 | Exact: both orders are run row by row (`runUpdate`, `unique_test.go:602`) | exact | keep |

### Values and rows that differ

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 48 | `select 0.0 union select -0.0` gives 0.0, SQLite -0.0 (M) | R | `union.md:38`, no decider named | The model is exact. The compare with the text takes -0.0 for 0.0 in **every** column (`unsigned` DI:764), and does not count it | `CompoundModel` | match SQLite, or make -0.0 one value |
| 49 | `select distinct x * 0.0 from t` with an index on `x desc` gives -0.0, SQLite 0.0 (M). Also a term of `group by` | R | `distinct.md:62`, no decider named | As 48, uncounted (M). Windows: only the columns that the model names, and counted | `DistinctModel` | as 48 |
| 50 | Which of 0.0 and -0.0 `min` and `max` keep follows the access | R | `aggregates.md:10`, Markus 2026-12-18 | SQLite runs in s4ql's order | exact for that order | as 48 |
| 51 | The last bits of a real `sum` or `avg` follow the access, or the direction drawn for a body | R | `aggregates.md:10`, `union.md:43`, `cte.md:49` | SQLite runs in s4ql's order | exact for that order | see the study of sums |
| 52 | So two runs of one statement over a streamed body can give another sum or sign, and an integer `sum` a value on one run and `integer overflow` on the next. Closed on 2026-12-25: such a body [reads forward](../todo/aggregates.md#read-forward-at-every-level-2026-12-25) | R | `cte.md:49` | The direction is read from the engine's event | exact for that direction | refuse the draw: read such a body forward |
| 53 | The clock: SQLite reads it once for each step, s4ql once for each statement | R | `date-functions.md:29`, spec | None needed: SQLite's clock stands still in the tests, and `FuzzSQL` moves the engine's alone | `FuzzSQL` | keep |

### Orders, messages, and times

| # | What differs | Cl. | Recorded | How the check excuses it, and how wide | Shown to hide nothing by | Verdict |
| --- | --- | --- | --- | --- | --- | --- |
| 54 | Rows without `order by` | O | spec | A sorted list, so a wrong number of equal rows is caught, with names and types (DT:108). The order by the drawn access is checked too (DT:2170), in the models also | planted bugs of order | keep |
| 55 | Rows that tie in `order by` | O | roadmap | Ranks: each group of ties as a multiset. Out of a model only a total order is compared | `TestPair_orderBy` | keep |
| 56 | Rows of `returning` | O | roadmap | In key order or its reverse, as the engine drew (DT:2334) | exact | keep |
| 57 | Rows of `distinct`, groups, and windows, by a key or a spool | O | `distinct.md:61`, `aggregates.md:223` | The model gives both directions, the event says which. `checkBody` never compares an order | the models | keep |
| 58 | A text with an error of a name and a later syntax error: s4ql gives the syntax error | M | `sql-front-end.md:23` | *cause*, `KnownGap` by the two messages, DT:1249 | hand tests | keep |
| 59 | `already exists` before a later syntax error in `create table` | M | stmt README | Exact: SQLite's error on an empty database, as the spec says | exact | keep |
| 60 | Another missing name in the error under a nested `or`; `misuse of window function`; the alias of a window in a subquery | M | `or.md:53`, `aggregates.md:225` | No excuse found, so the pair would fail on it (I) | **nothing** | match SQLite |
| 61 | Which of two errors a write gives, by the planner's order | M | `update-order.md:61`, the spec | Exact: the first failure in each order (DT:4861). Zero times in the default run | exact | keep |
| 62 | Limits of the parser: `WHERE deeper than SQLite's limit` for `Expression tree is too large` | M | `slice-02.md`, `slice-05.md` | Any refusal | tests of the pass | keep |
| 63 | Out of a model, any error of evaluation, `too big`, or refusal in place of rows | – | `joins.md:163` and `distinct.md:112` as open; bodies, windows, `or`, correlated: no entry found | *loose*, the widest of all: `judgeValues` VT:812, `unmodelled` JT:1451, `checkBody` BT:1100, `checkDistinct` DI:790, `checkWindow` WT:1325, `strayed` SIM:4937, `run.model` SIM:5044; groups `groups_test.go:111` | `TestPair_unmodelled` for the text alone, **nothing** for the rest (M: takes invented answers) | remove |
| 64 | The offset of an error | M | spec: not promised | Not compared by the pair; compared in the models of `union`, windows, and `returning` | hand tests | keep |
| 65 | Rows given before an error, by a sort or a stream | T | `distinct.md:59`, `select-list.md:48` | The models are exact | the models | keep |
| 66 | An error of evaluation beside a `too big`, or a refusal before the error of an earlier row; the count of changes after such an error | T | `or.md:51`, `writing.md:128`, `arithmetic.md:92` | *cause* | `TestPair_text` | keep |
| 67 | An error of the first row comes from `Query` in mattn's driver, from `Next` in s4ql's; an error of a name at `Prepare` or at the run | T | `driver.md:63` | Exact error, other step, DC `drivercheck_test.go:2739`, `:2832`. 9,235 pinned | exact error | keep |

Not counted, since they differ from mattn's driver and not from SQLite (DC, constants from line 1600): the rows affected of a text of several statements, trimmed spaces, names in double quotes, isolation levels, a statement while rows are open, and a nested begin. All are exact and pinned but one: `excusedQuotedSubquery` takes any error of the names of its class (DC:4470), recorded in `generated-workload.md:230`.

## Totals

| Class | Rows | Verdict | Rows |
| --- | --- | --- | --- |
| E, s4ql errors | 31 | keep, some with a corrected document or one more test | 53 |
| A, s4ql answers | 15 | narrow (2, 5, 14, 29, 37, 39, 45) | 7 |
| R, another value or state | 7 | match SQLite, or settle one rule for zero (48, 49, 50, 60) | 4 |
| O, order | 4 | refuse or stop the draw (52) | 1 |
| M, messages | 6 | left to the study of sums (51) | 1 |
| T, time | 3 |  |  |
| **In all** | **66** |  | **66** |

Row 63, the loose judges, is not counted here. Its verdict is to remove them.

What an excuse costs today (C, the pinned counts of `testdata/reached/TestDifferential.tsv`): almost all of it is E by exact rules, led by types (3,384), numbers of arguments (2,045), and arithmetic on other types (1,224). The rows that are *loose* are counted 44 and 4 times there, and the loose judges of bodies, `distinct`, and windows 0 times. `FuzzSQL` meets them, and it keeps no tally at all (DT:6889 passes nil).

Two of the loose places are met by generated profiles and leave no count (C): in the simulation, joins and conditions of the profile `time`, and correlated selects beyond the model, go to `judgeValues` and `unmodelled` (SIM:5044); and a grouped select whose `where` computes a value has its rows compared exactly, while any `too big` in their place passes (`groups_test.go:111`).

## The ten widest excuses

1. **Rows not compared where SQLite fails** (VT:812, BT:1100, DI:790, WT:1325). If SQLite gives `too big` or `integer overflow` for a select with two conditions, any rows pass; `checkBody` does not even ask for two conditions. *A user would see* missing or doubled rows, for the queries where the data are large.
2. **Any error of evaluation out of a model** (VT:848, JT:1451). A division by zero passes for a select if its text has a `/`, an overflow if it has any of `+-*/`, `sum`, or `abs`; for a write, always. *A user would see* a correct query fail with `division by zero`.
3. **Any refusal out of a model** (BT:1100, DI:790, WT:1325, SIM:4937, and for a join VT:812). *A user would see* a supported query refused, with advice that does not fit.
4. **Any `too big` out of a model** (VT:812, DI:790). It names no operator and no row, so nothing can be checked. *A user would see* an ordinary query fail for its length.
5. **A refusal by a part of its message** (VT:812): ` compared with `, ` for the column `, and six more. *A user would see* a comparison of equal types refused.
6. **An error of a select that is due, but not the first** (EX:641). *A user would see* the right kind of error at the wrong operator, or after the wrong rows.
7. **SQLite's `integer overflow` beside any `sum` in groups** (BT:1042, WT:1262). The model still judges the rows. *A user would see* a total that wrapped, but only if the model made the same mistake.
8. **SQLite's error of a join dropped without a count** (JT:1530). The model judges the rows here too. The harm is that a growing difference shows in no number.
9. **The sign of zero in every column** (DI:764). *A user would see* -0.0 for 0.0. The model catches it but where it shares the rule.
10. **A group near the limit** (SL:70), by an upper bound with a factor for each node of the terms. *A user would see* a group refused that fits.

## Recorded nowhere, or not checked

**In the tests and in no document that I found:**

- Excuses 1, 3, 4, and 5 above for bodies, windows, `or`, and correlated subqueries. `joins.md:163` and `distinct.md:112` record their parts as open. No entry for the others turned up in `cte.md`, `aggregates.md`, `or.md`, or `subqueries.md` (D).
- Excuse 8: a statement that SQLite fails and s4ql answers leaves no trace. The scratch run of row 38 passed with no excuse counted (M).
- Excuse 9 is recorded as a difference of two forms, but it holds for every zero in a compared row of a `distinct`, a body, or a compound.
- The simulation takes any refusal of a correlated subquery from the generators of other profiles (SIM:4937).

**In the documents and not checked by anything generated:**

- Row 36, the state after a `too big` in a transaction. Recorded as open in three places.
- Rows 34, 35, 39, and 60. Row 39 would *fail* the check if it were drawn, as would the open item at the end of `text-functions.md` ("a false failure that no generated run has met"). `FuzzSQL` can meet both.
- An error in a row that a subquery reads before its second match (`ci.md:49`), which access a subquery reads by (`generated-workload.md:229`), and that a misread default is noticed (`default-expressions.md:217`).
- Text under a lowered limit in the driver check and in `TestConn_differential` (`text-functions.md:204`).

**Documents that are out of date** (M): `writing.md:97` says that `returning coalesce(r, null)` gives 2.0, and s4ql refuses it. `expressions.md:122` calls its case "the one place where s4ql gives an answer and SQLite an error", but there are 14 rows of that class, and its example gave the same row on both sides here, with one row, a limit of 1,000, and two texts of 600 bytes. `cte.md:40` did not reproduce with three rows either; SQLite may need another plan for both.

## Class A and R in full

"Ran" means that a statement of the row was run for this note. "By the order" means that the difference follows from the spec's sentence that SQLite's plan is not part of the oracle and an outcome is judged as SQLite's for s4ql's order.

| Row | Is it really so? | Who decided |
| --- | --- | --- |
| 32 sort too long | Read in code: the check requires the rows | The lead, `slice-13.md:49`. **Not by the order**: SQLite fails in every order that sorts |
| 33 `returning` too long | Ran: s4ql gives the row, SQLite `too big` | The lead, 2026-11-25. **Not by the order** |
| 34, 35 added default, comments | Not run | Nobody named. Limits of SQLite's storage |
| 37 `and` | Ran a sibling (row 40) | By the order |
| 38 `or` with a subquery | Ran: rows against `too big` | By the order |
| 39 `k = 1 or k = abs(?)` | Ran: **s4ql writes the row**, SQLite writes nothing | By the order; the only A that changes data on a statement that SQLite refuses, beside 47 |
| 40, 41 constant parts | Ran 40: rows against `too big` | By the order |
| 42 `like` | Not run | By the order |
| 43 `randomblob` | Read in code | The lead, "from the spec" |
| 44 `distinct` with `limit` | Ran, over a table and over a body | The lead, 2026-12-24 |
| 45 groups with `limit` | Ran: did not reproduce | By the order |
| 46 running total | Ran one order: same answer | Markus, 2026-12-18 (forward order of the access) |
| 47 unique `update` | Ran: same answer with three rows, since SQLite seems to have chosen the same order | Markus, 2026-12-24 |
| 36 state after `too big` | Ran: after `update t set g = 9 returning s \|\| s` fails at row 2, SQLite holds 9 in rows 1 and 2, s4ql in none | **Open.** SQLite's is an unfinished statement; s4ql's is the atomic one |
| 48 zero of `union` | Ran | Nobody named. **Not by the order**: s4ql's own rule of the first row |
| 49, 50 zero by access | Ran 49 | 50: Markus, 2026-12-18. 49: nobody named |
| 51, 52 real sums | Not run, studied elsewhere | Markus, 2026-12-18, for the access; nobody named for the drawn direction |
| 53 the clock | Read | The spec |

So the rows that break "never a different answer" by the letter, with no decision of Markus behind them, are **48, 49, and 52**, and the A rows that the order does not explain are **32, 33, 34, and 35**, all at the length limit.

## Why the drift comes, and whether the oracle can be exact

| Cause | Rows | Can the oracle be exact? |
| --- | --- | --- |
| **s4ql's written order against SQLite's plan** | 17 to 20, 25, 26, 37 to 47, 49 to 51, 61 | **Yes, and it is, inside a model.** `JoinModel.NestedLoops` and its siblings force SQLite: each table a subquery with `limit -1`, left joins, guards in `case`, the drawn direction from the event. SQLite is asked for values only. `stmttest.Unserved` does the same with a unary `+`. The work left is the forms out of a model |
| **Exact types against affinity** | 1 to 3, 7, 10 | Yes, by rule. A refusal needs no SQLite. Exact today but for "one of the list" (2) |
| **Errors of evaluation where SQLite gives NULL or a real** | 14 to 18, 22, 23 | Yes: the operator's operands are read from SQLite, and the quirk is tested on them. Writes already require the first error. Selects can, with the model's access |
| **The length limit** | 24, 27 to 36, 38, 40, 41, 44 | Mostly. SQLite measures records that its plan makes and s4ql does not. The exact oracle is **SQLite without the limit** for the rows, plus s4ql's own measure for its errors. A few bytes stay open (28) |
| **Streaming against materialising** | 44, 45, 52, 65 | Yes, by the model with the event |
| **Drawn directions** | 48 to 52, 54 to 57 | Yes, by the event. A draw that decides a *value* (52) should not exist: it makes the statement itself give two answers |

**On testing getting harder.** Markus's worry holds in one respect. A model is needed for each new feature, and each pair of features that meet needs one that holds both. The loose judges are what stands where that was not done. A model that forces SQLite's order is still a check against SQLite. A second engine as an oracle would not help: none has STRICT tables, affinity, and SQLite's messages (I).

**In the order of value for the cost:**

1. **Rows without the limit.** In the four judges of excuse 1, where SQLite's error is `too big`, compare with `oracle.unlimited`, and where it is `integer overflow`, with the text whose `sum` and `abs` are guarded, or fail. Closes 1, and the false failures of row 39 for texts.
2. **Fail out of a model.** First turn each branch of the loose judges into a failure and run the checks at the nightly's size and the corpus of `FuzzSQL`. The branches that nothing reaches are deleted. `limit-order.md` step 4 did exactly this for the excuses of `limit`, and removed several. The rest become named forms, each with a model or a refusal.
3. **Count every tolerance,** also in the models' compare with the text (excuses 7 to 9), and give `FuzzSQL` a tally.
4. **Draw a lowered limit in `TestConn_differential`,** with a savepoint around each write in SQLite, so that its state is s4ql's after a failure (row 36).
5. **Settle zero.** One rule for rows 48 to 50. Storing already turns -0.0 into 0.0 (C, `addcolumn_test.go`, `judgeAdd`), so giving 0.0 wherever values are compared for equality (`distinct`, `group by`, `union`) would make the sign follow no order, but it is then not always SQLite's. Matching SQLite's `union` alone removes 48.

## A standing guard

**What exists (C).**

- The counts of `excused: ` are pinned exactly in `testdata/reached/*.tsv` for `TestDifferential`, `TestConn_differential`, and the driver check. A change that excuses more must change the file. It does not say why, and `S4QL_RECOUNT=1` writes the file again.
- `.kinds` files with floors, so that a kind cannot stop happening.
- `TestPair_*` tests that pin some rules by hand, and planted bugs (`internal/engine/bugs.go`).
- `internal/simlint/skiplint` forbids `t.Skip` other than under `-short`, so no check turns itself off. I found no skip that breaks it.
- Nothing ties an excuse to a documented difference, and an excuse that returns early without `y.excused` is invisible.

**The proposal.**

```go
// Difference is a place where s4ql does not give SQLite's answer.
type Difference struct {
	ID       string // "or-side-order"
	Class    Class  // Errors, Answers, Rows, Order, Message, Time
	Decided  string // "Markus 2026-12-24", or the file and heading
	Setup    []string
	Example  string // the smallest statement
	Args     []any
	S4QL     string // what each gives, as the answers are written
	SQLite   string
	Limit    int
}
```

One list, `stmttest.Differences`, and these tests:

1. **An excuse cites an entry.** `tally.excused` takes a `*Difference` and not a string, so an excuse without an entry does not compile. An analyzer beside `skiplint` reports a judge that returns "no failure" after an error on one side without a call of it.
2. **An entry is real.** One test runs each example on both sides and requires the two answers. It would have caught the stale documents above, and it fails when a new SQLite closes a difference.
3. **An entry is narrow.** For each entry, a few invented answers that its excuse must refuse: another row, a doubled row, another error, another operator. This is the check that shows excuses 1 to 5 to be loose.
4. **Class A and R need a name.** The test fails if `Decided` is empty for either, so a builder cannot add one without a decision.
5. **The documents follow.** "Known differences" in `docs/todo/` are generated from the list, or link to it by ID.

An entry can still be wrong in its reach: test 3 bounds that by examples, not by proof.

## What the branches in flight add

Read with `git diff main...<branch>` on 2026-12-25; not counted above.

| Branch | Adds |
| --- | --- |
| `foreign-keys` | **R and A, by a fault of SQLite.** The pinned version miscounts broken keys for some updates of a table that references itself: it refuses `update t set b = a`, which breaks nothing, and takes one that leaves a row without its parent. s4ql follows the rule. `stmttest.CountedRight` rewrites the statement, and a test fails when the pin moves to 3.55.0. Also A: `drop table` over more than 1,000 levels of `cascade`; A or E by the order of the actions near 1,000 levels; R: `changes()` after `drop table`. E: a parent must exist and be unique, checked by `excusedKey` against a rule. This is the model of a well-recorded excuse |
| `body-joins` | E as rows 19 and 20. Two forms of A: `abs` through a constant, as row 39, and a false condition beside a `union all` |
| `refusals` | E. `insert or replace` advice counts and returns no row where SQLite does. `select +c` has another declared type |
| `params` | E: `?0`, `?01`, and `$2` where it is not the second. SQLite's own errors of parameters are not reproduced (M) |
| `insert-select` | T: the error of the select where SQLite gives that of a row before it. No entry in its documents was found yet |
| `schema-read` | O: `select name from sqlite_master` comes by name and not in the order of creation. E and M: a column that a subquery could take from another table, and a reserved name, are refused with s4ql's message |
| `unique-order` | E, narrower than row 4: some orders that cannot tie are still refused, such as `where a = 1 order by b limit 2` with `unique (a, b)` |
| `cold-open`, `json` | None found. `json` has a parser and no SQL yet |

## What was not done

No search ran, and no nightly log was read, so how often the loose judges excuse something at the nightly's size is unknown. The generators' own filters were read by their comments only, so forms that a generator quietly avoids may be missing. The simulation's judge and the driver check were read for their excuses, not line by line. The tests of the core and of the binding compare with SQLite or with a model of the core, and no tolerance of an answer turned up there in a search for the words.
