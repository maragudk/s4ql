# Names

What the names in a statement stand for, across the pieces of work that use them. The order in which wrong names are reported and what an alias and a position stand for are in [joins.md](joins.md#step-7-names-in-sqlites-order-aliases-and-positions), and the rules are in [the roadmap](../roadmap.md#order-of-names).

## One column in two spellings

Built on 2026-12-24 on branch `hunt-fixes`, after [a search for differences from SQLite](../diary/2026-12-24-hunt-fixes.md) found that a grouped statement that wrote a column with its table in one clause and without it in another was refused.

- **A column with its table and without is one column.** `select t.g, g + 1, count(*) from t group by g having t.g > 0 order by t.g` runs, for one table and for a join, with the name of the table or its alias, inside expressions and aggregates, through the alias of a result column, and through a position.
- **How it is decided.** The statement pass knows no tables. It takes `t.n` and `n` for one column, since both can be right only if they are: a name without a table is that of the only table that has it. The engine then looks every name up, and gives SQLite's error where `n` is a column of two tables or `t` has none. So `a.n` and `b.n` stay two columns, also of a table joined with itself.
- **A column twice in one clause is refused,** in whatever writing: `group by g, t.g` gives `column named twice in GROUP BY; leave out the later one`, and the same holds for `order by`. SQLite takes both and ignores the later one. This is a known difference, and older than this step. Where the two are written in two ways the engine refuses, after the errors of the names, and otherwise the pass.
- **A literal keeps its spelling.** `group by r * 1.0` and `r * 1.00` are two terms, as [aggregates.md](aggregates.md) records, for one table without its name. With a name of a table in the statement, and in a join, the engine takes them for one and refuses the later, and the message adds `, and write its literals everywhere as the first one does`. SQLite takes both.
- **`select distinct` follows the same rule** for an expression of `order by` that the list has: `select distinct t.v + 1 from t order by v + 1` runs, and the engine looks up the names of both, so `order by x.v + 1` has SQLite's error.

## A whole `real` in `returning`

`insert into t (k, r) values (1, 3.0) returning coalesce(r, 0.5)` gives the integer 3 in SQLite and `returning r` gives the real 3.0. SQLite keeps a whole number of a `real` column in 48 bits or fewer as an integer in the row that it writes. `returning` of an `insert` and an `update` takes its values from what it writes, and turns the number back into a real for a column alone, for arithmetic, and for a comparison, but not for `case`, `coalesce`, `ifnull`, `nullif`, `iif`, and `min` and `max` of several values, which hand it on.

- **s4ql refuses it,** with `REAL column as a value of CASE or of a function in RETURNING, where SQLite gives a whole number as an integer; write r + 0.0 for a column r, which gives a real`. To give SQLite's answer, the type of the value would depend on the number in the row, so an application that reads a `float64` would fail on some rows only. To give the real would be an answer that SQLite does not give. The rewrite gives a real in both. It turns -0.0 into 0.0, which the table stores for it anyway.
- **What runs.** A `delete` reads the row from the table and gives the real, so it runs. So do `r` alone, arithmetic on it, a condition over it, `like`, and the second argument of `nullif`, which no value comes from. Every other function of s4ql that takes a `real` gives in `returning` what it gives in a `select`, measured on 2026-12-25 for `abs`, `round`, `typeof`, and `cast` to each type.

## Refusals that name a rewrite

Three refusals did not say what to write. `TestEngine_rewrites` follows each advice to SQLite's rows. The names are in [the README of the statement pass](../../internal/sql/stmt/README.md#names-of-the-checks).

| Form | Message | Write instead |
| --- | --- | --- |
| `update t set v = t.v + 1`, and the same in a `delete`, a `do update`, and a subquery of one table | `column with the name of a table; write the name of the column alone` | `update t set v = v + 1` |
| `set s = t.current_date`, of a column of that name | `...; write the name of the column alone, in double quotes` | `set s = "current_date"` |
| `where v = (select 1)` | `result column other than a column or *; write the value in place of the subquery` | `where v = 1` |
| `where v = (select unixepoch() + 1 from u)` | `...; write max() of the value, which is the same for every row, without DISTINCT, ORDER BY, and LIMIT` | `where v = (select max(unixepoch() + 1) from u)` |
| `where v = (select 1 limit 0)` | `...; pass its value as a ?, or NULL where its WHERE or LIMIT leaves no row` | `where v = ?` |
| `where v = (select w + 1 from u)`, `where v = (select 1 from u limit 0)` | `...; read the value in a statement of its own, and bind it` | Two statements |
| `where v = (select w + 1 from u where u.k = t.k)`, `where v = (select 5 where k = 1)` | `...; read the rows of the outer table, and then the value for each of them, in statements of one transaction` | A statement, and one for each of its rows |
| `select (v) from t`, `where v = (1)` | `parentheses; leave them out, which gives the same value` | `select v from t` |
| `select ((v + 1)) * 2 from t` | `parentheses; keep one pair around an operator ...` | `select (v + 1) * 2 from t` |
| `select 2 - (-3)` | `parentheses; write + for the two signs between two values, and no sign elsewhere` | `select 2 + 3` |
| `select (v = 1) + 1 from t`, `sum((v = 1))` | `value of a condition in parentheses; write CASE WHEN ...` | `case when v = 1 then 1 when v <> 1 then 0 end + 1` |
| `select lower((v = 1)) from t`, `(v = 1) \|\| 'x'` | `value of a condition in parentheses; write CASE WHEN ...` with texts | `lower(case when v = 1 then '1' when v <> 1 then '0' end)` |
| `select lower((s like 'a')) from t`, `(randomblob(1) < x'80') + 1` | `value of a condition in parentheses; select each condition as a result column of its own` | `select s like 'a' from t` |
| `where (v) is null` | `parentheses; leave them out, which gives the same value` | `where v is null` |
| `where (v + 1) is null` | `parentheses; select the value in them as a result column, without LIMIT, and test it for NULL outside the statement` | `select k, v + 1 from t`. In the `on` of a `left join`, and before `is 6`, the message is `parentheses` alone |

A column with the name of another table, as in `update t set v = u.v`, has no advice, since SQLite gives an error for it too, but for `update ... from`. In a subquery that names a table around it, as in `exists (select 1 from u where u.k = t.k)`, the message is `column with the name of a table; read the rows of the outer table, and then the subquery for each of them, in statements of one transaction`.

## `like` in `returning`

`stmt.Expression.Calls` did not count a `like` as a call, though SQLite computes it as one. A `like` without a column in `returning` was therefore computed before the statement ran, so `delete from t where k = 99 returning 'a' like 'a' escape 'ab'` failed where SQLite gives no row, and so did the same in an `update` and in an `insert` whose `on conflict` returns no row. The model of the generated checks used the same function, and the profile drew no `like`, so neither could show it. Every other walk over an expression reads the operands of a `like`: that of the columns, the aggregates, the parameters, the clock, and the random bytes. `TestEngine_likeInReturning` holds each to SQLite.

## Open

- **The advice for a value of a subquery does not see a table around it that no name shows.** In `where k = (select 1 from u where w = g)`, where `g` is a column of the outer table, the advice is `max()`, and following it gives `correlated subquery`. The statement pass knows no tables.
- **Four refusals of a condition as a value still name no rewrite:** `comparison as an operand`, `IN as an operand`, `EXISTS as an operand`, and `AND as a value`. The first has the rewrite of a condition in parentheses.
- **The advice for a condition in parentheses does not run beside a `group by` of the condition.** In `select (g = 1) + 1 from t group by g = 1`, the opposite `g <> 1` is no term of `group by`. `select g = 1, count(*)` gives the value, and the application adds to it.
- **Leaving out a repeated term of `order by` can change the sign of a zero.** For `group by v * 0.0 order by v * 0.0, t.v * 0.0`, SQLite sorts the groups on their own, and with one term it does not, so another row of the group gives the sign of the key, as [aggregates.md](aggregates.md) describes. s4ql gives SQLite's sign for the statement that it runs.
- **A `select` of several parts and a value before `is null` have a message that leads to a second one.** `(select 1 union select 2)` is to be read in a statement of its own, where `union` is refused, and `(select 5) is not null` is to be written `5 is not null`, which is refused for its literal.
