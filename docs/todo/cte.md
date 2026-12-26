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

- **A plain body is merged, and every other one is streamed.** A condition around a merged body can then find its rows by a key, and a streamed body stores nothing of its own. A body with a [window function](aggregates.md#window-functions-in-a-body-2026-12-24) is streamed.
- **A plain body can be a join of up to eight tables, and is merged too.** The conditions of the `on` of its inner joins then come after those of its `where` and before those of the `select` around it, and a left join keeps its `on`. So `select v from (select t.k, w.v from t join u on u.t = t.k left join w on w.k = u.k) as x where k = 1` finds its row of `t` by the key. An `on` that names a later table is refused in a body as elsewhere. A join with an aggregate, `group by`, `distinct`, or `limit` is streamed, and no condition around it goes into it.
- **A `limit` around a body requires an `order by` on what tells the body's rows apart.** The rows have no primary key, so the engine derives one from the body: the primary keys or the [unique sets](schema.md#orders-by-a-unique-set) of its tables, its grouping terms, or the list of its `distinct`. The body's own `order by` does not count, since rows that tie in it have no order. The refusal names the columns that the `order by` lacks, and says when the body must list them first.
- **`randomblob` in a body is refused.** SQLite computes such a column once, or again each time the `select` around it names the column, as its planner chooses. So one column of one row can show two values. A streamed body would give each value once, but not always SQLite's answer.
- **`order by` without `limit` in a body is refused,** since SQLite keeps that order only sometimes.
- **A CTE that nothing reads is parsed and its arguments are measured,** but its names are not looked up, as in SQLite. A form in it that s4ql does not support is refused, with the advice to leave out the CTE.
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
- **A `limit` on groups with a `sum`,** as over a table: `select g, sum(h) as n from t group by g order by g desc limit 1`, where the sum of a group behind the first overflows. SQLite can form every group and then sort them, and gives `integer overflow`. s4ql gives the row and stops.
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
- A `with` before an `insert`, an `update`, or a `delete`.
- What the model does not hold: columns of blobs in a body, `exists` in a list, two columns of one name, and an expression that a merge would make larger than 1,000 terms.
- `pair.checkBody`, which judges the bodies of `FuzzSQL` that no profile wrote, compares the rows without their order and takes any overflow or `string or blob too big` that SQLite alone gives.
- Mutation testing of the new code, in the workflow in CI.
- **The advice for a left join without a lookup in a merged body.** Where the equality that would find the right table is in the `on` of a later inner join of the body, the refusal calls it the `WHERE`, because a merge moves that `on` there. If it is the only condition of that `on`, moving it as the advice says leaves the later join without one. The other rewrite of the same message, `JOIN`, works.

## What a refusal beside another table says to do, 2026-12-25

A body in a join is refused, and an agent follows the message without a person. A rewrite that runs and gives other rows is then a wrong answer that nothing reports. The first messages described rewrites for many forms, and each review found another statement for which one of them was wrong. So the message now writes a statement only for the forms on a list, and says for every other form that no rewrite is known.

- **The list.** A body is `select` with columns of one table under their own names, or `*` alone, and an optional `where` of plain conditions: comparisons of a column with a column, a literal, or an argument, `is null`, `is not null`, and `in` of a list, with `and` and `or`. The joins are `join` and `left join`, each `on` of plain conditions with an equality on its table, and `where` has plain conditions too. No other `select` is in the statement. [The README of the statement pass](../../internal/sql/stmt/README.md#a-body-beside-another-table) has the whole list, and `rewriteBodies` in `internal/sql/stmt/rewrite.go` the reason for each part.
- **The message holds the statement itself,** and the order of its arguments where that changes, so nothing is left to read into a description. `with x as (select k, a from p where a = 1) select x.k, c.v from x join c on c.p = x.k` gets `select x.k, c.v from p as x join c on c.p = x.k where x.a = 1`. It also says what the schema decides, which the pass does not know: that each join needs a key or an index, and that a `limit` needs the primary keys, or unique sets without `null`, in `order by`. The message therefore has the text of the statement in it, with its literals.
- **Every other form gets one message:** `no rewrite as one statement is known to give these rows; in one transaction, run its SELECT and a SELECT for each other table as statements of their own, and do the joins and the rest of this statement, ..., on their rows in the application`. That holds for any statement, since it is what a join means.
- **An `on` or a `where` that computes a value is not on the list.** The search found that `... where y.h + 1 > 2 and y.h < 100` overflows in a row that the body leaves out. With the conditions of the body first, s4ql still computes the value for a row that a later join leaves out, and SQLite can test the `where` before the `on` of a `left join`, as both reviewers found. So `like`, a function, and arithmetic in `where` get the other message.
- **A name alone gets the name of its table in the statement,** `x.a` for `a`, unless every body has a `*`, and is on the list only where a wrong table then gives an error. `select a from (select p, a from c) as x join p ...` is an error in SQLite where `c` has no `a`, and would have read `p.a`.
- **What s4ql does not support in the body itself is said first,** since it stays when the body runs alone: `values`, `order by` without `limit`, a scalar subquery in the list, a column outside `group by`.

- **The reviews of 2026-12-25 took these forms off the list, and added a sentence.** A column `true` of a table is `column2` in a body, so a name such as `column2`, and a name alone in `order by` beside a `*`, can mean another column there. A column twice in `order by` or `group by`, as in `order by k, x.k` or a computed value twice, as in `group by k + 1, x.k + 1`, runs in SQLite and is refused once the engine knows the tables. `select z.*` over a table with another name is an error. The message now says that each column is named as its table spells it, since `select K from t` names it `K`. The advice to read a table by `k in (?, ?)` now names an `on` that is `k = v`, alone or with more conditions joined to it by `and`, since any other `on` can match more rows.
- **What is not supported in a later subquery** is said before the advice, too.

**What the list costs.** These forms have an exact rewrite in some statements, and get the other message all the same: a body with `union`, `group by`, `distinct`, `limit`, an aggregate, or a [window function](aggregates.md#window-functions-in-a-body-2026-12-24), and a window function around the bodies; a value or a column under another name in its list; a condition with a function, a `like`, or arithmetic; a body over a body or a join; a list of names after the name of a CTE; an `on`, a `where`, or an `order by` that computes a value; a subquery elsewhere in the statement; `distinct` with `order by`; a `limit` over groups; a name without its table, unless every table is a body with a list of columns, or no list has it and one table is left; and a name alone in `order by` beside a `*`. A form can be added to the list with the reason why it is exact and with a draw in `stmttest.DrawBesides`.

**How it is checked.** `stmttest.DrawBesides` draws joins on both sides of the list, with NULLs, equal rows, rows without a match, arguments, and values that fail for a row that a body leaves out. `TestEngine_besides`, the profile `cte` of `TestDifferential` and `TestConn_differential`, and, for the statement alone, `TestSimulation` read the message and do what it says. The rewrite must give SQLite's rows for the refused statement, in its order where `order by` decides it, on SQLite and on the engine, and the engine must not refuse it. For the other message they run each body and each table alone on the engine, and the rest of the statement over their rows. The planted bug `adviceComputes` puts a value of the list on the list, and the check finds it. `TestEngine_besidesForms` has each refused form by hand, with the four that were open: `s in ((k = 1), 'a')` over a computed text, a condition compared with 1 as in `x.big = 1`, a computed `order by`, and `having` over a column alone.

**Open:**

- **What the rewrite does not show.** A column in the list of a body that its table does not have and nothing reads, as in `(select k, missing from t)`, is an error in SQLite, and the rewrite runs. The pass knows no table.
- **What the engine refuses in every statement, it refuses in a rewrite too:** a comparison of an `integer` with a text, `x / 0`, an overflow, and a `limit` without the primary keys. For the last the message says what to add. With rows that tie, the added keys choose which of them the `limit` keeps.
- **An error for a row that `having`, the `limit`, or a later join leaves out** can come in SQLite and not in s4ql, as in `having x.s like '%' escape x.s`, and a sum of `real` values depends on the order of the rows. Both are so for a join of tables without a body.
- **An alias in the `where` of a body leads to a second refusal.** For `with x as (select p, coalesce(p, 0) as o from c where o > 1) ...`, the body run alone gives `alias in WHERE`. Only the table tells whether `o` is a column, and the pass knows none.
- **The advice to run each part alone reads whole tables,** unless the application reads the later ones by the values of the `on`, as the message says.
