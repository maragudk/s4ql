# SQL roadmap

A working document on which SQL s4ql supports, what is decided and not built, and what is undecided or rejected, by area. The rules that do not change are in [spec.md](spec.md). The details of what is agreed and not built are in the files of [the todo](todo.md).

A piece of work is named by its feature, such as "upserts", and no longer by a number. The slices 1 to 15 at the end are the record of what was built until 2026-11-24, in order.

## At a glance

| Area | Supported now | Decided next |
| --- | --- | --- |
| [Expressions and functions](#expressions-and-functions) | Literals, `null`, and [parameters](todo/params.md), `?`, `?1`, and `:name`. Arithmetic (`+`, `-`, `*`, `/`, and a unary `-` on integers and reals) and text (`\|\|`, `lower`, and `hex`), wherever an expression may stand. Arithmetic has generated checks, seven planted bugs, the driver's generated test, and mutation testing; text has generated checks in the evaluator, the engine, and the driver. `strftime` of the current time, and `current_timestamp`, `current_date`, `current_time`, `datetime`, `date`, `time`, `unixepoch`, and `julianday` of it, read from the host's clock once for each statement, checked against SQLite at set times. `randomblob` of the host's random bytes, computed anew for each row and each call, checked against SQLite with one stream of bytes on both sides. `length`, `octet_length`, `upper`, `substr`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `abs`, `round`, `unicode`, `char`, `typeof`, `min` and `max` of several arguments, and `cast`. All of them also run in a `default`. `->` and `->>`, which read a strict JSON document by a literal path. `case`, `coalesce`, `ifnull`, `nullif`, and `iif`, wherever an expression may stand. | The planted bugs of `\|\|`, `lower`, and `hex`. More operators and functions, and expressions in more places. Time values other than `'now'`, modifiers, and `timediff`. The evaluator is s4ql's own, in Go. SQLite's answer or an error. |
| [Reading](#reading) | `select` from one table, an [inner or left join of up to eight tables](todo/joins.md), or a [common table expression or a subquery in `from`](todo/cte.md), alone or in such a join, and several of them with [`union all` and `union`](todo/union.md) between them, with `count(*)`, `count(x)`, [`count(distinct x)`](todo/distinct.md#countdistinct-x-2026-12-23), `min(x)`, `max(x)`, `sum(x)`, `avg(x)`, and `total(x)` (including aggregate expressions and values beside aggregates), the window functions [`count(*) over ()` and `row_number()`](todo/aggregates.md#window-functions-2026-12-24), `group by` on columns, expressions, aliases, and positions with `having`, [`select distinct`](todo/distinct.md), expressions, comparisons, tests for `null`, `in` of a list, `exists`, and a scalar subquery as result columns, `as` aliases, `where`, `order by` (including aliases, positions, and aggregates), `limit`, and `in` of a list or [of a subquery](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-), a scalar subquery (including an aggregate), `exists`, or `not exists` in the `where`. A subquery can be [correlated](todo/subqueries.md), which means that it names columns of the statement around it. `or` and parentheses join conditions in `where`, `on`, and `having`. [`like` and `not like`](todo/text-functions.md#like-and-not-like), with `escape`, are conditions there and result columns. Also `select` of values without `from`, such as `select 1`. | Later, `using`. |
| [Writing](#writing) | `insert` of one or more rows and of the [rows of a `select`](todo/insert-select.md), `update`, also with a subquery as the value of a column, `delete`, `returning` with expressions, and upserts, `on conflict (key) do nothing` and `do update`, on the primary key or on other unique columns, for each row of an `insert`. Inserts of several rows and of the rows of a `select`, upserts, and expressions in `values` and in `returning` are checked against SQLite case by case and by generated checks. | Mutation testing of upserts, of inserts of several rows and of the rows of a `select`, and of expressions in `values` and in `returning`. |
| [Schema](#schema) | `strict, without rowid` tables with a primary key of one or more columns, defaults that are a literal or an expression in parentheses, which may read the time and call `randomblob`, `unique` constraints, foreign keys with `on delete cascade`, `on delete set null`, and `on update cascade`, indexes and unique indexes, `alter table ... add column`, `drop column`, `rename column`, and `rename to`, `if not exists`, and reading the names of tables and indexes from [`sqlite_master`](todo/schema.md#reading-the-schema). | `strict, without rowid` with a primary key stays required. |
| [The driver](#the-driver) | `s4ql.Open`, [parameters](todo/params.md) as `?`, `?1`, `:name`, `@name`, and `$name`, five kinds of argument, by position and by name, transactions, and several statements in one `Exec`, with hand-written tests, a generated workload, the driver's generated comparison with mattn, the engine's differential tests, the simulation with seven planted bugs, and mutation testing. | Go types (`time.Time`) when needed. A statement while rows of the same transaction are open stays refused. |
| [Limits of the core](#limits-of-the-core) | Commits and spools have size limits. The rows of a `returning`, and those that the engine itself sorts, count against the limit and stay in Go only while they are few. | A memory limit for the next operator that holds rows in Go. |

## Principles

- **Everything is opt-in.** Nothing is supported until it is listed here, all the way down to `select 1`. Anything else is rejected as not supported.
- **Reject, never reinterpret.** Whatever the engine accepts behaves exactly as in SQLite. Legacy behaviour is left behind by refusing it, not by changing what it means.
- **Small pieces.** Support grows one small piece of work at a time. Each piece goes through every layer and is checked against the oracle before the next one starts. The slices were checked by table tests against SQLite, by generated sequences in the engine's differential tests and in the driver's against mattn/go-sqlite3, by the simulation with planted bugs, by independent reviews, and by mutation testing.

## Restrictions

These hold for everything that s4ql supports, unless this document says otherwise.

- All tables are `STRICT`.
- All tables are `WITHOUT ROWID`. Every table therefore has a primary key, and no integer keys are generated.
- Foreign keys are always enforced. There is no way to turn them off, and a declared key is never a comment.
- Double quotes mean identifiers only. A double-quoted string is rejected, and so are `[brackets]` and backticks around names.
- Single quotes mean strings only. A single-quoted string where a name is expected is rejected.
- No `ANY` column type.
- A name is never empty. `""` as the name of a table or a column is rejected, and SQLite accepts it.
- No settings that change behaviour, for now.
- A table whose name starts with `s4ql_` or `sqlite_`, in any case of the letters, is rejected. SQLite reserves `sqlite_` itself, and `s4ql_` is for the tables that s4ql keeps in its cache. `sqlite_master` can be [read](#schema).
- A table with the name of one of SQLite's built-in virtual tables, such as `json_each` or `pragma_table_info`, is rejected. SQLite reads those tables without a `create table`.
- UTF-8 only. SQL text, identifiers, and text values are always valid UTF-8. A statement whose text is not valid UTF-8 is rejected before it is parsed, and so is a parameter or an expression that would produce text that is not valid UTF-8. SQLite accepts such text.
- No NUL byte in SQL text. A statement whose text has a NUL byte is rejected before it is parsed. SQLite reads such text up to the NUL byte and ignores the rest.

s4ql refuses comma joins and excludes `natural join` permanently. Adding a column to a table could change the conditions of a natural join without changing the query.

## Order of rows and expressions

Where the outcome of a statement depends on the order in which rows are visited or expressions are computed, s4ql follows the rules below, and the outcome is judged as SQLite's for that order. They are s4ql's own: where SQLite's planner reads in another order, these rules still hold ([the spec](spec.md): "SQLite's plan is not part of the oracle"). How the tests check them is in [the engine's README](../internal/engine/README.md) and in the files of [the todo](todo.md).

**A refusal comes first.** A statement that s4ql refuses as not supported is refused before any value is computed and before any row is read. This holds for the type of a value of `set`, in an `update` and in `do update`, and for the type of a value of the row that an upsert with `do update` proposes. Each comes before the constants, the subqueries, the access, and `NOT NULL`, also on an empty table. In a read-only transaction, SQLite refuses the write before it looks at a value of `set`, so no type of `set` is checked there. An `update` and a `delete` there still refuse a type of `where` before the error of the write; `do update` checks no type there, neither of its `where` nor of its proposed row, and gives the error of the write.

**A statement that fails changes nothing,** wherever it fails, and its transaction goes on. SQLite does the same but after `string or blob too big` in a transaction, where it keeps the rows that the statement changed before the one that failed. Markus on 2026-12-25: "Yes, keep s4ql behaviour".

The rows:

- **The access.** A statement reads by the access that the engine's fixed rules choose from its `where`, its `group by`, its `order by`, and whether it has a `limit` ([Slice 9](#slice-9-indexes) and [Slice 13](#slice-13-order-by-and-limit-on-select)). A row that the access does not read is not evaluated, so a condition that serves the access guards every other condition, wherever it stands in the text.
- **How the access is chosen.** The primary key and each index of a table are the candidates. The key of an index is its columns and then the columns of the primary key that it does not have. The rules below are one ordered list, the first that tells two candidates apart decides, and `accessRules` in the engine is the same list. No rule looks at a value or at the rows, so a statement on a schema always reads by one access. [What the rules mean](../internal/engine/README.md#the-rules) and [the decision](todo/access.md) have the rest.
  1. A condition that can never be true, such as a comparison with NULL, reads no row.
  2. `=` on every column of the primary key reads that row.
  3. `=` on every column of the primary key but one, and an `in` of a list on that one, read a row for each value.
  4. More leading columns of the key held by `=`, `is null`, or an `in` of a list win.
  5. No `in` wins over an `in`.
  6. The end of the key that has the `min` or the `max` which is all that the `select` computes wins, where its first row passes every condition by the key alone.
  7. Under a `limit`, a key in the order of the `order by` wins.
  8. A range on the next column of the key wins.
  9. The ranges that an `or` makes of the next column win over none.
  10. A key in the order of the `order by`, or with the `min` or the `max` at its end, wins.
  11. The primary key, and an index that holds every column that the statement names, win over an index that does not.
  12. The primary key wins, and then the index that was created first.
- **A `min` or a `max` of a column stops at the first row that passes,** where it is all that a `select` of one table without `group by`, `distinct`, and a window computes, and the key of the access has the rows in the order of that column. Rows with NULL come last. A condition is not tested on the rows after it, so their errors do not come, as in SQLite: with an index on `(g, v)`, `select max(v) from t where g = 1 and 1 / n > 0` gives the greatest `v` also where a row with a smaller `v` has `n` 0.
- **An index that holds every column that a statement names is read alone.** The order and the errors stay as they are.
- **[Lookups by `in` of a list](todo/key-lookups.md).** `x in (...)` serves the access of a `select`, an `update`, or a `delete` where `x` is a column of the primary key or of an index, `and` joins the `in` at the top of the `where`, and no element is computed for each row: none has a column, a `randomblob`, or a correlated subquery. The engine takes the distinct values of the list that are not NULL and looks each up in the key once, in the order in which the key holds them, whatever the order of the text, or in the reverse of it where the key is read backward. So the rows come as from a scan of that key that leaves the others out. An `order by`, the groups, an `update`, and the first error follow that order, as for a range.
  - **Which `in`.** The columns of the key before that of the `in` must be held by `=` or `is null`. The columns after it may be, and one may have a range, as after an `=`. One `in` serves an access: of two on one column the first in the order in which the conditions are tested, which is that of the text, and in a join `where` before `on`. Another `in` filters the rows that are read. An `=` on the same column wins over the `in`. The first table of a join is read so too, by its own conditions, and the lookup of a later table takes no `in`. `not in` never serves.
  - **The choice of the key.** The column of the `in` counts as one that `=` holds. Between two keys that hold as many columns, the one that needs no `in` wins. Where `=` and one `in` hold the whole primary key, the primary key wins over every index.
  - **It decides no order.** The column of an `in` has several values, so it is not left out of an `order by` as a column held by `=` is, and an `order by` with a `limit` must name it to be total.
  - **The text decides.** Neither the length of the list, nor its values, nor the rows of the table change which key is read and how its rows come. A list of NULL alone reads no row. One limit of the cache does depend on the list, and only the cost shows it: where the cache sorts the rows and the list has more than 16,384 distinct values, it reads the key from the least value to the greatest and leaves the rows between out.
- **A `select` that can return more than one row needs an `order by` that leaves no two rows tied,** and is refused without one, as [the spec](spec.md) says. So the rows that a statement returns are the same on every run. The test decides from the text and the schema: a row that ties in the terms must be the same row, or one that shows the same. A column that `=` pins counts as named, and so does one that follows from those named, such as every column of a table whose key is named, or the other side of an `=` of two columns in `where` or in `on`. [What it takes](todo/row-order.md) has the whole rule with its proofs. A subquery and a common table expression need an order for a `limit` alone. **`order by random()`,** alone and on the statement itself, gives the rows in a random order.
- **Every read has one direction.** A table is read in the order of the key of its access, and backward only where that key delivers the `order by` backward, or has the `max`, or the `min` of a descending column, at its far end.
- **A non-aggregate `select` from one table with `limit`** requires the same order. When an index delivers the order, the cache reads only up to the last row given. When the cache sorts, it reads the whole range first. In both cases the engine evaluates rows in result order up to the last row given.
- **A [join](todo/joins.md) reads the tables in written order.** In `from a join b` the engine chooses the access to `a` from conditions on `a` alone. For each passing row it looks up all matching rows of `b` by primary key or index. For an inner join, conditions in either `on` or `where` can serve the lookup. A condition that uses only `a` runs before the lookup, even for an outer row with no match. Conditions that need `b` run on each pair the lookup finds. At each loop the engine tests `where` conditions first, then `on` conditions, each in text order, stopping at the first false or NULL. Thus a false `where` condition on `b` can guard an error in an `on` condition on `b`, even though `on` comes first in the text.
- **A [left join](../internal/engine/README.md#left-joins) tests `on` before `where` on a pair.** In `from a left join b` only conditions in `on` serve the lookup of `b`. A `where` condition that uses only `a` runs once for each row of `a`, before the lookup. On each pair the lookup finds, the engine tests all `on` conditions in text order, including those that use only `a`. A pair that passes is a match, and only then do the remaining `where` conditions run on it, in text order. A row of `a` without a match gives one row with NULL for every column of `b`, and the remaining `where` conditions run once on that row. Thus a false `on` condition guards an error in a `where` condition on `b`, and a false `where` condition on `b` never guards `on`. The row of NULLs comes at the place of its row of `a`, and sorts as NULL does. An inner join and a left join differ here as they do in SQLite. SQLite can also rewrite a left join into an inner join or drop it, and the engine never does, so [an error can differ](todo/joins.md#step-3-left-joins) where the rows do not.
- **A join of three to eight tables nests one loop per table.** Each table after the first is read as `b` is above, with the rows of all the tables before it in the place of `a`. The rules below for constants, subqueries, and conditions between values hold for every `on`, in the order of the text. [An error can differ](todo/joins.md#known-differences-from-sqlite) from SQLite's here too, where SQLite ends a loop early or leaves out a join.
  - **The loops run depth first:** one row of the first table, its rows of the second, for each of them its rows of the third, and so on. So an error that a later loop meets on an earlier row comes before an error of an earlier loop on a later row. Without a sort, the rows before the error are given first.
  - **A condition of `where`, or of the `on` of an inner join,** is tested at the first loop that has all its columns. At one loop, those of `where` come first, then those of each inner `on` in the order of the joins, each clause in text order. The first that is false or NULL stops them.
  - **A left join tests its whole `on`,** in text order, on each combination that its lookup finds, also the conditions on earlier tables alone. The conditions of `where` and of inner `on`s that belong at that loop come next. A row without a match goes on with NULL for the columns of that table, after those conditions have been tested on it once. A later join sees that row like any other: an inner join whose `on` is not true of the NULLs removes it, and a left join gives NULLs again.
  - **An `on` names its own table and earlier ones.** One that names a later table is refused. SQLite takes such a condition of an inner join for one of `where`, and gives the error `ON clause references tables to its right` for one of a left join.
  - **The lookup of a table uses any earlier table,** also columns of two of them, as in `c.p = a.k and c.g = b.g`. For an inner join, conditions of `where` and of later inner `on`s serve it too. A row of NULLs supplies a NULL key, which finds nothing.
- **A statement on unchanged data gives the same rows, or the same error, on every run.** Where a result depends on the order in which the rows of a body or a table are read, that order is a rule. [Aggregates](todo/aggregates.md#read-forward-at-every-level-2026-12-25) has more on each. What reads forward:
  - everything that an aggregate reads, with and without `group by`: a body, a body in a body, each arm of a compound, and each table of a join, in the statement, in a body, and in a subquery;
  - what a `distinct` over a body and a `union` read, since the first of several equal rows shows. A body that is read so gives its rows in SQLite's order: with a `row_number()` in that of its first window, with a `distinct` as the first of each came, and with a `group by` ascending by its terms, unless an `order by` below it, one of the compound around it, or the key by which the table is read has the groups in another order. Where the groups come from a body with an `order by`, only SQLite's rewriting of the conditions decides whether it sorts them, and the order shows, the statement is refused;
  - every level of a `select` with a `limit`, and what it reads, since a row that the limit leaves out is often not computed, and its error not given;
  - the arms of a `union all` whose rows a `row_number()` counts. Rows that are equal in every column get their numbers in this order, and a `row_number()` is refused where a zero would show it.
- **Of equal rows, the first one read shows, and in a `union` that of the last arm.** This is SQLite's rule for the order in which s4ql reads. It holds for `distinct`, `group by`, `min`, `max`, and the rows within one arm. Beside a `min` or `max`, a group over a body that is not merged shows a column of the body as the row of the last of them has it: `select z, max(a) from (select 1 as a, -0.0 as z union all select 2, 0.0) as x group by z` gives `0.0, 2`. Where SQLite's way to run the statement decides which row that is, s4ql refuses to group by a real that can be `-0.0`. [Aggregates](todo/aggregates.md#step-6) has the rest of that rule. In a `union`, a row of an arm after a `union` takes the place of an equal one from an earlier arm, and a row of an arm after a `union all` does not. Two values that are equal differ in nothing but the sign of a zero, since s4ql refuses to compare an integer with a real there. So a new index can change which of `0.0` and `-0.0` shows, as it can in SQLite, and the two can show another one where they read by different paths: for `select distinct x * 0.0 from t` with an index on `x desc`, SQLite reads the index and s4ql the primary key. `x * 0.0 + 0.0` is never `-0.0`. SQLite gives the rows of a join with a `union all` arm by arm, and s4ql by one loop within the other. So s4ql refuses a `limit`, a `row_number()`, a `distinct`, a `group by`, a `min`, a `max`, and a `union` where that order would decide the sign of a zero, also where a `distinct` stands between the join and them, and a `sum` or an `avg` of reals over it ([oracle](todo/oracle.md#leftovers-of-the-oracles-work-2026-12-27)).
- **The order of joined rows.** Each loop reads its table in the order of its access. The [loops can deliver](../internal/engine/README.md#joins) an `order by` on the outer primary key alone or followed by the inner primary key, and with more tables by their primary keys in the order of the tables, up to any of them. Each loop then runs in the required direction, and those of the tables that `order by` leaves out forward. Otherwise a [read spool](todo/operators.md#spooling-reads) sorts the pairs that pass the conditions, preserving their arrival order on ties. Without `limit`, the spool computes the result columns outside the sort keys first, then the keys. With `limit`, it computes the keys first and the other results only for pairs entering the best N seen so far. An error while filling the spool precedes every result. A valid `limit 0` skips every loop.
- **An aggregate over a join** reads every access forward. With `group by`, the input spool orders the pairs by the grouping terms and keeps each group's pairs in forward loop order, even when the terms are all columns. The usual rules for ordering and limiting groups apply.
- **A `select distinct`** computes its list for each row that passes the conditions, in the order of the text, and then compares the row. Where a key holds equal rows side by side, it reads that key, in the direction of the `order by`, and gives each row as it comes, up to the `limit`. Otherwise it reads forward, both tables of a join too, and gives no row before it has read them all. See [Reading](#reading).
- **A `select` with a window function** reads the access of its `where` forward, both tables of a join too, and gives no row before it has read them all, also under a `limit`. It computes the terms of its windows then, and its select list as it gives each row, in the order of the `order by`, up to the `limit`. Over a merged body it computes the columns of the body that it names before the first row, as below.
- **A `select` over a [common table expression or a subquery](todo/cte.md)** runs that inner `select`, its body, in one of two ways, which the text and the columns of the tables decide.
  - **Merged.** A body with a `from` and without an aggregate, `group by`, `distinct`, `limit`, or window function becomes part of the `select` around it. The conditions of the body come first, then those around it, and an expression of the body's list is computed only where the `select` around it names it, each time that it does. A `select` with a window function is the exception below. So `with x as (select k, a from t where a > 0) select a from x where k = 5` reads one row by its key. A few such bodies are streamed all the same, as the [engine's README](../internal/engine/README.md#a-cte-or-a-subquery-in-from) lists.
  - **Streamed.** Any other body runs as a `select` of its own and gives its rows one at a time, in the order of its `order by` or in that in which it reads them. The `select` around it filters them in that order. Only the spools of sorts and groupings hold rows, and all of them share the one `Options.SpoolLimit` of the statement.
  - **Beside a window function, a merged body's columns are computed for every row,** as in SQLite. These are the computed columns of the body right below the `select` that the select list names, also inside an expression, that the `order by` names, or that the terms of a window other than the innermost name. An aggregate and a term of `group by` do not count. Each is computed for every row that passes the `where`, and with `group by` for every group that passes `having`, from the row that stands for the group: that of the last `min` or `max` that is not one that came before it, in the order of the select list, the `order by`, and `having`, with the pattern of a `like` before its operand, or else the first that s4ql reads, which can be another one than SQLite's when an index gives another order. This happens before the first row, and for each row before the terms of the windows: those of the select list first, then those of the `order by`, then those of the terms, each in the order of the text. So `with x as (select k, abs(v) as a from t) select coalesce(k, a), count(*) over () from x order by k limit 1` fails with `integer overflow` for the smallest integer in any row, although no row that it gives needs `a`. The same `select` over `t` itself, with `coalesce(k, abs(v))`, does not fail. A column that nothing names is not computed. Two calls with the same window are one window, if they also spell the types of their `cast`s alike. The different windows nest: that of the first call in the list is the outermost, then the others in the order of the list, then a window whose number the `order by` names. The last of them is the innermost.
  - **A body with a window function is always streamed.** Its windows see every row that its own `where` leaves, whatever stands around it. So `where rn = 1` around `row_number() over (partition by g order by ts desc, k) as rn` gives the latest row of each `g`, and a `limit` around `count(*) over () as total` leaves the total as it is. No condition around the body saves reading a row in it. A window function around a streamed body reads it whole before the first row. The rows that tie in a window then keep the order of the body.
  - **Errors of a streamed body.** Every column of each row is computed, whether or not the `select` around it names the column. An error comes when its row is reached: after the rows before it, and before any error around the body for the same row. A sort, a grouping, or a `distinct` around the body reads it whole before the first row, but for a `distinct` of values without a column and without an `order by`, which gives its one row with the first row of the body.
  - **When a streamed body starts.** It starts when its first row is asked for. Under `limit 0` or a false condition between values, none is, and then nothing in the body gives an error of evaluation. A comparison with NULL, an `exists` that finds nothing, and a false condition with a subquery still run the body.
  - **Errors of names** come before anything runs: `duplicate WITH table name` and `circular reference`, then the tables and the lists of names from the innermost `select` outwards, then all other names in the same order, and then lengths, types, and orders. As in SQLite, the names in a common table expression that nothing reads are not looked up.
- **A body as a table of a join** runs in one of three ways, which the text and the columns of the tables decide. The statement computes it at most once, however many places read it and however many rows stand before it.
  - **Merged.** A plain body, as above, that reads one table becomes that table in the join, and the join finds its rows by a key or an index. Its conditions go into the `where`, or into the `on` where it stands on the right of a `left join`. These plain bodies are not merged: one that is a join or reads a body that is not merged, one whose computed value an `on` names, one that computes a value or has a subquery on the right of a `left join`, a common table expression that computes a value and that several places read, any body of a join that has two tables of one name, any body of a join where a [correlated subquery](todo/subqueries.md) names a column of a table of the join, and one that itself has a correlated subquery.
  - **Streamed.** Any other body that is the first table gives its rows one at a time, in the order that it has alone. The loops of the join run for each row as it comes.
  - **Held.** Any other body after the first table is computed whole before the first row of the join, the bodies in the order of the text. So is a common table expression that is not merged and that several places read. The rows are kept in Go and then in a temporary file, and count against `Options.SpoolLimit` with the spools of the statement. The join finds them by every column that a condition compares with `=`, without an index, and takes them in the order in which the body gave them. A held body therefore needs such an equality with an earlier table or a constant, unless it has one row at most. Where no equality holds for every pair, a result column of the body with a constant does: `1 as one`, and `x.one = 1` in the `on`.
  - **The order of the rows** is that of joined rows, where a streamed or held body has its own order in place of a direction of the join. What tells the rows of a body apart counts in the `order by` as the primary key of a table does.
  - **The error of a held body** comes before every row of the join, also where no row before it finds one in it. The error of a streamed body comes at its row, as alone.
  - **A join that reads nothing,** for a `limit 0` or a false condition between values in its `where`, in the `on` of an inner join, or in the `having` of a `group by`, computes no body, but for a common table expression that several places read. A false `on` of a `left join` leaves its body to be computed.
- **A compound, [`union all` or `union`](todo/union.md),** runs its `select`s, the arms, one after the other in the order of the text.
  - **Each arm runs as the statement that it is,** with its own access. It starts when its first row is asked for, so under `limit 0` or a false condition between values around it no arm runs.
  - **`union all`** gives the rows of each arm after those of the arm before it, equal rows as often as they come. An error of an arm comes after the rows of the arms before it.
  - **`union`** gives each row once, compared as in `select distinct`. It reads every arm before the first row, so an error of any arm comes before every row. The different rows count against [`Options.SpoolLimit`](todo/operators.md#spooling-reads), and so do the rows that an `order by` sorts. The operators group from the left: in `a union b union all c` the rows of `c` are not compared. In a statement they come last. In a body, where another `select` reads them, all rows come sorted by every column, as SQLite gives them, and count against the limit. There, of equal rows those of the earlier arm come first.
  - **Without an `order by`,** a `union` in a body gives its rows sorted by its columns, ascending.
  - **An `order by`** is that of the whole compound. It reads every arm before the first row and sorts in a read spool. Rows of a `union all` that tie keep the order in which the arms gave them.
  - **A compound in a body** follows the rules of a body. `union all` without a `limit` is merged, and `union` or a `limit` makes the body streamed. In both the arms give their rows first, and the conditions around the compound then filter them. Those conditions find no row by a key inside an arm.
  - **Errors of names** come from the tables of every arm first. Then each arm, from the last to the first, has its names looked up and its number of columns compared with that of the arm after it, and the `order by` comes last. This is SQLite's order.
- **An `update` and a `delete`** read their access forward. A `delete` evaluates the `where` of every row that it reads before it deletes one.
- **An `update` changes its rows in one pass** where it sets no column of the primary key or of the index that it reads by, and has no subquery and no `returning`: it changes each row in the order of the key of its access, forward, before it evaluates the `where` of the next. An access by the ranges of an `or` on an index is one pass only where each side of the `or` is one `=` of the same column, which says what an `in` does. Otherwise it evaluates the `where` of every row that it reads first, and then changes the rows in the order of the primary key. Either way it gives the error of the first row that fails in this order, in its `where` or in its change, but for a constant `null` for a column that is `not null`, which fails at the first row that the `where` finds, by [the rule of the changed rows](#order-of-rows-and-expressions) below. An `update` that sets a column of a foreign key, or one that a foreign key references, always takes the second way, as in SQLite.
- **The actions of a `delete`.** When a `delete` has deleted a row, it at once deletes the rows that reference it by a key with `on delete cascade`, and sets the columns of those that reference it by one with `on delete set null` to `null`, before it deletes its next row. The keys come in SQLite's order: those of the table that was created last come first. Within a table, the keys that are written after the columns come first, the last one first, and then those that are written with a column, from the last column to the first, an added column being the last. The rows of one key come in the order of the index of its columns, or of the primary key without one, and the rows that reference a deleted one follow it before the next. No row that is left depends on this order, since the declarations that would make it matter are refused. It decides only whether some deletes over [more than 1,000 levels](todo/schema.md#known-differences-from-sqlite-of-foreign-keys) fail. The statement counts and returns only the rows of its own table that its `where` found, without those that an action deleted before it came to them, as SQLite does. After 1,000 rows of which each references the one before, it fails with SQLite's `triggers nested too deep`.
- **The cascades of an `update`.** When an `update`, or the `do update` of an upsert, has written a row and changed a value that a key with `on update cascade` references, it at once gives the new value to the rows that reference the old one, before it writes its next row. The keys come in SQLite's order, as those of a `delete` do, and here the rows can depend on it. The rows of one key come in the order of their primary key, and the rows that reference a changed one follow it before the next. `not null` and uniqueness are checked as each row is written, so a statement can fail for a value that a later row would have given up. An `update` reads each row that it found when it comes to it, with what the cascades before it have changed there. A value that stays the same changes nothing, and `null` is given on as any value is. The statement counts and returns only its own rows, with the values that it wrote. After 1,000 rows of which each references the one before, it fails with SQLite's `triggers nested too deep`.
- **A non-aggregate `select` from one table ordered by an expression alias** uses a [read spool](todo/operators.md#spooling-reads), which holds up to 1 MiB of rows in Go before it opens a temporary database. The engine visits rows in scan order and computes the keys in `order by` order for every row that passes `where`, before giving the first row. Rows that tie, and then show the same, come in the order of the scan. With a positive `limit N`, the spool keeps only the leading N rows seen so far. `limit 0` skips the scan. An expression never makes the order total. An alias of a column counts as that column. A position counts as the alias of its result column does.
- **The rows of `returning`** come in the order in which the statement names them. Those of `values` come as written, and those of an `insert ... select` in the order of its `select`, which needs an `order by` that leaves no two rows tied where it can give more than one row. Those of an `update` and a `delete` come in the order of the primary key that the rows had before the statement. An upsert that touches a row twice returns it twice. Rows that a cascade changes are not returned.
- **A [scalar subquery](todo/subquery-rows.md)** reads forward and fails at its second result row. A grouped subquery counts only groups that pass `having`. Without a `limit`, the engine ignores `order by` when choosing the order of groups. With a positive `limit`, a sort by an aggregate reads all groups before it gives the first row. See [Slice 15](#slice-15-a-scalar-subquery-in-where).
- **An aggregate `select`** reads the rows within each group forward, but for one `min` or `max` alone, which reads from [the end of the key that has it](#order-of-rows-and-expressions), and of `0.0` and `-0.0` keeps the one that it comes to first. The result is SQLite's for that order. A new index can change the order, and with it which of `0.0` and `-0.0` a `min` or `max` keeps. Both keep the first of two equal values. A `sum`, `avg`, or `total` does not depend on that order, [since 2026-12-28](todo/aggregates.md#the-order-of-a-sum-2026-12-28). One whose argument can be a real must state its order in the call, `sum(price order by id)`, so that no two rows tie, and is refused otherwise. One of integers needs no order: its value is exact, or it gives `integer overflow` where any order of its rows overflows. For example, with `M` the largest signed 64-bit integer, a `sum` over `M`, `1`, and `-1` fails, also where SQLite adds `-1` before `1`. With an order in the call that leaves no tie, it is SQLite's for that order.
- **The order of groups.** The engine starts with the grouping terms named directly, by alias, or by position in `order by`, then appends the remaining terms in `group by` order. The omitted ones are ascending. In a statement they follow from the named ones, or it is refused. When it sorts by an aggregate, it reads the groups forward.
  - **Columns alone from one table.** Where the access key starts with those columns and matches the explicit directions, the engine follows the key. Rows within each group follow it forward. Otherwise the cache sorts, and breaks ties by the primary key forward.
  - **Computed terms or a join.** For one table, the engine chooses the access from `where` alone and reads it forward. For a join it reads every access forward as above. A [read spool](todo/operators.md#spooling-reads) orders the rows by the grouping terms. Equal keys keep their arrival order. A sort by an aggregate uses a second spool for the finished groups.
- **The arguments and results of aggregates.** The rules below for constants, subqueries, and plain literals and parameters apply before the scan. With `group by`, the engine tests constant `having` conditions once before reading rows, even on empty input, unless `limit 0` skips the aggregate. Such a condition may use parameters but contains no column, aggregate, or `randomblob`. A false or NULL result discards all groups. On each row that passes `where`, the engine tests the `having` conditions that use grouping terms and contain neither an aggregate nor `randomblob`. No `having` condition serves the access.
  - With a computed grouping term or a join, the engine then evaluates the grouping expressions from left to right on each surviving row. It finishes this step for all rows before evaluating any aggregate argument. An error in the last key therefore precedes every group, even with `limit 1`.
  - Within a group the engine evaluates each distinct aggregate's argument once per surviving row, in order of first appearance in the select list, `having`, and `order by`. It finishes the aggregates in that order at the end of each group. An argument error takes precedence over an earlier overflow in the same group. The engine then tests the remaining `having` conditions, or all of them without `group by`. At each stage it tests the conditions in text order, stopping at the first false or NULL. Only for a group that passes does it compute result expressions. Without `group by`, even an empty input forms one group. With `group by`, an empty input forms none.
- **A `limit` on groups** requires an `order by` that names every grouping term, in any order and direction. An alias or the position of the whole term counts. A larger expression containing the term does not. `limit 0` skips the scan.
- **Streaming groups.** Without an aggregate in `order by`, the engine computes result expressions in text order and gives each group before any aggregate error in a later one. It can read the first row of the next group to detect a change of key. Once it gives the last group allowed by the limit, it evaluates no more aggregate arguments. With grouping columns alone on one table it also stops testing `where` and per-row `having` conditions there. With a computed term or a join it already tested both while filling the spool.
- **Ordering groups by an aggregate.** The engine finishes the scan before it gives the first row. It [spools](todo/operators.md#spooling-reads) the groups that pass `having`, keeping only the leading N under `limit N`. An error in any group therefore precedes every row. Without a `limit`, the engine computes the result expressions outside the sort key in select-list order, then the sort keys in `order by` order. With `limit N` for positive N, it computes the keys first. It computes the remaining result expressions in select-list order only if the group ranks among the first N seen so far, even if a later group displaces it. A sort key that matches a result expression or names its alias supplies that result too. [Literal spelling](../internal/sql/stmt/README.md#aggregates) can affect the match. For example, `count(*) + 1.0` and `count(*) + 1.00` occupy separate fields in SQLite's sort record.
- **Ordering a single group.** Without `group by`, an aggregate query gives at most one row. The engine computes even the aggregates used only in `order by`, skips the surrounding sort expressions, and opens no spool. In `select count(*) from t order by sum(i) + 1`, the sum can overflow, but the addition never runs.
- **An `exists`** reads forward, evaluates its `where` row by row in that order, and stops at the first row that passes; its select list is never computed; see [the select list, step 3](#the-select-list-step-3-comparisons-and-exists-as-values).
- **Every subquery of a statement outside an `or`, scalar, `exists`, or of `in`, is computed once, in the order of the text, before the statement reads or changes a row,** unless it is correlated, by the next rule. One inside an `or` waits for the first row that reaches it, as the rule of an `or` below says. The select list or `set` comes before `on`, then `where`, in the text. The first subquery that fails fails the statement, and those after it are not computed. None is skipped for the value of another or for another condition of the `where`: an `exists` that gives 0 and a condition that is never true, such as `k = null`, still leave the other subqueries computed. None is computed when the statement has `limit 0`, or when it is a write in a read-only transaction, which fails with SQLite's error of a write. Refusals and SQLite's errors of names still come before any subquery is computed, and so do the expressions without a column of the `where`, by the rule below. Where SQLite's plan computes a subquery only when a row reaches it and gives rows, s4ql may give the subquery's error, which is SQLite's answer or an error.
- **A [correlated subquery](todo/subqueries.md)** names a column of the statement around it, and runs once for each row that reaches it. Each run gives what the same subquery gives with a `?` in place of each of those columns and the values of the row as the arguments. A column so serves the primary key or an index of the subquery's table as a `?` does. Without one, each run scans that table.
  - **In a `where` or an `on`** it runs at its place in the text, and in a join at the first loop that has every column that it and its condition name. A condition before it that is not true leaves it out, and so does an earlier side of an `or` that is true. Its own condition is no condition between values, and serves no access and no lookup of the statement.
  - **In a comparison** the other side is computed first, or of two subqueries the first in the text. Where that side is NULL, the subquery does not run, as in SQLite. `in` and `not in` run it for every row that reaches them, also for a NULL.
  - **As a result column** it runs when the column is computed, by the rule of a result column below. **In `set`** it runs for each row that the statement changes.
  - **It reads the state that the statement reads,** in a transaction with the writes made before the statement. In the `where` of an `update` or a `delete` it sees every table as it was before the statement changed a row. In `set`, one that reads the table of the update is refused, since SQLite reads the rows there as changed so far.
  - **What a run gives.** Without a row, a scalar subquery gives `null`, `exists` 0, and `in` the empty set, in which `not in` is true also for a NULL. A scalar subquery that finds a second row, an overflow, and a division by zero fail at the row of the statement that meets them, after the rows before it. A write that fails so changes nothing.
  - **A name** is a column of the subquery's own tables first, and then one of the statement. The statement's needs no table before it where only one table has it. s4ql runs one level: a subquery inside a subquery is refused.
  - **Every refusal** comes before a row is read, whatever the rows are.

The expressions:

- **Within an expression,** each operator computes its left operand, then its right operand, then itself, and the first error ends it. Both sides of a comparison are computed, in the order of the text, also where the first is `null`.
- **The conditions of a `where`** run in text order at each loop. The first false or NULL stops them, as `&&` does in Go. An `or` is one of these conditions, with a rule of its own below. The same holds for `on`, which an inner join tests after `where` at that loop, and a left join before the `where` of the pair. A condition between values without a subquery comes before all of them, except in the `on` of a left join, by the next rule.
- **A condition between values** has no column of the table on either side and no call of `randomblob`: `? = 1`, `1 + 1 > ?`, `(select count(*) from u) > 0`, `? is null`, and `? in (1, 2)`, in a `where`, an `on`, the `where` of a subquery, and the `where` of `do update`. The engine tests it once, after it has computed every expression without a column and every subquery of the statement outside an `or`, and before it reads a row. Where it is true, the rest of the `where` chooses the access.
  - **Without a subquery,** one that is false or NULL empties the statement wherever it stands in the text, in the `on` of an inner join too: the statement reads no row and tests no other condition. A `select` gives no row, an aggregate without `group by` its one row over no input, and an `update` or a `delete` changes nothing and writes no commit. So `where s || ? = '' and 1 = 0` gives no `string or blob too big` for a long text, as in SQLite, which tests a constant condition before it opens the table.
  - **With a subquery,** SQLite tests the condition on each row that reaches it, so it counts at its place in the text: `where s || ? = '' and (select count(*) from u) > 5` fails on the long text, and with the two conditions the other way round it does not. The outcome is still found once. A statement with one that is false reads no row where every condition before it, at its loop, compares columns and values without computing anything, and otherwise it reads the rows and tests the conditions in order.
  - **In the `on` of a left join,** one that is false or NULL, with or without a subquery, matches no pair and removes no row of the left table: `select a.k, b.k from a left join b on b.k = a.k and 1 = 0` gives each row of `a` once, with NULL for `b.k`. It counts at its place in the text on each pair, although its outcome is found once. SQLite tests it so where it scans `b`. Where SQLite reads `b` by an index, it first tests the conditions that need no more of `b` than the index holds, a constant among them, so it can give rows where s4ql gives the error of an earlier condition. Since it counts at its place, the engine still looks up every pair, the conditions of `on` before it can fail on a pair, and those after it are never tested. An error can also still come from `where` and from the select list, which are computed on the rows of NULLs. In the `where` of a left join, a condition between values follows the two rules above and comes before the lookup.
  - **It guards no constant and no subquery.** In `where 1 = 0 and 1 / ? = 1` with 0, and in `where 1 = 0 and (select a from u) = 1` with two rows in `u`, the error comes, where SQLite may give no row, which is SQLite's answer or an error.
  - An `exists` in a `where`, or in the `on` of an inner join, is another matter: one that is not correlated and finds nothing leaves the statement no row to read, wherever it stands, by the rule of the access above, and so does a `not exists` that finds a row. So `where s || ? = '' and exists (select * from e)` gives no row and no error for an empty `e`. In the `on` of a left join an `exists` counts at its place, as a condition between values does.
  - In `do update` it is computed before the insert and tested on the conflict, among the other conditions in the order of the text. In `having` it is a constant condition, by the rule of aggregates above. With a call of `randomblob` on either side the condition is tested for each row that reaches it, in the order of the text.
- **An `or`** is one condition of its `where`, `on`, or `having`, and is tested at its place in the text. `and` binds more tightly than `or`, and parentheses group. The engine tests the sides from the left. A true side ends the `or`, and a false or NULL one lets the next side run. Within a side, the conditions run from the left up to the first that is false or NULL. Nothing after that is computed, so its error does not come: `where n = 0 or 10 / n > 2` divides by no zero. SQLite may test the sides in another order, and then [another error or none comes](todo/or.md#known-differences-from-sqlite); the rows are the same where nothing fails.
  - **It serves the access where every side bounds one column of a key:** the one after those that the conditions beside the `or` hold, with `=`, `in` of a list, `is null`, `<`, `<=`, `>`, or `>=`, and a literal or an argument. `k < 3 or k = 7 or k >= ? and k <= ?` reads three ranges of `k`. The first such `or` of the text serves. Ranges that overlap are read as one, and the ranges come in the order of the key or in its reverse, so the rows come as from a scan of the whole key. The `or` still filters each row that is read. A row in no range is not tested, so its error does not come: `(1 / n > 0 and k = 1) or k = 2` fails only for the rows 1 and 2.
  - **Any other `or` serves no access,** no `or` serves a lookup of a join, and no condition in one serves on its own. The other conditions that `and` joins at the top choose the access, and the `or` filters the rows that it reads. A statement whose only conditions stand in such an `or` reads the whole table.
  - **Constants and subqueries inside an `or`** are computed when the first row reaches their condition, its constants before its subqueries, and keep their value for the rest of the statement. A correlated subquery runs again for each row that reaches it. So `where k = 1 or 1 / ? = k` with 0 gives no error on an empty table, while `where 1 / ? = k` does. A subquery that no row reaches never runs. An `exists` that finds nothing makes its condition false, and does not empty the statement.
  - **A concatenation of literals and arguments alone,** such as `? || 'x'`, is the exception, also in a `cast` or in arithmetic. As a side of a comparison, an element of `in`, or an operand of a `like` that has a column, it is computed before any row even inside an `or`, as SQLite computes it, for its `string or blob too big`. An evaluation error in such a text comes then too if the text could be too long, and otherwise where a row reaches it. In the `on` of a left join it waits for a pair that reaches it, unless it stands in a subquery there.
  - **An `or` in which nothing names a column** and nothing calls `randomblob` is itself a condition between values, and follows the rules above. It is tested once, before the table is read: right after the constants if it has no subquery, and otherwise after the subqueries outside an `or`. An `exists` counts as a subquery here. Where a condition between values before it already leaves no row, it is not tested, and nor is it with `limit 0`. A false condition in the `on` of a left join leaves out no row of the left table, so an `or` in the `where` is still tested after one.
  - **In a [join](todo/joins.md)** the engine tests an `or` whole, at the first loop that has every column it names. In the `on` of a left join it decides which pairs match, in the order of the text with the other conditions of `on`.
  - **In `having`** an `or` is one condition, and the rule of aggregates above says when it is tested. With `group by`, one without a column is tested once before any row, one of grouping terms alone on each row, and one with an aggregate in any side whole on each finished group.
  - **An `update` and a `delete`** change the rows that a `select` with the same condition gives.
  - **Refusals and errors of names** do not depend on what a row reaches. A value of another type than its column is refused in every side, and a missing column in any side is an error, also on an empty table.
- **`like` and `not like`** are conditions of a `where`, an `on`, or a `having`, each tested at its place in the text: alone, beside `and`, or in a side of an `or`. The engine computes the operand before `like`, then the pattern, then the escape character, also after one that is NULL, and the first error ends it. It reads each of them as text, as SQLite's `like` does: an integer as its digits, a real as SQLite writes it, and a blob as its bytes. Nothing is converted in storage. The two cases of an ASCII letter match, and those of no other letter: `'a' like 'A'` is true, and `'æ' like 'Æ'` is false. SQLite may test another condition first, or read a join from its other table, and then [another error or none comes](todo/text-functions.md#known-differences-from-sqlite); the rows are the same where nothing fails.
  - **It serves no access and no lookup.** The conditions beside it choose the access, and the `like` filters the rows that it reads, also where the pattern is a prefix, such as `'ab%'`, and the column has an index. A statement whose only condition is a `like` reads the whole table. For the rows that start with `ab` in exactly that case, write the range, `s >= 'ab' and s < 'ac'`, which an index serves.
  - **An operand without a column** is computed once before any row, as the value of a comparison is, and inside an `or` when the first row reaches its condition.
  - **Its own two errors** are SQLite's `ESCAPE expression must be a single character`, also where another operand is NULL, and `LIKE or GLOB pattern too complex` for a pattern of more than 50,000 bytes. A pattern and an escape character without a column are checked where they are computed. Outside an `or` that is before any row, so `where k > 100 and s like 'a' escape 'ab'` fails whatever the keys are, also on an empty table and with `limit 0`, where SQLite may give no error. For a pattern or an escape character with a column, the error comes with the first row that reaches the condition. An escape character that is NULL makes the condition NULL.
  - **A `like` in which nothing names a column,** such as `? like 'a%'`, is a condition between values, and follows the rules above. It is tested once, before the table is read.
  - **As a result column** it gives 1, 0, or NULL, and is computed with its row, as a comparison there is. As a key of `group by` it is computed as any computed key is.
  - **A missing column** is an error also on an empty table. SQLite reads `x like p escape e` as the call `like(p, x, e)`, so it looks up the names of the pattern before those of the operand before `like`, and the engine gives the error that SQLite gives.
- **A result column of a `select`** is computed when its row is given, after the `where`, the order, and the `limit`, so `limit 0` computes none, and the error of a row comes after the rows before it. The exceptions above cover sorted joins, sorts by an expression alias and groups ordered by an aggregate. A literal or a `?` alone is computed once before any row, as an expression without a column.
- **A computed expression with a column** runs for each row the statement reads in `where` or `on`, or changes in `set`. An inner lookup can use a constant or a plain outer column. An expression such as `a.k + 1` cannot supply its key. The engine never rewrites an expression to serve the access. `k + 1 = 5` does not become `k = 4`. A part without a column inside it, such as `2 / ?` in `(2 / ?) / (k - i)`, is computed with it on each row, not once before the access. In `do update` it is also computed once before the insert, as the rule of an upsert below says.
- **An expression that calls `randomblob`** is never a constant: it is computed anew for each row and at each call, wherever it stands, also without a column. Two calls in one row give two blobs, and each row gets its own. It never serves the access, as the key of a lookup or as a bound of a range: `where b = randomblob(4)`, with an index on `b`, filters each row that is read. So an error of the call comes only where a row reaches it: under a length limit of 1000, `select * from t where k > hex(randomblob(1000))` gives no row and no error where no row reaches the condition, also on an empty table, where SQLite's plan may compute the call once, as the bound of its search of the key or of an index, before any row, and fail with `string or blob too big`. In `set` it is computed for each row that the update changes. In `do update` it is no part that is computed once before the insert, though a part of it without a column and without `randomblob`, such as `? + 1` in `randomblob(? + 1)`, still is. A subquery is still computed once, and its calls of `randomblob` are made for the rows that the subquery reads, once; the select list of an `exists` is never computed, so it draws nothing. A result column that `order by` sorts by through its alias is computed once for each row, and shows the value that it sorted by. `limit 0` computes nothing and draws nothing, and neither does a refused statement, one with the wrong number of arguments, or one that fails before a row. The number and the order of the draws follow from these rules alone, so the same seed gives the same draws. An `update` whose `set` or `where` calls `randomblob` reads its rows once, in the order of an update above, and is never run again in another order. Like every `update`, it evaluates its `where`, and so draws for it, on every row that it reads before it changes the first, up to a row whose `where` fails, also where its outcome is that of one pass: an update that fails at the first row that it changes has drawn for the `where` of every row that it read, where SQLite's one pass draws only up to that row.
- **`case` and the functions that give one of their arguments** compute only the operands that SQLite computes. A `case` computes its conditions in the order of the text up to the first that is true, and then the value after it, or else that of `else`. `case v when w` computes `v` once, and then each `w` up to the first that is equal. `iif` is a `case` of one condition or more. `coalesce` and `ifnull` compute their arguments up to the first that is not `null`. `nullif` computes both. `min` and `max` of several arguments, and every other function and `cast`, compute all of theirs, from the left. `and` in a condition of a `case` or of `iif` stops at the first condition that is false or `null`. So `coalesce(k, 1 / (1 - 1))` gives no error where `k` is not `null`. An operand is computed where the operator around it takes it, once for each row, also where it has no column. A whole `case` or call without a column is an expression without a column, by the next rules. In `do update` and in `returning`, a part without a column inside a `case` or a call is computed before the insert, or before the first row, only where it is computed for every row: in `coalesce(k, 1 / (1 - 1))` it is not. It serves no access, and as the value of an outer row it supplies no key of a join, as any expression.
- **`in` and `not in` of a list** compute the side that they test and then every element, in the order of the text, also after an element that is equal: an element without a column and without `randomblob` once, before the access and before any row, with the other constants of the `where`; an element with a column or with `randomblob` for each row that reaches the condition. An element that fails fails the statement, also where SQLite stops at an equal element before it, which is SQLite's answer or an error. An `in` on a column of a key looks its values up, by [the rule above](#order-of-rows-and-expressions), and also filters each row that is read. Every other `in`, and every `not in`, is a filter alone. An `in` without a column and without `randomblob` anywhere is a condition between values, by the rule above.
- **`in` and `not in` of a subquery** that is not correlated read the subquery once, by the rule of every subquery above, and keep its distinct values until the statement ends. So a write tests the rows of its own table as they were before it changed any. The kept values count against [`SpoolLimit`](#limits-of-the-core). In a `having` outside an `or`, the subquery is read before the groups. The condition tests the finished groups, also where it names a `group by` column alone, so an integer overflow of a `sum` comes also for a group that it leaves out. `in` of a list on such a column tests the rows. Where the left side has no column, as in `? in (select k from u)`, it is a condition between values with a subquery, by the rule above.
  - `in` of a subquery without a row is false and `not in` is true, also for `null`. Otherwise `null` on the left gives `null`, and so does a value that matches none where the subquery gave a `null`. So `not in` of a subquery that gives a `null` is true for no row.
  - The condition is a filter and serves no access, unlike `in` of a list. The subquery changes neither the order of the rows nor which index the statement reads by.
  - The subquery reads forward. Its `order by` without a `limit` decides nothing, so the engine checks its names and does not sort.
- **An expression without a column and without a call of `randomblob`**, outside an `or`, is computed once, before the access is chosen and before any row: those of `set` first, then those of `where`, then those of `on`, then those of each subquery, each in the order of the text. Its error comes whatever the rows, also on an empty table and with `limit 0`. An `update` or a `delete` in a read-only transaction computes none, and the constants of a subquery are computed only when the subquery is.
- **Text without a column** follows the same rule. Inside an `or`, the rule of an `or` above says which text comes before the rows. A text that is too long fails with SQLite's `string or blob too big` when it is computed, so a constant one fails before any row, whatever the rows: also on an empty table, with `limit 0`, behind a condition that is false for every row, and whether its condition serves the access or not. Where SQLite's plan computes such a text only when a row reaches it and gives an answer, s4ql gives this error, which is SQLite's answer or an error ([the spec](spec.md)). A literal or an argument that is too long fails before anything is computed. SQLite refuses an argument that is too long when it binds it; a literal it computes where its plan does, so there s4ql may be the stricter one. [The engine's README](../internal/engine/README.md#when-a-text-is-too-long) has the cases.
- **For each row that an `update` changes,** it computes the values of `set` in the order of the text, each from the row as it was before the statement; then it checks `NOT NULL` of the columns that it sets, in the order of the table; and last the length of the record and, for a new key or new values of other unique columns, that no other row has them, in SQLite's order of the unique columns, the newest index first. The length is checked where the key comes in that order, so an error of other unique columns can come before it. Where no value of `set` has a column or calls `randomblob`, and neither the `where` nor a correlated subquery calls it, a value that is `null`, for a column that does not take `null`, fails before any row changes, once the update finds a row. It finds a row at the first row, in the order of the access, for which the `where` holds, before it evaluates the `where` of any later row, also where it otherwise evaluates the `where` of every row first. Where a value of `set` has a column or calls `randomblob`, or the `where` or a correlated subquery calls it, `NOT NULL` is checked for each row after the values of `set` of that row, as above; with `randomblob`, a second read of the rows would draw again.
- **An `update` that sets a unique column** checks each row as it changes it, against the table as the rows before it left it, and never at the end of the statement. So `update t set n = n + 1` on the values 1 and 2 fails or succeeds by the order of its rows. That order is the order of the access that the rules choose for the `where`, forward, without a `where` that of the primary key. It is the order of the primary key too where SQLite changes the rows in a second pass: with `returning`, with a subquery in the `where` or in `set`, and where `set` names a column of the primary key, of the index that the access reads, or of a foreign key, or a column that a foreign key references. SQLite runs the statement by the same rule, but its planner may choose another access, so it can fail where s4ql succeeds, and the reverse. The error is SQLite's for the order of s4ql, and the rows stored are the same wherever both succeed. Agreed by Markus on 2026-12-24.
- **An `insert` of several rows** does what inserts of its rows, one after another in the order of the text, would do, as one statement. A later row sees what an earlier one wrote, so a key that the statement gives twice fails with `UNIQUE constraint failed`, or is the conflict that `do nothing` or `do update` answers. The first row that fails, in the order of the text, fails the statement with its error, and nothing of the statement stays. In a transaction the statement is undone and the transaction stays open.
  - **Before it writes any row,** the statement gives, in this order: SQLite's errors for the numbers of values, `too many columns in result set` and `all VALUES must have the same number of terms`, which come even before `no such table`, but only once the table and the columns of the list are found where SQLite reads the rows as a compound, as it does for a row with a name or `randomblob`, and for the row after a first one with a value that is a `cast`; the errors of the names; `string or blob too big` for an argument, or for a literal that is a value of the first row on its own; the refusals of every row, first those of the operands and the arguments of its expressions, in the order of the text, and then that of a value of another type than its column, in the order of the rows and, within a row, of the table; the error of an expression of the first row, and then that of a default of it; and that of a part of `do update` that is computed before the insert, and then of `returning`. With `returning`, SQLite reads every row into a table of its own first, so the error of an expression of a later row, and `string or blob too big` for a literal of one, or for the record of a row in that table, come here too.
  - **Then it takes each row in turn:** its expressions and the lengths of its literals, its defaults, `NOT NULL` in the order of the table, and last its key and its other unique values, which give `UNIQUE constraint failed` or the conflict. The columns of the target of `on conflict` come first of these, then the others in SQLite's order, the newest index first. The length of the record is checked where the key comes in that order.
  - **An `insert` of one row** checks `NOT NULL` before it refuses a value of another type, unless it computes a value or a default, or has `do update`. An `insert` of several rows refuses first.
  - **`do update` changes a row that the same statement inserted or changed before,** once for each row that meets it, and `returning` gives a row for each change. The count of changes is the number of rows inserted and changed, and 0 where a row fails with SQLite's error.
  - [The known differences from SQLite](todo/writing.md#known-differences-from-sqlite) are in the todo.
- **An [`insert ... select`](todo/insert-select.md)** computes every row of its `select` from the state before the statement, and only then inserts the first. So it never reads a row that it wrote. It holds the rows in a read spool, which counts against [`Options.SpoolLimit`](todo/operators.md#spooling-reads); above the limit the statement fails and writes nothing.
  - **It inserts the rows in the order in which the `select` gives them:** that of its `order by`, and otherwise that in which it reads its rows. With `returning`, a `select` that can give more than one row needs an `order by` as one that runs alone does: `SELECT of more than one row without ORDER BY`, or `SELECT with an ORDER BY that can tie`. With neither `returning` nor `on conflict`, the order is in nothing that the statement stores: two rows that meet fail it in any order. Only where rows break several constraints can it decide which one the error names.
  - **A `select` that reads a table which an `on update cascade` of the statement's own `do update` changes is refused.** SQLite would show it the rows that an earlier row of the `insert` changed. A `select` that reads the table of the `insert` itself runs: SQLite computes all its rows first, as s4ql does.
  - **With an `on conflict`, the text decides the order, or the statement is refused.** Where two rows of the `select` meet on a key or on other unique columns, the order decides which is inserted, and which is skipped or updates the other. So s4ql refuses the statement where two rows can meet and no `order by` decides which comes first: `insert into d (k, v) select g, v from t where true on conflict (k) do nothing` needs `order by v`, or a term that tells the rows apart. That holds for a compound too, whose arms SQLite merges or runs one after another as its planner chooses. s4ql decides it from the text and the schema, as for a `limit`. Rows that cannot meet, such as those with the primary key of the table read, need nothing, unless `do update` sets a unique column.
  - **Result columns go to the columns of the `insert` by position,** never by name. One that can give a value of another type than its column is refused before anything runs, also where the `select` gives no row. `null` alone fits every column.
  - **Before it writes any row,** the statement gives, in this order: SQLite's errors of the names and of the number of columns; the refusals; the error of a default, of a part of `do update`, or of a part of `returning` that is computed before the first row, also where the `select` gives no row; and the error of the `select`. Then it takes each row in turn, as an `insert` of several rows does, and a row that fails takes the statement back.
  - **The commit object holds the rows.** A replay does not run the `select`.
- **An expression in `values`** names no column, since SQLite finds none there: `values (k + 1)` gives `no such column: k`. The expressions of a row are computed when the row is built, in the order of the text, before its defaults: those of the first row before the statement writes anything, and those of a later row once the rows before it are written, or, with `returning`, before the first is. The first that fails fails the statement, and nothing of it stays. The value then does what a literal of it would: the type check of the column, `NOT NULL`, the length of the record, the key, `excluded.<column>`, and `returning` all see it, and a `null` that an expression gives is no reason to take the default. The type is checked before anything is computed, from the operators, the functions, and the arguments. Every row, its defaults, and `do update` see the one instant of the statement. `randomblob` draws anew for each row and each call. The commit object holds the values, and the statement's text in its annotation, so a replay computes nothing.
- **An upsert** takes these steps for each row of its `insert`. The length of the record of that row is checked before its key is looked up. On a conflict with `do update`, it computes the conditions of its `where` on the row in the order of the text, up to the first that is not true, then the values of `set` in the order of the text, then checks `NOT NULL` of the columns that `set` gives, in the order of the table, and last the length of the new record. In `do update`, every part without a column and without a call of `randomblob` of `set` and of `where`, a whole expression without a column and each largest part without a column of an expression with one, such as `? || ?` in `set u = ? || ? || excluded.u`, is computed before the insert, in the order of the text, in one sequence with its expressions without a column; an error of one fails the statement before it changes anything, whether or not a row has the key. A part of an expression with a column is computed again with it on the row of the conflict.
- **A `default` that is an expression** is computed once for each row that an `insert` leaves its column out of, when the row is built: for the first row before the statement writes anything, and for a later row once the rows before it are written. The defaults of a row are computed in the order of the table, after the refusals of the statement and before `NOT NULL`, the length of the record, and `UNIQUE`. The first that fails fails the statement with its error, and those after it are not computed. An upsert computes them for each row that it proposes, whether or not a row has the key, and for the first before the parts of `do update`. A function of date and time in a default sees the one instant of its statement, which the clock gives in one read: the statement's own calls of such functions, also in `do update`, and its other defaults see the same instant. `randomblob` in a default draws anew at every computation: for each column, each row, and each statement, and for the row that an upsert proposes. So an `insert` that fails at `NOT NULL` or at `UNIQUE` has drawn already, and one that is refused, that fails before its row is built, or that runs in a read-only transaction draws nothing. A replay of the log never computes a default, since the log holds the computed values. An instance after a restart, and a second instance, compute later defaults from the stored expression, with their own clock and their own random bytes.
- **The expressions of `returning`** are computed for each row in the order in which the statement writes them, once the row is written and before the next one is, in the order of the text. An `insert` and an `update` give the values that the table stores, an upsert those of the row as it is then, and a `delete` those that the row had. An alias is not visible to another expression. The rows come once every row is written, in the order of the rows of `returning` above.
  - **An error of one row fails the statement:** it gives no row, and nothing of it stays. In a transaction the statement is undone and the transaction stays open. The error comes after that of a constraint that its own row breaks, and before that of one that a later row breaks. The expressions of every row of `values` are computed before the first row is written, so an error of one of them, also of a later row, comes before any error of a row of `returning`. `Exec` computes the expressions too, so it fails as `Query` does.
  - **A part without a column and without a call** is computed once, before the first row and also where there is none, so `delete from t where k = 99 returning 1 / (1 - 1)` fails, and an error of such a part comes before `NOT NULL` and `UNIQUE`. A constant with a call, such as `lower(? || ?)`, or with a `like`, which SQLite computes as a call, is computed whole and only with a row, so `delete from t where k = 99 returning 'a' like 'a' escape 'ab'` gives no row and no error. So is the left side of an `in` that names a column anywhere, unless its list is one constant, which makes it an equality. So is each element of a list of more than two constants, though a part inside such an element that is no call is computed before. In `set`, `where`, and `do update` a constant with a call is computed before any row, as above.
  - **Before the first row** the errors come in this order: `string or blob too big` for a literal or an argument, but not for a literal in a later row of `values` or inside an expression of `where`; the refusals of a type; the expressions of the first row of `values`, and then its defaults; the constants of `set` and `where`, or the parts of `do update`; the parts of `returning`; and, in an `insert` of several rows, the expressions of each later row of `values`, in the order of the rows, with the lengths of its literals.
  - **The clock** is read once for the statement, its defaults, `set`, and `where` included. `randomblob` draws anew at each call and for each row. For a row that `do nothing` or the `where` of `do update` passes over, `returning` computes and draws nothing, while a default of the proposed row still draws.
  - **A `real` column as a value that a `case` or a function chooses** is refused in an `insert` and an `update`, as in `returning coalesce(r, 0.5)`. SQLite takes the row from what it writes, where a whole number of up to 48 bits is an integer, so it gives `3` for a stored `3.0` there and `3.0` for `returning r`. A `delete` runs it and gives the `real`, as SQLite does.
  - **The names of its columns** are SQLite's: the alias, the text of the expression, or the name of the column. A missing column is an error after those of `where` and `set`, and `misuse of aggregate function count()` comes after every missing column.
  - **The log** holds the text of the statement and the rows that it changed, and nothing that `returning` computed.

### Order of names

A statement with several wrong names gives the error of the one that SQLite looks up first, with SQLite's offset. The order was measured on SQLite 3.54.1, and the tests compare it with the pinned version, for a `select` of one table and of joins of two to four tables, inner and left:

1. The tables of `from`, and then those of the subqueries: of the select list, `where`, and each `on`, each in the order of the text.
2. The names of the select list, `having`, `where`, the first `on`, the second, and so on, `order by`, and `group by`, in that order. It is the same for a column and a table that are missing and for a name that is ambiguous. The numbers of `order by` and `group by` outside the range of 1 to 65,535 fail with the names of their clause.
3. More than 2,000 terms in `group by`, then its numbers that are higher than the select list is long, and then an aggregate in it. Those of `order by` fail before the names of `group by`, and those of a compound before any of its terms is looked up.

SQLite reads each `on` as a further condition of `where`, as in `(where and (on1)) and (on2)`. A missing name under `is null` or `is not null` does not end the lookup at once: a later such test replaces it, and the next comparison ends it. So does an `and` or an `or` that begins on the right of another, as that of an `on` with two conditions does, and that of `x is null and (y is null and z is null)`. s4ql stops where SQLite does. A `not exists` after such a missing name ends the lookup too, and an `exists` does not.

**A name in a subquery is looked up in the subquery first,** and in the statement around it only if no table of the subquery has it. A name that two of its tables have gives `ambiguous column name`, also where the statement has a column of that name and where the subquery names that column with its table: `delete from t where k in (select g from a join b on b.k = a.k and a.k = t.g)`. A subquery of `in` that s4ql refuses for a column of the statement in its `order by` or `group by` still gives SQLite's error of any other name in it first.

What a name or a number stands for:

- **A name in `order by`** is the first result column of that name, and else a column of the tables. The columns of a `*` have their names there, at the place of the `*`. So `select v as k, k as v from t order by k` orders by `v`, and in `select *, 0 - k as k from t order by k` the column wins.
- **A name in `group by`** is a column of the tables, and else the first result column with that alias. So `select v as g, count(*) from t group by g` groups by the column `g` where `t` has one, and `order by g` beside it orders by `v`.
- **A name that two or more tables of a join have** gives `ambiguous column name`, also in `group by` where it is an alias too. A name that one table has needs no table before it.
- **A column with its table and without** is one column, in every clause: `select t.g, g + 1, count(*) from t group by g having t.g > 0 order by t.g`. A term of `group by` is matched by the columns that its names stand for, as in SQLite, whether another clause writes them with the table, with its alias, by the alias of a result column, or by a position. `a.n` and `b.n` stay two columns, also of a table joined with itself. A column that `group by` or `order by` has twice, in whatever writing, is refused.
- **A whole number alone** in `order by` or `group by` is the position of a result column, from 1. One outside the list gives `1st ORDER BY term out of range - should be between 1 and 2`. Anything else is a value and no position: `1 + 0`, `?`, `'1'`, `1.0`, and a number that does not fit 32 bits. A value orders and groups nothing, so s4ql refuses it. It also refuses the other spellings of a position, `+1`, `(1)`, `0x1`, and `0_1`.

## Milestones

A milestone is a goal that several pieces of work lead to. It helps to choose what comes next. It is not a specification: s4ql's own decisions take precedence over what a milestone needs, and a conflict with its design is reported to Markus. Markus on 2026-11-24: "take care not to overfit to accomodate goqite and glue. They just serve as a milestone."

- **The first application on s4ql: [glue](https://www.maragu.dev/glue).** `maragu.dev/glue` runs on s4ql in place of SQLite. Markus on 2026-11-19: "a nice second milestone: get maragu.dev/glue working on this storage instead of SQLite." The SQL that it needs and s4ql does not have yet is in [the research note on glue](research/glue-on-s4ql.md), and by area in [the feature map](research/feature-map.md). Slices 5 to 15 led towards it. Its known conflicts with s4ql's design:
  - None of glue's six tables is `strict, without rowid`.
  - The table `migrations` of maragu.dev/migrate has no primary key.
  - goqite, the queue that glue uses, has a trigger.
  - The session store that glue uses, scs, writes with `REPLACE INTO`.

## Expressions and functions

**Supported now:**

- Literals: a decimal integer that fits 64 bits, with at most one `-` in front; a real, such as `1.5`, `.5`, or `1e3`, read to the same float as SQLite reads it, bit for bit; a string in single quotes; a blob, such as `x'6162'`; and `null` (slices 1, 4, and 6).
- A plain `?` in place of a value in `values`, `set`, `where`, and `limit` (slices 2, 7, 8, and 13).
- Numbered and named parameters, `?1`, `:name`, `@name`, and `$name`, wherever a plain `?` runs ([parameters](todo/params.md), 2026-12-25):
  - A statement has parameters of one kind. A mix is refused, also of `:a` and `@b`. Markus on 2026-12-25: "I want to keep plain ? working (why would we refuse it?), but refuse mix."
  - The numbers are SQLite's: `?3` is 3, and a name has one number wherever it stands, given in the order of the text. So one parameter is one value, and `select a + ?1, count(*) from t group by a + ?1` runs.
  - `?0`, `?01`, a number above 32,766, `#name`, a name with other characters than ASCII letters, digits, and `_`, and `$2` where SQLite numbers it 1 are refused.
- Exact types: a value that is not null has the type of its column (slice 4).
- Arithmetic, built on 2026-11-25, with the notes in [todo/arithmetic.md](todo/arithmetic.md):
  - An expression is built from columns, integer and real literals, parameters, parentheses, `+`, `-`, `*`, `/`, and a unary `-`. It may stand as the value of an assignment in `set` (of an `update` or an upsert's `do update`) and as either side of a comparison in a `where`, and since then also in the select list, `values`, `returning`, `on`, `having`, `group by`, and a `default`.
  - An integer overflow, a division by zero, and a real result that is not finite are errors, and the statement then changes nothing. In the driver they match `s4ql.ErrEvaluation`, with `s4ql.ErrOverflow`, `s4ql.ErrDivisionByZero`, or `s4ql.ErrNotFinite`.
  - Text and blobs never meet arithmetic. An integer against a real across a comparison or a `set` is refused.
  - A column may be compared with, or copied from, a column of the same type.
  - Checked with the evaluator against SQLite with generated expressions and a fuzz test, the engine's differential tests, and independent reviews. Its generated workload, planted bugs (seven in the differential test, six in the simulation), and driver test are built (2026-11-25); the statement pass and the evaluator are mutation-tested (2026-11-26: 645 and 649 mutants, none unexplained), and so is the engine (2026-11-26: 2,488 mutants, none unexplained).
- Text, built on 2026-11-26, with the notes in [todo/text-functions.md](todo/text-functions.md): the statement pass reads `||`, `lower`, and `hex`, and the evaluator, the engine, and the `database/sql` driver compute them, where arithmetic runs. The evaluator is compared with SQLite by generated expressions and a fuzz target, and the engine by `TestEngine_text`; since 2026-11-26 the generated workload writes text, and the engine's differential test compares it with SQLite, also at the edges of a lowered length limit. The driver's generated test runs the same workload. The planted bugs of `||`, `lower`, and `hex` are not built. A `where` compares values and expressions; see [Reading](#reading).
- `strftime` of the current time, built on 2026-12-03, with the notes in [todo/date-functions.md](todo/date-functions.md):
  - `strftime(format)` and `strftime(format, 'now')`, with every specifier of SQLite 3.55.0, each giving SQLite's exact text, wherever `lower` and `hex` run. The format is any text expression. An unknown specifier and a `null` format give `null`.
  - The engine reads the host's clock once for each run of a statement, at its first `strftime`, and every `strftime` of the statement sees that time, also in its subqueries and over all its rows. The time is taken to the millisecond, in UTC. A statement without `strftime` does not read the clock for its time (with a tracer, the start of each span reads it, which no value sees).
  - A time outside the range of SQLite's date functions, from the year -4713 to the year 9999, is an evaluation error, where SQLite gives `null`. In the driver it matches `s4ql.ErrEvaluation`.
  - Checked against SQLite at set times: the evaluator for every specifier at chosen and random instants, the engine with a clock that stands at the oracle's time, and moves within a statement in its fuzz targets so that a second read shows, and the driver with hand-written tests. The driver's comparison with mattn gives both sides one clock that the test sets, and compares every statement with `strftime` in full.
  - Not yet: a time value other than `'now'`; modifiers, such as `'utc'` and `'+1 day'`; and `strftime` in the select list of a subquery or in an index. Each is refused. A `default` takes `strftime` since 2026-12-04; see [Schema](#schema).
- The current time by its other names, built on 2026-12-23, with the notes in [todo/expressions.md](todo/expressions.md#the-current-time):
  - `current_timestamp`, `current_date`, and `current_time`, and `datetime()`, `date()`, `time()`, `unixepoch()`, and `julianday()`, each function also with `'now'`, wherever `strftime` runs. `unixepoch` is an integer, `julianday` a real, and the others are text. None gives `null`.
  - They follow the rules of `strftime`: one read of the host's clock for each run of a statement, in UTC, to the millisecond, and an evaluation error for a time out of range.
  - In a `default` too: `default current_timestamp`, and a function in parentheses, `default (unixepoch())`. The commit format stores the call, and an `insert` stores its value.
  - Checked against SQLite at set times by hand-written tests and by a profile of the generated checks, with twelve planted bugs.
  - Refused: the time in the select list of a subquery; a time value other than `'now'`; modifiers; and `timediff`.
- `randomblob`, built on 2026-12-04, with the notes in [todo/randomness.md](todo/randomness.md):
  - `randomblob(N)` gives a blob of N bytes from the host's random bytes, wherever `strftime` runs. `hex` takes it, as in goqite's id, `'m_' || lower(hex(randomblob(16)))`. The length is an integer expression: a literal from 1, a `?`, an `int` or `integer` column, or arithmetic of them.
  - An expression that calls `randomblob` is computed anew for each row and at each call, also without a column, and never serves the access. A subquery is still computed once. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions).
  - A length that is `null` or below 1 is an error, where SQLite gives one byte: a literal is refused, and a length from a row, an argument, or arithmetic is an evaluation error, which matches `s4ql.ErrEvaluation` in the driver. A real, text, or a blob as the length is refused, where SQLite converts it. A length above the length limit fails with SQLite's `string or blob too big`.
  - Checked against SQLite's own `randomblob` for the type, the length, and the errors; exactly, with one stream of bytes on both sides, in the evaluator, the engine, and the driver's comparison with mattn; and with a host that counts the draws.
  - Not yet: `randomblob` in an index, and `random()`. Each is refused. A `default` takes `randomblob` since 2026-12-04; see [Schema](#schema). Its generated workload writes it in `set` and `where`, and the engine's simulation plants two bugs of it, since 2026-12-08; its mutation testing is open.
- `case`, `coalesce`, `ifnull`, `nullif`, and `iif`, built on 2026-12-23, with the notes in [todo/expressions.md](todo/expressions.md#case-coalesce-ifnull-nullif-and-iif):
  - `case when c then x ... [else y] end`, `case v when w then x ... [else y] end`, `coalesce(a, b, ...)`, `ifnull(a, b)`, `nullif(a, b)`, and `iif(c, x, ... [, y])`, also spelled `if`, wherever an expression may stand: the select list, `where`, `on`, `group by`, `having`, `set`, `values`, `do update`, an argument of an aggregate, as in `sum(case when paid = 1 then 1 else 0 end)`, and a `default`. `order by` takes one through its alias, or as a grouping term.
  - The values and their types are SQLite's, row by row, and an operand that is not taken is not computed, by the rule under [Order of rows and expressions](#order-of-rows-and-expressions). `null` comes where no branch is true and there is no `else`.
  - A condition of a `case` or of `iif` is what a condition of a `where` is, with `and`. `or`, `not`, `between`, and a condition that is a number alone are refused.
  - Values of several types, as in `coalesce(name, 0)`, work where nothing compares or orders them: in the select list, in `count`, in arithmetic, `sum`, `avg`, `abs`, and `round` for integers with reals, in `hex`, `length`, `octet_length`, and `substr` for text with blobs, and in `typeof` and `cast`. In a comparison, `in`, `nullif`, `case v when`, `set`, `values`, `min`, `max`, `order by`, and `group by` they are refused.
  - Refused: a subquery inside a `case` or a function, a condition as a value of one, and `case`, `iif`, or a function before `is null` in a `where`, as every expression there.
  - Checked against SQLite with generated expressions in the evaluator, and with the profile `conditional` in the engine's differential tests, the simulation, which finds nine planted bugs, and the driver's generated test.
- More text functions and `cast`, built on 2026-12-24, with the notes in [todo/text-functions.md](todo/text-functions.md#more-functions-and-cast):
  - `length`, `octet_length`, `upper`, `substr` and `substring`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `abs`, `round`, `unicode`, `char`, `typeof`, `min` and `max` of two arguments or more, and `cast(x as type)` with `int`, `integer`, `real`, `text`, or `blob`, wherever `lower` and `hex` run. Each gives SQLite's value.
  - Each takes only the types of its arguments and refuses any other, where SQLite converts silently. `length(12.5)` is refused, and `length(cast(12.5 as text))` gives SQLite's answer. `cast` is the one explicit conversion, and gives SQLite's own.
  - A text that is not valid UTF-8 or has the character NUL, from `cast(x'ff' as text)` or `char(0)`, and an infinite `cast('1e999' as real)` are evaluation errors, which match `s4ql.ErrEvaluation` in the driver. `abs` of the smallest integer gives SQLite's `integer overflow`.
  - Refused: a `cast` to any other type, such as `bigint` or `numeric`.
  - Checked against SQLite with generated expressions in the evaluator, and with the profile `textfns` in the engine's differential tests, the simulation, which finds its planted bugs, and the driver's generated test.
- JSON, built on 2026-12-25, with the notes in [todo/json.md](todo/json.md):
  - `doc -> '$.a'` gives the JSON text of a value, byte for byte as SQLite does. `cast(doc ->> '$.a' as text)`, `as integer`, and `as real` give the value itself, and `doc ->> '$.a' is null` and `is not null` test for one. They run wherever `lower` and `hex` do, but not in a `default`.
  - The path is a string in the statement, a full one from `$`: `$.a`, `$."a b"`, `$.a[0]`, and `$.a[#-1]` for the last element.
  - Strict where SQLite is lenient. The document is checked whole: JSON5, a name twice in one object, an unpaired surrogate, and the character NUL in a name are evaluation errors, which match `s4ql.ErrEvaluation` in the driver. So is a value of another type than its `cast` names, which SQLite converts silently. A text that is no JSON gives SQLite's `malformed JSON`.
  - `->` is compared only by `=`, `<>`, `in`, and `not in`, and in `case x when` and `nullif`, with strings that are JSON as `->` writes it, such as `'[]'` and `'true'`. A field serves no index.
  - Refused: `->>` without a `cast`, a shorthand path, `->` as a number or in an order comparison, and every function of JSON, such as `json_extract`, `json_each`, and `json_set`.
  - Checked against SQLite with generated documents in the reader and the evaluator, and with the profile `json` in the engine's differential tests, the simulation, which plants twelve bugs, and the driver's generated test.
- No other function. `quote` and every other one are refused, the functions of JSON among them.
- A comparison (`=`, `==`, `!=`, `<>`, `<`, `<=`, `>`, `>=`) and `is null` or `is not null` as a value of the select list (the select list, step 3, 2026-12-03), with the notes in [todo/select-list.md](todo/select-list.md). Its value is SQLite's 1, 0, or `null`: a `null` on either side of a comparison gives `null`, and `is null` and `is not null` never do. Two operands of different types are refused, as in a `where`, and a literal `null` meets every type.
- [`like` and `not like`](todo/text-functions.md#like-and-not-like) as a value of the select list and of `returning`, 1, 0, or `null` (2026-12-24). Its operands may be of any type, since SQLite's `like` reads the text of each.

**Decided,** with the details in [todo/expressions.md](todo/expressions.md):

- Expressions are evaluated by an evaluator of s4ql's own, in Go, which is checked against SQLite with generated expressions. The cache's SQLite does not evaluate them. Agreed by Markus on 2026-11-24.
- For every expression, s4ql gives SQLite's answer or an error, never a different answer. An integer with a real, such as `1 + 0.5`, works as in SQLite. So an application written for s4ql also runs unchanged on SQLite. Agreed by Markus on 2026-11-24.
- Time and randomness come from the host. `'now'` is the host's clock, one value for each statement (also inside a transaction, where each statement reads the clock again), and random bytes come from the host's source. Agreed by Markus on 2026-11-24. Built for time through `strftime` on 2026-12-03 and its other functions on 2026-12-23, and for randomness through `randomblob` on 2026-12-04, all above.
- The annotation of a statement does not record the time that it read or the random bytes that it drew: it says what the client sent, and what a statement saw is in the rows. Agreed by Markus on 2026-11-26.
- Which operators and functions come first is decided by what is needed next, and the others follow by need. Decided by the lead on 2026-11-24.

**Undecided:**

- Other literals, such as `+1`, `0x10`, `1_000`, and `true`.

**Rejected,** where SQLite's answer is a quirk (agreed by Markus on 2026-11-24): arithmetic on text, such as `'1' + 1` and `'abc' + 1`; an integer overflow, where SQLite silently gives a float; a division by zero, where SQLite gives null; and a comparison of values of different types by SQLite's order of types.

## Reading

**Supported now:**

- `select` of named columns, in any order and also more than once, or of `*`, from one table (slice 5).
- [Joins of two to eight tables](todo/joins.md) in a top-level `select` and in the subquery of `in`, inner and left in any mix. Write `join`, `inner join`, `cross join`, or `left join` with `on`. A condition in `on`, or for an inner join in `where`, must pin the first column of the primary key or an index of each table after the first to a column of an earlier table or a constant. For example, `from a join b on b.parent = a.k` needs a key starting with `parent` on `b`.
- Table aliases with or without `as` and qualified names, also for one table. An alias hides the original name. In `select a.*, b.k from t a join t as b on b.k = a.parent`, `a.*` gives all columns of the first row. A plain `*` gives the columns of every table, in the order of the text.
- `count(*)`, `count(x)`, `min(x)`, `max(x)`, `sum(x)`, `avg(x)`, and, since 2026-12-28, `total(x)` in a `select` from one table or a join, with or without `as` and with any supported `where` ([aggregates](todo/aggregates.md), steps 1–4, 2026-12-16 to 2026-12-18). A result column may combine aggregates in arithmetic, text expressions, comparisons, tests for `null`, or `in` of a list. Literals, parameters, expressions without a column, and `exists` may stand beside aggregates.
  - The query gives one row per group that passes `having`. Without `group by`, even empty input forms one group. `count(*)` counts all passing rows in the group. Each aggregate with an argument ignores `null`. With no values left, `count(x)` gives 0, `total` gives 0.0, and `min`, `max`, `sum`, and `avg` give `null`.
  - `sum`, `avg`, and `total` take integer or real expressions. `sum` gives the same type as its argument, and the other two give a real. For integers, all three give SQLite's `integer overflow` if the total overflows in [some order of the rows](#order-of-rows-and-expressions). For reals they use SQLite's compensated summation. A non-finite result gives an evaluation error.
  - **An `order by` in the call,** as in `sum(price order by id desc)`, sets the order in which the values are added, [since 2026-12-28](todo/aggregates.md#the-order-of-a-sum-2026-12-28). A call that can add a real needs one that leaves no two rows of a group tied, by the test of a `limit`, or that names the argument itself. The other aggregates take none.
  - An aggregate query cannot select `*`. Every column in the select list, `having`, or `order by` must belong to an aggregate or a matching grouping expression. s4ql refuses duplicate aggregates whose argument calls `randomblob`, more than 1,000 aggregates in a statement, and a second outermost aggregate in the `where` of an aggregate query. It also refuses `count()`, other aggregates, `distinct` in an aggregate other than `count`, `all`, `filter`, `over` but for `count(*) over ()`, `order by` inside a call other than of `sum`, `avg`, and `total`, aggregates in `exists` or without `from`, and `limit` on an aggregate query without `group by`. Aggregates in `where` or `set`, nested aggregates, and aggregate aliases inside an aggregate in `where` give SQLite's misuse errors.
- `group by` one or more distinct columns or deterministic expressions over columns, with or without aggregate calls ([aggregates](todo/aggregates.md), steps 5 and 6). For example, `select g, lower(name) as n, count(*) from t group by g, lower(name) order by g, n limit 3` counts rows in the first three groups. Empty input gives no groups.
  - Grouping terms can use arithmetic, concatenation, `cast`, every supported function but `randomblob`, `case`, comparisons, tests for `null`, `in` or `not in` lists, and `like`. A term can also be the alias or the position of a result column, and then groups by its expression: `select g/2 as half, count(*) from t group by half` and `group by 1`. s4ql refuses terms without a column, subqueries, and calls of `randomblob` in `group by`, and an aggregate there gives SQLite's error.
  - A result may use a whole grouping term inside a larger expression. For example, `group by g/2` permits `g/2 + sum(i)` and refuses `g`. Matching follows the [same literal rules as ordering](../internal/sql/stmt/README.md#aggregates), so `g/2.0` differs from `g/2.00`.
  - Two `null` values group together, as do equal numbers, including both signs of zero. Text uses binary collation and blobs compare byte for byte. The [key a group shows](todo/aggregates.md#step-6) can depend on which row supplies a `min` or `max`.
  - `having` filters groups by comparisons, tests for `null`, and `in` or `not in` of a list or a subquery, and `like`, joined by `and` and `or`. It can use aggregates absent from the select list and can discard the single group of an ungrouped aggregate query. A literal before `is null` or `is not null` is refused, since SQLite drops the conditions beside a false one with the names in them.
  - `order by` may repeat grouping expressions or name their aliases or positions. `having` takes no result alias, and neither does a larger expression in `group by` or `order by`, such as `half + 1`.
- `order by` an aggregate, its alias, or an expression containing aggregates, with grouping terms in any order and direction ([aggregates](todo/aggregates.md#step-6), step 6). For example, `select g, count(*) as n from t group by g order by n desc, g limit 3` gives the three largest groups, breaking ties by `g`. A sort key can use an aggregate absent from the select list, as in `order by sum(i) + g`. A scalar subquery can order by an aggregate only with both `group by` and `limit`.
- `select distinct` over one table or a [join](todo/joins.md), without `from`, as a scalar subquery, and in `exists` and the subquery of `in`, where it changes nothing ([distinct](todo/distinct.md), 2026-12-23). It gives one row for each different row of the select list. `select all` is the plain select.
  - Two rows are equal as in `group by`: two `null` values are equal, and so are both signs of zero. Text uses binary collation and blobs compare byte for byte. The row shown is the first in the order of the scan, which reads forward.
  - The grouping always runs, also with a primary key in the list or with `limit 1`. The engine computes the select list for every row that it reads and that passes the conditions, also for a duplicate, so an expression that fails there fails the statement.
  - Where the key of the access holds equal rows side by side, the rows stream in the order of that key, a `limit` stops the scan, and the rows before an error are given. Otherwise, and for a join, the engine reads forward, and a [read spool](todo/operators.md#spooling-reads) sorts by the terms of `order by` and then by the other listed columns and expressions in the order of the list. The spool holds the first row for each key alone, and an error precedes every row.
  - `order by` takes the columns, aliases, and expressions that the list holds. A `limit` counts distinct rows. It requires an `order by` that names every listed column and expression, or the primary key, or a unique set without `null`, of each table that those it leaves out read, where [columns that the `where` pins](#slice-13-order-by-and-limit-on-select) count as named. A value without a column needs no term. For example, `select distinct p.* from posts as p join tags as t on t.post = p.id order by p.id limit 10` runs with an index on `tags (post)`.
  - s4ql refuses an `order by` outside the list, also in a subquery of `in`, where it decides nothing, a `limit` under any other order, `distinct` beside an aggregate or `group by`, and `randomblob` in the list, as the [table of refusals](todo/distinct.md#refusals) lists.
- `count(distinct x)` wherever `count(x)` may stand: alone and beside other aggregates, in groups, in `having` and `order by`, over a [join](todo/joins.md), and in a scalar subquery or one of `in` ([distinct](todo/distinct.md#countdistinct-x-2026-12-23), 2026-12-23). A query can have several with different arguments. For example, `select day, count(distinct visitor) as visitors, count(*) as views from hits group by day order by day` gives each day's visitors.
  - It counts the different values of `x` in the group. `null` is no value, so a group without another one gives 0. Two values are equal as in `select distinct`: text compares byte for byte, and both signs of zero are one value.
  - The engine computes `x` for every row of the group, also for a value that it has counted, so an expression that fails there fails the statement.
  - The count does not depend on the order of the rows, so the engine sorts nothing for it. It keeps the different values of the group until the group ends, and they count against [`Options.SpoolLimit`](todo/operators.md#spooling-reads). A million rows with ten different values hold ten. A million different integers hold 26 MB.
  - s4ql refuses `distinct` in `sum`, `avg`, `total`, and `group_concat`, whose result can depend on the order of the values, and in `min` and `max`, where it changes nothing. The [table of refusals](todo/distinct.md#refusals-of-distinct-in-an-aggregate) lists them.
- `count(*) over ()` and `row_number() over ([partition by ...] order by ...)`, each as a whole result column of a `select` from one table, a [join](todo/joins.md), or a [common table expression or a subquery](todo/cte.md), with or without `as` ([aggregates](todo/aggregates.md#window-functions-2026-12-24), 2026-12-24). For example, `select id, title, count(*) over () as total from posts where author = ? order by id limit 20` gives a page and the number of all rows that it is a page of.
  - **The latest row of each group** is a filter around a numbered body: `with ranked as (select t.*, row_number() over (partition by g order by ts desc, id) as rn from t) select id, g, ts from ranked where rn = 1 order by id limit 20`. `rn <= 3` gives three of each group. The `select` around it can filter, order, limit, group, and aggregate the rows as any `select` over a body can.
  - They see the rows that pass `where`, before `order by` and `limit`. With `group by`, `count(*) over ()` counts the groups that pass `having`, and `row_number()` is refused: it numbers the groups from a `select` around them.
  - `row_number()` counts from 1 in each partition, in the order of its window. The terms of `partition by` and `order by` are expressions with a column, and together they must include every column of the primary key, or of one unique set without `null`, of each table, as plain columns, so that no two rows tie. With `unique (a, b)`, `partition by a order by b` does. Columns that the `where` pins by `=` count too. Over a body they must include what tells its rows apart, as a `limit` around it does. Two rows of a `union all` can be equal but for the sign of a zero, and then no order of the window tells them apart: beside a `real` that can be `-0.0`, such a `row_number()` [is refused](todo/row-order.md#the-numbers-of-two-zeros). Two `null` values are in one partition, and so are both signs of zero. `null` comes first ascending and last descending.
  - `order by` may name a `row_number()` by its alias or its position. It is total, as a `limit` requires, if it also names every term of the `partition by`: a plain column by its name, and an expression by an alias or a column of a body that stands for the same one.
  - The engine reads every row before it gives the first, also with a `limit`, so an error in the `where` or in a term of a window precedes every row. An error in the select list comes after the rows before it, but for groups in the order of an aggregate, which have [their own rule](#order-of-rows-and-expressions). `limit 0` reads nothing.
  - The rows are held in [read spools](todo/operators.md#spooling-reads), once for each different window of a `row_number()` and once in the order of the statement, there with a `limit` only the first of them. All count against `Options.SpoolLimit`.
  - s4ql refuses the other window functions, other aggregates over a window, frames, named windows, a window function anywhere but as a whole result column, and one in a scalar subquery, in `exists`, or in the subquery of `in`. The [list of refusals](todo/aggregates.md#refusals-of-window-functions) has each.
- A common table expression or a subquery as the only table of a top-level `select` ([cte](todo/cte.md), 2026-12-23): `with x as (select ...) select ... from x` and `select ... from (select ...) as x`. For example, `with n as (select parent, count(*) as c from child group by parent) select parent, c from n where c > 1 order by c desc, parent limit 10`.
  - The body is any `select` that runs on its own, but for one that calls `randomblob`. It can read another body, up to 100 in a chain. One `with` can hold several common table expressions, which can name each other in either direction. A list of names, as in `x(a, b)`, names the columns, and a name in `with` hides the table of that name.
  - A `limit` around a body requires an `order by` that tells the body's rows apart. It must name every grouping term of a `group by`, the primary key, or a unique set without `null`, of each table that a plain body reads, or, where a `distinct` lists neither, every column of its list. The body must list what the `order by` needs. A body of one row needs no `order by`, and the body's own `order by` does not count.
  - s4ql refuses `with recursive`, `with` before an `update`, a `delete`, or an `insert` of `values`, either form inside a subquery, and, in a body, `values` and `order by` without `limit`. It also refuses the hint `materialized`.
- A common table expression or a subquery as a table of a join ([cte](todo/cte.md#a-body-as-a-table-of-a-join-2026-12-25), 2026-12-25): on either side of `join`, `cross join`, and `left join`, with tables and with each other, and one common table expression in several places. For example, `with n as (select parent, count(*) as c from child group by parent) select p.name, n.c from parent as p left join n on n.parent = p.id order by p.id, n.parent` gives each parent the number of its children, and a body with `row_number() over (partition by parent order by ts desc, id) as rn`, joined `on x.parent = p.id and x.rn = 1`, the latest child of each.
  - s4ql refuses a body after the first table that neither has an equality in a condition nor gives one row at most, and a `limit` that lacks what tells the rows of a body apart. A join without `on`, a `right join`, and `using` are refused as between tables.
- `union all` and `union` between up to 500 `select`s, also mixed, as a statement, in a common table expression, and in a subquery in `from`, alone or as a table of a join ([union](todo/union.md), 2026-12-24). For example, `select 'note' as kind, id, title from notes where owner = ? union all select 'task', id, name from tasks where owner = ? order by title, kind, id limit 20` gives the first 20 of both tables.
  - An arm is any `select` that runs on its own, but for one that calls `randomblob`. Several arms can read one common table expression, and a `with` stands before the first arm for all of them.
  - `order by` and `limit` after the last arm are those of the compound. A term is the position of a result column or a name, looked up in the arms from the first. An arm with an `order by` and a `limit` of its own is written `select * from (select ... order by ... limit ...)`.
  - A `limit` requires every result column in the `order by`, since no key tells the rows of two arms apart. The same holds for a `limit` around a compound in a body.
  - The result columns have the names of the first arm, and their number is the same in each arm. `union` and `order by` need the values of a column to be of one type in every arm, with `null` beside any. In a body, `union all` too refuses a column with reals in one arm, alone or beside blobs, and an integer in another.
- An expression in the select list, of literals, `?`, columns, arithmetic, `||`, `cast`, `case`, and [every supported function](#expressions-and-functions), mixed with columns and `*`, and an alias with `as` on any result column (the select list, step 1, 2026-12-02). `order by` may name an alias, which wins over a column of its name, the first of two equal aliases winning, as in SQLite. A column of the result is named by its alias, its column, or the text of its expression, as SQLite names it. A result alias in the `where`, a result alias without `as`, and an alias in single quotes, brackets, or backticks are refused; see [todo/select-list.md](todo/select-list.md).
- `order by` and `group by` by the position of a result column, such as `select g, count(*) from t group by 1 order by 2 desc, 1`, with and without a join ([joins](todo/joins.md#step-7-names-in-sqlites-order-aliases-and-positions), 2026-12-23). A `*` counts as its columns. [The rule of names](#order-of-names) says what a name and a number stand for.
- A `select` without `from`, of the values that a select list takes, such as `select 1` and `select ? + 1 as n, lower(?), null`, which gives one row (the select list, step 2, 2026-12-02). It is a read like any other, which needs the instance to serve. SQLite's `no tables specified` for a `*` and `no such column` for a name; `where`, `order by`, and `limit` on it, and a subquery without `from`, are refused; see [todo/select-list.md](todo/select-list.md).
- A comparison, `is null`, or `is not null` as a whole result column, and `exists (select ...)` as a whole result column, with and without `from`, and as a whole condition of the `where` of a `select`, an `update`, or a `delete`, alone or joined by `and` or `or` (the select list, step 3, 2026-12-03). The subquery of `exists` stops at the first row that passes its `where`; its select list is checked and never computed. `not`, `and` and `or` as result columns, parentheses around a comparison that is one, and a comparison or `exists` as an operand are refused; see [todo/select-list.md](todo/select-list.md).
- `where` with comparisons of a column, or an expression of arithmetic or text with a column, with a literal, a `?`, a scalar subquery, a column, or an expression of the same type, with either side first, by `=`, `==`, `!=`, `<>`, `<`, `<=`, `>`, and `>=`; `is null` and `is not null`; joined by `and` (slices 7, 12, and 15, arithmetic, and text) and by `or`. Both sides may be values without a column, as in `where (select count(*) from u) > 0` and `where ? = 1`, also in `on`, and a `?` or a scalar subquery may be tested for `null` ([comparisons between values](todo/expressions.md#comparisons-between-values), 2026-12-22). `is null` of a literal is refused.
- `in` and `not in` of a list, such as glue's `where id in (?, ?)`, in every `where` that takes a comparison, of the side that a comparison tests, with elements that a comparison takes as its value, each of the type of the side; and as a whole result column (IN of a list, 2026-12-04). Its values are [looked up by a key](#order-of-rows-and-expressions) where the column has one (2026-12-25), and it filters the rows that are read otherwise. The empty list, IN of a table, a row value, and IN as an operand are refused; see [todo/in-list.md](todo/in-list.md).
- `x in (select ...)` and `x not in (select ...)` in the `where` of a `select`, an `update`, or a `delete`, in the `on` of any join, and, where the subquery is not correlated, in `having`, alone, beside `and`, or inside `or` ([IN of a subquery](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-), 2026-12-24). The subquery is any `select` of one column that runs as a statement of its own, over the same table or another: with aggregates, `group by`, `distinct`, `order by` with `limit`, or a join. Its column must be of the type of `x`. For example, `delete from sessions where user_id in (select id from users where active = 0)` deletes the sessions of the inactive users.
- Correlated subqueries, one level deep ([correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24), 2026-12-24): `exists`, `not exists`, `in`, `not in`, and a scalar subquery in the `where` of a `select`, an `update`, and a `delete`, and in the `on` of any join, alone, beside `and`, or inside `or`; and `exists` and a scalar subquery as whole result columns. The statement around them reads one table, a join, or a common table expression or a subquery in `from`, also as a table of a join. For example, `select k from users where not exists (select 1 from orders where orders.user = users.k)` gives the users without an order, and `select k, (select count(*) from orders where orders.user = users.k) as n from users order by n desc, k` counts the orders of each. [Its rule](#order-of-rows-and-expressions) says when a subquery runs, and [the table of refusals](todo/subqueries.md#refusals-of-correlated-subqueries) has the forms that s4ql refuses.
- `not exists (select ...)` as a condition and a scalar subquery as a whole result column, with or without an alias, also where the subquery is not correlated and so runs once (2026-12-24).
- [`or`](todo/or.md) between conditions, and parentheses around them, in the `where` of a `select`, an `update`, a `delete`, and a subquery, in the `on` of an inner or left join, and in `having` (2026-12-23), as in `where owner = ? and (name = ? or (? is null and views > 10))`. Up to 100 parentheses can be open at once. An `or` filters and finds no rows; [its rule](#order-of-rows-and-expressions) says what is computed and when. The conditions of `do update` take parentheses, and no `or`.
- [`like` and `not like`](todo/text-functions.md#like-and-not-like), with `escape`, in every `where` that takes a comparison, that of `do update` too, in `on`, and in `having`, alone or joined by `and` and `or`; as a whole result column; and as a key of `group by` (2026-12-24), as in `where owner = ? and name like ? escape '\'`. Each operand is a column, a literal, a `?`, or an expression of arithmetic or text, of any type. `%` matches any number of characters and `_` one, the two cases of an ASCII letter match, and the character after the escape character matches itself. A `like` filters and finds no rows; [its rule](#order-of-rows-and-expressions) says what is computed and when.
- `order by` one or more columns, each `asc` or `desc`, and `limit` with a number or a `?` (slice 13). A `select` that can return more than one row, and a `limit` on a `select` or a scalar subquery, require an `order by` that [leaves no two rows tied](todo/row-order.md) (2026-12-29). `order by random()` gives a random order.
- A [scalar subquery](#slice-15-a-scalar-subquery-in-where) in the `where` of a `select`, an `update`, or a `delete` reads one column from one table (slice 15). It can also compute one aggregate result column, as in `where a = (select max(a) from t)` or `where (select count(*) from u) > k` (aggregates, step 3, 2026-12-17).
- A single table or the outer table of a join uses the primary key or an index, chosen by fixed rules, and scans the whole table otherwise (slices 7, 9, and 13). The rules of order are under [Order of rows and expressions](#order-of-rows-and-expressions).

**Decided,** with the details in [todo/operators.md](todo/operators.md):

- The engine groups and joins rows in Go. Both operators use the ordered scans and key lookups of the cache.
- An operator that holds rows has a limit on its memory; see [Limits of the core](#limits-of-the-core).

The [generated checks](todo/generated-workload.md#group-by-and-having-2026-12-19) cover all five aggregates, grouping by columns and expressions, ordering by an aggregate, and scalar subqueries of these. The engine simulation checks 61 planted bugs in these queries. The core simulation checks five more, two in scans of distinct prefixes and three in the read spool.

Joins have generated checks since 2026-12-22 ([todo/joins.md](todo/joins.md#step-4-generated-checks-and-planted-bugs)): a profile of joins of two tables, and since 2026-12-23 [one of joins of three tables or more](todo/joins.md#step-6-joins-of-three-tables-or-more), in the engine's differential tests, its simulation, and the driver's generated test, each judged by one model that has SQLite run the engine's loops. The engine simulation checks 26 planted bugs in joins.

`select distinct` has generated checks since 2026-12-23 ([todo/distinct.md](todo/distinct.md)): a profile of its own in the engine's two differential tests, its simulation, and the driver's generated test. One model judges each statement. It has SQLite give the rows that the statement visits and drops the duplicates in Go, so it shares nothing with the `distinct` of SQLite or of the engine. The engine simulation checks twelve planted bugs in `distinct`.

`count(distinct x)` has generated checks since 2026-12-23 ([todo/distinct.md](todo/distinct.md#countdistinct-x-2026-12-23)): a profile of its own in the same four tests, judged by one model. SQLite gives it the rows that the statement visits, and it computes the groups and every aggregate in Go. The engine simulation checks ten planted bugs in it, three of them in the core's set of values.

The window functions have generated checks since 2026-12-24 ([todo/aggregates.md](todo/aggregates.md#window-functions-2026-12-24)): a profile of its own in the same four tests, judged by one model. SQLite gives it the rows that the `where` leaves, and it numbers, counts, and orders them in Go, so it shares nothing with the window functions of SQLite or of the engine. The engine simulation checks sixteen planted bugs in them, three of them in a body.

`or` has the same checks since 2026-12-23 ([todo/or.md](todo/or.md#generated-checks-and-planted-bugs)), on selects of one table, groups, joins, updates, and deletes, with ten planted bugs.

A common table expression or a subquery in `from` has generated checks since 2026-12-23 ([todo/cte.md](todo/cte.md)): a profile of its own in the engine's two differential tests, its simulation, and the driver's generated test. One model judges each statement. It hands SQLite the rows of a streamed body as literals, so SQLite never sees the body and can move no condition into it. The engine simulation checks eleven planted bugs.

A body as a table of a join has the same checks since 2026-12-25 ([todo/cte.md](todo/cte.md#a-body-as-a-table-of-a-join-2026-12-25)), from a profile of its own. One model judges each statement. It has SQLite run each body that is not merged as a statement of its own, and joins the rows as those of a table. The checks also compare the rows with SQLite's answer to the statement as written. The engine simulation checks thirteen planted bugs.

`union all` and `union` have the same checks since 2026-12-24 ([todo/union.md](todo/union.md)): a profile of its own in the engine's two differential tests, its simulation, and the driver's generated test. One model judges each statement. It has SQLite run each arm alone and puts the rows together in Go, so SQLite never sees the compound. The checks also compare the rows with SQLite's answer to the statement as written. The engine simulation checks eleven planted bugs.

`like` has them since 2026-12-24 ([todo/text-functions.md](todo/text-functions.md#generated-checks-and-planted-bugs)), on two tables of its own, with ten planted bugs.

`in (select ...)` has the same checks since 2026-12-24 ([todo/in-list.md](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-)), on selects of one table, groups, joins, updates, and deletes. One model judges each statement. It takes the values of each subquery from SQLite and has SQLite run the statement with a list of them. The checks also compare the engine with SQLite's answer to the statement as written. The engine simulation checks twelve planted bugs in it.

Correlated subqueries have the same checks since 2026-12-24 ([todo/subqueries.md](todo/subqueries.md#generated-checks-and-planted-bugs)), on selects of one table, joins, a common table expression or a subquery in `from`, updates, and deletes. The model runs each subquery as a statement of its own for each combination of the values that it names, and has SQLite run the statement with a `case` of what they give. The engine simulation checks twelve planted bugs in them.

**Undecided:** which shapes come, and in which order. Among them are joins inside scalar subqueries and `exists`, a subquery inside a subquery, a subquery as an operand, `offset`, lookups by the values of `in` of a subquery, lookups by the sides of an `or` in several keys, lookups by the prefix of a `like`, conditions around a compound that find rows by a key in its arms, and `and` and `or` as values.

**Refused.** `right join`, `full join`, `using`, joins without `on`, comma joins, joins in parentheses, joins of more than eight tables, joins in writes, and `with recursive`. See [Restrictions](#restrictions) for `natural join` and [joins](todo/joins.md) for what comes later.

Also refused ([all of them](../internal/sql/stmt/README.md#or-and-parentheses)):

- `not` before a condition or a value. `not exists (...)` is a condition of its own, and runs.
- `or` as a result column, as an operand, in `set`, in `do update`, and in a `default`.
- A join in which only an `or` could find the rows of a table after the first, as in `on b.k = a.x or b.k = a.y`.
- `in (select ...)` whose subquery has `union`, `intersect`, or `except`; and `in (select ...)` as a result column, in `set`, in `do update`, or inside another subquery. [The table](todo/in-list.md#refusals-of-in-of-a-subquery) has each.
- A subquery as an operand, as in `(select ...) + 1` and `coalesce((select ...), 0)`, inside another subquery, in `order by`, and in `returning`; `exists`, `not exists`, a scalar subquery, and a correlated `in (select ...)` in `having`; and a correlated subquery as a result column beside an aggregate, `group by`, or `distinct`. [The table](todo/subqueries.md#refusals-of-correlated-subqueries) has each.
- `intersect` and `except`.
- A compound in a scalar subquery or in `exists`, `values` in place of an arm after the first, `randomblob` in an arm, and an expression in the `order by` of a compound. [The statement pass](../internal/sql/stmt/README.md#compounds) has each.

Refused beside `like` ([all of them](../internal/sql/stmt/README.md#like)):

- `glob` and the function `glob`.
- `regexp`, for which SQLite has no function, and `match`, which it has for full-text search only.
- `not glob`, `not regexp`, and `not match`.
- `not v like p`. `v not like p` runs.
- The function `like(p, v)`.
- `collate` beside `like`. SQLite's `like` compares the same under every collation.
- A subquery as an operand.
- `v like p is null`.
- `like` as an operand, as in `(v like 'a') = 1`, in a condition of a `case` or `iif`, and in `set`, `values`, and a `default`.

## Writing

**Supported now:**

- `insert` of one row, with or without a list of columns. A column that the list leaves out gets its default, or null (slices 1, 5, 6, and 11).
- `insert` of several rows, `insert into t (k, n) values (1, 10), (2, 20)`, built on 2026-12-23, with everything that an `insert` of one row has: parameters, defaults, `on conflict`, and `returning`. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions). s4ql sets no limit on the number of rows; [todo/writing.md](todo/writing.md#cost-and-limits) says what a large batch costs and what limits it.
- `insert` of the rows of a `select`, `insert into archive (k, s) select k, s from notes where done = 1`, built on 2026-12-25, for every `select` that runs as a statement, with `with` before the `insert` or before the `select`, `on conflict`, and `returning`. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions), and the refusals and the differences from SQLite are in [todo/insert-select.md](todo/insert-select.md). An `on conflict` right after the `from` needs `where true` before it, as in SQLite. A profile of its own in the generated checks and eleven planted bugs check it.
- Expressions in `values`, `insert into users (id, created, name) values ('u_' || lower(hex(randomblob(16))), unixepoch(), lower(?))`, built on 2026-12-23, in an `insert` of one row and of several, with `on conflict` and `returning`. Every expression that `set` takes and that names no column runs: arithmetic, `||`, [every supported function](#expressions-and-functions), `cast`, the forms of date and time, `randomblob`, `case`, `coalesce`, `ifnull`, `nullif`, `iif`, a negation, and parameters inside them. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions). Refused: every other function and operator, a comparison and `in` other than as a condition of a `case` or `iif`, `or`, `not`, a scalar subquery, `exists`, an aggregate, and parentheses that hold a single value or other parentheses, as in `(4)` and `((1 + 1))`. The notes are in [todo/writing.md](todo/writing.md#expressions-in-values-2026-12-23).
- Upserts, built on 2026-11-26, with the notes in [todo/upserts.md](todo/upserts.md): `insert ... on conflict (key) do nothing` and `insert ... on conflict (key) do update set ... [where ...]`, where `key` is every column of the primary key in any order, or since 2026-12-24 those of a `unique` constraint or of a unique index, with `excluded.<column>`, also in arithmetic and text, checked against SQLite case by case and by generated checks (agreed by Markus on 2026-11-24).
- `update ... set` with literals, `null`, `?`, arithmetic, text, and a column of the same type, also of the primary key, and `delete`, each with or without a `where`, which takes `or`, `like`, `in (select ...)`, and correlated subqueries as that of a `select` does. `RowsAffected` counts as SQLite counts (slice 8).
- `update ... set` with a scalar subquery as the whole value of a column, correlated or not, as in `update users set orders = (select count(*) from orders where orders.user = users.k)` ([correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24), 2026-12-24). A correlated one that reads the table of the update is refused.
- `returning` on `insert`, `update`, and `delete`, of columns or `*` (slice 14), and since 2026-12-23 of every expression that the select list of a one-table `select` takes, `insert into t (n) values (?) returning id, n + 1 as next, strftime('%s', 'now')`: arithmetic, text, the time, `randomblob`, comparisons, `in` of a list, `case`, `coalesce`, `ifnull`, `nullif`, `iif`, `as` aliases, `*` beside other columns, and `t.c`. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions). A subquery and `t.*` stay refused; the notes are in [todo/writing.md](todo/writing.md#expressions-in-returning-2026-12-23).
- `on conflict do nothing` without a target, which skips a row that meets any other row on the key or on other unique columns, built on 2026-12-24. `do update` needs a target.
- An `insert` without `on conflict` (SQLite's `abort`), or an `update` that would give a key or other unique values twice, fails with SQLite's error and changes nothing (slices 1 and 8).

**Decided,** with the details in [todo/writing.md](todo/writing.md):

- Mutation testing of upserts (see [todo/upserts.md](todo/upserts.md)), of inserts of several rows and of the rows of a `select`, and of expressions in `values` and in `returning`.

**Undecided:** `insert ... default values`, `update ... from`, and `set (a, b) = (...)`.

**Rejected:** `replace into`, and the spellings `insert or abort`, `or fail`, `or rollback`, `or ignore`, and `or replace`. A `replace` deletes the old row and inserts a new one, so a column that the statement does not name falls back to its default. Agreed by Markus on 2026-11-24: "b sounds like the least surprising right choice here."

[todo/writing.md](todo/writing.md#refused-forms-of-insert) says where two of these forms differ from `on conflict`.

## Schema

**Supported now:**

- `create table` of a `strict, without rowid` table, with a primary key of one column at any position or of several, and columns of the types `int`, `integer`, `real`, `text`, and `blob`, each `not null` or taking null, with or without a `default` that is a literal or an expression in parentheses (slices 1, 4, 5, 6, and 11, and default expressions).
- A `default` in parentheses holds a literal alone or an expression of literals, arithmetic, `||`, `lower`, `hex`, the functions of date and time, and `randomblob`, without a column, a parameter, or a subquery, and since 2026-12-23 `case`, `coalesce`, `ifnull`, `nullif`, and `iif` of them, and since 2026-12-24 `cast` and [the other text functions](todo/text-functions.md#more-functions-and-cast), such as goqite's `default ('m_' || lower(hex(randomblob(16))))` and `default (strftime('%Y-%m-%dT%H:%M:%fZ'))` (default expressions, 2026-12-03, `strftime` and `randomblob` on 2026-12-04, and the other functions of the current time on 2026-12-23). `current_timestamp`, `current_date`, and `current_time` also stand without parentheses. Its type is that of its column, and an `insert` that leaves the column out computes it for its row: the time at the one instant of the statement, and `randomblob` with new bytes at each computation, by the rule under [Order of rows and expressions](#order-of-rows-and-expressions). A default that gives `null`, as `strftime` does for an unknown specifier and `unicode` for the empty text, stores `null` or gives `NOT NULL constraint failed`. A default with a column, a parameter, or a subquery gives SQLite's `default value of column [v] is not constant`. Every other function, a time value other than `'now'`, a modifier, `random()`, and a comparison, `and`, `or`, `not`, or `is` in a default are refused; see [todo/default-expressions.md](todo/default-expressions.md).
- `primary key (a, b)` after the columns, built on 2026-12-24, with up to 250 columns in any order, which is the order of the key. No column of it takes null, whether it says `not null` or not. An equality on each column finds the one row, and equalities on the first columns, with or without a range on the next, read that part of the key in its order, for a `where` and for the lookups of a join. `on conflict` names the columns of the key in any order. `desc`, `asc`, a name (`constraint pk`), `on conflict`, `collate`, a column named twice, and one in parentheses or in single quotes are refused in the key. The decisions are in [todo/schema.md](todo/schema.md#primary-keys-of-several-columns).
- `drop table`; `create index` on one or more columns, each `asc` or `desc`, and `drop index` (slices 1 and 9).
- `unique` on a column, `unique (a, b)` after the columns, before or after the primary key, and `create unique index`, built on 2026-12-24. No two rows have the same values in the columns, but for rows with `null` in one of them. A row that breaks this fails with SQLite's `UNIQUE constraint failed: t.a, t.b`, as does `create unique index` on a table with two such rows. A `where` reads by the index of a constraint as by any index. A name of a constraint, `asc`, `desc`, `collate`, and `on conflict` in it, a `unique` on the columns of the primary key or of an earlier `unique`, a partial unique index, and one on an expression are refused. The decisions are in [todo/schema.md](todo/schema.md#unique-constraints).
- `if not exists` and `if exists` on all of them (slice 10).
- `alter table t add column c int not null default 0`, built on 2026-12-24, with or without the word `column`: a column of any type, with or without `not null`, and with the defaults that `create table` takes. It comes after the last one, in `select *` and in an `insert` without a list of columns. **The rule:** the rows that the table holds read the default, which is a constant fixed when the column is added, and no commit lists them. So a table with rows takes no `not null` column without a default other than `null`, and no default that is an expression or the current time; these give SQLite's `Cannot add a NOT NULL column with default value NULL` and `Cannot add a column with non-constant default`. A table without rows takes both, and each later row computes its default. A column that needs a table without rows is refused on one whose rows the same transaction deleted. `primary key` gives SQLite's error. `unique`, and the forms `alter column`, `add check`, and `drop constraint` of `alter table`, are refused. The decisions are in [todo/schema.md](todo/schema.md#alter-table--add-column).
- `alter table t drop column c`, built on 2026-12-25, with or without the word `column`. **The rule:** the column goes, with its value in every row and with the foreign keys that are written on it, and nothing else does. No commit lists the rows, and the values stay in the log, in the commits that wrote them. The dropped name can be added again at once, with any type, and the rows then read the new default. The last column besides the key can go too. A column of the primary key gives SQLite's `cannot drop PRIMARY KEY column: "k"`. A column that an index, a `unique`, or a `foreign key (...)` after the columns holds, or that a foreign key references, is refused. SQLite refuses these too, with other texts. The decisions are in [todo/schema.md](todo/schema.md#alter-table--drop-column).
- `alter table t rename column a to b`, with or without the word `column`, and `alter table t rename to u`, built on 2026-12-25. **The rule:** a rename changes names and nothing else. The key, the indexes, the `unique` constraints, the defaults, and the foreign keys of the table and of every table that references it follow, and no row is written. The new name holds from the next statement of the transaction on, and a statement that was prepared before means the table that has its name when it runs. The old name is free, so another table can take it in the same transaction, and two columns or two tables exchange their names through a third.
  - **SQLite's errors:** `no such table`, `no such column`, `there is already another table or index with this name`, which `rename to` the same name in another case of its letters gives too, and `duplicate column name`. A column takes its own name, also in another case. To change the case of the name of a table, rename it to a third name and then back.
  - **Refused:** the names that `create table` refuses. The decisions are in [todo/schema.md](todo/schema.md#alter-table--rename).
- Foreign keys, built on 2026-12-25: `references p (id)` on a column of `create table` and of `alter table ... add column`, and `foreign key (a, b) references p (x, y)` after the columns, to the table itself or to another, each with `on delete cascade`, `on delete set null`, or `on delete no action`, and with `on update cascade`, built the same day, or `on update no action`. `no action` is what a key without an action has. A key with `null` in one of its columns references nothing.
  - **The rule:** a statement that leaves a row without the row that it references fails with SQLite's `FOREIGN KEY constraint failed` (787) and changes nothing. It is judged once, when the statement ends, so its rows may come in any order, and a row and its parent may come in one `insert`. The rule on [the order of the actions](#order-of-rows-and-expressions) says what a `delete` does to the rows that reference its own, and that on [the cascades](#order-of-rows-and-expressions) what an `update` does.
  - **A key always has a parent that can hold it.** The parent must exist, with the referenced columns as its primary key or as a `unique`, in any order, and with the types of the referencing columns. A table that another references cannot be dropped, and neither can the last unique index of referenced columns. SQLite takes all of these, and then fails later statements with `foreign key mismatch` or `no such table`.
  - **An added column** takes a key as in SQLite: on a table with rows, a default other than `null` gives `Cannot add a REFERENCES column with non-NULL default value`.
  - **Refused:** `on delete restrict`, `on delete set default`, `on update restrict`, `on update set null`, `on update set default`, `match`, every `deferrable`, a name (`constraint fk`), a `references` without the columns of the parent, a column named twice, `on delete set null` on a column that is `not null` or in the primary key, two keys with a column in common of which one sets it to `null` and the other has an action, a key to a column that another key sets to `null`, and two keys with `on update cascade` that would give a column the values of two columns of one table. Refused when it runs is an `update` of several rows where the cascade of one changes the primary key of another that it has yet to change. Two tables that reference each other are created with `alter table ... add column`. A `drop table` of one of them is refused until an `alter table ... drop column` breaks the circle. The messages are in [the statement pass](../internal/sql/stmt/README.md#not-supported), and the decisions in [todo/schema.md](todo/schema.md#foreign-keys).
- `select type, name, tbl_name from sqlite_master where type = 'table' and name = ?`, built on 2026-12-25: the tables and the indexes of the database, read as any table is, also in a join, a subquery, a common table expression, and a `where` of an `update` or a `delete`. **The rule:** `sqlite_master` has SQLite's rows for the same schema, in these three columns. That is a row for each table and each index, with the names that SQLite gives the indexes of `unique` constraints, such as `sqlite_autoindex_t_2`. SQLite lists no index for the primary key of a table without a rowid, so neither does s4ql. The key of the table is `name`: without `order by` the rows come in either order of a direction that is drawn, as those of any table do, and `order by name` decides their order and allows a `limit`. A transaction sees its own changes of the schema, and an instance sees the schema of its position in the log.
  - Refused: `select *`; `sqlite_schema`, `main.sqlite_master`, and `sqlite_temp_master`; and `pragma table_list` and `pragma index_list`, also as `pragma_table_list` and `pragma_index_list('t')`.
  - Refused, and nothing that runs gives the same: the column `sql`, since the text of a statement is not kept, and `rootpage`; and the columns of an index and the foreign keys, `pragma index_info`, `index_xinfo`, and `foreign_key_list`. `pragma table_info` and `table_xinfo` are refused too. The columns of `t` are those of the result of `select * from t where 1 = 0`, and its key, `not null`, and defaults cannot be read. Markus on 2026-12-25: "No pragma, only sqlite_master".
  - Refused as before: every write to `sqlite_master`, and a table or an index whose name starts with `sqlite_`.
  - The decisions are in [todo/schema.md](todo/schema.md#reading-the-schema).

**Decided:** `strict, without rowid` with a primary key stays required. Markus on 2026-11-24: "a, definitely, for the reasons we agreed on earlier when discussing that design."

**Undecided:**

- Triggers are deferred. Markus on 2026-11-24: "Let's defer triggers, not sure yet". When they come, replay must not run them ([todo/storage-formats.md](todo/storage-formats.md)).
- `check` stays undecided until it is next. Decided by the lead on 2026-11-24. No statement gives the key, `not null`, and the defaults of a table's columns ([todo/schema.md](todo/schema.md#decisions-of-the-builder-of-reading-the-schema)).
- Also open: views, a partial index or one on an expression, and `create table ... as select`.

**Rejected:** a table that is not `strict` or that has a rowid, and so also a table without a primary key and `autoincrement` (see [Restrictions](#restrictions)).

## The driver

**Supported now:**

- `s4ql.Open`, which returns a `*sql.DB`, and `s4ql.Register`, for `sql.Open` by name ([todo/driver.md](todo/driver.md)).
- [Parameters](todo/params.md), directly and through prepared statements: `?` (slice 2), and `?1`, `:name`, `@name`, and `$name` (2026-12-25).
- Arguments by position, one for each number up to the largest, or by name with `sql.Named("a", v)` for `:a`, `@a`, or `$a`. Every parameter needs an argument and every argument a parameter, and the error says which one has none, where SQLite binds NULL. In several statements, arguments by position go to the statements in order, and each argument by name to every statement that has its name.
- Arguments: Go integers, a `float64` or `float32`, a `string`, a `[]byte` that is not nil, and nil, also through a `driver.Valuer` (slices 2, 4, and 6).
- Transactions with `db.BeginTx`: a write transaction, which waits for the single writer, and a read-only one, at `sql.LevelDefault` or `sql.LevelSerializable`. A statement outside a transaction is a transaction of its own (slice 3).
- Several statements in one `Exec`, built on 2026-11-25, with the notes in [todo/several-statements.md](todo/several-statements.md): they mean the same as running them one after another, inside a transaction as part of it, and outside one each committing on its own, as in SQLite and mattn's driver (agreed by Markus on 2026-11-24). `Query` and `Prepare` take one statement. Checked with hand-written tests and a comparison with mattn's driver, and since 2026-11-26 with a generated workload of texts of several statements, which the driver's generated test runs in one `Exec` on both sides and compares with mattn's own `Exec`, and since 2026-11-26 the split is compared with SQLite by a differential test and a fuzz target, and the engine's differential tests run each text in one `ExecAll` and compare it with its statements run one after another (built 2026-11-26), and the engine's simulation runs the texts through `ExecAll` with crashes between their statements and finds seven planted bugs of its loop and commit path (built 2026-11-26). Mutation testing of the statement pass, the parser entry, the engine, and the driver is done (2026-11-26 and 2026-11-27: 1,104 mutants, none unexplained).

**Decided,** with the details in [todo/driver.md](todo/driver.md):

- A statement while rows of the same transaction are open stays refused until an application needs it. Decided by the lead on 2026-11-24.
- Go types such as `time.Time` are details for when they are next. Decided by the lead on 2026-11-24.

**Undecided:** the SQL texts `begin`, `commit`, `rollback`, `savepoint`, and `release`, and the other isolation levels.

**Rejected:** a nil `[]byte`, because it does not say whether it means null or the empty blob (slice 4).

## Limits of the core

**Today:**

- A transaction whose commit object is larger than the store takes fails at its commit with `s4ql.ErrTooLarge` (slice 3).
- A text or a blob holds up to 1,000,000,000 bytes, SQLite's limit (slice 4).
- A statement and its subqueries, with the values that `in (select ...)` keeps, can together [spool](todo/operators.md#spooling-reads) up to `s4ql.Options.SpoolLimit` bytes, by default 1 GiB. The limit counts the bytes of retained rows, including keys and row numbers, and excludes SQLite page overhead. Eviction frees a row's bytes. Closing a scalar subquery's spool leaves its total in the count. A run of a correlated subquery gives its bytes back when it ends, so the statement needs room for its largest run, not for the sum of the runs. No limit bounds the rows that the runs read. Exceeding the limit fails only the statement with `s4ql.ErrSpoolLimit`. A real file failure stops the instance. A spool stores up to 999 separate sort terms, including any tie-breakers. For a wider non-aggregate sort of one table by expression aliases, the engine packs the sort key into one blob. An input spool counts every row that passes `where`, any `on`, and the per-row `having` tests, even under a positive `limit`.
- `create index` sorts the rows of the table, and the temporary files of that sort count against `SpoolLimit`. On a large table it fails with `s4ql.ErrSpoolLimit`. Raise `Options.SpoolLimit` on the instance that runs it, or create the index while the table is small. An instance that applies the commit builds the index without this limit.
- When no index gives the requested order of columns of a single table, the cache's SQLite sorts the rows and can spill to disk ([research/memory-bounds.md](research/memory-bounds.md)). Reads and writes keep all temporary files in the cache's directory. A local I/O failure there stops the instance (2026-12-20).
- The rows of a `returning` stay in memory up to 64 KiB. A larger result goes to a spool, which can spill to disk. Both count against `SpoolLimit` (2026-12-22, [todo/operators.md](todo/operators.md#spooling-the-rows-of-returning)).
- A catch-up downloads the commit objects that the cache lacks one after another, each once while they fit in a local file of `s4ql.Options.CatchUpSpoolLimit` bytes, by default 256 MiB, and twice beyond it. An open of an empty cache therefore takes at least one round trip to the store for each commit of the log. A snapshot will shorten it. Its format, its write, and its load are built, and only tests run them: no instance writes a snapshot or opens from one yet (2026-12-25, [todo/snapshots.md](todo/snapshots.md), [todo/storage-core.md](todo/storage-core.md#the-time-of-a-cold-open)).
- A stop of the instance does not stop a sort that runs ([todo/storage-core.md](todo/storage-core.md)), and the first phase of `db.Close()` has no bound ([todo/driver.md](todo/driver.md)).
- The core runs the cache's checkpoints itself, a failed sync or checkpoint stops the instance, which then closes without SQLite's checkpoint, and production runs `synchronous = full` (2026-11-26, [todo/cache-checkpoints.md](todo/cache-checkpoints.md)).

**Decided.** Operators that still hold rows in Go will get a memory limit with a clear error, then a spool. `returning` has its spool.

**Undecided.** The size and form of the memory limit and a limit on SQLite's own sort files. See [operators](todo/operators.md).

**Rejected:** nothing.

## What was built, slice by slice

Until 2026-11-24 the work was planned as numbered slices. Slices 1 to 15 below are the record of what was built, in order. A built slice stays here as it was built, and is never removed or folded into another. Some pieces of work after them follow, each in short, with its details in its file of [the todo](todo.md).

### Slice 1: one integer column

Status: built. The engine is checked against SQLite, and the `database/sql` driver runs these statements, without parameters, which slice 2 added, and without `db.BeginTx`, which slice 3 added.

```sql
create table t1 (v1 int primary key) strict, without rowid;

select * from t1;

insert into t1 (v1) values (1);

select * from t1;

drop table t1;
```

Included, without adding syntax:

- Any table name, column name, and integer value, in exactly these statement shapes: one `int primary key` column, `select *` from one table, a single-row `insert` that names the column, and `drop table` with one table name. An integer value is a decimal integer literal, with at most one `-` in front, that fits a signed 64-bit integer. A `+` sign, a hex literal, a digit separator, and a number outside 64 bits are not supported yet.
- Several rows and several tables. `select *` returns rows in primary-key order, as SQLite does for these tables.
- The errors these statements can produce, matching SQLite's: inserting a key twice, creating a table that exists, reading, writing, or dropping a table that does not exist, and inserting into a column that does not exist.
- Each statement is its own transaction.
- Surviving a restart: with an empty cache, replaying the log from S3 gives the same answers.

Everything else is rejected, including a second column, `integer` spelled out, `where`, `begin`, and `drop table if exists`.

### Slice 2: parameters

Status: built. The statement pass and the engine are checked against SQLite, and the `database/sql` driver runs an insert with an argument, directly and through a prepared statement. The generated tests make arguments: one insert in three has a `?`, and some calls have none, one too many, one of a type that is not supported, or one with a name. The engine's differential test compares every other call with SQLite and checks those 717 of its 12,000 statements against s4ql's rule; the driver's compares 8,000 calls with mattn/go-sqlite3, also prepared statements run several times, and checks 515 against the rule. The simulation checks that each commit holds the rows that its statements make in SQLite with the arguments that their callers gave, and finds a planted bug that runs a statement with other arguments. Mutation testing of the new code left no mutant unexplained.

```go
db.ExecContext(ctx, "insert into t1 (v1) values (?)", 1)
```

Included, without adding syntax:

- A plain `?` in the place where slice 1 has the integer literal of an `insert`. Nowhere else: the other statements of slice 1 have no value.
- An argument that is a Go integer and fits a signed 64-bit integer: what `database/sql` turns into an `int64`.
- Both directly, with `db.ExecContext` and its arguments, and through a prepared statement, with `db.PrepareContext` and then `stmt.ExecContext`, any number of times with different arguments.
- The number of arguments must equal the number of `?` in the text. Any other number is an error, the same for a direct call and a prepared one, and the statement does not run. This also holds for a text with no `?` that is given an argument. SQLite would bind NULL for a missing one; s4ql does not. The error is an ordinary error of s4ql's, whose message starts with `s4ql: ` and says both numbers, and not "not supported".
- The commit object keeps the text of the statement in its annotation, without the arguments (since 2026-11-26: see [todo/storage-formats.md](todo/storage-formats.md)).
- The errors of slice 1, matching SQLite's: a key inserted twice through a parameter gives the same error as with a literal.
- Surviving a restart: with an empty cache, replaying the log gives the same rows for rows inserted through parameters.

Rejected as not supported, where SQLite would accept it:

- The other forms of a parameter: `?1`, `:name`, `@name`, `$name`, and an argument made with `sql.Named` (they came with [parameters](todo/params.md)).
- An argument of any other type: nil, a string, a float, a bool, a `[]byte`, a `time.Time`. The message says which type.
- A parameter inside an expression, such as `values (-?)`, or in any other place.

The text is judged first, then the arguments, then the instance: a syntax error is SQLite's whatever the arguments are, and an error of the arguments does not depend on whether the instance serves.

### Slice 3: transactions

Status: built. The engine is checked against SQLite: pinned and generated sequences of statements run in transactions on both sides, SQLite's between `begin immediate` and `commit` or `rollback`, or under `pragma query_only`. The `database/sql` driver runs transactions, tested through `database/sql`. The differential test of the driver, `internal/sqlite/crosscheck/drivercheck`, runs generated transactions through `database/sql` on both sides, against SQLite through `mattn/go-sqlite3`, whose transactions begin with `begin immediate` and whose read-only ones run under `pragma query_only`: 200 sequences of 40 calls make 499 transactions, 342 write and 157 read-only, of which 359 commit and 140 roll back, on pinned connections and through the pool. The result of each commit and roll back and every table after it are compared with SQLite, and so is every call in them, except the 139 that s4ql refuses by its own rule (67 isolation levels, 44 statements while rows of the transaction are open, and 28 second begins on a connection), which are checked against the rule, with their numbers pinned. The engine's simulation runs transactions: one turn of a caller in four is a write or a read-only transaction of two to six statements, under the faults of the store, crashes, and closes. It checks that a commit holds exactly the statements of its transaction that succeeded and that write, in order, that nothing of a transaction that rolled back is in the log, that every statement gives what SQLite gives on the state of its transaction's beginning with the transaction's own writes, and that two write transactions never overlap. 1,000 seeds of each workload made 3,974 commits of more than one statement, with no violation, and the simulation finds three planted bugs of transactions. The core has a property test of its savepoints, against a model and a replay of the log. Mutation testing of the code of transactions, 628 mutants of the engine and 101 of the savepoints and checks of serving of the core, left no mutant unexplained: 14 survivors of the first run were gaps in the tests, which new tests close, and 33 mutants are equivalent or out of the reach of any test.

```go
tx, err := db.BeginTx(ctx, nil)
tx.ExecContext(ctx, "insert into t1 (v1) values (?)", 1)
tx.ExecContext(ctx, "insert into t1 (v1) values (?)", 2)
err = tx.Commit()
```

Included, without adding syntax:

- `db.BeginTx(ctx, nil)` and `db.Begin()` begin a write transaction. It takes the place of the single writer when it begins, as SQLite's `begin immediate` does, and holds it until its commit or its roll back. `BeginTx` waits for that place as long as its context allows.
- `db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})` begins a read-only transaction. It reads the state of its beginning, whatever commits meanwhile, and holds up no one.
- The isolation levels `sql.LevelDefault` and `sql.LevelSerializable`, for both kinds of transaction. They are what the transactions give: writers run one after another, and a read-only transaction reads one committed state.
- Everything of slices 1 and 2 inside a transaction: `tx.ExecContext`, `tx.QueryContext`, `tx.QueryRowContext`, `tx.PrepareContext`, and `tx.StmtContext` with a statement prepared on the `db`, with the arguments of slice 2. `tx.Commit` and `tx.Rollback` end the transaction. `conn.BeginTx` on a `sql.Conn` works the same way.
- A write transaction reads its own changes, and nothing outside it sees them before its commit.
- A statement that fails leaves the transaction usable, with the effects of the statements before it, as in SQLite.
- `create table` and `drop table` are transactional: the later statements of the transaction see them, and a roll back undoes them.
- One commit object for each transaction. It holds the statements of the transaction that write and that succeeded, in order, each by its text. A transaction that changes nothing writes none.
- A write in a read-only transaction gets SQLite's error `attempt to write a readonly database`, with the code 8 and the extended code 8.
- A commit object that is too large for the store fails the commit with an error that matches the new `s4ql.ErrTooLarge`, and nothing is committed.
- Surviving a restart: with an empty cache, replaying the log gives the same rows and tables for what transactions committed.

Rejected as not supported, where SQLite would accept it:

- The SQL texts `begin`, `commit`, `end`, `rollback`, `savepoint`, and `release`, also inside a transaction, which stays open.
- Every other isolation level, such as `sql.LevelReadCommitted`. Nothing is begun.
- A statement in a transaction while the rows of an earlier query of the transaction are open. For now, this rules out a write inside a loop over the rows of a query: close the rows first.

### Slice 4: the other types

Status: built. The statement pass, the engine, and the `database/sql` driver hold all five types, with literals, arguments, and exact types. The pass reads a real literal by a port of SQLite's own conversion, and agrees with SQLite bit for bit on 100,000 texts that are hard to round (81,351 reals and 18,649 infinities), on 6,998 of which Go's `strconv.ParseFloat` gives another float. The generated tests make tables of all five types, with literals and arguments of every kind, weighted to the edges, values of another type than their column, and arguments that no column holds. The engine's differential test compares 12,000 statements with SQLite, half of its sequences with the length limit lowered to 1,000 bytes, and checks 1,152 of them against s4ql's rule (644 with the wrong number of arguments, 140 with an argument that no column holds, 363 with a value of another type than its column, and 5 with a literal longer than the limit); the driver's compares 8,000 calls with mattn/go-sqlite3 and checks 694 against the rule. Both pin how often each case is reached. The simulation runs with typed tables and checks that every insert in the log holds a value of the type of its column, and it finds a planted bug, `convertReal`, which stores a whole real in an `int` column as an integer; no comparison with SQLite can see that bug, since SQLite converts the value in the same way. Mutation testing of the code of slice 4 made 2,627 mutants in five packages: 781 in `stmt`, 1,010 in the engine, 628 in the core, 90 in the format, and 118 in the driver. Of them 513 did not compile, 1,987 were killed, 16 timed out, and 105 are equivalent, each listed with its reason. Six are left open, all in the core: they drop the error of the temporary tables of a transaction, and [todo.md](todo.md) records the test to write. No mutant showed a fault in the code. The fuzz targets `FuzzTypes` and `FuzzTypes_core` give the engine and the core the bytes of their input as the value of an insert into a table of each type, in each form of literal and argument; the second also lowers the length limit and replays the log.

```sql
create table t1 (v1 text primary key) strict, without rowid;

insert into t1 (v1) values ('a');

select * from t1;
```

```go
db.ExecContext(ctx, "insert into t1 (v1) values (?)", "b")
```

Included:

- The column types `int`, `integer`, `real`, `text`, and `blob`, for the one column of a table, which is its primary key.
- Literals: an integer as in slice 1; a real number, such as `1.5`, `.5`, and `1e3`, with at most one `-` in front; a string in single quotes, with `''` for a quote in it; and a blob as `x'6162'`. s4ql reads every real literal to the same 64-bit float as SQLite, bit for bit, by a port of SQLite's own conversion. It rejects none for that reason, only a literal that SQLite reads as an infinity.
- Arguments: a Go integer, a `float64` or `float32`, a `string`, and a `[]byte` that is not nil.
- Exact types. A value must have the type of its column: an integer for `int` and `integer`, a real for `real`, text for `text`, a blob for `blob`. A value of another type is rejected as not supported. This holds also where SQLite converts the value, such as the integer `1` for a `real` column, the text `'1'` for an `int` column, and the real `1.5` for a `text` column, and where SQLite gives an error of its own, such as text for a `blob` column. Markus on 2026-11-19: "Let's stay strict and maybe loosen later".
- Keys are compared as SQLite compares them: text and blobs byte by byte, reals by their number. `select *` returns rows in that order. `0.0` and `-0.0` are the same key, and each is stored with its sign, as in SQLite.
- The error of a key that exists, matching SQLite's, for every type.
- A text or a blob of up to 1,000,000,000 bytes, SQLite's limit. A longer argument gets SQLite's error. A literal that long gets `string or blob too big` from s4ql, where SQLite gives `statement too long`, which [todo/sql-front-end.md](todo/sql-front-end.md) records as an open difference.
- The commit object names the type of a column as it was declared, so `int` and `integer` stay apart, and replay declares the column in the same way.
- Everything of slices 1 to 3 with these types: arguments, prepared statements, transactions, and a restart with an empty cache.

Rejected as not supported, where SQLite would accept it:

- A text value with a NUL byte. SQLite stores it, and its own functions stop at the NUL. A blob takes any bytes.
- A text argument that is not valid UTF-8, as the restrictions say.
- A real that is not a number, and an infinite one, as an argument or as a literal that is too large, such as `1e999`. SQLite stores a NaN as NULL.
- `null` and a nil argument, and a nil `[]byte`: a table has no column yet that takes NULL.
- An argument of type `bool` or `time.Time`.
- An integer literal outside 64 bits, which SQLite reads as a real, a hex literal, and a digit separator, as before.

### Slice 5: several columns

Status: built. The statement pass, the engine, and the `database/sql` driver hold tables of one or more columns, `insert` with and without a list of columns, and `select` of names and of `*`, with SQLite's errors in SQLite's order. The engine's `TestEngine_columns` compares 13 shapes of tables, of two and three columns of mixed types with the key at each position, with SQLite, and a table of 2,000 columns, SQLite's limit. The generated tests make tables of one to three columns with the key at any position; inserts with a list in the order of the table and in another, with a column left out, a column that the table does not have, a wrong number of values, a value of another type, and two faults at once; and selects of `*`, of names in another order, of a name twice, and of a name that the table does not have. The engine's differential test compares 12,000 statements with SQLite, half of its sequences with the length limit lowered to 1,000 bytes, and checks 1,254 of them against s4ql's rule (718 with the wrong number of arguments, 197 with an argument that no column holds, 336 with a value of another type than its column, and 3 with a literal longer than the limit); the driver's `TestGenerated` in `internal/sqlite/crosscheck/drivercheck` compares 8,000 calls with mattn/go-sqlite3 and checks 746 against the rule (396 with the wrong number of arguments, 189 with an argument that the driver does not support, and 161 with a value of another type than its column). Both pin how often each case is reached. The simulation checks that every row in the log has one value for each column of its table, of the type of that column, and it finds a planted bug, `listOrder`, which gives the values of an insert to the columns in the order of its list. The replay of the log, which the bug breaks, also finds it. The fuzz targets `FuzzColumns` and `FuzzColumns_core` in `internal/engine` cover tables of several columns. Mutation testing of the new code was done on 2026-11-20; `internal/sql/mutation/README.md` has the record.

```sql
create table t1 (v1 int primary key, v2 text not null, v3 real not null) strict, without rowid;

insert into t1 values (1, 'a', 1.5);

insert into t1 (v3, v1, v2) values (2.5, 2, 'b');

select v2, v1, v2 from t1;

select * from t1;
```

```go
db.ExecContext(ctx, "insert into t1 (v1, v2, v3) values (?, ?, ?)", 3, "c", 3.5)
```

Included:

- A table with one or more columns, each of one of the five types of slice 4. Exactly one column is the primary key. It is declared on the column, and it can be at any position. Since 2026-12-24 a [key can have several](#schema). Every table is still `strict, without rowid`.
- Every column that is not the primary key is declared `not null`. The primary-key column can also say `not null`. SQLite accepts it, and it changes nothing.
- `insert into t1 values (...)` gives one value for each column, in the order of the table. `insert into t1 (v2, v1) values (...)` names the columns in any order. Each value is a literal or a `?`, with the exact type of its column, as in slice 4.
- A column that is left out of the list of an `insert` has no value. It gets SQLite's error `NOT NULL constraint failed: t1.v2`.
- The other errors of these statements match SQLite's: a wrong number of values, an unknown column, a column named twice in a table, and more columns than SQLite allows.
- The errors of an `insert` come in SQLite's order. The names and the number of values come first, then a text or a blob that is too long, then the refusal of a read-only transaction. After these comes `NOT NULL constraint failed`, for the first column without a value in the order of the table. Next is "not supported" for a value of another type than its column, for the first such column in the order of the table. A row that is too long comes next, also when its key exists, because SQLite builds the record of the row before it looks for its key. A key that exists comes last.
- `select` names columns in any order, and it can name a column more than once. `select *` gives all columns in the order of the table. An unknown column gets SQLite's error.
- Rows come in the order of the primary key. A `select` that can return more than one row states their order since 2026-12-29; see [Order of rows and expressions](#order-of-rows-and-expressions).
- The commit format does not change: a row already holds several values.
- Everything of slices 1 to 4 with several columns: arguments, prepared statements, transactions, and a restart with an empty cache.

Rejected as not supported, where SQLite would accept it:

- A column that is not the primary key and is not declared `not null`. `null` comes in slice 6.
- A column named twice in the column list of an `insert`, such as `insert into t1 (v1, v2, v2)`. SQLite accepts it and uses the first value.
- `null` as a value.
- A default value for a column.
- A table constraint, such as `primary key (v1, v2)`, and a primary key of several columns. Both came on 2026-12-24; see [Schema](#schema).
- `where`, `update`, and `delete`.
- An expression or an alias in the select list, such as `v1 + 1` or `v1 as a`.

### Slice 6: `null`

Status: built. The statement pass, the engine, the storage core, and the `database/sql` driver hold columns that take null, with null given by the literal, by a nil argument, and by a column that an `insert` leaves out, and with SQLite's errors in SQLite's order. The commit format got the field `nullable` on a column, and the cache went to version 2. The engine's `TestEngine_columns` compares 44 shapes of tables with SQLite, of two and three columns with the key at each position and with none, some, or all of the other columns taking null, and a table of 2,000 columns. The generated tests make tables in which some, all, or no columns outside the key take null, and null as a literal and as a nil argument, also beside a key that exists and a value of another type, in the key and in a column that does not take it, and for a column that a list leaves out. The engine's differential test compares 12,000 statements with SQLite, half of its sequences with the length limit lowered to 1,000 bytes, and checks 1,270 of them against s4ql's rule (703 with the wrong number of arguments, 220 with an argument that no column holds, 339 with a value of another type than its column, and 8 with a literal longer than the limit); the driver's `TestGenerated` in `internal/sqlite/crosscheck/drivercheck` compares 8,000 calls with mattn/go-sqlite3 and checks 787 against the rule (426 with the wrong number of arguments, 200 with an argument that the driver does not support, and 161 with a value of another type than its column). It gives nil in ten kinds that `database/sql` turns into nil, such as a nil pointer and a `sql.Null*` value that is not valid, and reads each row into an `any`, into `sql.Null*` values, and into pointers. Both pin how often each case is reached. The simulation of the engine requires null values in the log of each workload, and checks that each is in a column that takes null. It finds a planted bug, `zeroLeftOut`, which gives a column that takes null and that a list leaves out the zero value of its type, mostly by a query that gives 0 where SQLite gives null. The simulation of the core finds a planted bug, `nullZero`, which writes each null of a row in the commit object as the zero value of its column's type. Mutation testing of the code of slices 5 and 6 was done on 2026-11-20; `internal/sql/mutation/README.md` has the record.

```sql
create table t1 (v1 int primary key, v2 text) strict, without rowid;

insert into t1 values (1, null);

insert into t1 (v1) values (2);

select * from t1;
```

```go
db.ExecContext(ctx, "insert into t1 (v1, v2) values (?, ?)", 3, nil)
```

Included:

- A column that is not the primary key can be declared without `not null`. It then takes null.
- The primary-key column is never null, because the table is `without rowid`. A null for it gets SQLite's error `NOT NULL constraint failed: t1.v1`.
- The literal `null` as a value in an `insert`.
- A nil argument: a Go `nil`, and whatever `database/sql` turns into nil before it reaches the driver, such as a nil pointer and a `sql.Null*` value that is not valid. `database/sql` hands the driver nil for a nil pointer of any type, also `(*[]byte)(nil)`, for a `driver.Valuer` that gives nil, such as a `sql.NullString` or a `sql.Null[T]` that is not valid, and for a nil pointer to a `Valuer` with a value receiver; it hands a nil `[]byte`, which stays rejected, for `[]byte(nil)`, a pointer to one, a valid `sql.Null[[]byte]` whose value is nil, and `sql.RawBytes(nil)`.
- A column that is left out of the list of an `insert` gets null if it takes null.
- A null for a column that is declared `not null` gets SQLite's error `NOT NULL constraint failed: t1.v2`. The error names the first column, in the order of the table, that does not take null and gets one. A null that the `insert` gives and a column that it leaves out are one case there. The error comes before the refusal of a value of another type, and before the error of a key that exists.
- A null goes into a column of any type. The exact types of slice 4 hold for every value that is not null.
- A null comes back as nil. It scans into a `sql.Null*` value, a pointer, and an `any`.
- The commit format gets the field `nullable` on a column, which says that the column takes null. It already has a null value.
- Everything of slices 1 to 5 with null: arguments, prepared statements, transactions, and a restart with an empty cache.

Rejected as not supported, where SQLite would accept it:

- A nil `[]byte`, as in slice 4. It does not say whether it means null or the empty blob.
- `default`.
- `is null` and `is not null`. They come with `where`, in slice 7.
- A null after a sign, `-null` or `+null`. SQLite reads both as null.
- The column constraint `null`, as in `v2 text null`. SQLite reads it as no constraint, so the column takes null with it as without it.
- A null anywhere but as a value of an `insert`, such as `select null from t1`.

### Slice 7: `where` on `select`

Status: built. The statement pass, the engine, and the `database/sql` driver run a `where` on a `select`. The plan reads by the primary key where the conditions allow it: no row at all for a comparison with null or for `key is null`, a point lookup for `key = value`, a scan between the bounds that `<`, `<=`, `>`, and `>=` put on the key, and a scan of every row otherwise. The filter tests every condition on every row that the scan gives, so the use of the key can only leave out rows that a condition rejects. The generated tests write selects with a `where`, with values that the inserts gave and values beside them. The engine's differential test runs every such select both by the key and with a scan of every row, compares both with SQLite, and checks that the plan reads by the key as the rule says, which no comparison of rows can see. The fuzz targets `FuzzWhere` and `FuzzWhere_core` build a `where` from their input, and read and compare it both ways too. The driver's generated test compares the selects with mattn/go-sqlite3, by the key only, because the driver has no option to read every row. In the simulation, every second engine of a node reads every row, so the comparisons with SQLite see both ways, also across crashes and closes. It finds a planted bug, `openBound`, which reads a closed bound of the key as open and leaves out the row whose key is the bound. Mutation testing of the code of slice 7 was done on 2026-11-20; `internal/sql/mutation/README.md` has the record.

```sql
select * from t1 where v1 = 1;

select v2 from t1 where v1 >= 2 and v1 < 10 and v2 is not null;
```

```go
db.QueryContext(ctx, "select * from t1 where v2 = ?", "a")
```

Included:

- `select ... from t1 where <condition>`.
- A condition compares a column with a literal or a `?`, with `=`, `==`, `!=`, `<>`, `<`, `<=`, `>`, or `>=`. The column is on the left.
- The value of a comparison is a literal of slice 4, `null`, or a `?`.
- `=` and `==` mean the same, and so do `!=` and `<>`.
- The conditions `v2 is null` and `v2 is not null`.
- Conditions joined with `and`. Several conditions can test the same column, as in `v1 >= 2 and v1 < 10`.
- Exact types. The value has the type of its column, as in slice 4. A value of another type is rejected as not supported. This holds also where SQLite converts the value, such as the text `'1'` for an `int` column and the integer `1` for a `real` column.
- A comparison with null, such as `v2 = null` or `v2 = ?` with a nil argument, is unknown, as in SQLite, and gives no rows.
- Values compare as SQLite compares them. Text compares by its bytes, which is SQLite's `binary` collation.
- Rows come in the order of the key. A `select` that can return more than one row states their order since 2026-12-29; see [Order of rows and expressions](#order-of-rows-and-expressions).
- Everything of slices 1 to 6 with `where`: arguments, prepared statements, transactions, and a restart with an empty cache.

Further details are decided when the slice is built, and recorded here. The forms of the `where`, token for token, are in [internal/sql/stmt/README.md](../internal/sql/stmt/README.md).

- The errors of a `select` with `where` come in SQLite's order. An unknown table comes first, then an unknown column of the select list, then the columns of the conditions, in the order of the text. After these comes `string or blob too big` for a value of a condition that is too long. Last is "not supported" for a value of another type than its column, for the first such condition in the order of the text.
- The first comparison of an unknown column gets SQLite's error, such as `no such column: v8`. An unknown column under `is null` or `is not null` does not stop SQLite at once: a later such test replaces the name, and the next comparison ends the search with it. So `v8 is null and v9 is null` names `v9`, and `v8 is null and v9 = 1` names `v8`, in a table that has neither.
- The refusal of a value of another type names the value and the column: `s4ql: not supported: a string literal compared with the column t1.v1 of type INT`, or `s4ql: not supported: argument 1, which is text, compared with the column t1.v1 of type INT`. A null has no type, and is never refused.
- A `select` by the key, such as `v1 = 1`, reads only the row of that key. One by a range of the key, such as `v1 >= 2 and v1 < 10`, reads only the rows of that range. A `where` that does not bound the key reads every row of the table.
- The rows are the same however they are read, and they come in the order of the key.

Rejected as not supported, where SQLite would accept it:

- `update` and `delete`, with or without `where`. They come in slice 8.
- A literal or a `?` on the left of a comparison, such as `1 = v1`.
- `or`, `not`, and parentheses. (`or` and parentheses came with [`or`](todo/or.md); `not` stays refused.)
- A column compared with another column.
- A column with the name of its table, such as `t1.v1 = 1`.
- Expressions and functions, such as `v1 + 1 = 2` and `lower(v2) = 'a'`.
- `in`, `between`, `like`, and `glob`. (`like` came with [`like`](todo/text-functions.md#like-and-not-like); `glob` stays refused.)
- `collate`.
- `is` with anything but `null`, such as `v1 is 1`, `v1 is true`, and `v1 is distinct from 1`.
- `isnull`, `notnull`, and `not null` after a column. SQLite reads them as `is null` and `is not null`.
- `order by` and `limit`.
- A `where` deeper than SQLite's limit of 1000 levels for an expression, which SQLite refuses while it parses. The most is 999 conditions, or 998 if one of the first two has a sign before its value.

### Slice 8: `update` and `delete`

Status: built. The statement pass, the engine, and the `database/sql` driver run `update` and `delete`, each with or without a `where`, with literals, `null`, and arguments as values, with exact types, with a change of the primary key, and with `RowsAffected` as SQLite reports it. They are checked statement by statement against SQLite in table tests, and an independent review ran its own random comparison with SQLite. The generated tests write updates and deletes, with and without a `where`, from the values that the inserts gave. The engine's differential test runs every update and delete with a `where` both by the key and with a scan of every row, and compares the rows afterwards and the count of changes with SQLite. The driver's generated test compares `RowsAffected` and the tables afterwards with mattn/go-sqlite3. The simulation compares the count of changes of every update and delete with SQLite's, and finds two planted bugs, `changeNothing`, which changes no row, and `keepOldKey`, which leaves the old row of an update of the key. The fuzz targets `FuzzChanges` and `FuzzChanges_core` build updates and deletes from their input. Its generated checks and its mutation testing were done on 2026-11-20; `internal/sql/mutation/README.md` has the record.

```sql
create table t1 (v1 int primary key, v2 text, v3 real not null) strict, without rowid;

update t1 set v2 = 'b', v3 = 2.5 where v1 = 1;

update t1 set v2 = null;

delete from t1 where v1 >= 10;

delete from t1;
```

```go
res, err := db.ExecContext(ctx, "update t1 set v2 = ? where v1 = ?", "c", 2)
n, err := res.RowsAffected()
```

Included:

- `update t1 set v2 = <value>, v3 = <value>` and `delete from t1`, each with or without the `where` of slice 7.
- A value in `set` is a literal, `null`, or a `?`. A value that is not null has the exact type of its column, as in slice 4.
- `null` only for a column that takes null. For any other column, it gets SQLite's error `NOT NULL constraint failed: t1.v2`.
- An `update` can change the primary key, as in SQLite. If a key then exists twice, the statement gets SQLite's error of a key that exists, and it changes nothing.
- An unknown column in `set` gets SQLite's error.
- `RowsAffected` gives the number of rows that SQLite reports as changed. That is every row that the `where` matches, also when an `update` sets a value that the row already has.
- `LastInsertId` is not supported for any statement, since no table has a rowid; `insert ... returning <key>` gives the key (2026-12-25, [todo/driver.md](todo/driver.md#the-result-of-a-statement)).
- The commit format does not change: it already has rows to write and keys to delete.
- Everything of slices 1 to 7 with `update` and `delete`: arguments, prepared statements, transactions, and a restart with an empty cache.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it (except the last item):

- An expression in `set`, such as `v1 = v1 + 1`.
- `returning`.
- `update ... from`.
- `set (v2, v3) = (...)`.
- `or replace` and the other conflict clauses.
- `limit` and `order by` on `update` and `delete`. The pinned SQLite build gives a syntax error for them, and so does s4ql.

### Slice 9: indexes

Status: built, with the generated checks done on 2026-11-20 and the mutation testing on 2026-11-21; `internal/sql/mutation/README.md` has the record. The statement pass, the commit format and storage core, the engine, and the `database/sql` driver run `create index` and `drop index`, and the engine picks the index for a `where` by the fixed rules. It is checked by table tests against SQLite, by two independent reviews, and by pinned counts of rows read. Generated sequences with indexes run every query through every path that can serve it, the engine's choice is compared with a model of the rules, and the query plan of the cache is checked. The simulations find planted bugs of indexes, golden plans pin the plans, and fuzz targets run every path.

```sql
create table t1 (v1 int primary key, v2 text not null, v3 real) strict, without rowid;

create index t1_v2_v3 on t1 (v2, v3 desc);

select v1 from t1 where v2 = 'a' and v3 > 1.5;

drop index t1_v2_v3;
```

Included:

- `create index i on t1 (v2, v3 desc)`: an index on one or more columns of the table, each `asc` or `desc`. When neither is written, it is `asc`.
- `drop index i`.
- The log holds only the definition of an index. A commit says that a table has an index of a name on its columns with their directions, or that the index is dropped. No index entries go to S3. The commit format changes for this.
- The cache holds a real SQLite index, which SQLite keeps up to date on every write. Each instance builds it when it replays the commit that defines it. The cache's layout version rises to 3, and an older cache is refused, with no upgrade, because nothing uses s4ql yet.
- s4ql's engine picks the index by fixed rules, with no statistics and no `analyze`, and the cache's SQLite then scans exactly that index. The choice depends only on the statement and the schema, so it is the same on every instance. Markus on 2026-11-20: "Agree, and we can revisit later". The rules can change later without a change of format, because results cannot show the choice.
- The rules, for the `where` of slice 7, as this slice had them; [the list of today](#order-of-rows-and-expressions) is above. The key of an index is its columns followed by the columns of the primary key, as SQLite stores an index of a `without rowid` table. A column is pinned by `=` or by `is null`.
  - A `where` that pins the whole primary key with `=` uses the primary key.
  - Otherwise the index, or the primary key, that has the most leading columns of its key pinned wins. With as many pinned, one with a range on the next column wins.
  - A tie goes to the primary key, then to the index created first.
  - When nothing fits, the engine scans the whole table.
  - The rules for `order by` with `limit` come with slice 13.
- From here on the order in which a table is read depends on the index used. Until 2026-12-29 rows without `order by` came forward or backward, chosen at random. Since then a `select` states [the order of its rows](todo/row-order.md).
- A column named twice in an index, the name of an index that is the name of a table, what `drop table` does to the indexes of the table, and `create index` in a transaction that rolls back are decided when the slice is built, by SQLite's behaviour, and recorded in [the todo](todo/slice-09.md).
- Everything of slices 1 to 8 with indexes: arguments, prepared statements, transactions, and a restart with an empty cache.
- The reason: glue has two indexes, goqite's on `(queue, priority desc, created)` and the sessions table's on `(expiry)`, and this slice covers both.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- `create unique index` ([built on 2026-12-24](#schema)).
- A partial index, with `where`.
- An index on an expression.
- `collate` in an index.
- `create index if not exists` and `drop index if exists`. They come with slice 10.
- `reindex` and `analyze`.
- In the application's SQL: `indexed by`, `not indexed`, and `explain query plan`.

How it is checked:

- Every generated query runs through every path that can serve it: the full scan, the primary key, and each index, forward and backward. Each path must give the rows that SQLite gives.
- The chosen path is checked against a small model of the rules, because no comparison of rows can see it.
- The statement that the engine sends to the cache is checked with `explain query plan`: it must use the index and the bounds that s4ql asked for. An `indexed by` with an index that does not fit makes SQLite scan the whole index without an error, so the rows alone do not show it.
- The simulation finds planted bugs: a bound turned around on a `desc` column, and an index key without the columns of its primary key.
- `pragma integrity_check` runs on the cache after replay and after crashes. It checks every index against its table.
- The plans of pinned queries, goqite's receive among them, are kept as golden files, so a change of the rules shows as a diff.
- Counts that are exact are pinned in tests and fail on a regression: the rows read from the cache per query, for the pinned queries, goqite's receive among them, with and without the index. So the gain of an index shows as a number that does not depend on the machine or on timing.

Background: [the research note on how engines pick an index](research/index-selection.md).

### Slice 10: `if not exists` and `if exists`

Status: built, with the generated checks and the mutation testing done on 2026-11-21. The statement pass, the engine, and the `database/sql` driver run `create table if not exists`, `create index if not exists`, `drop table if exists`, and `drop index if exists`. A statement that does nothing writes nothing to the log, is not annotated, and runs also in a read-only transaction. One of its own that does nothing waits for no writer, as in SQLite. It is checked by table tests against SQLite, statement by statement and in transactions. Generated sequences with the clauses run in the engine's differential tests and in the driver's against mattn/go-sqlite3. The simulation finds a planted bug, `replaceExisting`, and an independent review checked the branch.

```sql
create table if not exists t1 (v1 int primary key, v2 text) strict, without rowid;

drop table if exists t1;
```

Included:

- `create table if not exists t1 (...)`: when no table `t1` exists, it does what `create table` does. When a table `t1` exists, the statement does nothing and gives no error, whatever the columns of the existing table are, as in SQLite.
- `drop table if exists t1`: when no table `t1` exists, nothing happens and there is no error. When it exists, it does what `drop table` does.
- The two forms also hold for indexes: `create index if not exists i on t1 (...)` and `drop index if exists i`.
- A statement that does nothing writes nothing to the log.
- An error that the declaration would give is still given by SQLite's rules when the table exists, for example a syntax error in the column list. What SQLite does with a declaration that is valid in syntax but not supported by s4ql, when the table exists, is decided when the slice is built, by SQLite's behaviour and the rule of the statement pass, and recorded in [the todo](todo/slice-10.md).
- The commit format does not change.
- Everything of slices 1 to 9 with the two forms: transactions, prepared statements, and a restart with an empty cache.
- The reason: the migration tool of glue creates its migrations table with `create table if not exists`.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- `create temp table`.
- `create table ... as select`.
- Everything else that slices 1 to 9 reject in a declaration.

### Slice 11: `default` with a literal

Status: built, with the generated checks and the mutation testing done on 2026-11-21. The statement pass, the commit format and storage core, the engine, and the `database/sql` driver run a `default` with a literal on a column of `create table`, and an `insert` with a list of columns gives each column that it leaves out its default, or null where the column has none. It is checked by table tests against SQLite, with goqite's schema among them as far as slices 1 to 11 take it. Generated sequences with defaults run in the engine's differential tests and in the driver's against mattn/go-sqlite3. The simulation finds a planted bug, `nullDefault`, and two independent reviews checked the branches.

```sql
create table t1 (v1 int primary key, v2 int not null default 0, v3 text default 'a') strict, without rowid;

insert into t1 (v1) values (1);
```

Included:

- A column declaration may carry `default <literal>`, where the literal is one of the literals that `insert` takes, or `null`.
- An `insert` with a column list that leaves the column out stores the default. Until now such a column gets `null` if it takes null, and the statement is refused if it is `not null`.
- The commit format changes: a column carries its default. The cache's layout version rises to 4, and an older cache is refused, with no upgrade, because nothing uses s4ql yet.
- A default whose type is not the column's type, a default on the primary key column, `not null default null`, signed numbers, and `true` and `false` are decided when the slice is built, by SQLite's behaviour and the rule of exact types, and recorded in [the todo](todo/slice-11.md).
- Everything of slices 1 to 10 with a default: transactions, prepared statements, and a restart with an empty cache.
- The reason: the schema of goqite, the queue that glue uses, declares two columns with `default 0`.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- A default that is an expression, such as `default (1 + 1)` (it came with [default expressions](#default-expressions-default-expression-on-a-column)).
- `current_time`, `current_date`, and `current_timestamp` ([built on 2026-12-23](todo/expressions.md#the-current-time)).
- `insert ... default values`.

### Slice 12: a value on the left of a comparison

Status: built, with the generated checks and the mutation testing done on 2026-11-21. The statement pass, the engine, and the `database/sql` driver run a comparison with its literal or `?` on the left and its column on the right, in the `where` of a `select`, an `update`, and a `delete`, and the engine uses the primary key and the indexes for it as for the other order. It is checked by table tests against SQLite. Generated conditions of both orders run through every path that can serve them, in the engine's differential tests and in the driver's against mattn/go-sqlite3, and the engine's choice is compared with the model of the rules. The golden plans hold goqite's receive query in both orders. The simulation finds a planted bug, `unturnedBound`, and an independent review checked the branch with a random test of its own.

```sql
select v1 from t1 where 5 < v1;

select v1 from t1 where ? >= v2;
```

Included:

- In a `where`, a comparison may have the literal or `?` on the left and the column on the right, such as `? >= timeout` and `5 < a`. Slice 7 allows only the column on the left.
- It means what SQLite says it means. The rule of exact types holds as for the other order, and the primary key is used for lookups and ranges as in slice 7, and an index by the rules of slice 9: `5 < a` bounds `a` from below.
- The commit format does not change.
- Everything of slices 1 to 11 with the new order: arguments, prepared statements, transactions, and a restart with an empty cache.
- The reason: goqite, the queue that glue uses, writes its receive query both ways round, `? >= timeout` and `received < ?`.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- A column on both sides of a comparison.
- A value on both sides of a comparison, which is supported since [comparisons between values](todo/expressions.md#comparisons-between-values).
- `is null` and `is not null` with anything but a column on the left. A `?` and a scalar subquery there are supported since the same piece of work.

### Slice 13: `order by` and `limit` on `select`

Status: built, with the generated checks done on 2026-11-21 and the mutation testing on 2026-11-23. The statement pass, the engine, and the `database/sql` driver run `order by` and `limit` on `select`.

```sql
select v1, v2 from t1 order by v2 desc, v1 limit 10;

select v1 from t1 where v2 > ? order by v1 limit ?;
```

Included:

- `order by` takes one or more column names, each with `asc` or `desc`. When neither is written, it is `asc`.
- `limit` takes a number or `?`.
- For ordinary rows, a `limit` needs an `order by` that leaves no two rows tied. **The rule:** an order is total when its terms hold, for each table, every column of the primary key, or every column of one `unique` constraint or unique index whose columns are all `not null`, each as a plain column, in any place and in either direction; a unique column that takes `null` does not count, since several rows can have `null` there, and the primary key after it makes the order total. The unique sets count since 2026-12-25 ([decisions](todo/schema.md#orders-by-a-unique-set)). `drop index` of a unique index that an order needs makes the statement refused from then on. **What the text decides** runs as well since 2026-12-28, agreed on 2026-12-25 ([decisions](todo/key-lookups.md#a-limit-runs-where-tied-rows-cannot-be-told-apart)). A column that the `where`, or the `on` of an inner join, compares by `=` with one value for the whole statement counts as if the `order by` had it, so `where org = ? order by id limit 5` runs on a table with the key `(org, id)`, and `where id = ? limit 1` on one with the key `id`. And a `limit` runs where every result column is one that the `order by` or such a `=` fixes, or an expression of those, as in `select 1 from t where g = ? limit 1` and `select n from t order by n limit 1`: the rows that tie then give the same result row. In a correlated subquery, a column of the statement around it counts as one value for both, so `select (select t.a from u limit 1) from t` runs. A `real` that is pinned or in the `order by` is not fixed so, since `0.0` and `-0.0` tie, and for the same reason neither part serves a `distinct` that lists a `real` of tied rows, or a body whose rows only such values tell apart. This second part holds for rows of tables, not over a body or beside a window function. The rule is decided from the text and the schema, never from the rows, so `limit 0` needs an order too. It holds for the `limit` of a `select` and of a scalar subquery. In `exists` a `limit` needs no order. Any other `limit` without `order by` is refused, as is one whose `order by` lacks a column of the key, each with an error of s4ql's own that says to add the columns of a unique key to the `order by`, or the columns of the primary key that it lacks where it has some of them, and names a unique set that would do as well, except for a `distinct` and for a body that must list a key first, once SQLite's errors of the statement before its rows and s4ql's other refusals of it have come. A `limit` thus gives the same rows on every run and every instance, and the direction that a query draws decides none of them. Agreed by Markus on 2026-11-30 as a trial, built that day; the details are in [todo/limit-order.md](todo/limit-order.md). goqite's receive needs `, id` at the end of its `order by`.
- Rows cannot tie since 2026-12-29: a `select` that can return more than one row [is refused](todo/row-order.md) where its `order by` leaves two of them tied, with or without a `limit`. The same test holds for both, and takes more than the rule above: what follows from the named and pinned columns counts as named.
- Two rules for picking an index come with this slice. With the same leading columns pinned and a `limit`, an index that gives the order beats one that only narrows a range. On goqite's receive query with 100,000 rows, that is about 400 times faster when all messages are ready, as [the research note](research/index-selection.md) measured. With nothing pinned, an index that gives the order beats a full scan with a sort.
- `null` sorts where SQLite sorts it: first in `asc`, last in `desc`.
- The commit format does not change.
- A negative `limit`, `limit 0`, a `limit` argument that is not an integer, a column named twice in `order by`, and a column in `order by` that is not in the list of selected columns are decided when the slice is built, by SQLite's behaviour, and recorded in [the todo](todo.md).
- Everything of slices 1 to 12 with `order by` and `limit`: arguments, prepared statements, transactions, and a restart with an empty cache.
- The reason: goqite picks the next message with `order by priority desc, created limit 1`, which since 2026-11-30 must end with its key: `order by priority desc, created, id limit 1`.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- `offset`, also as `limit x, y`.
- Ordering by an expression. By position, such as `order by 1`, came on 2026-12-23.
- `nulls first` and `nulls last`.
- `collate`.
- `order by` and `limit` on `update` and `delete`. The pinned SQLite build gives a syntax error for them, and so does s4ql.

### Slice 14: `returning` on `insert`, `update`, and `delete`

Status: built, with the generated checks and the mutation testing done on 2026-11-23. The statement pass, the engine, and the `database/sql` driver run `returning` on `insert`, `update`, and `delete`. It is checked by table tests against SQLite, and through the driver against mattn/go-sqlite3, with goqite's send and its receive by id among them. Generated sequences with `returning` run in the engine's differential tests and in the driver's against mattn/go-sqlite3. The simulation checks that the rows a caller read belong to a committed change, and it finds the planted bugs. Two independent reviews checked the branches.

```sql
insert into t1 (v1, v2) values (?, ?) returning v1;

update t1 set v2 = ? where v1 = ? returning v1, v2;

delete from t1 where v1 = ? returning *;
```

```go
rows, err := db.QueryContext(ctx, "update t1 set v2 = ? where v1 = ? returning v1, v2", "b", 1)
```

Included:

- `returning` at the end of an `insert`, an `update`, or a `delete`, with a list of column names of the statement's table, or `*` for all columns in the order of the table.
- The statement gives one row for each row that it inserts, updates, or deletes. An `insert` and an `update` give the values after the change. A `delete` gives the values that the row had.
- SQLite does not specify the order of the returned rows. In s4ql they come in the order in which the statement names them: see [Order of rows and expressions](#order-of-rows-and-expressions).
- Outside a transaction, the statement commits before it gives its first row. If the commit fails, the statement gives the error and no rows. So a row that a caller has read belongs to a change that is committed. Inside a transaction, the statement gives the rows at once, and the change belongs to the transaction like any other. Agreed by Markus on 2026-11-24.
- `Exec` runs a statement with `returning` and drops its rows. `RowsAffected` gives the same count as without `returning`. `Query` gives the rows.
- The commit format does not change.
- A column named twice in the list, a statement that changes no row, and whether an `update` that sets a row to the values it already has returns that row are decided when the slice is built, by SQLite's behaviour, and recorded in [the todo](todo.md).
- Everything of slices 1 to 13 with `returning`: arguments, prepared statements, transactions, and a restart with an empty cache.
- The reason: goqite, the queue that glue uses, sends a message with `insert ... returning id` and receives one with `update ... returning id, body`.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- An expression in the list, such as `returning v1 + 1` or a function call (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)).
- An alias, such as `returning v1 as x` (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)).
- A column with the name of its table, such as `returning t1.v1` (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)), and `t1.*`.

### Slice 15: a scalar subquery in `where`

Status: built, with the generated checks done on 2026-11-24 and the mutation testing on 2026-11-25; `internal/sql/mutation/README.md` has the record. It was agreed by Markus on 2026-11-24 and is built in the statement pass, the engine, and the driver. It is checked by their tests, by the engine's differential tests against SQLite, and by independent reviews. It is also checked by a new area of the generated workload, by the simulation with planted bugs, and by the driver's generated test against mattn/go-sqlite3.

```sql
select v1 from t1 where v2 = (select v2 from t2 where v1 = ?);

update t1 set v2 = ? where v1 = (select v1 from t1 where v2 < ? order by v2 desc limit 1) returning v1;

delete from t1 where v1 = (select v1 from t1 order by v2 limit 1);

delete from t where k < (select min(k) from u where b = ?);
```

Included:

- A scalar subquery is a `select` in parentheses that stands where one value stands. It gives one value: the one column of its one row.
- It may stand in the `where` of a `select`, an `update`, or a `delete`, as an operand of a comparison, wherever a `?` may stand there today. The case that Markus agreed, and that goqite needs, is the right of `=`.
- The inner `select` reads one table, either the table of the outer statement or another table. It may have a `where` and `?` parameters. A subquery of a column or `*` may also have an `order by` and a `limit`.
- An aggregate subquery gives one result column, with an optional `as` alias. It may combine several aggregates, as in `where k = (select max(a) - min(a) as spread from u)`. With `group by`, it can also take `order by` and `limit`, as in `where k = (select max(k) from t group by g/2 order by g/2 limit 1)`. The other side of the comparison must still name a column of the outer statement.
- The `?` parameters are numbered in the order of the text over the whole statement, the subquery's included. In goqite's receive, the `?` of `queue = ?` inside the subquery is the third argument.
- A subquery that finds no row gives `null`, so the comparison matches no row. Under a [total order](#reading), `limit 1` gives the first row if there is one, and `limit 0` gives no row and so `null`.
- A subquery that finds a second row fails, with an error of s4ql's own: `s4ql: subquery used as a value gave more than one row (at offset N)`, at its opening parenthesis, which matches `ErrEvaluation` and `ErrSubqueryRows`. SQLite gives the first row, which no order decides; the SQL standard, PostgreSQL, and MySQL give an error. With at most one row the answer is SQLite's, by "SQLite's answer or an error". It is an evaluation error, decided from the rows, with the effect of any other: the statement changes nothing, and a transaction that it ran in stays open. A `limit` of 2 or more can give it, `limit 1` never. Agreed by Markus on 2026-11-30, built that day; the details are in [todo/subquery-rows.md](todo/subquery-rows.md).
- A subquery reads its access forward. With a positive `limit`, a grouped subquery that orders by an aggregate first sorts the groups that pass `having`, as in `where k = (select g from t group by g order by count(*) desc, g limit 1)`. Otherwise it can stop at the second group that passes `having`. Without `limit` it ignores `order by` when choosing [the order of groups](#order-of-rows-and-expressions).
- A subquery of a column or `*` stops at its second row. Without a `limit`, the engine checks the names of its `order by` and reads by the access of its `where` alone. With a `limit`, the rows come in the order of its `order by`. An evaluation error before the second row in that order comes first, and otherwise the second row gives the error.
- The engine computes each scalar subquery in text order, after the constant expressions of the outer `where` and before reading the outer rows. The first subquery that fails fails the statement, and those after it are not computed. So where two subqueries fail, the error is that of the first in the text, whether it fails at its second row or by an evaluation error of a row before it. A `select` with `limit 0` computes none of them and gives none of their errors, and so does an `update` or a `delete` in a read-only transaction, which fails with SQLite's error of a write instead. (Until 2026-12-03 a statement with another condition that is never true, a comparison with `null` or a test for `null` of a column of the primary key, computed none either. [Step 3 of the select list](#the-select-list-step-3-comparisons-and-exists-as-values) dropped that skip: every subquery is computed whatever the other conditions, as [Order of rows and expressions](#order-of-rows-and-expressions) says. The skip had given no row where SQLite fails, as in `select k from t where s = null and i = (select k from u where hex(x) = '')`, whose subquery SQLite computes for its index on `i`.)
- The subquery runs once, before the outer statement changes anything, and inside the same transaction. In an `update` or a `delete`, it sees the rows as they were before the statement.
- The errors of a statement with a subquery, their order, and how the rule of exact types applies to the value of a subquery are decided, and recorded in [the todo of slice 15](todo/slice-15.md).
- Everything of slices 1 to 14 with a subquery: arguments, prepared statements, transactions, `returning`, and a restart with an empty cache.
- The reason: goqite, the queue that glue uses, picks the message that it receives with `id = (select id from goqite where ... order by priority desc, created limit 1)`. The same statement has `received = received + 1` in its `set`. That arithmetic is not in this slice. It comes after, as a design question on how s4ql evaluates expressions.

Further details are decided when the slice is built, and recorded here.

Rejected as not supported, where SQLite would accept it:

- A subquery that names a column of the outer statement, which is a correlated subquery (it came with [correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24)).
- A subquery inside a subquery.
- `in (select ...)` and `exists (select ...)` (`exists` came with [step 3 of the select list](#the-select-list-step-3-comparisons-and-exists-as-values), in the select list and in a `where`, and `in (select ...)` as a condition with [IN of a subquery](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-)).
- A subquery in `from`.
- A subquery anywhere else: in the select list, in `set`, in `values`, in `order by`, in `limit`, and in `returning` (an `exists` in the select list came with step 3 of the select list, and a scalar subquery there and in `set` with [correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24)).
- A subquery whose result has a different type from the column or expression it meets in the comparison. The type comes from the declared column (`int` and `integer` count as one type) or the bound aggregate expression, even on an empty table.
- An argument of the subquery's `limit` that is not an integer from 0.
- A `limit` of the subquery whose [order can tie](#slice-13-order-by-and-limit-on-select).

Refused as well, as SQLite refuses them: a subquery with more than one result column, such as `v1 = (select v1, v2 from t2)`, and a subquery in a default. Which error s4ql gives for each is recorded in [the todo of slice 15](todo/slice-15.md).

### The select list, step 1: expressions and aliases

Status: built on 2026-12-02, with hand-written tests in the statement pass, the engine, and the driver; the generated checks are not done. Agreed by Markus: "Leave out count(*) for now, otherwise agreed". [todo/select-list.md](todo/select-list.md) has the rules and the tests.

```sql
select v1 + 1 as n, lower(v2), v1, * from t1 where v1 > ? order by n, v1 limit 3;
```

- An expression or an alias with `as` as a result column of `select ... from`, mixed with columns and `*`; `order by` of an alias; SQLite's names and declared types of the columns.
- Refused: an alias in the `where`, without `as`, in single quotes, brackets, or backticks; aggregates, `count(*)` included; `distinct`; a comparison as a result column; and an expression or alias in `returning` (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)).

### The select list, step 2: a select without `from`

Status: built on 2026-12-02, with hand-written tests in the statement pass, the engine, and the driver, and seeds of the fuzzed pairs; the generated checks are not done. [todo/select-list.md](todo/select-list.md) has the rules and the tests.

```sql
select 1;
select 'test' as value;
select ? + 1 as n, lower(?), null;
```

- A select list of values without `from` gives one row, through every path of a select in the driver, in a read transaction that needs the instance to serve; names and declared types as in step 1.
- SQLite's errors: `too many columns in result set`, then `no tables specified` for a `*`, then `no such column` for a name. Since step 3, the errors of its subqueries come after the first of these, and with a `*` only the `no such table` of the first subquery does.
- Refused: `where`, `order by`, and `limit` without `from`, each by name, a subquery without `from`, and everything step 1 refuses.

### The select list, step 3: comparisons and `exists` as values

Status: built on 2026-12-03, with hand-written tests in the statement pass, the evaluator, the engine, and the driver, and seeds of the fuzzed pairs; the generated checks are not done. [todo/select-list.md](todo/select-list.md) has the rules and the tests.

```sql
select k, v = 1, v is null, v <> ? as n from t;
select exists (select * from migrations);
select k from t where exists (select * from u) and k > ?;
```

- A comparison, `is null`, or `is not null` as a whole result column, with SQLite's 1, 0, or `null`; names and declared types as in step 1.
- `exists (select ...)` as a whole result column, with and without `from`, and as a whole condition of the `where` of a `select`, an `update`, or a `delete`. glue's migration library checks its state with `select exists (select * from migrations)`.
- The subquery of `exists` follows the rules of the scalar subquery: it is not correlated (a correlated one came with [correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24)), and runs once, before the rows of the statement. Its value is 1 if a row passes its `where`, and 0 otherwise. It stops at the first row that passes, and its select list is checked and never computed.
- A statement computes every subquery, scalar or `exists`, once, in the order of the text, before it reads or changes a row: the `exists` of its select list, then the subqueries of its `where`. The first that fails gives its error. An `exists` that gives 0 and another condition that is never true do not stop the others. With `limit 0`, and in a write in a read-only transaction, none is computed. The rule is s4ql's own, under [Order of rows and expressions](#order-of-rows-and-expressions).
- SQLite's errors: `too many columns in result set` also for more than 2,000 columns in the select list of `exists`, after the `no such table` of its table. In a select without `from`: `too many columns in result set` of its own list; then, with a `*`, the `no such table` of the first subquery in the text, and otherwise `no tables specified`, so `select *, exists (select * from u), exists (select * from nope)` gives `no tables specified`; without a `*`, the errors of its subqueries, then `no such column`.
- Refused: `not` (as a condition, `not exists` came with [correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24)); `and` and `or` as values; parentheses around a comparison (around a condition of a `where` they came with [`or`](todo/or.md)); a comparison or `exists` as an operand; `in (select ...)` (as a condition it came with [IN of a subquery](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-)); a scalar subquery as a result column and a correlated name (both came with [correlated subqueries](todo/subqueries.md#correlated-subqueries-2026-12-24)); two types compared; `exists` in `returning`, `set`, `values`, `do update`, and `order by`; and an `exists` whose height and that of its select, its select list included, together pass SQLite's limit of 1000.

### Default expressions: `default (expression)` on a column

Status: built on 2026-12-03, with hand-written tests in the commit format, the storage core, the statement pass, the engine, and the driver, seeds of the fuzzed pair, and the generated check `TestDifferential_defaults`, added in the round after its review. Markus agreed to store the default as a tree in the commit format: "sure". [todo/default-expressions.md](todo/default-expressions.md) has the rules and the tests.

```sql
create table q (id text primary key default ('m_' || lower(hex(x'00ff'))), n int not null default (1 + 2), s text) strict, without rowid;

insert into q (s) values ('x');
```

- A `default` in parentheses: a literal alone, which is the literal, or an expression of literals, `+`, `-`, `*`, `/`, a unary `-`, `||`, `lower`, and `hex`, of the type of its column, also on the primary key.
- An `insert` that leaves the column out computes the default once for each row, also for the row that an upsert proposes, and `returning` gives it. An explicit `null` is not replaced.
- The commit format stores the default as a small tree of literals, operators, and calls, and never its text. Operators and functions are values of enumerations, and a stored one never changes its meaning. The cache's layout version rises to 5, and an older cache is refused, with no upgrade.
- SQLite's error `default value of column [v] is not constant` for a default with a column, a parameter, or a subquery, in the order of the text with `duplicate column name`.
- An overflow, a division by zero, and a real result that is not finite fail the insert with s4ql's evaluation error, which names the column. Such an insert gives its errors in this order: a value of another type than its column, the defaults, `NOT NULL`, the length of the record, and `UNIQUE`.
- Refused: a default of another type than its column; `strftime`, `randomblob` (both came with [the step of 2026-12-04](#strftime-and-randomblob-in-a-default)), and every other function; `current_timestamp` and the like ([built on 2026-12-23](todo/expressions.md#the-current-time)); a comparison, `and`, `or`, `not`, and `is`; and an expression of more than 10,000 literals, operators, and calls, or more than 100 of them deep, until [the step of 2026-12-07](todo/default-expressions.md#the-depth-of-a-default-is-sqlites) took every depth that SQLite takes, 1,000.
- The generated workload writes them since 2026-12-08, and the engine's simulation plants five bugs of them the same day. Not done: mutation testing. `strftime` and `randomblob` joined through [a follow-up](#strftime-and-randomblob-in-a-default).

### `strftime` of the current time

Status: built on 2026-12-03, with hand-written tests in the statement pass, the evaluator, the engine, and the driver, and seeds of the fuzzed pairs; the generated checks are not done. Markus agreed on 2026-12-02 that date functions come after the select list. [todo/date-functions.md](todo/date-functions.md) has the rules and the tests.

```sql
update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = ?;
select strftime('%s', 'now') as now;
```

- `strftime(format)` and `strftime(format, 'now')`, wherever `lower` and `hex` run, with every specifier of SQLite 3.55.0 and SQLite's exact text. goqite sets its timestamps with `strftime('%Y-%m-%dT%H:%M:%fZ')`.
- The engine reads the host's clock once for each run of a statement, at its first `strftime`, after the refusals of that expression and before any value is computed. Each statement of a transaction and each run of a prepared statement reads it again.
- An unknown specifier and a `null` format give `null`. A result as long as the length limit fails with SQLite's `string or blob too big`.
- A time outside the range of SQLite's date functions is an evaluation error, where SQLite gives `null` for `'now'`: `null` would hide a clock that is wrong.
- The tests give SQLite the time of s4ql through a VFS whose clock a test sets, `internal/sqlite/clockvfs`, so `'now'` is compared exactly.
- Refused: `strftime()` without a format; a time value other than `'now'`; a modifier; `timediff`; `date`, `time`, `datetime`, `julianday`, `unixepoch`, `current_timestamp`, `current_date`, and `current_time` (all eight [built on 2026-12-23](todo/expressions.md#the-current-time)); and `strftime` in `values` ([built on 2026-12-23](todo/writing.md#expressions-in-values-2026-12-23)), in `returning` (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)), in a `default` (it came with [the step of 2026-12-04](#strftime-and-randomblob-in-a-default)), and in an index.

### `randomblob`

Status: built on 2026-12-04, with hand-written tests in the statement pass, the evaluator, the engine, and the driver, generated cases in the evaluator, seeds of the fuzzed pairs, the generated workload in `set` and `where`, and two planted bugs of the engine's simulation (both 2026-12-08); the mutation testing is not done. Markus agreed on 2026-12-02 that a `default` of an expression with `randomblob` comes after date functions. [todo/randomness.md](todo/randomness.md) has the rules and the tests.

```sql
update goqite set id = 'm_' || lower(hex(randomblob(16)));
select randomblob(16);
```

- `randomblob(N)`, wherever `strftime` runs, with a length that is an integer expression. goqite writes its ids with `'m_' || lower(hex(randomblob(16)))`.
- The bytes come from the host: `crypto/rand` in production, and the stream of the seed in the simulation.
- An expression that calls `randomblob` is computed anew for each row and at each call, never once for a statement, and never serves the access. A subquery is still computed once. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions).
- An `update` whose `set` or `where` calls `randomblob` reads its rows once and checks `NOT NULL` on each row that it changes, because a second read would draw again.
- A length that is `null` or below 1 is an error, where SQLite gives one byte: refused as a literal, and an evaluation error from a row, an argument, or arithmetic. A length above the length limit fails with SQLite's `string or blob too big`.
- The tests give SQLite a `randomblob` whose bytes are a pure function of the length, and s4ql a host with the same bytes, `internal/sqlite/fixedrandom`, so a statement with `randomblob` is compared exactly. SQLite's own function is the oracle of the type, the length, and the errors, and a host that counts checks the number of the draws.
- Refused: a literal below 1, a real, text, a blob, or `null` as the length; `random()`; and `randomblob` in `values` ([built on 2026-12-23](todo/writing.md#expressions-in-values-2026-12-23)), in `returning` (it came with [expressions in `returning`](todo/writing.md#expressions-in-returning-2026-12-23)), in a `default` (it came with [the step of 2026-12-04](#strftime-and-randomblob-in-a-default)), and in an index.

### `strftime` and `randomblob` in a `default`

Status: built on 2026-12-04, with hand-written tests in the commit format, the storage core, the statement pass, the engine, and the driver, recorded vectors of the two stored functions, the generated check of defaults, seeds of the fuzzed pairs, the generated workload, and planted bugs of the engine's simulation (both 2026-12-08); the mutation testing is not done. [todo/default-expressions.md](todo/default-expressions.md#strftime-and-randomblob-in-a-default) has the rules and the tests.

```sql
create table goqite (id text primary key default ('m_' || lower(hex(randomblob(16)))), created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')), body blob not null) strict, without rowid;

insert into goqite (body) values (x'01');
```

- A `default` may call `strftime(format)`, with or without `'now'`, and `randomblob(N)`, with a format and a length that have no column and no parameter. goqite's defaults of `id`, `created`, `updated`, and `timeout` work as goqite declares them.
- The commit format gets two functions, `FUNCTION_STRFTIME` and `FUNCTION_RANDOMBLOB`, each with a meaning that never changes. A stored expression may now give `null`: only `strftime` makes one, for a format with an unknown specifier or with a `%` at its end. A column that takes `null` stores it, and one that does not gives `NOT NULL constraint failed`.
- A default is computed for each row, when the row is built. `strftime` sees the one instant of its statement, and `randomblob` draws anew for each column, each row, and each statement. A replay never computes a default. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions).
- A time outside the range of SQLite's date functions, and a length below 1 that arithmetic gives, fail the insert with s4ql's evaluation error, which names the column.
- The tests give s4ql and SQLite one clock and one stream of bytes, so an insert that computes such a default is compared exactly, and a host that counts checks the draws. Since inserts of several rows, the count of the draws also tells "once for each row" from "once for each statement".
- Refused: every other function; `strftime` with a time value other than `'now'` or with a modifier; `current_timestamp` and the like ([built on 2026-12-23](todo/expressions.md#the-current-time)); `random()`; and a literal length below 1.

### `in` of a list

Status: built on 2026-12-04, with hand-written tests in the statement pass, the evaluator, the engine, and the driver, and seeds of the fuzzed pairs; the generated checks are not done. The trial of goqite, migrate, and glue of 2026-12-04 found that glue's helpers write `where id in (?, ?)`. [todo/in-list.md](todo/in-list.md) has the rules and the tests.

```sql
select name from users where id in (?, ?);
update t set v = 0 where k in (?, ?) and n > 1;
select k, v not in (1, null) from t;
```

- `x in (list)` and `x not in (list)` in every `where` that takes a comparison, of `select`, `update`, `delete`, `do update`, and a subquery, alone or with `and`, and as a whole result column. `x` is the side that a comparison tests; each element is what its value may be, of the same type.
- SQLite's meaning: 1 for an equal element, else `null` where `x` or an element is `null`, else 0; `not in` the reverse, with `null` for `null`.
- Every element is computed, in the order of the text, also after an equal one, so an element that fails fails the statement, where SQLite may stop before it. Elements without a column are computed once before any row, the others for each row. The rule is under [Order of rows and expressions](#order-of-rows-and-expressions).
- `in` tests every row that is read. Its values are looked up by a key where the column has one, since 2026-12-25: see [Order of rows and expressions](#order-of-rows-and-expressions).
- Refused: the empty list `in ()`, which SQLite takes as a quirk of its own; `in (select ...)` (as a condition it came with [IN of a subquery](todo/in-list.md#step-4-x-in-select--and-x-not-in-select-)); `in` of a table; a subquery in the list; a row value; and `in` as an operand. A value without a column before `in` in a `where` is supported since [comparisons between values](todo/expressions.md#comparisons-between-values).
