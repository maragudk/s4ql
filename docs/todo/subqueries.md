# Subqueries

The piece of work after [IN of a subquery](in-list.md#step-4-x-in-select--and-x-not-in-select-): subqueries that name columns of the statement around them. [Slice 15](slice-15.md) has the scalar subquery, [the select list](select-list.md#step-3-comparisons-and-exists-as-values) has `exists`, and [the piece of work on its rows](subquery-rows.md) has the error for more than one row.

## Correlated subqueries (2026-12-24)

Built on 2026-12-24 on the branch `correlated`. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), the code in the [engine's README](../../internal/engine/README.md#correlated-subqueries), and the checks in the [generator's README](../../internal/sql/stmt/stmttest/README.md#correlated-subqueries).

```sql
select k from users where not exists (select 1 from orders where orders.user = users.k);
select k, (select count(*) from orders where orders.user = users.k) as n from users order by n desc, k;
select u.k, o.k from users u left join orders o on o.user = u.k and o.k = (select max(p.k) from orders p where p.user = u.k);
update users set latest = (select max(orders.k) from orders where orders.user = users.k);
delete from users where k not in (select orders.user from orders where orders.day > users.day);
```

### What runs

- **`exists` and `not exists`** as a condition of a `where` or an `on`, also inside an `or`, in a `select`, an `update`, and a `delete`. `not exists` runs without a correlation too. `exists` is also a whole result column.
- **A scalar subquery** on either side of a comparison, before `is null` and `is not null`, and before `in` of a list, in a `where` or an `on`; as a whole result column, with or without an alias; and as the whole value of a column in `set`. The last two run without a correlation too, and then once.
- **`x in (select ...)` and `x not in (select ...)`** in a `where` or an `on`. This subquery may join tables.
- **Around the subquery** stands a table, a join of up to eight tables, or a common table expression or a subquery in `from`. An `order by` may name the alias of a subquery of the select list.
- **Inside the subquery** may stand `order by` with `limit`, `distinct`, aggregates, `group by`, and `having`. It may name the statement's columns in its select list, `where`, `having`, and the argument of an aggregate that also names a column of its own. Beside an aggregate it names them with their table: `(select coalesce(max(u.a), t.n) from u where u.t = t.n)`.

### Decisions of correlated subqueries

- **A run is the subquery with arguments.** The engine puts a `?` in place of each column of the statement and runs the subquery with the values of the row. So a run has the access, the order, and the errors that the plain statement has.
- **It runs in the order of the text,** at the row that reaches it. SQLite may test another condition first, but the rows are the same where nothing fails.
- **It does not run beside a NULL.** A comparison computes its other side first, as SQLite does, and leaves the subquery out where that side is NULL.
- **An uncorrelated subquery keeps its rule:** once, before the first row.
- **No refusal waits for a row.** The engine builds the subquery once before it reads, with a value of each column's type, so a refused form is refused on an empty table too.
- **The result is not cached.** Two rows with the same values run the subquery twice.
- **`set` takes no subquery that reads the table of the update.** SQLite reads the rows there as changed so far, so its answer depends on the order in which it changes them.
- **One level.** A subquery inside a subquery is refused, whichever tables it names.
- **The spools of the runs share the budget of the statement,** and each run gives its share back. The statement needs room for its largest run.
- **The event has one attribute for it,** `statement.subqueries.runs`. A high count beside `full_scan` in `statement.subqueries.access` finds a subquery whose table lacks an index. `statement.subqueries.rows_read` adds up the rows of all runs.

### Refusals of correlated subqueries

`TestEngine_correlatedRefusals` runs each rewrite, and compares its rows with SQLite's for the refused statement. An update that reads its own table is the exception: SQLite's answer depends on the order of the changes, and the rewrite reads the rows as they were. `t` and `u` have the key `k`.

| Form | Write instead |
| --- | --- |
| `select k from t where exists (select 1 from u where u.t = t.n and exists (select 1 from t as o where o.a = u.a))`, a subquery in a subquery | Read `select k, n from t`, and run `select 1 from u where u.t = ? and exists (select 1 from t as o where o.a = u.a)` for each row |
| `select k from t where exists (select 1 from u join t as o on o.a = u.a where u.t = t.n)`, a join | `select k from t where 1 in (select 1 from u join t as o on o.a = u.a where u.t = t.n)` |
| `select k from t where not exists (select 1 from u join t as o on o.a = u.a where u.t = t.a)` | `select k from t where 1 not in (select 1 from u join t as o on o.a = u.a where u.t = t.a)` |
| `select k, (select count(*) from u where u.a = t.a) + 1 from t`, an operand | `select k, v + 1 from (select k, (select count(*) from u where u.a = t.a) as v from t) as x` |
| `select k from t where (select count(*) from u where u.a = t.a) + 1 > 2` | `select k from (select k, (select count(*) from u where u.a = t.a) as v from t) as x where v + 1 > 2` |
| `update t set n = coalesce((select max(u.k) from u where u.t = t.n), 0)` | `update t set n = (select coalesce(max(u.k), 0) from u where u.t = t.n)` |
| `select n, count(*) from t group by n having n in (select u.t from u where u.k = t.n)`, and with `exists`, `not exists`, or a scalar subquery, which `having` refuses without a correlation too | `select * from (select n, count(*) from t group by n) as x where x.n in (select u.t from u where u.k = x.n)` |
| `select n, count(*) as c, (select max(u.k) from u where u.t = t.n) from t group by n` | `select x.n, x.c, (select max(u.k) from u where u.t = x.n) from (select n, count(*) as c from t group by n) as x` |
| `select distinct n, (select max(u.k) from u where u.t = t.n) from t` | `select distinct * from (select n, (select max(u.k) from u where u.t = t.n) as v from t) as x` |
| `select k as z from t where exists (select 1 from u where u.t = z)`, an alias | `select k as z from t where exists (select 1 from u where u.t = t.k)` |
| `(select u.k from u where u.t = t.n order by t.s, u.k limit 1)`, a column of the statement in `order by` | `(select u.k from u where u.t = t.n order by u.k limit 1)` |
| `(select max(u.k) from u where u.t = t.n group by t.a)`, one in `group by` | `(select max(u.k) from u where u.t = t.n group by u.k = u.k)` |
| `(select t.s from u where u.t = t.n group by t.s)`, one in `group by` without an aggregate | `(select t.s from u where u.t = t.n group by u.k = u.k)` |
| `(select u.t as z from u group by u.t having z > 1 order by u.t limit 1)`, an alias in `having` that is no column of `u` | `(select u.t from u group by u.t having u.t > 1 order by u.t limit 1)` |
| `(select coalesce(max(u.a), n) from u where u.t = t.n)`, one without its table beside an aggregate | `(select coalesce(max(u.a), t.n) from u where u.t = t.n)` |
| `(select distinct t.s from u where u.t = t.n)`, one under `distinct` | `(select t.s from u where u.t = t.n order by u.k limit 1)` |
| `update t set a = (select max(o.a) from t as o where o.k < t.k)`, the table of the update | Select the keys and the values first, and then write `update t set a = case k when 1 then null when 2 then 10 end where k in (1, 2)` |
| `select k from t where s like (select u.s from u where u.k = t.k)`, an operand of `like` | `select k from (select k, s, (select u.s from u where u.k = t.k) as p from t) as x where x.s like x.p` |
| `select k from t where n in (3, (select u.t from u where u.k = t.k))`, an element of a list | `select k from t where n = (select u.t from u where u.k = t.k) or n in (3)` |
| `select k from t order by (select count(*) from u where u.t = t.k), k` | Select the subquery with an alias, and order by the alias |
| `select not exists (select 1 from u where u.t = t.k) from t` | Select `exists (...)`, and test the value in the application |

An aggregate of the statement's columns alone, as in `(select max(t.a) from u)`, is one of the rows of the statement in SQLite. No rewrite as one statement is known, and the refusal says so: select the aggregate in a statement of its own, and compute the rest in the application. It says the same for one in a subquery that has another in it, where each column names its table. Where an aggregate there has columns without a table, the advice for the two levels asks for the tables first, since the pass knows no columns.

Three places take no subquery at all, and each refusal names statements that give SQLite's rows:

- **`do update`.** Write one `insert` for each row. Before each, run the subquery with the values of the row and of the row that it meets as arguments, and pass its value.
- **`values`.** Run the subquery first, and pass its value.
- **`returning`.** Run the subquery after the statement, with the returned columns as arguments. SQLite computes it after the change of each row, so where the subquery reads the changed table, change one row with each statement.

A refusal whose rewrite puts the statement into a subquery in `from` says which clauses stay outside: a `limit` or a window function inside would give other rows. In the `on` of a left join no such rewrite holds, since a `where` around the join drops the rows without a match. The refusal there says that no rewrite as one statement is known, and to join the rows in the application. `exists` in a `case` or a function of an `update` or a `delete` asks for the keys and the value first.

Advice that says to run a subquery first adds what to do for one that names a column of the statement: run it for each row, with the values of the row as arguments. The [README of the statement pass](../../internal/sql/stmt/README.md#names-of-the-checks) has the messages of the pass.

### Known differences of correlated subqueries from SQLite

In each, s4ql gives an error where SQLite gives an answer. No row differs.

- **Two rows for one value.** `select k, (select u.k from u where u.t = t.n) from t` fails with `ErrSubqueryRows` at the first row of `t` with two rows in `u`. SQLite takes the first row that it meets.
- **Division by zero and overflow.** `select k, (select max(6 / u.h) from u where u.t = t.n) from t` fails where a run meets an `h` of 0. SQLite computes NULL there. `max(u.a + 1)` fails at the greatest integer, where SQLite computes a real.
- **`in` of one element that is NULL.** `select k from t where (select sum(u.a) from u where u.t = t.n) in (null)` fails where the sum overflows. SQLite reads `in` of one element as `=`, does not run the subquery beside the NULL, and gives no row.
- **An uncorrelated subquery beside a NULL.** `select k from t where a = (select sum(u.a) from u)`, with an `a` of NULL in every row, fails where the sum overflows. The engine computes the subquery before the rows, and SQLite never runs it.

### Generated checks and planted bugs

The profile `correlated` of the generator writes correlated subqueries in selects of one table, in joins, over a common table expression or a subquery in `from`, in updates and deletes, and in refused forms, whose advice the next call follows. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` run it, and `FuzzSQL` has 15 such statements among its seeds.

- **Slot 39.** Slot 38 is empty.
- **The oracle** is the model of joins. It runs each subquery in SQLite as a statement of its own, once for each combination of the values that it names, and puts a `case` of the results in its place. So SQLite runs no correlated subquery in the model's query. The checks also compare the rows with SQLite's answer to the statement as written.
- **What the model does not hold,** a `distinct` and a body in `from`, is compared with SQLite's rows alone.
- **The generators of other profiles** write a few subqueries that turn out correlated. `run.strayed` judges those in `TestSimulation`, by the models where they hold them, and else by SQLite's rows.
- **The runs are counted.** For a select of one table without `limit` and without a subquery inside an `or`, the model says what `statement.subqueries.runs` must be.
- **A search beside the tests** ran 10,000 random statements with correlated subqueries against SQLite on 2026-12-25, on 500 databases. s4ql ran 9,550, which gave 7,328 rows, and refused 450. No answer differed.
- **Twelve planted bugs** cover a subquery that runs once for all rows, the values of the row before, NULL, the order of a scalar subquery, a name taken from the wrong table, the snapshot, the budget of the spools, a run without a row, a second row, and a run too early. The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them, and [its results](../../internal/engine/README.md#results) say how many of 1,000 seeds find each.

### Open after correlated subqueries

- **Open.** Correlated subqueries whose `order by` holds [a unique set](schema.md#orders-by-a-unique-set) in place of the key in the generated checks. The tables of `correlated` have no unique constraint, and `uniqueorder` writes no correlated subquery, so `TestEngine_uniqueOrder` alone covers them.
- **Open.** A second level of correlation, and any subquery in a subquery.
- **Open.** A join in a scalar subquery or in `exists`. `exists` has its rewrite with `in`. A scalar subquery needs the keys of the rows from a statement before it.
- **Open.** A subquery in `returning`, in `values`, and as an operand.
- **Open.** A subquery in `do update`, which can name the columns of two rows. [The upserts](upserts.md) have the reason for the refusal.
- **Open.** Advice for a missing index. A join without one is refused with the `create index` to write, and a correlated subquery scans its table for each row. Only the telemetry shows it.
