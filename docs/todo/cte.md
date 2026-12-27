# Common table expressions

**Agreed** with Markus on 2026-12-23. Markus asked "Should we maybe tackle CTEs after?" and, shown the research's order with recursive CTEs as its fourth step, said: "Maybe leave out recursive CTEs for now." So `with recursive` stays refused. No single statement replaces it. An application reads a tree level by level.

A CTE and a subquery alone in `from` are [built](#a-cte-or-a-subquery-alone-in-from-2026-12-23), and so are both [as tables of a join](#a-body-as-a-table-of-a-join-2026-12-25), with several CTEs of one `with` and one CTE read twice.

**Research:** [cte-2026-12-23.md](../research/cte-2026-12-23.md).

## A CTE or a subquery alone in `from`, 2026-12-23

`with x as (select ...) select ... from x` and `select ... from (select ...) as x` run, also in each other and with several CTEs in one `with`. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#a-cte-or-a-subquery-in-from), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#a-cte-or-a-subquery-in-from).

### Decisions

- **A plain body is merged, and every other one is streamed.** A condition around a merged body can then find its rows by a key, and a streamed body stores nothing of its own. A body with a [window function](aggregates.md#window-functions-in-a-body-2026-12-24) is streamed.
- **A plain body can be a join of up to eight tables, and is merged too.** The conditions of the `on` of its inner joins then come after those of its `where` and before those of the `select` around it, and a left join keeps its `on`. So `select v from (select t.k, w.v from t join u on u.t = t.k left join w on w.k = u.k) as x where k = 1` finds its row of `t` by the key. An `on` that names a later table is refused in a body as elsewhere. A join with an aggregate, `group by`, `distinct`, or `limit` is streamed, and no condition around it goes into it.
- **A `limit` around a body requires an `order by` on what tells the body's rows apart.** The rows have no primary key, so the engine derives one from the body: the primary keys or the [unique sets](schema.md#orders-by-a-unique-set) of its tables, its grouping terms, or the list of its `distinct`. The body's own `order by` does not count, since rows that tie in it have no order.
- **`randomblob` in a body is refused.** SQLite computes such a column once, or again each time the `select` around it names the column, as its planner chooses. So one column of one row can show two values. A streamed body would give each value once, but not always SQLite's answer.
- **`order by` without `limit` in a body is refused,** since SQLite keeps that order only sometimes.
- **A CTE that nothing reads is parsed and its arguments are measured,** but its names are not looked up, as in SQLite. A form in it that s4ql does not support is refused.
- **The event says how each body ran.** `statement.bodies` has `merged` or `streamed` for each, the innermost first; `statement.bodies.rows` has the rows that the streamed ones gave, and `statement.bodies.direction` the directions drawn for them. The attributes of the table and its access are those of the innermost `select`. A body has no span of its own.
- **The profile `cte` has slot 28 of `stmttest.Slots`.** `Profiles` lists only the slots that are filled, so the shard of `cte` is 29 of 35.
- **A body column can have values of several types,** such as `coalesce(i, 1.5)`, which no column of a table has. The engine gives it a type of its own (`expr.ColumnNumber` and `expr.ColumnMixed`), and refuses to compare, sort, or group by it, as for the expression itself, whether the body is merged or streamed.
- **An `or` of a body stays one condition** when the body is merged, so `where (a or b) and c` keeps its parentheses. `or`, `like`, `case` and its functions, and `count(distinct x)` run in a body and around one, and change nothing about which bodies are merged.
- **`TestConn_differential` runs 160 sequences of `cte`,** eight times those of a plain profile. A division by zero over a merged body comes about 0.11 times a sequence, with this generator and with the two before it, and the first 120 sequences happen to reach it 4 times, a floor of 1. The first 160 reach it 11 times, a floor of 3. The other floors of `cte` in that test are a third of the counts of the same run.
- **A sum over a body can overflow in SQLite and not in s4ql,** as over a table, where the running total passes the largest integer in the order that SQLite's planner chose and not in s4ql's. `judgeBody` takes s4ql's rows only if SQLite gives the same rows by the primary key or by an index, in one direction or the other (`sumsOtherwise`). Two of 1,000 sequences meet it, neither of them in a default run.
- **What decides a value reads a streamed body forward.** The direction drawn for a body decided the last bits of a real `sum`, the sign of a zero, and whether an integer `sum` overflowed, so that `select sum(i) from (select distinct i from f) as x` gave a value on one run and `integer overflow` on the next. Since 2026-12-25 an aggregate, a `distinct`, and a `limit` [read forward at every level](aggregates.md#read-forward-at-every-level-2026-12-25). A group by a column of a body that is not merged showed the first row's zero beside a `min` or `max` too, where SQLite shows that of the row of the [last of them](aggregates.md#step-6), and does so now. Where SQLite's choice depends on how it runs the statement, a group that holds both zeros is refused.
- **The text for `with` in `stmttest.InsertRefused` is now `with w as (select 1) insert ...`,** since a CTE before a `select` runs. This text alone moved the digest of the profile `inserts`.

### Known differences from SQLite

In each but the first two, s4ql gives an error where SQLite gives rows. In none does it give other rows. `t` has the columns `k`, its primary key, `g`, `h`, and `s`.

- **A `limit` on a `distinct` with an `order by` of its whole list, over a merged body,** as over a table: `select distinct 1 as x from (select s || s || s as w from t) as y where w <> 'q' order by x limit 1`, where a later `s` is too long. SQLite groups here, and reads the whole group before it gives its row, so it gives `string or blob too big`. s4ql gives the row and stops, as the [roadmap](../roadmap.md#reading) has it for `distinct`. The same holds for `select distinct g from t where s || s || s <> 'q' order by g limit 1` with an index on `g`, without a body. A streamed body is read whole.
- **A `limit` on groups with a `sum`,** as over a table: `select g, a, sum(h) from t group by g, a order by a, g limit 1`, where the sum of a group behind the first overflows. SQLite forms every group and then sorts them, and gives `integer overflow`. s4ql gives the row and stops. With one term, as in `group by g order by g desc limit 1`, SQLite reads the groups in the order of the `order by` and gives the row too.
- **A sort around a body that has the order already.** `select w from (select k, s || s || s as w from t order by k limit 3) as x order by k limit 1`, where a later `s` is too long to repeat three times: SQLite leaves out the outer sort and gives the first row. s4ql reads the body whole and gives `string or blob too big`.
- **A condition that SQLite moves into a body.** `select w from (select g, max(s || s || s) as w from t group by g) as x where g = 1`, where an `s` of another group is too long: SQLite reads the group 1 alone and gives its row. s4ql fails when it reaches the other group.
- **A condition that SQLite finds false before it reads a row.** `select c from (select count(*) as c, sum(h) as n from t) as x where c = 1 and c < c`, where the sum overflows: SQLite puts 1 for `c` in the second condition and runs nothing. s4ql runs the body and gives SQLite's `integer overflow`.
- **A column of a streamed body that nothing names.** `select k from (select k, s || s || s as w from t order by k limit 3) as x order by k desc`, where an `s` is too long: SQLite leaves out the column and gives the rows. s4ql computes it and gives `string or blob too big`.
- **An `exists` around a streamed body that finds nothing** reads the body, too. SQLite makes a join of an `exists`, and its planner decides which of the two it reads first, so the error of the body comes in some statements only.
- **A comparison with NULL around a streamed body** reads the body, since SQLite runs it and gives its error. So `select h from (select h, k from t order by k limit 2) as x where h / h <> 3 and k > null` fails on an `h` of 0, where the same select of a table reads no row and gives none, as SQLite does for both.
- **The differences of every `select`** hold in a body too. `select n from (select 6 / h as n from t order by k limit 3) as x` fails on an `h` of 0, where SQLite gives NULL.

A syntax error after two names of one `with` comes before `duplicate WITH table name`, which SQLite gives while it parses.

### Limits found, not of this step

- An `order by` must spell a grouping column as `group by` does.
- Two spellings of one expression in a `distinct` count as two, so a `limit` asks for both.

### Open

- `hex(x)` of a body column of texts and blobs, such as `coalesce(s, b) as x`, is refused, where `hex(coalesce(s, b))` runs. The same holds for `length`, `octet_length`, and `substr`.
- A CTE or a subquery in `from` inside a scalar subquery or `exists`.
- A `with` before an `update`, a `delete`, or an `insert` of `values`.
- What the model does not hold: columns of blobs in a body, `exists` in a list, two columns of one name, and an expression that a merge would make larger than 1,000 terms.
- `pair.checkBody`, which judges the bodies of `FuzzSQL` that no profile wrote, compares the rows without their order and takes any overflow or `string or blob too big` that SQLite alone gives.
- Mutation testing of the new code, in the workflow in CI.

## A body as a table of a join, 2026-12-25

A common table expression or a subquery in `from`, a *body*, is a table of an inner, cross, or left join, on either side, with tables and with other bodies, and one CTE can be read in several places. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#a-body-as-a-table-of-a-join), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#a-body-as-a-table-of-a-join). The two messages of 2026-12-25 that refused such a join, and the statement that one of them wrote, are gone with the forms that they were for.

### Decisions of bodies in joins

- **A body that is no plain one is computed on its own.** The list of plain bodies for which writing the table in place of the body was exact is where the merge starts. It is wider, since the engine knows the tables: other names, computed values, `like`, and functions are in it. A body whose merge would not be exact is not refused.
- **The first body is streamed and a later one held.** SQLite does the same: the first item runs as a coroutine, and each later one is computed before the loops of the join into a table with an index of its own, but on the right of a left join at the first row before it. We measured when it does so, and when the errors come, before writing the engine. So the errors come where SQLite's do, but for the differences below.
- **Held rows are in a table of the core,** `core.RowTable`: in Go up to the limit of a sort in Go, and then in a temporary file, with a lookup by the values of the columns that the join compares. Its rows, and a key for each row and lookup, count against `Options.SpoolLimit`.
- **A held body gives the rows that a lookup finds in the order in which it computed them,** in both directions of the join. A direction for them would be another draw that says nothing.
- **A body on the right of a left join is held unless it only shows columns.** Merged, a computed value such as `coalesce(a, 0)` would be 0 and not NULL in a row without a match.
- **A CTE that computes a value and that several places read is held,** also where each place could merge it: its value can fail, and is computed once. A CTE of columns alone is merged into each place, and reads its table once for each, in the one state that a statement sees.
- **A false condition computes no body, but for one that several places read,** which SQLite computes too where it does not write it into each place.
- **An equality is required of a held body,** as a key is of a table. Any column serves. A body of one row needs none, so `join (select max(ts) as m from t) as x on 1 = 1` runs.
- **Where no equality holds for every pair, a constant does.** `join x on x.c > g.k` is refused. A known rewrite gives `x` a result column `one` of the value 1, in each `select` of a compound, and puts `x.one = 1` in the `on`. The join then reads every held row for each row before it. A `*` over the body shows the new column, and under a `limit` the `order by` can lack it.
- **An alias changes nothing in how a join runs.** A subquery without one is merged by the same rule.
- **A `union all` can give two equal rows,** so its columns order its rows but do not tell them apart. After such a body the order of a later table is sorted, not taken from the loops. The `row_number()` of a select over it differs between equal rows, so a `limit` needs that column in the `order by` too. That holds for a body alone too.
- **The event says `materialized` for a held body** in `statement.bodies` and, for its lookup, in `statement.join.access`. `statement.bodies.held_rows` has the rows of the held bodies and `statement.bodies.spilled` whether those of one went to a file: the two numbers that tell why such a join is slow. A CTE that several places read is there once.
- **A correlated subquery keeps the bodies of its join apart.** A merge gives the table of a body the name of the body and shows all its columns, so the names in a subquery could be missing or mean another column. The join then streams or holds every body. The same holds for a body with a correlated subquery of its own.
- **The profile is a new one, `bodyjoins`, in slot 42,** and not `cte`. The `cte` profile keeps its joins with bodies, whose statements are what they were, and its counts of other kinds do not move.

### Known differences of bodies in joins

In each of these s4ql gives an error where SQLite gives rows, and never other rows. The differences of a body alone hold here too. `g` has the primary key `k`, and `l` the columns `k`, `g`, and `n`. `x` is `(select g, sum(case when g = 2 then 9223372036854775807 else 1 end) as m from l group by g) as x`, where the sum of the group 2 overflows.

- **A condition that SQLite moves into a body with `group by`.** `select g.k, x.m from g join x on x.g = g.k where x.g < 2` reads the group 1 alone in SQLite. s4ql computes the body whole and gives `integer overflow`. The same holds for `where g.k = 99`, from which SQLite concludes `x.g = 99`, for `x.g < 2` in the `on` of a left join, and for a condition that is never true: `where x.g > null`, and `left join x on x.g = g.k and 1 = 0`. For a body without `group by`, SQLite gives the error as well.
- **An `exists` that finds nothing.** `select g.k, x.m from g join x on x.g = g.k where exists (select * from g where k = 99)`: SQLite can read the `exists` first, and gives no row. s4ql gives the error of the body.
- **An error in a body after an empty left table.** `select g.k, x.n from g left join (select max(abs(n)) as n from l) as x on 1 = 1`, where `g` is empty and an `n` is the smallest integer: SQLite computes the body of a left join at the first row before it, so it gives no rows. s4ql computes it before the first row and gives `integer overflow`. For an inner join both give the error.
- **What the subqueries of a body without `from` read is not in the event,** as for a [select without `from`](select-list.md) alone: `statement.subqueries` counts them, and `statement.rows_read` does not.
- **A column that nothing names, and a left join that adds nothing.** `select g.k from g left join (select k, abs(n) as m from l order by k limit 9) as x on x.k = g.k`, where an `n` is the smallest integer: SQLite computes no `m`, and gives the rows. s4ql computes the rows of a held body whole, as those of a streamed one, and gives `integer overflow`.
- **A CTE that computes a value and that several places read.** With `with y as (select k from l where abs(n) > 0) select a.k from y as a join y as b on b.k = a.k where a.k = 1`, SQLite writes `y` into both places, and computes `abs(n)` only for the rows that the join reads. s4ql computes `y` once and whole, and gives the `integer overflow` of any row, also under `where 1 = 0`, and under `having 1 = 0` with a `group by`.

In four forms it is the other way round: SQLite gives an error where s4ql finds no row that reaches it. The rows that s4ql gives are right.

- **SQLite can compute a condition early,** as in a join of tables. With `x.n = -9223372036854775808 and abs(x.n) > 0` in the `where`, SQLite puts the number for the second `x.n` and gives `integer overflow` before the first row, also where no row has that number. With `join l on l.k = g.a and abs(g.k) = 5 where g.s in ('a', 'b')`, it can compute the `abs` before the condition on `g.s`. s4ql takes the conditions of a body before those around it, and each clause in the order of the text.
- **A false condition beside a `union all`.** In `with x as (select sum(9223372036854775807) as m from l) select x.m from x join (select k from l union all select n from l) as y on y.k = x.m where 1 = 0`, SQLite writes the join once for each arm of the `union all`. That reads `x` twice, so SQLite computes it. s4ql computes a body under a false condition only where the text reads it in several places, and gives no row.
- **A `distinct` around a left join of a plain body.** `select distinct g.k, x.k from g left join (select k from l where abs(n) > 0) as x on x.k = g.k`, where an `n` that no row of `g` finds is the smallest integer: SQLite computes the body whole under a `distinct`, and gives `integer overflow`. s4ql merges it, finds its rows by the key, and computes the condition for those alone, as SQLite does without the `distinct`.
- **A CTE that several places read inside other bodies, in a statement that reads nothing.** With an `x` that computes a value, `select count(a.m) from (select g, m from x) as a join (select g, m from x) as b on b.g = a.g where 1 = 0`: SQLite computes `x`, as it does without the bodies around it. The same holds where one body reads `x` twice, as in `select z.m from (select a.m from x as a join x as b on b.g = a.g) as z where 1 = 0`. It also holds for a CTE that two arms of a compound read, where no arm joins a body. s4ql computes under a false condition only the CTEs that the join itself names.

### Open for bodies in joins

- **A body that is a join is never merged.** It is computed whole, so no condition around it finds its rows by a key. Until then the join is written without the body.
- **A correlated subquery in a join costs the lookup in the table of a plain body,** also where it names only columns of another table of the join. The bodies that it does not name could be merged.
- **An `on` that names a later table can ask for more than a body of one row needs.** For `g join (select max(k) as m from l) as x on x.m > y.k join g as y on y.k = g.k`, the join is refused. Moving the condition into `where` and writing `on 1 = 1` gives the same rows.
- **A condition around a held body does not go into it.** `with x as (select g, count(*) as c from l group by g) select ... from g join x on x.g = g.k where g.k = ?` counts every group. The condition belongs in the body too.
- No generated check draws a correlated subquery in a join of a body. A search beside the tests ran 30,000 joins of bodies with correlated subqueries drawn into them, of which 8,658 gave rows and 5,959 were refused. It found two differences from SQLite, both of the kind above where SQLite computes a condition early. `TestEngine_joinedBody` has eleven.
- What the model of the checks does not hold is compared with SQLite's rows alone: `distinct` and window functions around such a join, `in` of a subquery inside a body that is not merged, and a join of bodies inside a body.
- Bodies in subqueries, comma joins, `right join`, `full join`, and `using` stay refused, as for tables.
- Mutation testing of the new code, in the workflow in CI.
