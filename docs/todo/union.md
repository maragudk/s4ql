# Compound selects: `union all` and `union`

`union` and `union all` are item 5 of [the next forms](next-forms.md), and are [built](#union-all-and-union-2026-12-24). `intersect` and `except` stay refused, and their messages give a rewrite with `union`.

## `union all` and `union`, 2026-12-24

`select ... union all select ...` and `select ... union select ...` run, with up to 500 `select`s, called arms, and with the two operators mixed. A compound can be the statement, the body of a common table expression, or a subquery alone in `from`. An `order by` and a `limit` after the last arm are those of the whole compound. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), how the engine does it in the [engine's README](../../internal/engine/README.md#compounds), and the checks in [How it is tested](../../internal/engine/README.md#how-it-is-tested) and in the [generator's README](../../internal/sql/stmt/stmttest/README.md#compounds).

### Decisions

- **Each arm runs as the statement that it is.** It chooses its own access and draws its own direction, and every form that runs alone runs as an arm, but for one that calls `randomblob`. So the rules of a `select` hold in an arm without a second set of them.
- **The arms run one after the other, in the order of the text,** and each starts when its first row is asked for. `union all` without an `order by` stores no row of its own. The rows of an earlier arm come before the error of a later one.
- **A `union` is a `distinct` of the rows of its arms, and an `order by` is that of a `select` over a body.** Both use the code that was there, and their spools share the statement's `Options.SpoolLimit`. Both read every arm before the first row. A `union` of more than 999 columns is refused, as a `distinct` is.
- **The operators group from the left, as in SQLite.** In `a union b union all c` the rows of `a` and `b` are compared, and those of `c` come after them, equal or not. In `a union all b union c` the rows of all three are compared.
- **A `union` without an `order by` gives its rows sorted in a direction that is drawn.** SQLite gives them in ascending order, and does not promise it.
- **A `limit` requires every result column in the `order by`.** No key tells the rows of two arms apart. Rows that tie in every column are equal, so it does not matter which of them the `limit` takes. The refusal names the columns that are missing.
- **What compares values needs one type in every arm.** `union` and `order by` refuse a column with an integer in one arm and a text or a real in another, and so does whatever compares the column around a compound in a body. `union all` as a statement gives each value with its type, as SQLite does. NULL alone has no type and stands beside any.
- **A compound in a body refuses a column with reals in one arm, alone or beside blobs, and an integer in another,** also with `union all`. SQLite turns the integers into reals where the first arm that has a column's type has a real, and in an expression sometimes not. Other mixes run, such as `select * from (select 1 as a union all select 'x')`, and so does an arm that has both itself, such as `case when k = 1 then 1 else 2.5 end`, beside one of integers. A value that can have several types, such as `coalesce(r, 'n/a')`, counts as one that can be an integer.
- **A refusal for several types says to write what gives SQLite's rows, or that no rewrite is known.** The type of each arm decides it:
  - With integers, texts, and blobs, or with reals, texts, and blobs, a result column for each type, with `null` in the arms without it, is exact: values of two types are never equal. In the `order by`, the column of the blobs comes first, then that of the texts, then that of the numbers, all in one direction. `null` sorts first, so this is SQLite's order.
  - With integers beside reals, no rewrite as one statement is known to give the same values. SQLite takes 1 for equal to 1.0 and shows the last of the two that it reads. The message says to run each `select` in a statement of its own. It also gives the rewrite with `cast(a as real)`, for the case where reals can stand for the integers and no integer is beyond 2^53. The other types then have a column of their own. Two columns for the numbers would not do, since 1 and 1.0 would no longer be equal.
  - The same advice follows a refusal around a compound in a body, such as `where v = 1` on a column with integers and texts.
- **`union all` in a body is merged, and `union` and a compound with a `limit` are streamed.** The conditions around a merged compound filter the rows that the arms give. They are not moved into the arms, so they find no row there by a key. Moving them is [open](#open).
- **An `order by` takes a name or a position.** A name is looked up in the arms from the first, as in SQLite: `select k from t union all select h as n from t order by n` sorts by the first column. A name with its table, as in `order by t.k`, is the first result column that is this column, in the first arm that has one. An expression or a value is refused, and the message says to order by its position. SQLite takes one that is a result column of some arm.
- **The names of the result are those of the first arm.** The declared types are those of the first arm for a compound that is the statement, and those of the last arm for one in a body. Both are SQLite's.
- **`randomblob` in an arm is refused.** The message says to call it in a `select` around the compound where every arm calls it for the same column, with `union all` also for `union`, since SQLite drops no row there. Otherwise it says to run each `select` alone.
- **`intersect` and `except` are refused with a rewrite that is exact also with NULL.** `a intersect b` is `select a from (select a, 1 as select_no from ... union select a, 2 from ...) group by a having count(*) = 2`, and `except` has `having max(select_no) = 1`. The shorter `in` and `not in` are right only for one column of one type without NULL, and the message says so. The operators group from the left, so where several arms stand before the operator, the first `select` of the rewrite reads all of them.
- **A statement has 1,000 `select`s at most,** where a common table expression counts once for each `select` that reads it. Without the limit, each expression that reads the one before it in two arms would double the arms that run.
- **SQLite's errors of the parse come from the pass:** `ORDER BY clause should come after UNION not before`, the same for `LIMIT`, and `too many terms in compound SELECT` from the 501st arm.
- **The event says what each arm read,** in `statement.arms` and the attributes under it. It has no direction for an arm. The model of the checks accepts the rows in each direction that an arm can take, so it needs none.
- **The profile `union` has slot 40 of `stmttest.Slots`,** and its shard is 38 of 38. Slots 35, 38, and 39 are reserved.
- **The profile `cte` has another statement for its refusal of a compound:** a compound as the value of a scalar subquery, since one in a body now runs. This text alone moved the digest of `cte`.

### Known differences from SQLite

In all but the first and the last, s4ql gives an error where SQLite gives rows. `t` has the columns `k`, its primary key, `h`, and `s`.

- **The sign of a zero that a `union` shows.** `select 0.0 union select -0.0` gives 0.0, and SQLite gives -0.0. The two are equal, and s4ql shows the first that the arms give, as a [`distinct`](distinct.md) does. Each arm draws its direction, so for `select r from t union select r from t`, with both zeros in `r`, the sign can differ between two runs.
- **A `limit` behind which an arm fails.** `select k from t union all select k from t where s || s || s <> 'q' order by k limit 1`, where a later `s` is too long to repeat three times: SQLite reads each arm in the order of `k` and stops after one row. s4ql reads both arms whole and gives `string or blob too big`. The same holds with `union`.
- **A condition around a compound.** `select w from (select k, s || s || s as w from t union all select k, s from t) as x where k = 1`, where the `s` of another row is too long: SQLite moves the condition into each arm. s4ql fails when it reaches the other row. The same holds with `union`.
- **A column of a body that nothing names.** `select k from (select k, s || s || s as w from t union all select k, s from t) as x`, where an `s` is too long: SQLite leaves out the column. s4ql computes it and gives `string or blob too big`.
- **The differences of every `select`** hold in an arm too. `select k from t union all select 6 / h from t` fails on an `h` of 0, where SQLite gives NULL.
- **The last bits of a real `sum` or `avg` over a `union` in a body.** The aggregate takes the rows in the direction drawn for the `union`, as over [every streamed body](cte.md). SQLite gives them in ascending order.

### Limits found, not of this step

- An aggregate or an expression over a column of a body that is NULL in every row counts as an integer. So `select max(n) from (select null as n) union select 'a'` is refused for its types, where SQLite gives both rows. `select n from (select null as n) union select 'a'` runs.

- `cast(a as real)`, in the refusals of integers beside reals, rounds an integer beyond 2^53, and a `union` can then drop two that differ. It also makes `v / 2` around the compound a division of reals. The message names both conditions.

### Open

- **Conditions around a compound do not reach the arms.** With `x` as `select * from t union all select * from archive`, `select * from x where k = ?` reads both tables whole. Until then, write the condition in each arm.
- A compound inside `in (...)`, `exists`, or a scalar subquery. Each is refused, with a rewrite or with the advice to run the compound first, and, for a compound that names a column of the statement around it, to run it for each row.
- A compound in a body beside another table. This waits for the steps of [cte.md](cte.md) on joins.
- `with recursive`, whose body is a compound; see [cte.md](cte.md).
- `values` as an arm. Its refusal says to write a `select` without `from` for each row.
- Mutation testing of the new code, in the workflow in CI.
