# Compound selects: `union all` and `union`

`union` and `union all` are item 5 of [the next forms](next-forms.md), and are [built](#union-all-and-union-2026-12-24). `intersect` and `except` stay refused.

## `union all` and `union`, 2026-12-24

`select ... union all select ...` and `select ... union select ...` run, with up to 500 `select`s, called arms, and with the two operators mixed. A compound can be the statement, the body of a common table expression, or a subquery alone in `from`. An `order by` and a `limit` after the last arm are those of the whole compound. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#compounds), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#compounds).

### Decisions

- **Each arm runs as the statement that it is.** It chooses its own access and draws its own direction, unless [what reads its rows](aggregates.md#read-forward-at-every-level-2026-12-25) needs them forward, and every form that runs alone runs as an arm, but for one that calls `randomblob`. So the rules of a `select` hold in an arm without a second set of them.
- **Of equal rows, a `union` shows that of the last arm (Markus, 2026-12-25),** as SQLite does. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions). Only a zero of a real can tell two equal rows apart, so a row with one carries the number of its arm in the spool, and a later arm replaces it there. That takes no more memory than one row for each key.
- **The arms run one after the other, in the order of the text,** and each starts when its first row is asked for. `union all` without an `order by` stores no row of its own. The rows of an earlier arm come before the error of a later one.
- **A `union` is a `distinct` of the rows of its arms, and an `order by` is that of a `select` over a body.** Both use the code that was there, and their spools share the statement's `Options.SpoolLimit`. Both read every arm before the first row, and so does [a body with a `union all` after a `union`](#the-order-of-a-union-b-union-all-c-2026-12-27). A `union` of more than 999 columns is refused, as a `distinct` is.
- **The operators group from the left, as in SQLite.** In `a union b union all c` the rows of `a` and `b` are compared, and those of `c` stand beside them, equal or not, [in an order of its own](#the-order-of-a-union-b-union-all-c-2026-12-27). In `a union all b union c` the rows of all three are compared.
- **A `union` without an `order by` gives its rows sorted in a direction that is drawn.** SQLite gives them in ascending order, and does not promise it.
- **A `limit` requires every result column in the `order by`.** No key tells the rows of two arms apart. Rows that tie in every column are equal, so it does not matter which of them the `limit` takes.
- **What compares values needs one type in every arm.** `union` and `order by` refuse a column with an integer in one arm and a text or a real in another, and so does whatever compares the column around a compound in a body. `union all` as a statement gives each value with its type, as SQLite does. NULL alone has no type and stands beside any.
- **A compound in a body refuses a column with reals in one arm, alone or beside blobs, and an integer in another,** also with `union all`. SQLite turns the integers into reals where the first arm that has a column's type has a real, and in an expression sometimes not. Other mixes run, such as `select * from (select 1 as a union all select 'x')`, and so does an arm that has both itself, such as `case when k = 1 then 1 else 2.5 end`, beside one of integers. A value that can have several types, such as `coalesce(r, 'n/a')`, counts as one that can be an integer.
- **A refusal for several types has a known rewrite for some types.** The type of each arm decides it:
  - With integers, texts, and blobs, or with reals, texts, and blobs, a result column for each type, with `null` in the arms without it, is exact: values of two types are never equal. In the `order by`, the column of the blobs comes first, then that of the texts, then that of the numbers, all in one direction. `null` sorts first, so this is SQLite's order.
  - With integers beside reals, no rewrite as one statement is known to give the same values. SQLite takes 1 for equal to 1.0 and shows the last of the two that it reads. Each `select` runs in a statement of its own. `cast(a as real)` will do where reals can stand for the integers and no integer is beyond 2^53. The other types then have a column of their own. Two columns for the numbers would not do, since 1 and 1.0 would no longer be equal.
  - The same holds for a refusal around a compound in a body, such as `where v = 1` on a column with integers and texts.
- **`union all` in a body is merged, and `union` and a compound with a `limit` are streamed.** The conditions around a merged compound filter the rows that the arms give. They are not moved into the arms, so they find no row there by a key. Moving them is [open](#open).
- **An `order by` takes a name or a position.** A name is looked up in the arms from the first, as in SQLite: `select k from t union all select h as n from t order by n` sorts by the first column. A name with its table, as in `order by t.k`, is the first result column that is this column, in the first arm that has one. An expression or a value is refused, and its position runs. SQLite takes one that is a result column of some arm.
- **The names of the result are those of the first arm.** The declared types are those of the first arm for a compound that is the statement, and those of the last arm for one in a body. Both are SQLite's.
- **`randomblob` in an arm is refused.**
- **`intersect` and `except` are refused.** A known rewrite is exact also with NULL: `a intersect b` is `select a from (select a, 1 as select_no from ... union select a, 2 from ...) group by a having count(*) = 2`, and `except` has `having max(select_no) = 1`. The shorter `in` and `not in` are right only for one column of one type without NULL. The operators group from the left, so where several arms stand before the operator, the first `select` of the rewrite reads all of them.
- **A statement has 1,000 `select`s at most,** where a common table expression counts once for each `select` that reads it. Without the limit, each expression that reads the one before it in two arms would double the arms that run.
- **SQLite's errors of the parse come from the pass:** `ORDER BY clause should come after UNION not before`, the same for `LIMIT`, and `too many terms in compound SELECT` from the 501st arm.
- **The event says what each arm read,** in `statement.arms` and the attributes under it. It has no direction for an arm. The model of the checks accepts the rows in each direction that an arm can take, so it needs none.
- **The profile `union` has slot 40 of `stmttest.Slots`,** and its shard is 38 of 38. Slots 35, 38, and 39 are reserved.
- **The profile `cte` has another statement for its refusal of a compound:** a compound as the value of a scalar subquery, since one in a body now runs. This text alone moved the digest of `cte`.

### Known differences from SQLite

In each of these, s4ql gives an error where SQLite gives rows. `t` has the columns `k`, its primary key, `h`, and `s`.

- **A `limit` behind which an arm fails.** `select k from t union all select k from t where s || s || s <> 'q' order by k limit 1`, where a later `s` is too long to repeat three times: SQLite reads each arm in the order of `k` and stops after one row. s4ql reads both arms whole and gives `string or blob too big`. The same holds with `union`.
- **A condition around a compound.** `select w from (select k, s || s || s as w from t union all select k, s from t) as x where k = 1`, where the `s` of another row is too long: SQLite moves the condition into each arm. s4ql fails when it reaches the other row. The same holds with `union`.
- **A column of a body that nothing names.** `select k from (select k, s || s || s as w from t union all select k, s from t) as x`, where an `s` is too long: SQLite leaves out the column. s4ql computes it and gives `string or blob too big`.
- **The differences of every `select`** hold in an arm too. `select k from t union all select 6 / h from t` fails on an `h` of 0, where SQLite gives NULL.

### Limits found, not of this step

- An aggregate or an expression over a column of a body that is NULL in every row counts as an integer. So `select max(n) from (select null as n) union select 'a'` is refused for its types, where SQLite gives both rows. `select n from (select null as n) union select 'a'` runs.

- `cast(a as real)`, a known rewrite for integers beside reals, rounds an integer beyond 2^53, and a `union` can then drop two that differ. It also makes `v / 2` around the compound a division of reals.

### Open

- **Conditions around a compound do not reach the arms.** With `x` as `select * from t union all select * from archive`, `select * from x where k = ?` reads both tables whole. Until then, write the condition in each arm.
- A compound inside `in (...)`, `exists`, or a scalar subquery. Each is refused.
- `with recursive`, whose body is a compound; see [cte.md](cte.md).
- `values` as an arm.
- Mutation testing of the new code, in the workflow in CI.

## The order of `a union b union all c`, 2026-12-27

Two answers were not those of any path of SQLite's: what a body of such a compound decides by its order, and an integer `sum` over a join with a `union all`. The code is in `compound.go`, `joinedbody.go`, and `sum.go`.

### Decisions

- **In a body, the rows come sorted by every column, those of every arm.** SQLite 3.55.0 runs a compound that has a `union` and a `union all` as a merge of its arms, each sorted by every column, ascending and by the bytes of a text. Of equal rows, those of the earlier arm come first. It reads so in a common table expression, a subquery in `from`, and a body that it holds, whatever its planner chooses, so s4ql does too (`level.sortsArms`). With `x` as `(select a, z from t where k < 2 union select a, z from t where k = 2 union all select a, z from t where k = 3)`, the zero of `select distinct z from x`, of a `min`, and of a group is SQLite's, and so is whether a `sum` overflows.
- **Such a body is no longer merged, and its later arms are held.** Their rows count against `Options.SpoolLimit`, where only those of the `union` did, and all are read before the first row. An error of a later arm therefore comes before every row.
- **A statement still gives the rows of `c` last,** as they come, and holds none of them. So does the `select` of an `insert`. Without an `order by` their order is [open](../roadmap.md#order-of-rows-and-expressions), and in an `insert` it decides which of two rows that meet on a key is stored. SQLite gives them sorted there too: see the open item below.
- **SQLite sorts the arms as well,** and so decides which row stands for a group in an arm. `GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX` is now refused in each arm of such a compound, as in those of a `union`, and in a statement as in a body.
- **An integer `sum` over a body with a join of a `union all` fails where any order of its rows overflows.** SQLite writes such a join once for each arm where another `select` reads it, and adds the rows of one arm before those of the next. Whether it does depends on the statement, so s4ql adds the values above 0 and those below apart (`sum.addInAnyOrder`): one of the two overflows exactly where some order of the rows does. It gives SQLite's `integer overflow`. Any other sum is the same in every order.
- **An integer `avg` over such a join runs as before.** With 4 to 1,000 values and thousands of orders of them, SQLite gave the same bits in each.

### Known differences from SQLite

- **`integer overflow` where SQLite has a sum.** `select sum(v) from (select x.v from p join (select 1 as a, 5000000000000000000 as v union all select 1, -5000000000000000000 union all select 2, 5000000000000000000) as x on x.a = p.k union all select -1)`, where `p` has the keys 1 and 2, fails in s4ql and not in SQLite, whose order keeps the total small. It is the difference `joined-total` of the registry.

### Checks

- **By hand:** `TestEngine_compoundMixed` and `TestEngine_joinedBodySum`.
- **The profile `unionorder`** of `stmttest`, in slot 65, draws such selects, and groups whose record is too long, in the four generated checks. [Its README](../../internal/sql/stmt/stmttest/README.md#the-order-of-a-union-beside-a-union-all) has the forms and the judge. The slots from 64 on have the seeds from 2^62 + 2^40.
- **Five planted bugs,** found by 255 (`unionAllLast`), 96 (`armsUnsorted`), 245 (`sumsOneOrder`), 701 (`longGroupsRefused`), and 662 (`longGroupsGiven`) of 1,000 seeds, in the [engine's README](../../internal/engine/README.md#how-it-is-tested).
- **Five least counts of the profile `union` fell in the recount of 2026-12-27,** by the change itself: "rows before the error of a compound" from 51 to 49, 71 to 66, and 28 to 27, since the error of a later arm comes before the rows in such a body, and "compound whose rows can come in several orders" by one. No number in a `.kinds` file fell.
- **A search of its own, not committed:** 45,000 statements over compounds of both operators and 30,000 over joins with a `union all`, on tables with zeros of both signs and integers near the limits, against SQLite. 33,799 gave the same rows and 10,745 the same error, 277 failed in s4ql alone, and s4ql refused most of the others. None gave another value. A sign that differed was on another path of SQLite's each time, and rows where SQLite fails came of another path or of the order of a `row_number()` in the body. In a third search, of 4,000 inserts of the rows of such a compound with an `on conflict`, 903 left another state than SQLite's, by the open item on them below.

### Open

- **An `insert ... select` of a compound with a `union` and an `on conflict`.** By the rule of the [roadmap](../roadmap.md#order-of-rows-and-expressions), two rows that meet are inserted in the order drawn for the `select`. The reason was that SQLite's planner chooses its order. Of a compound with a `union` it always inserts the rows in ascending order. So `insert into d (a, v) select 1, v from t where k = 1 union select 1, v from t where k = 2 on conflict (a) do update set v = excluded.v` always keeps the greater `v` in SQLite, and either in s4ql. s4ql could read these in SQLite's order, or refuse them.
- **A `row_number` in the body orders it in SQLite.** `select sum(v) from (select v, row_number() over (order by a) as n from x)` reads the rows in the order of the window in SQLite, and in that of the table or the compound in s4ql, so an overflow can come in one alone. It is [written down](aggregates.md#window-functions-2026-12-24) for a table, and holds for every body. A sum in any order would turn it into an error.
- **An integer `avg` over some millions of such rows near the limits of `int64`** can differ from SQLite's. After an overflow both add up with a correction, which is exact until it passes 2^53. That takes about two million values near 2^63. In an example of 18 million values of both signs beside 3,000 ones, worked out by hand and not run, SQLite's order loses the ones and s4ql's keeps them. s4ql would have to give an error where the correction gets that far.
- **SQLite's sort of an arm has a record of its own,** which can be over the length limit of 1 GB where each value fits, such as that of an arm `select distinct s`, which has the value twice. s4ql gives the rows. In a statement, whose later arms s4ql does not sort, it also gives those of an arm with two long columns. It is the difference `sorted-record` of the registry, which a compound of `union` alone has too.
