# Common table expressions

**Agreed** with Markus on 2026-12-23. Markus asked "Should we maybe tackle CTEs after?" and, shown the research's order with recursive CTEs as its fourth step, said: "Maybe leave out recursive CTEs for now." So `with recursive` stays refused. No single statement replaces it, and its refusal says to read a tree level by level.

A CTE and a subquery alone in `from` are [built](#a-cte-or-a-subquery-alone-in-from-2026-12-23). **The order of the rest,** decided by the lead from the research:

1. [`coalesce` and `case`](expressions.md#case-coalesce-ifnull-nullif-and-iif), built on 2026-12-23. A `left join` to a grouped CTE needs `coalesce`, since a missing group gives NULL.
2. A CTE as a join's first table.
3. A CTE as a later table of a join, or used twice. This needs a spool with a lookup, and is the open case of an inner table without a key in [joins.md](joins.md).

A statement that joins two CTEs of one `with` comes with the last two steps. Markus on 2026-12-23: "Add multiple CTEs to the list?"

**Research:** [cte-2026-12-23.md](../research/cte-2026-12-23.md).

## A CTE or a subquery alone in `from`, 2026-12-23

`with x as (select ...) select ... from x` and `select ... from (select ...) as x` run, also in each other and with several CTEs in one `with`. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#a-cte-or-a-subquery-in-from), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#a-cte-or-a-subquery-in-from).

### Decisions

- **A plain body is merged, and every other one is streamed.** A condition around a merged body can then find its rows by a key, and a streamed body stores nothing of its own.
- **A plain body can be a join of up to eight tables, and is merged too.** The conditions of the `on` of its inner joins then come after those of its `where` and before those of the `select` around it, and a left join keeps its `on`. So `select v from (select t.k, w.v from t join u on u.t = t.k left join w on w.k = u.k) as x where k = 1` finds its row of `t` by the key. An `on` that names a later table is refused in a body as elsewhere. A join with an aggregate, `group by`, `distinct`, or `limit` is streamed, and no condition around it goes into it.
- **A `limit` around a body requires an `order by` on what tells the body's rows apart.** The rows have no primary key, so the engine derives one from the body: the primary keys of its tables, its grouping terms, or the list of its `distinct`. The body's own `order by` does not count, since rows that tie in it have no order. The refusal names the columns that the `order by` lacks, and says when the body must list them first.
- **`randomblob` in a body is refused.** SQLite computes such a column once, or again each time the `select` around it names the column, as its planner chooses. So one column of one row can show two values. A streamed body would give each value once, but not always SQLite's answer.
- **`order by` without `limit` in a body is refused,** since SQLite keeps that order only sometimes.
- **A CTE that nothing reads is parsed and its arguments are measured,** but its names are not looked up, as in SQLite. A form in it that s4ql does not support is refused, with the advice to leave out the CTE.
- **The event says how each body ran.** `statement.bodies` has `merged` or `streamed` for each, the innermost first; `statement.bodies.rows` has the rows that the streamed ones gave, and `statement.bodies.direction` the directions drawn for them. The attributes of the table and its access are those of the innermost `select`. A body has no span of its own.
- **The profile `cte` has slot 28 of `stmttest.Slots`.** `Profiles` lists only the slots that are filled, so the shard of `cte` is 29 of 35.
- **A body column can have values of several types,** such as `coalesce(i, 1.5)`, which no column of a table has. The engine gives it a type of its own (`expr.ColumnNumber` and `expr.ColumnMixed`), and refuses to compare, sort, or group by it, as for the expression itself, whether the body is merged or streamed.
- **An `or` of a body stays one condition** when the body is merged, so `where (a or b) and c` keeps its parentheses. `or`, `like`, `case` and its functions, and `count(distinct x)` run in a body and around one, and change nothing about which bodies are merged.
- **`TestConn_differential` runs 160 sequences of `cte`,** eight times those of a plain profile. A division by zero over a merged body comes about 0.11 times a sequence, with this generator and with the two before it, and the first 120 sequences happen to reach it 4 times, a floor of 1. The first 160 reach it 11 times, a floor of 3. The other floors of `cte` in that test are a third of the counts of the same run.
- **A sum over a body can overflow in SQLite and not in s4ql,** as over a table, where the running total passes the largest integer in the order that SQLite's planner chose and not in s4ql's. `judgeBody` takes s4ql's rows only if SQLite gives the same rows by the primary key or by an index, in one direction or the other (`sumsOtherwise`). Two of 1,000 sequences meet it, neither of them in a default run.
- **The text for `with` in `stmttest.InsertRefused` is now `with w as (select 1) insert ...`,** since a CTE before a `select` runs. This text alone moved the digest of the profile `inserts`.

### Known differences from SQLite

In each but the first two, s4ql gives an error where SQLite gives rows. In none does it give other rows. `t` has the columns `k`, its primary key, `g`, `h`, and `s`.

- **A `limit` on a `distinct` with an `order by` of its whole list, over a merged body,** as over a table: `select distinct 1 as x from (select s || s || s as w from t) as y where w <> 'q' order by x limit 1`, where a later `s` is too long. SQLite groups here, and reads the whole group before it gives its row, so it gives `string or blob too big`. s4ql gives the row and stops, as the [roadmap](../roadmap.md#reading) has it for `distinct`. The same holds for `select distinct g from t where s || s || s <> 'q' order by g limit 1` with an index on `g`, without a body. A streamed body is read whole.
- **A `limit` on groups with a `sum`,** as over a table: `select g, sum(h) as n from t group by g order by g desc limit 1`, where the sum of a group behind the first overflows. SQLite can form every group and then sort them, and gives `integer overflow`. s4ql gives the row and stops.
- **A sort around a body that has the order already.** `select w from (select k, s || s || s as w from t order by k limit 3) as x order by k limit 1`, where a later `s` is too long to repeat three times: SQLite leaves out the outer sort and gives the first row. s4ql reads the body whole and gives `string or blob too big`.
- **A condition that SQLite moves into a body.** `select w from (select g, max(s || s || s) as w from t group by g) as x where g = 1`, where an `s` of another group is too long: SQLite reads the group 1 alone and gives its row. s4ql fails when it reaches the other group.
- **A condition that SQLite finds false before it reads a row.** `select c from (select count(*) as c, sum(h) as n from t) as x where c = 1 and c < c`, where the sum overflows: SQLite puts 1 for `c` in the second condition and runs nothing. s4ql runs the body and gives SQLite's `integer overflow`.
- **A column of a streamed body that nothing names.** `select k from (select k, s || s || s as w from t order by k limit 3) as x order by k desc`, where an `s` is too long: SQLite leaves out the column and gives the rows. s4ql computes it and gives `string or blob too big`.
- **An `exists` around a streamed body that finds nothing** reads the body, too. SQLite makes a join of an `exists`, and its planner decides which of the two it reads first, so the error of the body comes in some statements only.
- **A comparison with NULL around a streamed body** reads the body, since SQLite runs it and gives its error. So `select h from (select h, k from t order by k limit 2) as x where h / h <> 3 and k > null` fails on an `h` of 0, where the same select of a table reads no row and gives none, as SQLite does for both.
- **The differences of every `select`** hold in a body too. `select n from (select 6 / h as n from t order by k limit 3) as x` fails on an `h` of 0, where SQLite gives NULL.

An aggregate around a streamed body takes its rows in the direction drawn for the body, so the last bits of a real sum, and the sign of a zero that a group shows, can differ between two runs. Each is SQLite's answer for that order.

A syntax error after two names of one `with` comes before `duplicate WITH table name`, which SQLite gives while it parses.

### Limits found, not of this step

- An `order by` must spell a grouping column as `group by` does.
- Two spellings of one expression in a `distinct` count as two, so a `limit` asks for both.

### Open

- `hex(x)` of a body column of texts and blobs, such as `coalesce(s, b) as x`, is refused, where `hex(coalesce(s, b))` runs. The same holds for `length`, `octet_length`, and `substr`.
- A CTE or a subquery in `from` inside a scalar subquery or `exists`.
- A `with` before an `insert`, an `update`, or a `delete`.
- What the model does not hold: columns of blobs in a body, `exists` in a list, two columns of one name, and an expression that a merge would make larger than 1,000 terms.
- `pair.checkBody`, which judges the bodies of `FuzzSQL` that no profile wrote, compares the rows without their order and takes any overflow or `string or blob too big` that SQLite alone gives.
- Mutation testing of the new code, in the workflow in CI.
- **The advice for a left join without a lookup in a merged body.** Where the equality that would find the right table is in the `on` of a later inner join of the body, the refusal calls it the `WHERE`, because a merge moves that `on` there. If it is the only condition of that `on`, moving it as the advice says leaves the later join without one. The other rewrite of the same message, `JOIN`, works.

## What a refusal beside another table says to write, 2026-12-24

The hunt for faults across features found that the advice for a body after a `left join` gave other rows than SQLite (finding 3): `write its table in its place` puts `coalesce(title, '-')` in the place of the name, and it is then computed in a row without a match too. `stmt.bodyInJoin` now reads what the body shows and how the join names it. The [names of the checks](../../internal/sql/stmt/README.md#names-of-the-checks) have each message.

- **After a `left join`,** each value that the body computes is to be written as `case when x.k is not null then ... end`, with a column `k` of the table's primary key. SQLite gives NULL for it in a row without a match. A `where` or an `on` that tests such a value for NULL is to test the key, if the value is a literal or a `coalesce` with one: no `is null` in a `where` takes a `case`.
- **A name can stand for another value in the table.** For `(select p, coalesce(v, '-') as v from c) as x`, `x.v` is another column once the table is in the place of the body, and no error says so. So the advice says to write what the list has for each name, in every clause, wherever the `select` around it names such a column or has a `*` that shows it.
- **A literal of the list in `order by` or `group by`** would be a position there, so the advice is two statements.
- **An alias** that `where`, `group by`, or an expression in `order by` names is to be written as its value, if no column of the `from` of its `select` has the name. The table can have a column of that name, which all but a lone term of `order by` take before the alias, and an alias of the body is no name in the `select` around it. Where the name is also a column, as in `select lower(x.v) as v ... group by v`, it is the column, and what the list has for that is to be written.
- **A column of the body outside its `group by`,** as in `select p, v, max(k) from c group by p`, is taken by SQLite from the row of the `max`, and a condition on it in the `where` of the rewrite would leave out rows before the `max`. So it gets two statements, and so does a body whose `group by` names an alias that the table could have as a column.
- **A body with `group by`** is to be joined and grouped, with its own `where` and `having`, and with a condition on its aggregate in `having`. After a `left join`, beside another body that is not plain, with a third table, and where the `on` of a `left join` names the aggregate, the advice is two statements.
- **A join on the aggregate or on another computed value alone** has no general rewrite, since the engine finds no rows by such a value, and the message says so. So it does for an `exists` or another subquery of a body after a `left join`, which no `case` takes. Where the `select` names no other column of the body, as for the latest row of each group, the message names the `in` that gives the rows if no two rows of the body have one value there.
- **`k in (?, ?)` for a body with a `limit` or a `distinct`** gives each row of the other table once, so the message now says to put the rows of the two together in the application, and comes only for a join by an equality. Under an aggregate, `group by`, `distinct`, or `limit`, the advice is to do that in the application too.
- **A body of one row,** such as `select max(k) from c` or `select 6 as low`, gives its values as arguments, also under an aggregate, but not beside a `left join`, which can keep its row.
- **The rule errs on the side of two statements.** The pass knows no tables, so it takes a bare name for the body's column of that name.

The profile `cte` draws the new forms. A statement that follows the advice on a body beside another table has the refused one in `Call.Rewrites`, and `TestDifferential` compares the rows that SQLite gives for the two. Before, no check did. A search of 36,000 drawn joins, with aliases, followed the advice by rule: 13,623 rewrites ran, each with SQLite's rows for the refused statement, 5,399 were refused for another reason, mostly a missing lookup, and 16,978 were two statements.

**Open:** after `right join`, `select *` shows the columns in another order once the tables are swapped, as in [joins.md](joins.md). A bare name that only the body has can be ambiguous once the table is there, which SQLite and s4ql report as an error. The elements of an `in` list beside a column of a CTE that is a computed text, as in `s in ((k = 1), 'a')`, get the advice for a column of texts. An `order by` of a computed value in a join leads to a second refusal, which asks to add the value to the list. So does a condition of the list that is compared with 1 or 0, as in `x.big = 1` for `v = 'x' as big`.
