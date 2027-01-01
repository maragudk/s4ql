# Answers where SQLite gives an error

s4ql gave rows for some statements over a CTE or a subquery in `from` for which SQLite gives an error, and other rows for one. The rule that holds now is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), and the operators are in the [engine's README](../../internal/engine/README.md#window-functions).

## The columns of a body beside a window function, 2026-12-26

SQLite computes a window function over a select of its own, whose result columns are those that the select around it names. A plain body is written into that inner select. So each named column of the body is computed for every row, before an operator such as `coalesce` or a `limit` can leave it out.

### Decisions

- **s4ql computes what SQLite computes,** instead of refusing. One rule says which columns these are, so no statement had to be refused for it.
- **Only the columns of the body itself count.** `select coalesce(k, abs(v)), count(*) over () from t` names the columns `k` and `v` of `t`, and computes `abs(v)` where `k` is NULL, in SQLite and in s4ql. With a body in a body, the columns of the outer one count.
- **The terms of a window count, unless it is the innermost.** Each window but the innermost has the terms that it sorts by as columns of the next select. The first of the list is the outermost. A window whose number the `order by` names is one more, further in.
- **With `group by`, the row that stands for the group decides,** and only a group that passes `having` is computed.
- **A value under two names is computed once,** and its error has the offset of the first in the text. The length of SQLite's row has it twice, and s4ql counts it so.
- **SQLite's own comparison decides what is one expression,** in `stmt.Expression.Same`: which of two windows is the same, which `min` or `max` decides the row of a group, and which aggregates share a draw. SQLite compares the type of a `cast` and most literals by their text. It also marks a value of a body that is no plain column, so `min(k + 1)` and a `min(b)` of a body with `k + 1 as b` are two aggregates, and `min(a)` and `min(b)` of a body with `k + 1` for both are one. This holds through every body that SQLite writes into the select, also one that s4ql runs by itself since it has a constant or a test. SQLite never takes two uses of a scalar subquery for one, so one name of a body's subquery that the select has twice is two expressions.
- **Two aggregates that are one in SQLite are refused where they draw random bytes.** In `select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from t)`, both read `k`, and SQLite computes one aggregate, whose draw both share. s4ql gives `duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names`. SQLite shares the draw because of how it happens to run the body, and no other text asks for that.
- **A value of more than 1,000 parts is not compared.** Beside a window function and with an expression in `group by`, two different calls of `min` and `max` are then refused if one is of such a value of a body, since s4ql cannot tell which decides on the row of the group.
- **A body that is a table of a join counts too.** When joins of bodies were merged with this work, the columns of every body that is written into the join are computed in the one order of the list, and the row that stands for a group is told by the values of all bodies. `with x as (select k, abs(v) as a from t) select coalesce(x.k, x.a), count(*) over () from x join e on e.k = x.k` fails as in SQLite, where the join alone gave rows.
- **A group that holds both zeros [fails](negative-zero.md) where its key shows,** beside a window function too, since 2026-12-29.
- **Telemetry:** `statement.windows.carried` counts the columns, since each costs an evaluation for every row, also under a `limit`.

### Known differences from SQLite

In each, a written rule of the order decides, or s4ql fails where SQLite answers. The table is `t (k int primary key, g int, v int)`, and `u (k int primary key)` is empty. The smallest integer is the `v` of one row, whose `abs` is `integer overflow`.

| Statement | The row that fails | SQLite | s4ql |
| --- | --- | --- | --- |
| `select k from (select k, abs(v) as a from t order by k limit 9)` | any | gives every row, since nothing names `a` | fails: a streamed body computes every column |
| `with x as (select k, abs(v) as a from t) select k, coalesce(k, a), row_number() over (order by k) from x order by k limit 1` | the last | stops before it, and gives a row | fails: a window function reads every row before the first is given |
| `with x as (select distinct k, g, v from t) select coalesce(g, a) as c, count(*) over () from (select k, g, abs(v) as a from x) as y group by c` | the last of a group of two | gives every group: the first row stands for the group | fails if the direction drawn for the body has the last row stand for it, and can fail alone the other way too. So can a body that s4ql runs by itself since it has a constant or a test, which SQLite writes into the select |
| `with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, count(*) over () from x group by c`, with an index on `(g, v)` | the last of a group of two | fails: it reads by the index, which has that row first | gives the group: it reads by the primary key, whose first row stands for the group |
| `select k from (select k, v from t where exists (select 1 from u where u.k = t.k)) where abs(v) > 1` | any | fails: it tests an `exists` last | gives no row: the conditions of the body come first, in the order of the text |
| `with x as (select k, abs(v) as a, abs(g) as b from t) select a from x order by b desc, k limit 1` | the first, whose `b` is not the largest | fails: it computes `a` for each row that is among the first so far | gives the row: without a window function, the list is computed only for the rows that it gives |

Under a small length limit, s4ql refuses some rows that SQLite takes, with `window function over a row over the length limit`. The longest values of all groups count, also those of a group that `having` leaves out, and a value under two names counts twice beside the column that it is computed from.

Beside these, a `sum` can overflow in one order of its rows and not in another, over a body as over a table, and s4ql [reads forward](aggregates.md).

The five statements that the work on joins with a body reported are of these kinds, or were the fault:

- Conditions of the body before those around it: allowed, by the rule on merged bodies.
- A false condition beside `union all`: allowed. An arm starts when its first row is asked for.
- `distinct` around a left join: allowed. An `on` is tested only on the pairs that the lookup finds.
- A computed column beside a window function under a `limit`: the fault, and closed.
- A CTE that two bodies read, one of them under a false condition: allowed, as the arm.

### Checks

- **By hand:** `TestEngine_windowCarried`, `TestEngine_windowEvent`, `TestEngine_bodyRefusals`, and `TestSelect_Merge_carried`.
- **The profile `bodyanswers`** of `stmttest`, in slot 63, draws such selects in the four generated checks. [Its README](../../internal/sql/stmt/stmttest/README.md#a-body-whose-columns-fail) has the forms and the oracle.
- **Fourteen planted bugs,** each found by at least 142 of 1,000 seeds, in the [engine's README](../../internal/engine/README.md#how-it-is-tested).
- **A search of its own, not committed:** 100,000 statements against SQLite. 44,244 gave the same rows and 14,266 the same error. s4ql refused 35,013 and failed alone for 6,027, and 429 gave another error. None gave other rows. In 21, SQLite failed and s4ql gave rows: 10 since s4ql tests the conditions of a body first, 2 since SQLite tests a condition before it looks for the partner of a join, 3 for a `sum` in another order, 1 for a row after a `limit`, and 5 for the first open item below. Before the fix, a search of 120,000 had 163, about 114 of them the fault. The search does not look at the sign of a zero.

### Open

- **An `order by` of two names of one value.** SQLite's sort has the value twice, so `select k from (select k, s as a, s as b from u) order by a, b` fails with `string or blob too big` when twice the value is over the length limit of 1 GB. s4ql sorts by it once and gives the rows. It is the difference `sorted-record` of the registry. A `group by` of two such names fails as in SQLite since 2026-12-27 (`groupInputs.check`), also over a plain column, but for a `limit` that stops before the long row. An `order by` of them on the finished groups gives `string or blob too big` where SQLite's record can be too long for some spelling of the terms (`groupKey.copies`), since the merged select no longer says which name stood where. So s4ql can fail for a value of more than a third of the limit that SQLite takes.
- **The record of a finished group that SQLite may not sort.** `select n, s, count(*), s from g group by n, s order by n, s`, where a later `s` is over half of the length limit: SQLite sorts the groups by a record with `s` twice, and fails, where it reads them by an index on `(s, n)`, and needs no sort where it reads them in the order of the `order by`. s4ql streams the groups and gives `string or blob too big` at the long one, after the rows of those before it. Until 2026-12-27 it refused the statement there, and a refusal is to come before the first row. It is the difference `sorted-groups` of the registry.
- **The record of a `group by` over a body that s4ql streams.** SQLite's has the columns that a value of the body is computed from, and s4ql's has the value, so it can fit where SQLite's does not. This needs a body that s4ql does not merge, such as one with a constant or a value of more than 1,000 parts, and a record near the length limit. s4ql would have to keep the columns beside the value through the body. It is the difference `streamed-group-record` of the registry.
- **The value of a correlated subquery beside a window function.** SQLite's record of a row has it, so `select k, v, (select u.x from u where u.k = t.k) as s, count(*) over () from t order by k` fails with `string or blob too big` where `v` and `s` together are over the length limit. s4ql checks the length of a row before it sorts and runs the subquery after that, so it gives the row. To check it, s4ql would run the subquery a second time for each row, also for the rows that a `limit` leaves out, or keep its value beside the row. The value of a subquery that runs once counts since 2027-01-01.
- Mutation testing of the new code, in the workflow in CI.
- A `randomblob` in the body itself, `select min(a) = min(b) from (select randomblob(8) as a, ...)`, is refused as before.
