# Inserts of the rows of a select

`insert ... select` is [built](#insert--select-2026-12-25). Markus was not sure on 2026-12-23 that it is needed, and said yes to it on 2026-12-25.

## `insert ... select`, 2026-12-25

`insert into t (a, b) select ...` runs with every `select` that runs as a statement: joins, `group by`, `distinct`, `order by` and `limit`, `union all` and `union`, bodies, window functions, subqueries, parameters, and no `from`. A `with` can stand before the `insert`, before the `select`, or in both places, where the inner one wins. `on conflict` and `returning` work as they do after `values`. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#inserts-of-the-rows-of-a-select), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#inserts-of-the-rows-of-a-select).

### Decisions

- **The `select` runs whole before the first row is written,** also where it does not read the table of the `insert`. SQLite holds the rows only where it reads that table or has a `returning`. One rule for every statement means that no statement reads its own rows, and that an error of the `select` always comes before the first write.
- **The rows count against `Options.SpoolLimit`,** together with what the `select` itself holds. Above it the statement fails with `ErrSpoolLimit` and writes nothing. Copy a larger table in several statements, each with a range of the key.
- **The rows are inserted in the order in which the `select` gives them,** drawn where it has no `order by`. With an `on conflict` that is SQLite's order, or the statement is refused: see [below](#the-order-of-the-rows-under-on-conflict-2026-12-27).
- **Types are checked before anything runs,** from the type of each result column, as for `values`. SQLite would convert some values and refuse others row by row.
- **`where true` is supported in one place,** as the whole `where` of a `select` of an `insert`, an arm of its compound included. SQLite reads the `on` of an `on conflict` that comes right after a `from` as that of a join, and its documentation gives `where true` as the way out. Without it, s4ql gives SQLite's syntax error.
- **The commit object holds the rows,** as for every other write, so a replay does not run the `select`. No format changed.
- **Foreign keys are judged when the statement ends,** as for every other write, so its rows can reference each other in any order, and rows of the table that it reads.
- **The event of the `insert` has the attributes of its `select` too.** The direction of the `select` is `statement.insert.direction`, since `statement.direction` is that of `returning`.
- **The profile `insertselect` has slot 47 of `stmttest.Slots`,** and its shard is 42 of 43.
- **The profile `inserts` has another text for its refusal of `insert ... select`,** `values` before a `union all`, since the old one now runs. This text alone moved the digest and the counts of `inserts`.

### Refusals

What a `select` is refused for as a statement, it is refused for here, with the same message. So is what an `insert` is refused for: `insert into t values (1) union all select 2` is `VALUES in a compound SELECT`. The refusals of the types are in the README of the [engine](../../internal/engine/README.md#types).

`where true` is refused on a table with a column named `true`, and beside a result column with that alias. `where 1 = 1` is a known rewrite.

A result column of integers for a `text` column is refused, as every other type than the column's. A known rewrite is `cast(x as text)` for its expression `x`, in each `select` of a compound, and for a subquery or a window function in a `select` around it. The `cast` can store a value that SQLite refuses for the column or stores as another. For `1.5` or `'1x'` in an `int` column SQLite fails, and `cast(x as int)` stores 1. SQLite also fails for a blob in a `text` column, and for a number or a text in a `blob` column. For `'1e3'` in an `int` column SQLite stores 1000, and the `cast` 1.

`insert or ignore`, `insert or replace`, and their like stay refused, also with a `select`. So does `with` before an `insert` of `values`.

### Known differences from SQLite

In the first four, s4ql gives an error where SQLite gives another error or succeeds.

- **An error of the `select` comes before a constraint error of an earlier row.** Where SQLite does not hold the rows, it inserts each before it computes the next, and gives the error of the constraint.
- **A value that `strict` would convert is refused,** such as the text `'1'` for an `int` column, as in every write. An aggregate of NULL alone, such as `max(null)`, counts as an integer, so it is refused for a `text` column.
- **A part of `do update` without a column that fails** fails the statement also where no row meets a conflict, as with `values`. SQLite computes it at the first conflict.
- **A default that fails, such as `(9223372036854775807 + 1)`,** fails the statement also where the `select` gives no row. SQLite inserts nothing and succeeds. A default whose call fails, such as `abs` of the smallest integer, fails in both.
- **Which of two rows that meet fails, without an `order by` and without an `on conflict`,** follows SQLite's planner there and is drawn here. The statement fails either way, with the same error.
- **The differences of every `select`** hold: `insert into t select k, 6 / h from u` fails on an `h` of 0, where SQLite inserts NULL.

### Open

- **A body that nothing reads is not checked for its depth,** in a `select` as in an `insert`, on `main` too: with 500 `select * from (` inside each other in such a `with x as (...)`, the statement runs, where SQLite's parser gives `Recursion limit`.
- **Every row is held,** also where SQLite streams them, so a copy costs a spool of its size.
- Mutation testing of the new code, in the workflow in CI.

## The order of the rows under `on conflict`, 2026-12-27

Where two rows of the `select` have the same key, their order decides which one stays. A search over inserts of a `union` with an `on conflict` found 903 of 4,000 with another state than SQLite's. The code is in `insertselect.go` (`meeting`, `build.decides`) and `compound.go` (`level.orderCompound`).

### What SQLite does

It writes each row as its `select` gives it, so the order is that of the `select` as a statement:

- **A compound with a `union`** is a merge of its arms, whatever the planner chooses: ascending by every column, after the terms of an `order by`. Rows that tie come from the earlier arm first. This holds with a `union all` beside the `union` too.
- **A `union all`** runs its arms in the order of the text. With an `order by` and rows that tie, the plan decides.
- **A scan, a join, a `distinct`, and a `group by`** follow the index that the planner chose, and a new index or `analyze` changes it.

### Decisions

- **The rows of a compound with a `union` go in ascending** where the statement has an `on conflict`. Without one, two rows that meet fail the statement in any order.
- **Every other order that the text does not decide is refused,** if two rows can meet: `ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet`, and `ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY`. The offset is that of the `on conflict`.
- **Rows can meet** if nothing says that they do not: a unique set of the table that is filled from a key of the table read, from the terms of a `group by`, or with one row in all. A unique column that is left out holds `null` or its default, and only `null`, or a random value of 8 bytes or more that the default shows whole, keeps two rows apart. A `do update` that sets a column of a unique set can make any two rows meet.
- **Two rows that are the same in every column may come in any order,** but not where they can differ in the sign of a zero.
- **The rule is the one of a `limit`,** and needs the same unique indexes to stay (`needs`).

### Known differences from SQLite

- **More is refused than has to be,** since s4ql reads the text and the schema, and no rows. `insert into d select g, v from t where true on conflict (k) do nothing` is refused also where no two rows of `t` have the same `g`. `select g, 7 from t` runs, since the rows that meet are the same.
- **The zero that a `union` shows** of two equal rows of one arm is that of the first one read, and SQLite reads an arm by an index where one helps its sort. The stored zero can then be the other one, as in a [`select`](../roadmap.md#order-of-rows-and-expressions).

### Checks

- **By hand:** `TestEngine_insertSelectOnConflict`, against SQLite.
- **The profile `insertorder`** of `stmttest`, in slot 66, draws such inserts, and selects over [a body whose order shows](aggregates.md#the-order-of-a-body-2026-12-27), in the four generated checks. [Its README](../../internal/sql/stmt/stmttest/README.md#the-order-of-the-rows-of-an-insert-and-of-a-body) has the forms and the judge.
- **Six planted bugs:** `meetsTaken`, `meetsInKey`, `meetsUnmoved`, `meetsZeroSame`, `mergedDrawn`, and `mergedDescends`.
