# `select distinct`

**Agreed** with Markus on 2026-12-22, with [`or` in a `where`](or.md). The [research](../research/distinct-2026-12-22.md) has SQLite's behaviour, measured, that of other engines, and the published bugs that the planted ones come from.

## `select distinct` (2026-12-23)

`select distinct` runs over one table, over an inner or a left join of up to eight tables, and without `from`, with `where`, `order by`, and `limit`. It also runs in a scalar subquery and in `exists`, in the `where` of a write too. The list takes `*`, `t.*`, columns, expressions, values, and aliases, also a column twice. `select all` is the plain select. The rule is in the [roadmap](../roadmap.md#reading), the operator in the [engine's README](../../internal/engine/README.md#distinct), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#distinct).

### Decisions

- **The grouping operator runs it, and the text is not rewritten to `group by`.** `group by` refuses `*`, a value without a column, and a column named twice, and it has errors of names of its own. `distinct` has the names, the errors, and the result columns of the plain select.
- **The grouping always runs.** A primary key in the list or a `limit 1` does not drop it. The largest family of published bugs of `distinct` comes from that shortcut.
- **`order by` takes what the list holds,** a column, an alias, or an expression, which matches as `group by` matches. SQLite takes any term, and the order then follows the row of each group that its plan visits first: a new index changes the order, and with `limit 1` the row.
- **A column outside the list is refused once every name is looked up,** so `select distinct a from p order by k, q` gives SQLite's `no such column: q`. An expression outside the list is refused before that, by the pass, which knows no table.
- **In `exists`, `distinct` makes the order decide nothing,** so `exists (select distinct a from p limit 1)` runs. Since 2026-12-28 a `limit` in `exists` needs no order without `distinct` either.
- **A `limit` takes the primary keys, or [a unique set without `null`](schema.md#orders-by-a-unique-set), in place of the whole list.** Rows that agree in the key of a table agree in all that the list reads from it, also in the row of NULLs of a left join. A body with `group by` can have NULL in its key, so for one on the right of a left join the keys of the tables before it count too.
- **More than 999 different columns and expressions are refused,** the most that a spool sorts by, also where a key would deliver the rows.
- **The event says how many rows were compared,** in `statement.distinct.rows`. With `statement.rows` it tells how much `distinct` dropped. `statement.rows_read`, `statement.order`, `statement.direction`, and `statement.spool_rows` already tell what the statement read, whether a key or a spool brought equal rows together, and how many rows the spool kept.

### Refusals

`p` has the primary key `k`. `TestEngine_distinctRefusals` has each. The rewrites that are known are in the [notes for the agent skill](agent-skill.md), under the names, but for those after the table.

| Form | Refusal |
| --- | --- |
| `select distinct count(*) from p` | `DISTINCT with an aggregate` |
| `select distinct a, s from p group by a, s`, also in a subquery used as a value | `DISTINCT with GROUP BY` |
| `select distinct a from p group by a, s`, also with a `having` | `DISTINCT with GROUP BY that the select list does not repeat` |
| `select distinct randomblob(4) from p` | `DISTINCT with randomblob` |
| `select distinct a, s from p order by k`, `select distinct a from p order by a + 1`, `select distinct a as x from p order by x + 1`, and the same in a subquery used as a value | `ORDER BY outside the list of SELECT DISTINCT` |
| `select distinct a from p order by min(k)`, for which SQLite gives `misuse of aggregate: min()` | `ORDER BY an aggregate with DISTINCT` |
| `select distinct *, a + 1 from p order by a + 1` | `ORDER BY an expression after * in the list of SELECT DISTINCT` |
| `select distinct a, a as b from p order by a, b` | `column named twice in ORDER BY`, as for a plain select |
| `select distinct a, s from p limit 2` | `LIMIT on SELECT DISTINCT without ORDER BY` |
| `select distinct * from p order by a limit 2` | `LIMIT on SELECT DISTINCT under an ORDER BY that can tie` |
| More than 999 different columns and expressions | `SELECT DISTINCT of more than 999 columns` |
| `select max(all a) from p`, and in every call | `ALL in a call` |

Three rewrites are known that the notes do not have:

- `select distinct a, s from p order by k` as `select a, s from p group by a, s order by min(k)`, which fixes which `k` counts. With a `limit`, the `order by` needs the listed columns too: `order by min(k), a, s`. SQLite orders each value by the row that its scan visits first, and `min` of the column is that row's only sometimes: for `select distinct a from p order by k desc` the scan by the key reads the greatest `k` first, and for a column without an index the row of the least key decides. So the rewrite can give another order, and under a `limit` other rows.
- A `limit` with the whole list in the `order by`, `select distinct a, s from p order by a, s limit 2`, or with the primary key, where the list shows it.
- For a row over the length limit or more than 999 columns, a shorter list.

The engine gives the refusals that need the table: that of a column outside the list, the two of `limit`, that of 999 columns, and that of a long row. The [statement pass](../../internal/sql/stmt/README.md#not-supported) gives the others. The one of a long row comes while the rows are read, once the row is computed, and every other before anything is computed.

### Known differences from SQLite

- **An error behind a `limit`.** SQLite turns a `distinct` with an `order by` of its whole list into a `group by`, and reads a whole group before it gives its row. `select distinct g from t where s || s || s <> 'q' order by g limit 1`, with an index on `g` and a later `s` of the first group that is too long, gives `string or blob too big` in SQLite. s4ql gives the row and stops, by the [roadmap](../roadmap.md#reading)'s rule. The lead decided on 2026-12-24 to keep this. It shows more often over a [CTE or a subquery in `from`](cte.md#known-differences-from-sqlite).
- **Rows before an error.** Where a spool sorts, an error comes before every row. For `select distinct hex(b) from p` with a later `b` that is too long for `hex`, SQLite gives the values before it and then `string or blob too big`. s4ql gives the error alone.
- **Rows over the length limit.** SQLite builds a record of a row to compare it, unless its plan keeps the rows apart. s4ql gives SQLite's error, `string or blob too big`, for each row whose longest record over SQLite's plans is over the limit, after the rows before it where a key gives them one by one. Until 2026-12-27 it was a refusal. With two texts that fit alone and not together, SQLite gives the row of `select distinct ?, ? from p where k = 1`, and `string or blob too big` without the `where`. s4ql gives the error for both. It also fails for some rows that no plan of SQLite does. Under an `order by` it counts each ordered value twice, as the record of a sort has it, so `select distinct s from p order by s` takes no text of more than half the limit. And it counts the columns that the expressions read where the `order by` has two results that are the same in every row in another order than the list. The limit is a billion bytes unless `sqlite3_limit` lowers it, so this is seen in tests alone.
- **The order without `order by`.** For `select distinct a from p`, SQLite gives the order of its plan, such as that of the first appearance. s4ql gives the order of a key or of its spool, in the direction drawn. The rows are the same.
- **The sign of a zero.** The row shown is the first that the scan visits, so it follows the access. For `select distinct x * 0.0 from t` with an `x` of -1.0 in the first row and 1.0 in the second, s4ql gives -0.0. SQLite gives 0.0 once an index on `x desc` serves its scan. Since SQLite 3.55.0 a `real` column can hold -0.0, so this holds for `select distinct r from t` too. The draw decides no sign: where a spool sorts, the scan runs forward, and where the draw turns a scan that delivers the groups, the last row of each that it visits is shown, which is the first in the order of the key.
- **A scalar subquery with several distinct values.** `where a = (select distinct a from p)` fails in s4ql at the second value, as [every scalar subquery](subquery-rows.md) does at its second row. SQLite takes the first.

## `count(distinct x)` (2026-12-23)

`count(distinct x)` runs wherever `count(x)` does. The rule is in the [roadmap](../roadmap.md#reading), the operator in the [engine's README](../../internal/engine/README.md#countdistinct-x), the set of values in the [core's README](../../internal/core/README.md#a-set-of-values), and the checks in the [generator's README](../../internal/sql/stmt/stmttest/README.md#countdistinct-x).

### Decisions of `count(distinct x)`

- **The values are kept, and the rows are not sorted.** To sort the input by `x` after the grouping terms would need nothing kept, but it holds every row, serves one argument only, and moves the errors and the input order of `sum` and `avg` beside it. A set holds each different value once, serves any number of arguments, and leaves the scan as it is.
- **The set is in Go up to 1 MiB and in a temporary database after that,** as the spools are. Every `count(distinct x)` of a query shares it, each with its values apart, so they share the 1 MiB and one database.
- **A value costs its bytes and 18 more,** which is 26 for a number. A repeated value costs nothing. The bytes come back when the group ends, before its row takes room in a sort. A statement over the limit fails with `ErrSpoolLimit`.
- **What it costs in time.** Over 200,000 rows on a busy Mac Mini, `count(x)` takes 0.16 seconds, `count(distinct x)` of ten values 0.27, and of 200,000 different integers, which no longer fit in Go, 0.72. That is 5.2 MB of the limit.
- **A distinct count in both the list and `order by` is computed once,** as every repeated aggregate is. As for those, that goes by the text: `count(distinct a)` and `count(distinct p.a)` are two aggregates, and each takes its bytes.
- **The event needs no attribute of its own.** `statement.spool_rows` and `statement.spool_bytes` say how many values and bytes the statement held at the most, also when none of them left Go. With `statement.rows_read` they tell an operator what they need: whether a count is slow for its rows or for its values, and roughly how near it is to the limit. As for spools, what each set and each spool held at the most is added, also where the statement did not hold them at once, so the sum can be over the limit.

### Refusals of `distinct` in an aggregate

`TestEngine_countDistinctRefusals` has each. The rewrites that are known are in the [notes for the agent skill](agent-skill.md).

| Form | Refusal |
| --- | --- |
| `select sum(distinct a) from p`, and `avg` | `DISTINCT in sum or avg` |
| `select total(distinct a) from p` | `DISTINCT in total` |
| `select group_concat(distinct s) from p`, and `string_agg` | `DISTINCT in group_concat or string_agg` |
| `select min(distinct a) from p`, and in `max`, `lower`, and `hex` | `DISTINCT in a call` |
| `select distinct count(distinct a) from p` | `DISTINCT with an aggregate` |
| `select count(distinct a, s) from p` | SQLite's `wrong number of arguments to function count()`, after the errors of names. With more than 1,000 arguments, s4ql's `wrong number of arguments`, where SQLite's parser gives `too many arguments on function count` |
| `select count(distinct *) from p` | SQLite's `near "*": syntax error` |
| `count(distinct x)` of a value over the length limit | `count(DISTINCT) of a value over the length limit`. A known rewrite leaves the value out with `where`, and counts it in the application |

### Known differences of `count(distinct x)` from SQLite

- **A value near the length limit.** SQLite makes a record of the value to compare it, unless its plan reads one row by a key. A value of a column is in the record of its row, which is longer, so only a computed one can be too long. Where the record of `s || 'x'` is over the limit, `select count(distinct s || 'x') from p` gives `string or blob too big` in SQLite, and with `where k = 1` it gives 1. s4ql gives its own refusal for both. The limit is a billion bytes unless `sqlite3_limit` lowers it.

Everything else that differs does so for every aggregate, such as the refusals of a [column beside an aggregate](aggregates.md) and of a `limit` without `group by`.

## Next and open

- **Open: `sum(distinct x)` and `avg(distinct x)`.** The order of the values decides their overflow and their last bits, and SQLite's order is that of its scan. The set tells which value is new, so they could add it as it comes, which is SQLite's result for the same scan.
- **Open: `count(a, b)` without `distinct`,** and `sum`, `avg`, and `randomblob` with a wrong number of arguments, give s4ql's `wrong number of arguments` from the statement pass. `count(distinct a, b)` gives SQLite's error, and the others could in the same way.
- **Open: values of both kinds at once.** A bound argument has one type for a statement, so 1 and 1.0, or a text and a blob of the same bytes, never meet in one count. The set tells them apart as SQLite does, and `TestValueSet_Add` in the core checks it, but no statement reaches it.

- **Open: each value is in the spool twice.** The spool holds the key that it sorts by and the row that it gives, which has the same values, so a text counts twice against `SpoolLimit`. A spool that gives its key back would need half the space. It must keep the sign of a zero.
- **Open: `group by` without aggregates keeps every row in its spool.** It needs only the first row of each group, and could look a key up as `distinct` does.
- **Open: a `distinct` over a join always sorts in a spool,** unless its list holds values alone. Where the list starts with the primary key of the outer table and the outer loop reads by it, the rows could stream one outer row at a time.
- **Open: the rule for `limit` on `group by`.** A grouped `limit` still needs every grouping term in its `order by`. The primary keys would make the order as total there.
- **What the model does not hold.** The profile `distinct` has integer and text columns, and reals from expressions alone. A `distinct` over a real or blob column is judged by the text of the statement, as [oracle.md](oracle.md) says.
