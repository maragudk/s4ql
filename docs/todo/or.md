# `or`

`or` between conditions, and parentheses around them, in `where`, `on`, and `having`. The [roadmap](../roadmap.md#order-of-rows-and-expressions) has the rule: what an `or` computes, when, and in which order. The [engine's README](../../internal/engine/README.md#or) says how it runs, and the [statement pass](../../internal/sql/stmt/README.md#or-and-parentheses) lists what is refused and what to write instead. The [research](../research/or-2026-12-22.md) has SQLite's behaviour, the published bugs of other engines, and the design of a union of index reads.

## Decided with Markus

On 2026-12-22 Markus was asked whether three refused forms that applications use often should run or be refused with their rewrite, and said: "Build: or and distinct, refuse ignore/replace". Across different columns, `or` has no supported equivalent.

## Decided by the lead

On 2026-12-22, from the research:

- **An `or` is a filter.** The conditions that `and` joins at the top choose the access as before. Nothing inside an `or` serves an access or the lookup of a join, so no rule about the order of rows changes.
- **No union of index reads.** A statement whose only conditions stand in an `or` reads the whole table.
- **`not` stays refused.** Every form has a rewrite, and under `not` a condition would have to tell false from NULL, which it need not do today.

## Step 1

Built on 2026-12-23. The step departs from the research in three places:

- **Constants and subqueries inside an `or` wait for a row.** The research computed them before the rows, as outside an `or`. Then `k > 0 or hex(?) = ''` would fail for a long text where every row has a true first side, and a caller could not use one side to guard the next. Computed at the first row that reaches them, they follow SQLite, which also computes them there. SQLite computes a concatenation of literals and arguments alone when the statement starts, so the engine does too.
- **`do update` takes no `or`.** The refusal names the rewrite, for each row of the `insert`: an `insert` of that row with `do nothing`, and an `update` of the row of that key, with the condition and the values for `excluded`, if no row was inserted, all in one transaction. Parentheses around conditions that `and` joins do work there.
- **`statement.ors` is new.** The research found that `full_scan` with `statement.rows_read` tells the truth, and it does. It does not tell which scans have an `or` as their cause. The count of the `or`s does, and so finds the statements that a union would help. `statement.access` keeps its values. `statement.subqueries.access` says `skipped` for a subquery that no row reached. Nothing records which side was true: that is work on each row, and answers no question of an operator.

Four more decisions:

- **A nested `or` is flattened.** `(a or b) or c` is one `or` of three sides, since the sides run in the same order either way.
- **100 parentheses** may be open at once, counted with those of expressions, as before. SQLite has no such limit.
- **The advice of a join** depends on its sides. If each side would find the rows of the inner table on its own, the refusal advises one join for each side. Otherwise it asks for a key or an index as for any join. `TestEngine_orAdvice` follows the advice.
- **Every `not` has a rewrite of its own.** The refusal depends on what the `not` negates and where it stands. `TestEngine_orRewrites` runs each rewrite and compares it with SQLite's answer to the refused form, and `TestEngine_orRewritesOutside` does so where the application computes a part.

### Generated checks and planted bugs

The profile `or` of the generator writes `or` in selects of one table, in groups with `having`, in joins, in updates and deletes, and in refused forms, whose advice the next call follows. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` run it. The [generator's README](../../internal/sql/stmt/stmttest/README.md#or) has the details.

- **The oracle** is the model of joins, which now holds a select of one table too. It writes each `or` as a `case`, so SQLite tests the sides in the engine's order, and it raises the errors that only s4ql has where a row reaches them. A write is judged by the select of its keys and of the values that it computes.
- **Ten planted bugs** cover the access, the binding of `and`, the order of the sides, their errors, NULL, a false constant, and joins. The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them, and [its results](../../internal/engine/README.md#results) say how many of 1,000 seeds find each.
- **A search outside the tree** compared 316,800 statements with SQLite 3.54.1. It found faults that this step fixed. At the end seven statements differ: six are the `or` between values in the `on` of a left join, below, and one is an `exists` whose rows SQLite reads by an index that the engine does not choose.

## Known differences from SQLite

In these statements, `?` is a text long enough that `hex(?)` or `? || ?` passes the length limit. Where neither side fails, the rows are the same.

- **The order of the sides.** SQLite tests a side with a subquery last, or first where the side serves an index, whatever the text says. The engine tests it at its place. In `select k from t where (select count(*) from u) > 0 or hex(b) || ? || ? = 'x'`, the true first side guards the second in the engine, and SQLite fails with `string or blob too big`. Elsewhere the engine can be the one that fails.
- **Equalities of one column.** SQLite reads `k = 1 or k = abs(?)` as `k in (1, abs(?))` and computes both values before it reads a row. The engine computes the second where a row fails the first. In a table with the row of key 1 alone, `update t set s = 'x' where k = 1 or k = abs(?)` with the smallest integer fails with `integer overflow` in SQLite and changes the row in the engine.
- **An `or` between values with a subquery** is tested once before the rows. `select k from t where 1 = 2 or (select count(*) from u) = 9 or 1 + 9223372036854775807 = 1` fails also on an empty table, and where an earlier condition lets no row through. SQLite tests it on each row that reaches it.
- **An `or` between values in the `on` of a left join** fails also where no pair reaches it. In `select a.k, b.k from a left join b on b.g = 2 and (1 = 2 or hex(?) = 'x')` where no `b.g` is 2, the engine fails, and SQLite gives each row of `a` with NULL. A constant there without an `or` has the same difference.
- **A long concatenation in the `on` of a left join whose `where` rejects the row of NULLs.** SQLite then runs an inner join and computes the text before any row, and the engine where a pair reaches it. In `select t.k, u.k from t left join u on u.k = t.k and (t.k > 0 or u.s = ? || ?) where u.k > 0`, SQLite fails and the engine gives the rows.
- **A long concatenation inside a larger expression.** SQLite computes the part without a column before any row, and the engine only where a row reaches it. `select k from t where n >= 0 or s || (? || ?) = 'x'` gives the rows, where SQLite fails. So does a side of `having` that no group reaches: `select n from t group by n having n >= 0 or ? || ? = 'x'`. The same holds for one in a `case` without a column, such as `case when 1 = 1 then ? || ? end`.
- **A long concatenation in an `in` list of three constants or more.** SQLite fills such a list when a row reaches it, and the engine computes the text before any row: `select k from t where n >= 0 or s in ('x', 'y', ? || ?)` fails, and gives the rows in SQLite.
- **An evaluation error beside a long text without a column.** It comes before any row if the text could be too long, and the engine reckons that roughly: a division by zero counts as 30 bytes, although it is NULL in SQLite and makes the whole text NULL, and so does a text of fewer than 30 bytes that is not valid UTF-8. With 0 and two texts that are too long together, `select k from t where n >= 0 or s = cast(1 / ? as text) || ? || ?` fails, and gives the rows in SQLite. Where the text is too long as well, the error is the evaluation error, and SQLite's is `string or blob too big`.
- **A test for NULL of a `not null` column in an `update` or a `delete`.** SQLite decides it while it plans and may drop what stands beside it. In `update t set a = 10 where k = 1 or hex(s || ?) = 'x' and n is null`, with `n` declared `not null`, the engine fails at the first row past `k = 1`, and SQLite changes that one row.
- **The name in an error.** `select k from t where nosuch is null or (nosuch2 is null or a = 1)` names `nosuch2` in the engine and `nosuch` in SQLite. Both columns are missing.

A division by zero, an integer overflow, and a subquery of two rows are errors of s4ql's own inside an `or` as outside it, and come only where a row reaches them.

## Next and open

- **Open.** A union of index reads, one for each side, as for `a = 1 or b = 2` with an index on each column. It needs a rule for the order of the rows and for a row that two sides find, and most published bugs of `or` in other engines are in that merge. The research has a form that keeps today's rules. `statement.ors` with `statement.access` at `full_scan` shows who needs it.
- **Open.** The optional filter, `(? is null or name = ?)`, runs, and reads the table by the other conditions or whole, also with an index on `name`. The engine chooses the access after it knows the arguments, so it could drop a side that is false before the rows and look `name` up. It must not drop a side because a later one is true, since the error of the earlier side would vanish.
- **Open.** The next page, `views < ? or (views = ? and id > ?)` with `order by views desc, id limit 20`, reads its index from the start. The caller can give the access a bound with the same rows: `views <= ? and (views < ? or id > ?)`. No documentation for callers shows this form yet.
