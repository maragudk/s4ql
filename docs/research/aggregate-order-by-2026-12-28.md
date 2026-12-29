# Does SQLite add in the order of `sum(x order by y)`?

2026-12-28, on the pinned SQLite 3.55.0. Asked before s4ql took an `order by` inside `sum`, `avg`, and `total`, because s4ql then promises that order. The answer is yes, in every form that SQLite takes, but for `distinct` beside a term other than the argument.

## How it was checked

A program of its own drew tables, indexes, and queries, ran each query on SQLite, and compared the 64 bits of every sum with those of an own writing of SQLite's step (`sumStep`, `kahanBabuskaNeumaierStep`, and the three `Finalize` functions of `sqlite3.c`), fed with the rows in the written order.

SQLite's sum is compensated, so that an order seldom shows on ordinary values. The tables hold values that cancel: ±1e100, ±1e60, 1.0, 3.0, both zeros, and `null`. The program also counted how many sums another order of the same rows changes, since only those can show a fault.

Each query ran under a random choice of indexes (that give the order, contradict it, are partial, or are on an expression), `indexed by`, `not indexed`, `cross join` in both directions, `reverse_unordered_selects` on and off, `automatic_index` on and off, and with and without `analyze`, on tables with and without `rowid`.

| Rows from | Sums compared | Of them changed by another order | Differences |
|---|---|---|---|
| a table | 2,036,624 | 25,440 | 0 |
| a subquery in `from` | 1,005,144 | 12,688 | 0 |
| a subquery in `from` with `limit` | 948,384 | 5,128 | 0 |
| a subquery in `from` with `group by` | 1,065,936 | 3,800 | 0 |
| a subquery in `from` with `union all` | 1,674,400 | 11,344 | 0 |
| a join | 1,112,424 | 2,232 | 0 |
| a left join | 1,006,848 | 7,368 | 0 |

That is the second of two runs; the first compared about 8 million sums over other seeds, also without a difference. Integer sums were in both: no overflow was missed, and none came that the written order does not give.

## Form by form

| Form | SQLite 3.55.0 |
|---|---|
| `sum`, `avg`, and `total` with one term, several terms, expressions, `desc`, `nulls first`, `nulls last` | adds in the written order |
| order by the argument itself | adds in the written order |
| `group by`, `having`, `order by` of the select, a scalar subquery, `filter` | adds in the written order, per group |
| several calls with other orders in one select, beside `count`, `min`, `max` | each call has an order of its own |
| `sum(distinct x order by x)` | allowed, adds in the written order |
| `sum(distinct x order by y)` | allowed; the first row read of each `x` decides its `y`, so the order follows the plan (from the source: `codeDistinct` runs before the row goes in the sorter) |
| `sum(x order by y) over (...)` | error, `ORDER BY may not be used with non-aggregate sum()` |
| `sum(distinct x) over ()` | error, `DISTINCT is not supported for window functions` |
| `min(x order by y)`, `max(x order by y)` | the order is ignored |
| `order by 1` or `order by 'x'` in the call | a constant, not the position of a column: every row ties |
| an alias of the select list in the call | `no such column` in the select list, allowed in `having` and `order by` |
| `sum(order by y)` | `wrong number of arguments` |
| an aggregate or a window function in the terms | `misuse of aggregate function`, `misuse of window function` |

Rows that tie in the written order come in the order in which SQLite reads them, which is that of the plan.

## Why it holds

SQLite gives each call with an `order by` an ephemeral b-tree per group, whose key is the terms and a sequence number, and steps the aggregate from it when the group ends (`updateAccumulator` and `finalizeAggFunctions`). The planner may drop the inner order of `min` and `max` only, whose functions carry `SQLITE_FUNC_NEEDCOLL`. Two details matter to a follower:

- A row's record, the terms, the sequence number, and the argument, is under the length limit: a long term gives `string or blob too big`.
- The terms are computed before the argument for each row, which decides which error comes first.

For names, SQLite walks the arguments up to the first error, then the terms up to theirs, and the message is that of the last one.
