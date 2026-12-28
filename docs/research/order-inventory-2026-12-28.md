# Where a value depends on an order that the statement does not state: an inventory

Written on 2026-12-28 by a research agent, from `main` at 50635035. It answers Markus's question of that day: "Do we have other cases like this right now that we should change?" The rule it applies is in [oracle.md](../todo/oracle.md), lines 86 and 87. In order of preference:

1. an order written in the query, where the syntax has a place for one;
2. an answer that holds for every order;
3. a refusal.

What other engines do is in [order-dependent-values-2026-12-28.md](order-dependent-values-2026-12-28.md).

This is a reading of the code and the documents. **Nothing was built, run, or compared with SQLite.** Each statement is marked **[C]** read in the code, **[D]** read in a document, or **[I]** inferred. Code paths are relative to `internal/engine/` unless they say otherwise. Line numbers are those of 50635035. What stands without a mark in the last four columns, the proposals and their effects, is [I]. Planted bugs and rules are named there from their descriptions, not from a trial of removing them.

## The answer in short

- **Yes.** The largest cases are the sums of reals, the integer sums that overflow in one order, and the sign of a zero in `distinct`, `group by`, `union`, `min`, and `max`. Smaller ones are the row that stands for a group beside a window function, the order in which an `on conflict` takes the rows of a `union`, updates of a unique column, and cascades.
- **`order by` inside an aggregate call is parsed today and then refused.** The parser reads it (`internal/sql/parser/expr.go:426`) [C], and the statement pass refuses it as `ORDER BY clause` (`internal/sql/stmt/vocabulary.go:195`, `internal/sql/stmt/refusals.go:438`; `docs/dialect.md:644`) [C, D]. The plan and the engine have no place for it [C].
- **It helps `sum` and `avg` only.** Inside `min` and `max` it had no effect in SQLite (`order-dependent-values-2026-12-28.md:49`, measured there) [D]. So no written order decides which zero they show.
- **The two zeros are the only equal values that can be told apart** (`docs/todo/union.md:12`; `distinct.go:680`) [D, C]. A refusal for them by the text would be broad, since a plain `real` column can hold `-0.0`. See [the disagreements](#where-the-code-and-the-documents-disagree).

## The table

### Aggregates

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| A1 | `sum` and `avg` of reals, plain, grouped, in `having`, in `order by`, in a scalar subquery: `select sum(price) from t` | Follows the order of the access, forward: `sum.add` (`sum.go:23`) with SQLite's correction [C]; `docs/roadmap.md:111` [D]. The checks accept the answer of any path (`ordersOtherwise`, `body_test.go:1552`) [C]. | Last bits; far more where values cancel. Also whether the result is finite: `1e308, 1e308, -1e308` (`order-dependent-values-2026-12-28.md:214`, marked there as inferred) [D]. | **Yes, inside the call: `sum(price order by id)`.** Parsed, not supported. Required: total by the test of `limit` (`docs/todo/oracle.md:87`) [D]. See [the notes](#notes-on-order-by-inside-an-aggregate). | Not needed. | Every `sum` or `avg` of a real without an `order by` in the call is refused, by the text and the schema. | Register entry `sum-of-reals`; the excuse "a sum that SQLite gives on another path"; `ordersOtherwise`; the part of `oneOrder` that refuses real sums over a join of a `union all` (`joinedbody.go:245`). |
| A2 | `sum` of integers: `select sum(n) from t` | Follows the order of the access [C], but over a join with a `union all` it fails where any order overflows (`sum.addInAnyOrder`, `sum.go:58`; `anyOrder` in `operator.go:676`) [C]. | Overflow or a value. The value itself is the same in every order. | Yes, the same as A1, but not needed. | **Independent answer exists and is built:** `addInAnyOrder` everywhere. SQLite gives the value or the error in some order. | No statement is refused. A sum whose positive or negative values alone leave 64 bits fails, also where the total fits. | Register entry `running-total`; planted bug `sumsOneOrder` in its present form; `SumsJoined`; the flag `anyOrder`. |
| A3 | `avg` of integers: `select avg(n) from t` | Adds exactly until an overflow, then as reals with a correction; no error (`sum.go:46`) [C]. | Last bits, only after an overflow. `docs/todo/union.md:85` has an example with 18 million values, worked out by hand [D]. | Yes, as A1. | Without an overflow in any order the sum is exact, so the answer is independent. With one: an error by the data, or an `order by` required for all integer averages. SQLite gives no error here, but an error is allowed. | By the data: averages of values near the limits of 64 bits fail. By the text: every integer `avg` would need an order, for a rare case. | The open item at `docs/todo/union.md:85`. |
| A4 | `sum` or `avg` of integers and reals mixed: `select sum(case when a then 1 else 1.5 end) from t` | **Unguarded.** Runs: only `TypeMixed` is refused, not `TypeNumber` (`results.go:1122`) [C]. A real after an integer overflow clears the error (`sum.go:30`) [C]. | Last bits, and overflow or not [I]. | Yes, as A1. | A refusal by the text also fits: `min` and `max` refuse the same type (`results.go:1137`) [C]. | The form needs an order, or is refused. | The rule that forgets an overflow, if the form is refused. |
| A5 | `min` and `max` of a real: `select max(r) from t` | Keeps the first of equal values, forward (`operator.go:735`) [C]. | Sign of a zero, only where the result is zero and both signs are there. | **No.** The syntax exists and SQLite ignores it (`order-dependent-values-2026-12-28.md:49`) [D]. | No single answer that SQLite always can give: a group of `-0.0` alone gives `-0.0` (same note, line 172) [D]. **By the data:** an error where the result is a zero and both signs were met. **By the text:** hits every `min` or `max` of a real column. `r + 0.0` is never `-0.0` (`body.go:353`) [C], and is the rewrite. | By the data: rare errors at run time. By the text: `max(price)` is refused. | Register entry `zero-of-extremum`; planted bug `maxLastReal`; part of `otherZero`. |
| A6 | `count(*)`, `count(x)`, `count(distinct x)`; `min` and `max` of an integer, a text, or a blob | Independent (`docs/roadmap.md:329` for `count(distinct)`) [D]; equal values are the same [I]. | None in the value. An error of the argument: see E1. | Not needed. | Determined. | Nothing. | Nothing. |

### Grouping, `distinct`, and `union`

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| G1 | `group by` a real: `select r, count(*) from t group by r` | Shows the first row's zero, or beside a `min` or `max` that of the row of the extremum (`operator.go:745`) [C]. The rows of a group are read forward, by Markus on 2026-12-18 [D]. Refused where SQLite's choice is unsure (`oneExtremum`, `body.go:1315`) [C]. | Sign of a zero. | No. An `order by` of the statement sorts groups, not the rows in one. | As A5: an error by the data where one group holds both signs, or a refusal by the text of every `group by` of a real that can be `-0.0`. | As A5. If by the data, the forms that `oneExtremum` refuses today could run. | `oneExtremum` and the comparisons of text and of left joins that serve it (`body.go:1505` on), where nothing else reads them; `ExtremeCallRefusals`; planted bugs `groupColumnFirst`, `groupNoWinner`, `groupZerosTaken`, `groupReverseRows`, `differenceSigned`, `differenceUnsigned`; the known difference at `docs/todo/sqlite-pin.md:94`. |
| G2 | `select distinct r from t` | Shows the first row read (`distinct.go`; `docs/roadmap.md:76`) [C, D]. | Sign of a zero. | No. The statement's `order by` sees the two zeros as equal. | As G1. A `distinct` that streams under a `limit` can meet the second zero after it gave the first, so an error by the data can come after rows, or needs all rows first (`order-dependent-values-2026-12-28.md:212`) [D]. | As G1. | Register entry `zero-of-distinct`; planted bug `distinctShowsLast`; the excuse "a zero of the sign that SQLite gives on another path". |
| G3 | `union` of reals: `select 0.0 union select -0.0` | Shows the last arm's row, and in an arm the first (`distinct.go:679`), by Markus on 2026-12-25 (`docs/todo/union.md:12`) [C, D]. | Sign of a zero. | No. Between arms the order of the text could count as stated, but within one arm nothing states it. | As G1. | As G1. | The number of the arm in the spool; planted bugs `unionFirstArm`, `unionArmDrawn`, `armsUnsorted`. |
| G4 | A computed column of a body beside a window function and a `group by`: `with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, count(*) over () from x group by c` | Computes the column from the row that stands for the group. With an index SQLite takes another row and fails where s4ql answers (`docs/todo/answers.md:31`, `:32`; `docs/roadmap.md:84`) [D]. | Error or an answer. | No. | Independent answer: compute it for every row of the group and fail if any fails [I]. That can fail where SQLite answers, which is allowed. Or refuse the form by the text. | More errors, only where some row's column fails. | The rows at `answers.md:31` and `:32`; planted bugs `carriedGroupFirst`, `carriedGroupWritten`; `carriedGroupEvery` would become the rule. |

### Bodies, joins, and windows

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| B1 | An aggregate, a `distinct`, or a `group by` over a body with `order by` and `limit`: `select sum(r) from (select r from t order by k limit 9)` | Follows the order in which SQLite would give the body's rows: `bodyorder.go`, 952 lines, whose job is this (`groupsOf` 165, `readsBackward` 345, `looped` 852). Refused where that is unsure (`uncertain`, 281) [C]. `docs/todo/aggregates.md:302-363` [D]. | Bits, overflow, sign of a zero, through A1 to A5 and G1 to G3. | The body's `order by` with `limit` decides which rows there are. It does not count as the order of the sum (`docs/todo/oracle.md:87`) [D]. | Follows from A1 to G3. No rule of its own is needed: once no reader shows the order, the order of a body matters to nothing but errors (E1). | The refusal `GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain` goes. | Most of `bodyorder.go`; `distinct` by arrival (`distinct.go:524`); `GroupsUnsureRefusals`; planted bugs `bodyGroupsAscend`, `bodyDistinctSorted`, `groupsKnowNothing`, `groupsKnowWhere`, `groupsRowConstant`, `groupsReadForward`, `groupsExistsLast`, `groupsTakeArm`, `groupsTurnWindow`, `groupsLoseBody`. |
| B2 | A reader over a body with a `row_number()`: `select sum(r) from (select r, row_number() over (order by k) as n from t)` | The body gives its rows in the order of its first window, as SQLite does (`window.go:357`) [C]. | As B1. | As B1. | As B1. | Nothing beyond A1 to G3. | The part `within` of `windowRows`; planted bug `windowBodyScanned`. |
| B3 | A reader over a compound that mixes `union` and `union all`: `select sum(r) from (select r from a union select r from b union all select r from c)` | Sorted by every column, as SQLite merges the arms (`sortsArms`, `compound.go:53`) [C]. | As B1. | As B1. | As B1. | Nothing beyond A1 to G3. | `sortsArms`; planted bugs `unionAllLast`, `armsUnsorted`. |
| B4 | A join with a `union all` as a later item | `oneOrder` refuses what shows the order: a `row_number` or `limit` whose ties can differ in a zero, `distinct`, `group by`, `min`, `max`, `union`, and real sums (`joinedbody.go:245-330`; `docs/todo/oracle.md:62`) [C, D]. | Sign of a zero, bits, overflow. | For the sums, as A1. For the ties of a `limit` or a window, none: `order by` cannot separate the two zeros. | Aggregates, `distinct`, and `union`: as their own rows. Ties: keep the refusal, by the text and the schema. | Some forms refused today run, if the zeros are judged by the data. | Most of `oneOrder`; `UnionJoinRefusals`, `ZeroKeyRefusals`, `SplitSums`; register entry `joined-total`; planted bugs `unionsJoined`, `unionsJoinedUnsigned`, `distinctOrders`. |
| B5 | Which table of a join drives: `select sum(x.r) from x join y on y.k = x.y` | The order of the text, and a left join is never made an inner one (`docs/roadmap.md:61-62`) [D]. SQLite may choose otherwise. | As A1 to G3. | `order by` in the call must name keys of both tables. | Follows from A1 to G3. | Nothing beyond A1 to G3. | For values, the need to force SQLite's joins in the checks (`keepLeft`, `body_test.go:1152`) [I]. |
| B6 | `count(*) over ()` | Independent [D: `docs/dialect.md:778`]. | None. | Not needed. | Determined. | Nothing. | Nothing. |
| B7 | `row_number() over (partition by a order by b)` | Refused unless the window's order is total (`orderWindows`, `window.go:205`) [C]. | Which row has which number. | **Yes, and already required.** | Determined. | Nothing. | Nothing. |

### `limit` and order of the result

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| L1 | `select k from t order by a limit 5` | Refused unless the order is total. A column that the `where` pins by `=` counts, and so do rows that tie and show the same (`total.go:13-35`, `pins.go`) [C]. | Which rows. | **Yes, and already required.** | Determined. | Nothing. | Nothing. |
| L2 | Tied rows that show the same, where one of them fails: `select 1 from t where 10 / a > 1 limit 1` | Accepted. Reads forward, so it fails on every run or on none (`docs/todo/key-lookups.md:31`) [D]. | Error or an answer. | Yes, a total `order by`; the rule that ties may show the same waives it. | Or fail wherever any row fails, which reads the whole table and defeats the `limit`. | If the waiver is narrowed to conditions that cannot fail, such statements need an `order by` again. Even a total order does not fix which rows SQLite tests [I]. | Nothing. |
| L3 | A `select` without `order by`, or with ties | The direction is drawn (`engine.go:172`) [C]; `docs/spec.md:26` [D]. | Order of the rows only. | Yes, and the caller may leave it out. Agreed in the spec. | Not a case: no value differs. | Nothing. | Nothing. |

### Writes

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| W1 | `insert into t select ... on conflict do nothing` or `do update`, whose rows can meet | Refused unless the `order by` of the `select` decides between rows that meet (`build.decides`, `insertselect.go:318`) [C]. | Which row is stored. | **Yes, in the `select`, and already required.** | Determined. | Nothing. | Nothing. |
| W2 | The same over a `union` without `order by`: `insert into t select a, b from x union select a, b from y on conflict do nothing` | **Follows SQLite:** the rows go in ascending by every column, as SQLite merges the arms (`orderCompound` with `merged`, `compound.go:126`; `docs/roadmap.md:182`) [C, D]. | Which row is stored. | **Yes, the `order by` of the compound.** Supported today. | Not needed. | These statements need an `order by` that decides between rows that meet. | `merged`; planted bugs `mergedDrawn`, `mergedDescends`; part of `MeetRefusal`. |
| W3 | The same over a `union all`: the arms go in in the order of the text (`docs/roadmap.md:182`) [D] | Follows SQLite. | Which row is stored. | Yes, as W2. | Whether the order of the arms counts as stated is a choice: the text shows it, but SQL does not promise it. | If it does not count, an `order by` that tells the arms apart. | Planted bug `meetsArmsSame`, perhaps. |
| W4 | `insert into t values (1, 'a'), (1, 'b') on conflict do nothing` | The order of the text (`docs/roadmap.md:173-177`) [D]. | Which row is stored. | The list itself is written in an order. | Determined. | Nothing. | Nothing. |
| W5 | `update t set n = n + 1` with `n` unique | Checks row by row in the order of the access: `changeOrder` (`operator.go:2499`, `:2045`) [C]. Agreed by Markus on 2026-12-24 (`docs/roadmap.md:172`) and written in the spec (`docs/spec.md:22`) [D]. | Error or the new rows. | **No.** `update` has no `order by` in s4ql. | **By the data:** fail where a new value equals an old value of another row that the statement changes, since some order then fails [I]. Or judge at the end of the statement; SQLite can fail in every order there (a swap), so that leaves "SQLite's answer or an error". A refusal by the text would hit every `update` that sets a unique column. | By the data: `set n = n + 1` over neighbouring values always fails, where it succeeds today in one order. **Reverses an agreement and touches the spec.** | Register entry `unique-by-access`; planted bug `uniqueKeyOrder`; the order in which such an update runs. |
| W6 | `on update cascade` through several keys | The keys come in SQLite's order, "and here the rows can depend on it" (`docs/roadmap.md:107`; `docs/todo/schema.md:298`) [D]. Two keys that give one column two values are refused where they are declared (`foreignkey.go:556`) [C]. | Stored rows, and success or failure. | No. | No independent answer found by reading. A refusal by the schema would cover keys that share a column, which includes the common composite key with a tenant [I]. By the data it needs both orders compared. | Unclear; needs its own study. | The order of the keys in the cache and the commit object, if nothing else needs it. |
| W7 | Actions of `on delete` | No row that is left depends on the order. Only the error `triggers nested too deep` can (`docs/roadmap.md:106`) [D]. | Which error, or an error at the limit of the depth. | No. | Determined but for that limit. | Nothing. | Nothing. |
| W8 | A `real` unique key: `insert into t select r, k from s on conflict do nothing`, with both zeros in `s` | Meets as W1; the zero that a `union` gives of two rows of one arm can be the other one (`docs/todo/insert-select.md:72`) [D]. | Sign of a stored zero. | Yes for W1. No for the `union`. | As G3. | As G3. | Planted bug `meetsZeroSame` stays with W1. |
| W9 | `returning` of several rows | The direction is drawn (`returning.go:459`) [C]; `docs/roadmap.md:109` [D]. | Order of the rows only. | No. | Not a case. | Nothing. | Nothing. |

### Subqueries and errors

| # | Form and example | Today | What shows the order | Place for an order | No place: independent answer or refusal | What changes for a caller | What becomes unnecessary |
| --- | --- | --- | --- | --- | --- | --- | --- |
| E1 | Which of several failing rows gives the error, and the rows before it: `select abs(v) from t` | Left open: two runs can differ in the error, "but not in whether there is one" (`docs/roadmap.md:75`) [D]. Register entries `which-write-error` and `rows-before-error` [C]. | Which error. | An `order by` does not fix it, since a sort computes in the order read. | Not covered by the decision, which speaks of values. Leaving it open is consistent. | Nothing. | Nothing. |
| E2 | Which error an `update` gives: `update t set a = abs(v) where b > 0` | **Follows SQLite:** a run that fails is replayed in SQLite's order to find its first error (`changeOrder`, `operator.go:2499`; `docs/todo/update-order.md`; `README.md:434`) [C, D]. | Which error. The statement fails either way. | No. | Any of the errors is true. Treat it as E1. | A failing `update` can give another of its errors. | The replay, and `changeOrder` unless W5 keeps it. |
| E3 | `exists` with a condition that can fail: `select 1 from u where exists (select 1 from t where 10 / a > 1)` | Reads forward and stops at the first row that passes, so a failing row counts only before it (`docs/roadmap.md:122`) [D]. **Unguarded against SQLite's other plans** [I]. | Error or an answer. | An `order by` can be written, but nothing says that SQLite tests rows in that order. | Fail wherever any row fails: reads all rows and loses the early stop. Refusing by the text hits every `exists` with a condition that can fail. | Slower `exists`, or refusals. Accepting it as a plan's answer changes nothing. | Nothing. |
| E4 | A subquery used as one value with several rows | Fails at the second row (`errors.go:347`; `docs/todo/subquery-rows.md:3`) [C, D]. | None in the value. | `order by` with `limit 1`, already required to be total. | Determined, but which error comes first can differ. | Nothing. | Nothing. |
| E5 | `x in (select ...)` | A set, so no order in the value [I]; read forward (`docs/roadmap.md:168`) [D]. | Only errors, as E1. | Not needed. | Determined. | Nothing. | Nothing. |

## Notes on `order by` inside an aggregate

All [I], unless marked.

- **Ordering by the argument alone always decides a real sum.** Rows that tie in `sum(price order by price)` add the same value. The two zeros tie too, and add the same, since a sum is never `-0.0` (`signed` in `body.go:353` treats it so) [C]. The test of `limit` as it is would refuse this, since it does not take a real that is ordered for the same in tied rows (planted bug `tiedReal`) [C]. Accepting it gives a place to write the order also over a body that shows no key, such as a `union all`. It does not hold for A4, where `1` and `1.0` tie and add differently.
- **Within a group, the terms of `group by` are constant,** so they can count as pinned.
- **Over a join** the order needs a key of every table, unless it is the argument.
- **`having` and `order by` of the statement** that repeat the aggregate must repeat its order too, or name its alias. Two calls that differ only in their order are two aggregates.
- **To verify before building** (`docs/todo/oracle.md:87`) [D]: that SQLite 3.55 adds in the written order under every plan, beside `distinct`, and with an index.

## Rules that could go

If A1 to G4 and W2 move, these exist only to follow SQLite's order [I]. Whether each has another reader needs a check by the compiler, which this reading did not do.

- Most of `bodyorder.go`. `rewritten` and the lookups of columns may be used elsewhere.
- `distinct` by arrival, the order of a body with a window, `sortsArms`, and `merged` in `orderCompound`.
- The number of the arm in a `union`, `oneExtremum`, and most of `oneOrder`.
- The replay of a failed `update` (E2), which is a separate choice.
- In the checks: `otherZero`, `ordersOtherwise`, and most of the use of `pathAnswers`; the register entries `running-total`, `zero-of-distinct`, `zero-of-extremum`, `sum-of-reals`, and `joined-total`.

Reading forward (`settles`, `engine.go:327`) would then serve only L2, E1, and E3: whether and with what a statement fails.

The sentence of the spec on the order in which rows are visited (`docs/spec.md:16`) no longer fits, and `docs/spec.md:22` changes only if W5 does. Both need Markus's wording.

## Where the code and the documents disagree

- **Can a column hold `-0.0`?** `order-dependent-values-2026-12-28.md:212` says no, so that only computed reals are concerned. The code says yes (`body.go:369`, `distinct.go:459`) [C], and so does `docs/todo/sqlite-pin.md:44` and `:71` [D]. The note is out of date on this. A refusal by the text would therefore hit plain `real` columns.
- **Can a sum mix integers and reals?** `docs/todo/aggregates.md:81` says that the argument has one type, so that an overflow is never cleared. `sum.go:11` says that a `case` or a function can mix them, and `results.go:1124` lets `TypeNumber` through [C]. The code is right about itself, so A4 is open.
- **What may a real sum differ in?** `docs/todo/oracle.md:31` and the register entry `sum-of-reals` still say that nothing is refused (2026-12-25). `docs/todo/oracle.md:87` replaces that [D].

## Not settled by reading

- What SQLite 3.55 does with `order by` in `sum` and `avg` under each plan.
- Whether A4 gives another outcome than SQLite's in practice, and whether G4's "any row fails" is wanted.
- Whether W5's rule by the data is exact where several unique columns move at once.
- An answer for W6.
- How often one group holds both zeros in real data.

## Looked for and not found

| Case | Why it does not exist |
| --- | --- |
| `group_concat`, `string_agg` | Refused (`docs/dialect.md:632-638`) [D]. They would need A1's `order by`. |
| `total`, `sum(distinct x)`, `avg(distinct x)` | Refused (same place) [D]. Over reals they fall under A1. |
| JSON whose content depends on the order of rows | Only `->` and `->>` run. Functions that build JSON are refused (`docs/todo/json.md:3`) [D]. |
| Texts that are equal and look different | Only the binary collation; two zeros are the only such values [D: `docs/todo/union.md:12`]. |
| `1` and `1.0` taken for equal in `distinct`, `group by`, `min`, `max` | `min` and `max` refuse the mix (`results.go:1137`) [C]. For the others the refusal is from the rule of exact types [I]. |
| A bare column beside an aggregate | Refused (`docs/dialect.md:639`) [D]. |
| `rank`, `lag`, `first_value`, running sums, frames | Refused (`docs/dialect.md:792-812`) [D]. |
| `offset`, `except`, `intersect` | Refused (`docs/dialect.md:706`, `:760-761`) [D]. |
| `update` or `delete` with `limit` | Not supported [I]. |
| Foreign keys checked row by row | Judged when the statement ends (`docs/spec.md:22`) [D]. |
| Rows of `insert ... select` that meet without `on conflict` | The statement fails with the same error either way (`docs/todo/insert-select.md:40`) [D]. |
