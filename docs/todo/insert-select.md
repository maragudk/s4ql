# Inserts of the rows of a select

`insert ... select` is [built](#insert--select-2026-12-25). Markus was not sure on 2026-12-23 that it is needed, and said yes to it on 2026-12-25.

## `insert ... select`, 2026-12-25

`insert into t (a, b) select ...` runs with every `select` that runs as a statement: joins, `group by`, `distinct`, `order by` and `limit`, `union all` and `union`, bodies, window functions, subqueries, parameters, and no `from`. A `with` can stand before the `insert`, before the `select`, or in both places, where the inner one wins. `on conflict` and `returning` work as they do after `values`. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#inserts-of-the-rows-of-a-select), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#inserts-of-the-rows-of-a-select).

### Decisions

- **The `select` runs whole before the first row is written,** also where it does not read the table of the `insert`. SQLite holds the rows only where it reads that table or has a `returning`. One rule for every statement means that no statement reads its own rows, and that an error of the `select` always comes before the first write.
- **The rows count against `Options.SpoolLimit`,** together with what the `select` itself holds. Above it the statement fails with `ErrSpoolLimit` and writes nothing. Copy a larger table in several statements, each with a range of the key.
- **The rows are inserted in the order in which the `select` gives them,** drawn where it has no `order by`. Write one where two of the rows can meet on a key or on other unique columns.
- **Types are checked before anything runs,** from the type of each result column, as for `values`. SQLite would convert some values and refuse others row by row.
- **`where true` is supported in one place,** as the whole `where` of a `select` of an `insert`, an arm of its compound included. SQLite reads the `on` of an `on conflict` that comes right after a `from` as that of a join, and its documentation gives `where true` as the way out. Without it, s4ql gives SQLite's syntax error and adds what to write.
- **The commit object holds the rows,** as for every other write, so a replay does not run the `select`. No format changed.
- **Foreign keys are judged when the statement ends,** as for every other write, so its rows can reference each other in any order, and rows of the table that it reads.
- **The advice of the refused `alter table` forms copies the rows with this form,** through a second table without foreign keys, since a second table that references the first would stand in the way of its `drop`.
- **The event of the `insert` has the attributes of its `select` too.** The direction of the `select` is `statement.insert.direction`, since `statement.direction` is that of `returning`.
- **The profile `insertselect` has slot 47 of `stmttest.Slots`,** and its shard is 42 of 43.
- **The profile `inserts` has another text for its refusal of `insert ... select`,** `values` before a `union all`, since the old one now runs. This text alone moved the digest and the counts of `inserts`.

### Refusals that name a rewrite

What a `select` is refused for as a statement, it is refused for here, with the same message. `TestEngine_insertSelect` runs each rewrite below. The messages are in the READMEs of the [engine](../../internal/engine/README.md#types) and of the [statement pass](../../internal/sql/stmt/README.md#names-of-the-checks).

| The form | What the message says to write |
| --- | --- |
| A result column of integers for a `text` column | `cast(x as text)` for its expression `x`, in each `select` of a compound. |
| The same from a subquery or a window function | The `select` as a subquery in `from`, with the `cast` in the list around it. |
| `insert into t values (1) union all select 2` | A `select` without `from` in place of `values`, once for each row. |
| `where true` on a table with a column named `true`, or beside a result column with that alias | `where 1 = 1`. |

Where the `cast` stores a value that SQLite refuses for the column or stores as another, the message says so. For `1.5` or `'1x'` in an `int` column SQLite fails, and `cast(x as int)` stores 1. SQLite also fails for a blob in a `text` column, and for a number or a text in a `blob` column. For `'1e3'` in an `int` column SQLite stores 1000, and the `cast` 1.

`insert or ignore`, `insert or replace`, and their like stay refused, also with a `select`. So does `with` before an `insert` of `values`.

### Known differences from SQLite

In the first four, s4ql gives an error where SQLite gives another error or succeeds.

- **An error of the `select` comes before a constraint error of an earlier row.** Where SQLite does not hold the rows, it inserts each before it computes the next, and gives the error of the constraint.
- **A value that `strict` would convert is refused,** such as the text `'1'` for an `int` column, as in every write. An aggregate of NULL alone, such as `max(null)`, counts as an integer, so it is refused for a `text` column.
- **A part of `do update` without a column that fails** fails the statement also where no row meets a conflict, as with `values`. SQLite computes it at the first conflict.
- **A default that fails, such as `(9223372036854775807 + 1)`,** fails the statement also where the `select` gives no row. SQLite inserts nothing and succeeds. A default whose call fails, such as `abs` of the smallest integer, fails in both.
- **Which of two rows that meet comes first, without an `order by`,** follows SQLite's planner there and is drawn here.
- **The differences of every `select`** hold: `insert into t select k, 6 / h from u` fails on an `h` of 0, where SQLite inserts NULL.

### Open

- **A body that nothing reads is not checked for its depth,** in a `select` as in an `insert`, on `main` too: with 500 `select * from (` inside each other in such a `with x as (...)`, the statement runs, where SQLite's parser gives `Recursion limit`.
- **Every row is held,** also where SQLite streams them, so a copy costs a spool of its size.
- Mutation testing of the new code, in the workflow in CI.
