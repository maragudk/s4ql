# Names

What the names in a statement stand for, across the pieces of work that use them. The order in which wrong names are reported and what an alias and a position stand for are in [joins.md](joins.md#step-7-names-in-sqlites-order-aliases-and-positions), and the rules are in [the roadmap](../roadmap.md#order-of-names).

## One column in two spellings

Built on 2026-12-24 on branch `hunt-fixes`, after [a search for differences from SQLite](../diary/2026-12-24-hunt-fixes.md) found that a grouped statement that wrote a column with its table in one clause and without it in another was refused.

- **A column with its table and without is one column.** `select t.g, g + 1, count(*) from t group by g having t.g > 0 order by t.g` runs, for one table and for a join, with the name of the table or its alias, inside expressions and aggregates, through the alias of a result column, and through a position.
- **How it is decided.** The statement pass knows no tables. It takes `t.n` and `n` for one column, since both can be right only if they are: a name without a table is that of the only table that has it. The engine then looks every name up, and gives SQLite's error where `n` is a column of two tables or `t` has none. So `a.n` and `b.n` stay two columns, also of a table joined with itself.
- **A column twice in one clause is refused,** in whatever writing: `group by g, t.g` gives `column named twice in GROUP BY`, and the same holds for `order by`. SQLite takes both and ignores the later one. This is a known difference, and older than this step. Where the two are written in two ways the engine refuses, after the errors of the names, and otherwise the pass.
- **A literal keeps its spelling.** `group by r * 1.0` and `r * 1.00` are two terms, as [aggregates.md](aggregates.md) records, for one table without its name. With a name of a table in the statement, and in a join, the engine takes them for one and refuses the later. SQLite takes both.
- **`select distinct` follows the same rule** for an expression of `order by` that the list has: `select distinct t.v + 1 from t order by v + 1` runs, and the engine looks up the names of both, so `order by x.v + 1` has SQLite's error.

## A whole `real` in `returning`

`insert into t (k, r) values (1, 3.0) returning coalesce(r, 0.5)` gives the integer 3 in SQLite and `returning r` gives the real 3.0. SQLite keeps a whole number of a `real` column in 48 bits or fewer as an integer in the row that it writes. `returning` of an `insert` and an `update` takes its values from what it writes, and turns the number back into a real for a column alone, for arithmetic, and for a comparison, but not for `case`, `coalesce`, `ifnull`, `nullif`, `iif`, and `min` and `max` of several values, which hand it on.

- **s4ql refuses it,** with `REAL column as a value of CASE or of a function in RETURNING`. To give SQLite's answer, the type of the value would depend on the number in the row, so an application that reads a `float64` would fail on some rows only. To give the real would be an answer that SQLite does not give. `r * 1.0`, a known rewrite, gives a real in both, and keeps the sign of -0.0.
- **What runs.** A `delete` reads the row from the table and gives the real, so it runs. So do `r` alone, arithmetic on it, a condition over it, `like`, and the second argument of `nullif`, which no value comes from. Every other function of s4ql that takes a `real` gives in `returning` what it gives in a `select`, measured on 2026-12-25 for `abs`, `round`, `typeof`, and `cast` to each type.

## Refusals

`TestEngine_expressionRefusals` has them. The rewrites that are known are in the [notes for the agent skill](agent-skill.md).

| Form | Refusal |
| --- | --- |
| `update t set v = t.v + 1`, and the same in a `delete`, a `do update`, and a subquery of one table; also `t.current_date`, of a column of that name | `column with the name of a table` |
| `where v = (select 1)`, `(select unixepoch() + 1 from u)`, and `(select w + 1 from u)`, also correlated or with a `limit` | `result column other than a column or *` |
| `select (v) from t`, `where v = (1)`, `select ((v + 1)) * 2 from t`, `select 2 - (-3)`, `where (v) is null`, `where (v + 1) is null` | `parentheses` |
| `select (v = 1) + 1 from t`, `sum((v = 1))`, `lower((v = 1))`, `(v = 1) \|\| 'x'`, `lower((s like 'a'))` | `value of a condition in parentheses` |

A column with the name of another table, as in `update t set v = u.v`, has the first refusal too. SQLite gives an error for it, but for `update ... from`.

## `like` in `returning`

`stmt.Expression.Calls` did not count a `like` as a call, though SQLite computes it as one. A `like` without a column in `returning` was therefore computed before the statement ran, so `delete from t where k = 99 returning 'a' like 'a' escape 'ab'` failed where SQLite gives no row, and so did the same in an `update` and in an `insert` whose `on conflict` returns no row. The model of the generated checks used the same function, and the profile drew no `like`, so neither could show it. Every other walk over an expression reads the operands of a `like`: that of the columns, the aggregates, the parameters, the clock, and the random bytes. `TestEngine_likeInReturning` holds each to SQLite.

## Open

- **Leaving out a repeated term of `order by` can change the sign of a zero.** For `group by v * 0.0 order by v * 0.0, t.v * 0.0`, SQLite sorts the groups on their own, and with one term it does not, so another row of the group gives the sign of the key, as [aggregates.md](aggregates.md) describes. s4ql gives SQLite's sign for the statement that it runs.
