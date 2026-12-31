# A `real` column holds no negative zero, and no order decides between the two zeros

`0.0` and `-0.0` are equal and differ in their bits, so which of the two stands for a group depended on the order in which the rows came. Markus decided on 2026-12-28 what the spec has: a write of `-0.0` into a `real` column fails, and a statement fails where a computed value puts both zeros into one group and the choice would show. Built on 2026-12-29. What other engines do is in [the research](../research/signed-zeros-2026-12-28.md).

## The write

SQLite stores `-0.0` in a `real` column. s4ql fails: `s4ql: negative zero for the REAL column t.r`, which matches `ErrNegativeZero` and `ErrEvaluation`. It is an error of the data, at the row, after its NOT NULL and before its key is looked for, and it holds for every way to write: values, arguments, and expressions of an `insert`, `insert ... select`, `update`, `do update`, and a default that is computed. A default that is a literal, such as `default -0.0` or `default (-1e-400)`, is refused with the table: `DEFAULT of negative zero`.

- The proposed row of an upsert fails also where the conflict would drop it, as it does for NOT NULL.
- An `insert ... select ... on conflict do nothing` fails at the first row with `-0.0`, also where that row would be left out.
- The rows of an `insert ... select ... order by ... returning` that tie with both zeros fail for the `-0.0` that would be stored, and not for their order.
- An integer `-0` is 0, and is stored as `0.0`.

SQLite 3.55.0, by running it: a strict `real` column keeps the sign of `-0.0`, also in a primary key without rowid and in an index, and gives it back. The two zeros are one key: a second row with the other zero fails with `UNIQUE constraint failed`, and an upsert finds the row and keeps the zero that is stored. `cast(x as text)` is `0.0` for both, so the sign shows in the value alone.

## What gives `-0.0`

`TestEngine_givesNegativeZero` computes every operator and function that can give a real, over operands of every kind, and compares with SQLite to the bit.

| Gives `-0.0` | Never does |
| --- | --- |
| a literal `-0.0`, `-1e-400`; an argument | `-x` of a column or an expression, which is `0 - x`; the integer `-0` |
| `*` and `/`, by a negative operand or by underflow | `x + 0.0`, `x + 0`, `0.0 - x` |
| `-0.0 + -0.0`, `-0.0 - 0.0`, `-0.0 - 0` | every other sum and difference |
| `cast` of a text or a real as `real`; `->>` in a `cast` as `real` | `cast` of an integer |
| `coalesce`, `ifnull`, `nullif`, `iif`, `if`, `case`, and `min` and `max` of several arguments, of one that is | `abs`, `round`, `julianday` |
| `min` and `max` of such values, and `avg`, by underflow | `sum`, `total` |

## Both zeros in one group

SQLite shows one of the two zeros, by the order in which it reads the rows, and for a `union` that of the last arm. s4ql fails where that would show: `s4ql: 0.0 or -0.0 by the order of the rows in the result column 1`, or `in the REAL column t.r` where it would be stored. The error matches `ErrOpenZero` and `ErrEvaluation`.

A group in which both zeros meet has an **open zero** (`internal/expr/openzero.go`): a real 0.0 with a mark. The key of a `group by`, a row of a `distinct` or a `union`, and a `min` or a `max` get one where both zeros are there. So does a value of rows that tie in an `order by`, in the last rows under a `limit`, or in the order of a `row_number()`, where they show different zeros. An expression over an open zero is computed for both signs, and its result is an open zero only if the two differ in the sign alone. The statement fails where it returns one or writes one.

So the statement runs where nothing shows the choice: `count(*)` of the groups, `z + 0.0`, `abs(z)`, `z = 0.0`, and `cast(z as text)`, and where only one of the two zeros is there. Adding `0.0` is what a statement that fails needs.

It fails in these cases too, where SQLite's answer does not depend on the order:

- A `union` of both zeros, of which SQLite shows that of the last arm. The rule of the spec is on the group, and the arm is as little stated as the order.
- The key of a group beside one `min` or `max`, which SQLite takes from the row of that value.

## What it opened

A stored `real` column is a value as any other. These run and were refused for the zeros:

- `limit`, `row_number()`, and the outer `order by` over rows that tie in a `real` column, as in `select r from t order by r limit 2`.
- A `real` from a `union all` under an `order by`.
- A `real` through a `group by`, `distinct`, or `union` over a common table expression or a subquery in `from` whose order shows, and over a join of a `union all`.
- `group by` a `real` that is computed beside `min` or `max`.
- A `real` in `insert ... select ... on conflict`, from a `union` or a `union all` with an `order by` of its columns, which [states the order](row-order.md#the-rows-of-returning-2026-12-30).
- `sum(x order by y)` of reals where `y` is a `real`.

Two refusals stay for a term of the `group by` that is computed beside a window function, whose failure on one row or another is the error that the statement gives. They are about the error, not a zero:

- `GROUP BY over a join of a UNION ALL whose order shows`, as before.
- `GROUP BY over a GROUP BY whose order shows`, where a body reads groups of several terms, or groups of a body with an `order by`, also beside another table of a join. s4ql followed SQLite's order of the groups there before the models of that order went.

A row that a `limit` leaves out is not computed, so its error is not given, and [which rows those are](../roadmap.md#order-of-rows-and-expressions) follows s4ql's order. SQLite computes each row that enters the first ones on its way: over a table, over the groups of a body, and over its `distinct`, `select abs(v) ... order by x, k limit 1` can give SQLite's `integer overflow` for a row that s4ql leaves out.

## Under a `limit`

A row that the `limit` leaves out can still turn a zero that is given: `select price * n as total from t order by total limit 10`. Until 2026-12-31 the sort held every row for that, and failed with `ErrSpoolLimit` where all rows together passed `Options.SpoolLimit`. It now holds the first rows alone, as any `limit` does. Beside them it keeps one row with the signs of the zeros of those left out that tie with the last row held (`openTies.leave`): the last row only moves up in the order, so no other row that was left out can tie with one that is given. The answers and the errors are the same.

## Limits that are known

The first two fail where SQLite gives an answer that no order changes.

- Two open zeros of one row count as independent. `min(k * 0.0) - min(k * 0.0)` is one aggregate and one zero, but two different aggregates over the same rows, such as `min(k * 0.0) - min(t.k * 0.0)`, are two, and so are two keys of a group and the values of two columns.
- An expression over more than six open zeros is not computed for every combination of them. Its result is an open zero if it is a zero.

## Checks

- **By hand:** `TestEngine_negativeZero`, `TestEngine_givesNegativeZero`, `TestEngine_openZero`, `TestEngine_openZero_groups`, and `TestDifferences`, against SQLite.
- **The write:** SQLite stores `-0.0`, so the generated checks give each of its REAL columns a CHECK that refuses it, with s4ql's error as its name (`stmttest.NegativeZeroChecks`). The two then fail for the same row, and leave the same table.
- **The group:** no model has the zeros. SQLite runs the statement again with the rows of its tables, bodies, and arms in other orders (`stmttest.OpenZeros`), and the failure is due where two of the answers differ in the sign of a zero alone. A statement that fails without one is a fault, and so is one that runs with one.
- **Every other answer is compared to the bit.** The excuses for a zero of the other sign, and the models of the order of a body, are gone. `-0.0` and `0.0` are in the data of every profile that has reals, as arguments, literals, and what an expression gives.
- **The order of the rows of a group or a body shows by an error, no longer by a zero.** In the profile `crossed` a value of a body overflows in one row of a group, so the group fails where the wrong row stands for it. The bugs of these orders are found there.
- **An open zero under `order by random()`** is an error for some orders and none for others where one row is read, so the check through `database/sql` reads all rows of such a select.
- **What the runs reached** is in the counts `zeros: ...` of the `.tsv` files, and has a floor where it is common.
- **Planted bugs.** Fifteen let a write through, take the first of two zeros in each kind of group, fail where no zero shows, or take a stored column for one that can be `-0.0`. [The engine's README](../../internal/engine/README.md) has what each does and how many seeds find it.
- **A search of its own:** 400,000 generated statements on 1,600 random databases, each without an index and with two sets of them, on 2026-12-30. 214,611 ran and gave SQLite's answer to the bit, 51,079 of them with a `-0.0`. 42,298 failed for an open zero that some order of the rows shows, 120 where SQLite does not tell, and 5,590 for a write of `-0.0`. No answer changed with an index.
