# The generator of statements

`internal/sql/stmt/stmttest` writes random statements for tests. It is code for tests only. It has two parts:

- **`Generator` writes one statement.** It gives the text and the typed form of [`stmt`](../README.md) that the text holds. The tests of the statement pass use it directly. They turn each feature on with an option, such as `Generator.Exists` or `Generator.OrderBy`. It draws from the one `Rand` that the test gives it.
- **`Sequence` writes a series of calls that meet at a few tables.** `Sequence.Next` gives a `Call`: a text, its arguments, and whether it runs as a query. A sequence drives a `Generator` through its hooks. The differential tests of the engine, the simulation of the engine, and the driver check run sequences.

The package also holds the rules that tests check answers against (`rule.go`, and `arithmetic.go` for arithmetic), and the check of what a generated test reaches (`reached.go`).

This document is about `Sequence`: its profiles, its random streams, the numbers that pin it, and how to add to it. The reasons for the design are in [the diary of the workload profiles](../../../../docs/diary/2026-11-21-workload-profiles.md).

## Profiles

A sequence is a function of its seed alone. `NewSequence(seed)` takes nothing else.

The seed names the profile of the sequence. A `Profile` gives a weight to each kind of statement, and odds to each area of the generator. An area whose odds are 0 is off.

- **`Profiles` is the list of the profiles,** in the order of their slots. The slot of a profile is the one after that of the profile before it, or the later one that it names in `Profile.slot`, which leaves gaps for profiles to come. Slots 38, 44, 45, 52, 54, and 61 are reserved.
- **`ProfileOf(seed)` gives the profile at the slot `seed % Slots`.** `Slots` is 32. A slot that no profile has gives `Mixed`.
- **`Profile.Seed(k)` gives seed number `k` of a profile, from 0.** It is `k*Slots` plus the slot of the profile. A slot from 32 to 63 has no such seed. Its seeds are the same numbers from 2^62 on, less 32: `k*Slots + slot - Slots + 1<<62`. Those of a slot from 64 to 95 start 2^40 later, less 64. So the seeds of the slots below 32 stay what they are, and none of their counts moves.

So one number replays a run. The flags `-seed` and `-replay` of the engine's tests need no second flag for the profile.

### The profiles by slot

`mixed` combines areas. Only the `aggregates`, `joins`, `distinct`, `time`, `or`, `joins3`, `conditional`, `countdistinct`, `cte`, `insubquery`, `like`, `keys`, `textfns`, `unique`, `windows`, `union`, `correlated`, `bodyjoins`, `json`, `nested`, `inlookup`, `access`, `params`, `forward`, `insertselect`, and `bodyanswers` profiles generate aggregate queries, only `joins`, `distinct`, `time`, `or`, `joins3`, `conditional`, `countdistinct`, `cte`, `insubquery`, `like`, `keys`, `textfns`, `unique`, `windows`, `union`, `correlated`, `bodyjoins`, `json`, `nested`, `uniqueorder`, `limittext`, `inlookup`, `access`, `params`, `forward`, `insertselect`, and `bodyanswers` generate joins, only `aggregates`, `inserts`, `valuesexprs`, `returningexprs`, `keys`, `unique`, `json`, `inlookup`, and `params` generate inserts of several rows, only `or`, `access`, `cte`, `returningexprs`, `insubquery`, `like`, `union`, `correlated`, `bodyjoins`, `params`, `nested`, `json`, and `bodyanswers` write an OR, only `returningexprs`, `like`, `union`, `params`, `nested`, and `json` write a LIKE, only `cte`, `union`, `correlated`, `bodyjoins`, `json`, `uniqueorder`, `limittext`, `params`, `forward`, `insertselect`, and `bodyanswers` generate a CTE or a subquery in FROM, only `union`, `bodyjoins`, `json`, `nested`, `uniqueorder`, `params`, `forward`, `insertselect`, and `bodyanswers` generate a compound that runs, only `valuesexprs`, `params`, and `json` write an expression in VALUES that runs, and only `insubquery`, `correlated`, `bodyjoins`, `json`, `nested`, `uniqueorder`, `limittext`, `params`, and `insertselect` write IN of a subquery that runs, but for the statements that follow a refusal of INTERSECT or EXCEPT in `union`. `unionorder`, `insertorder`, `bodychains`, and `orderedsums` generate groups, joins, DISTINCT, compounds, and bodies too, and no other of these forms. A read of `sqlite_master` in `schema` can be of any of them.

Five areas are on in every profile: `names`, `plan`, `tables`, `inserts`, and `text`. The table gives the other areas that each profile has on. `Profile.on` decides it from the fields of the profile.

| Slot | Name | What it weighs | Other areas that are on |
| --- | --- | --- | --- |
| 0 | `mixed` | Every area, with the odds at which a statement of several features meets each. Bugs also live where areas meet. | `selects`, `changes`, `indexes`, `exists`, `defaults`, `valuefirst`, `arguments`, `order`, `returning`, `subquery`, `arithmetic`, `several`, `textfunctions`, `upserts`, `random`, `others` |
| 1 | `tables` | The tables themselves: their columns, types, and keys, and the columns that take NULL. Also the lists and the faults of an insert, whole reals for a column of integers, and a select of all rows. | `selects`, `arguments` |
| 2 | `where` | The select with WHERE, on keys and on other columns. | `selects`, `arguments` |
| 3 | `changes` | The update and the delete. | `selects`, `changes`, `arguments` |
| 4 | `indexes` | The create index, the drop index, and the WHERE that an index serves. | `selects`, `changes`, `indexes`, `arguments` |
| 5 | `exists` | IF NOT EXISTS and IF EXISTS, on tables and indexes that are there and that are not. | `selects`, `changes`, `indexes`, `exists`, `arguments` |
| 6 | `defaults` | The DEFAULT, and the inserts that leave a column out. | `selects`, `changes`, `defaults`, `arguments` |
| 7 | `valuefirst` | The value on the left of a comparison, in the WHERE of a select, an update, and a delete, on keys and on indexes. | `selects`, `changes`, `indexes`, `valuefirst`, `arguments` |
| 8 | `transactions` | The statements that write, and those that read what was written. Its test begins transactions more often. | `selects`, `changes`, `indexes`, `arguments` |
| 9 | `arguments` | The parameters, the arguments around those that s4ql supports, and the texts of `Others`: the errors and the refusals. | `selects`, `changes`, `arguments`, `others` |
| 10 | `order` | The ORDER BY and the LIMIT of a select: on columns of every type, ascending and descending, with NULL and with rows that tie, with WHERE and without. Also the ORDER BY that an index delivers, beside an index that only narrows a range, around a pinned column of its key, with mixed directions, and with a gap in the key, and the LIMIT as a literal and as a `?`, with the arguments that s4ql refuses. | `selects`, `changes`, `indexes`, `arguments`, `order` |
| 11 | `returning` | The RETURNING of an insert, an update, and a delete: `*` and named columns, a column twice, and a column that the table does not have, of every type, with NULL and with defaults. Its statements change no row, one row, and several rows, change the key and the columns of an index, move a row to a key that it did not have, change every row, and fail on a constraint. Its tables have a column with a default before one without, where `*` shows the order of the columns. Also goqite's send and its receive by id. Its test begins transactions more often. | `selects`, `changes`, `indexes`, `defaults`, `arguments`, `returning` |
| 12 | `subquery` | The scalar subquery in the WHERE of a select, an update, and a delete: of no row, one row, and several rows, with an ORDER BY that decides the first row or leaves rows that tie, or with none, and with NULL first. Its subqueries read the table of the statement and another, by an index that serves them and by none, on either side of a column with each operator, with RETURNING, with parameters around them and in them, and two in one WHERE. Some statements compute none. Also the shapes that s4ql refuses: a correlated name, a column of another type, `*` of several columns, and an argument of LIMIT that is no integer from 0. Also goqite's receive: an update of the row whose key a subquery of its own table gives, by goqite's index and with RETURNING. Its selects with subqueries have a LIMIT of their own and subqueries that give rows, and its receives meet queues of messages that tie. Its texts run again as a prepared statement runs them, and its test begins transactions more often. | `selects`, `changes`, `indexes`, `arguments`, `order`, `returning`, `subquery` |
| 13 | `arithmetic` | The arithmetic of the piece of work arithmetic: `+`, `-`, `*`, `/`, and the negation of integers and reals, nested and in parentheses, with literals, parameters, and NULL. It is in the SET of an update, with a column and without one, also of the column that it sets, as `n = n + 1`, and of the key. It is on either side of a comparison of the WHERE of a select, an update, and a delete: a value without a column that serves the key or an index as a `?` does, an expression of a column that serves nothing, a column compared with a column, two expressions of columns, and an expression of a column compared with a literal, a `?`, or a scalar subquery. One select, update, or delete in six has scalar subqueries, whose WHERE has arithmetic too. Its values reach each evaluation error, an integer overflow, a division by zero, and a real result that is not finite, for every row, for some rows, and for none, with a LIMIT whose direction decides which. Its faults are the refusals of the types: an expression of another type than its column, also an integer expression in SET for a REAL column and an expression of the type of NULL for a TEXT or BLOB column, a plain value or a subquery of another type than the expression that it is compared with, a TEXT or BLOB column in arithmetic, and an argument that is text or a blob. Also the texts of `ArithmeticRefused`, which the statement pass refuses. Its test begins transactions more often, where a statement that fails leaves the transaction usable. | `selects`, `changes`, `indexes`, `arguments`, `order`, `returning`, `subquery`, `arithmetic` |
| 14 | `several` | Texts of several statements in one `Exec`, as glue's migrations and goqite's schema run them: two to five statements of every kind, also selects, with their arguments in order, and with too few and too many. A statement in the middle fails when it runs, on a constraint or with an evaluation error, or SQLite does not prepare it, or s4ql does not support it. Empty statements, comments, and spaces stand before, between, and after the statements, and a last statement has RETURNING one time in three. Its faults are the spaces that Go's `TrimSpace` removes and SQLite reads as part of a token, which s4ql refuses, the texts of `Others` and `ArithmeticRefused` in the middle, and the wrong number of arguments. One text in eight is a query. Its test begins transactions more often. `TestDifferential`, `TestConn_differential`, and `TestSimulation` in `internal/engine` run it through `engine.Conn.ExecAll`. | `selects`, `changes`, `indexes`, `exists`, `arguments`, `returning`, `arithmetic`, `several` |
| 15 | `textfunctions` | The text of the piece of work text functions: `\|\|`, `lower`, and `hex`, nested, over literals, parameters, and columns, with NULL in every place, empty text, text that is not ASCII, and blobs in `hex`. It is in the SET of an update, also of the column that it sets, and on either side of a comparison of the WHERE of a select, an update, a delete, and a scalar subquery: a text without a column that serves the key or an index as a `?` does, an expression of a column that serves nothing, a column compared with a text of another column, and goqite's id, `'m_' \|\| lower(hex(?))`. Its tables have keys and columns of type TEXT, which its indexes hold. Its values make texts of the length limit, one byte shorter, and one byte longer, of a constant and of a row. Its faults are the refusals of the types: a number in a concatenation, in `lower`, and in `hex`, a blob in a concatenation and in `lower`, as a column and as an argument, text compared with or set for a column of a number or a blob, and a plain value or a subquery of another type than the text that it is compared with. Its statements have arithmetic too, and its texts run again with other arguments, as a prepared statement runs them. Also the texts of `TextRefused`, which the statement pass refuses. Its test begins transactions more often. | `selects`, `changes`, `indexes`, `arguments`, `order`, `returning`, `subquery`, `arithmetic`, `textfunctions` |
| 16 | `upserts` | Upserts: `on conflict (key) do nothing` and `do update set ...`, with and without a `where`, with `excluded.` references, parameters, and RETURNING. Where the insert gives its key a value, five keys in eight are one that an earlier insert gave the key, two in eight one that no row holds, and the last as the insert drew it. An earlier key can be stale, of a row that was not taken, deleted, or changed, so the share of upserts that meet a row is SQLite's answer: about two in five of those that succeed in the default run of `TestDifferential`. The values of `set` are `excluded.` of the column, other columns, plain values, NULL, and expressions of their class, with arithmetic that fails and texts at the edge of the length limit. Its faults are a target that is not the key, a column that the table does not have, a value of another type in `set` and in the `where`, and NULL for a column that does not take NULL. Its test begins transactions more often. `NewSequenceWithoutUpserts` gives the sequences of a seed with the area off. | `selects`, `changes`, `indexes`, `defaults`, `arguments`, `returning`, `upserts` |
| 18 | `computed` | The values that a statement computes as it runs: the DEFAULT that is an expression, of arithmetic, `\|\|`, `lower`, `hex`, `strftime`, and `randomblob`, also on the key, on a column that does not take NULL, and of a length near the length limit, with inserts and upserts that leave its column out, so that it is computed, fails with an evaluation error, gives NULL to a column that does not take NULL, or meets a key that a row has; and `randomblob` in the SET of an update and on either side of a comparison of the WHERE of a select, an update, and a delete, with lengths that are literals, parameters, arithmetic, not above 0, near the length limit, and NULL, text, or a blob. Its faults are `randomblob` set for or compared with a column of a number, and the texts of `RandomRefused`, which the statement pass refuses. | `selects`, `changes`, `indexes`, `defaults`, `arguments`, `returning`, `upserts`, `random` |
| 19 | `aggregates` | [Grouped queries](#grouped-queries) with and without HAVING, `count(*)`, `count(x)`, `min(x)`, `max(x)`, `sum(x)`, and `avg(x)` selects (across integer, real, text, and blob columns with NULLs, ties, and winners in first/middle/last scan positions), expressions over aggregate results, repeated aggregates, values beside aggregates (literals, parameters, constant expressions, `EXISTS`), and aggregate scalar subqueries in `WHERE` of `SELECT`, `UPDATE`, and `DELETE`, over empty and populated tables, without `WHERE` and with every generated `WHERE` form, in and out of transactions. Its faults are alias-in-`WHERE` refusals, nested and aliased aggregate misuse, single and double aggregate misuse in `WHERE`, competing subquery errors, misused aggregates in non-aggregate `SELECT`/`UPDATE`/`DELETE`, and the texts of `AggregateRefused`. | `selects`, `changes`, `indexes`, `valuefirst`, `arguments`, `subquery`, `arithmetic`, `textfunctions`, `random`, `aggregates` |
| 20 | `joins` | [Joins](#joins) of two tables of its own, and of each with itself: inner and left, with lookups by the primary key and by an index, conditions in ON and in WHERE on either table, on both, and between values, ORDER BY with and without LIMIT, aggregates, GROUP BY, and HAVING. Also the joins that s4ql refuses, each followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `joins` |
| 21 | `distinct` | [`select distinct`](#distinct) of two tables of its own, over one of them and over their joins, whose lists repeat rows, side by side in a key and apart, with NULL and with zeros of both signs. With ORDER BY of terms of the list, with and without LIMIT, and with a DISTINCT in a scalar subquery and in EXISTS. Also the forms that s4ql refuses, each followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `distinct` |
| 22 | `time` | [The current time](#the-current-time): `current_timestamp`, `current_date`, `current_time`, `date`, `time`, `datetime`, `unixepoch`, and `julianday` in every place that takes an expression, on two tables of its own whose defaults read the time. Also the forms that s4ql refuses, most of them followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `time` |
| 23 | `inserts` | [Inserts of several rows](#inserts-of-several-rows), with a list and without, with literals and parameters, with defaults that each row computes, and with RETURNING and both actions of ON CONFLICT, in and out of transactions. A row has a new key, that of an earlier row of its statement, or that of a row of the table. Its faults are those of a row after the first. Also the forms beside them that s4ql refuses. | `selects`, `changes`, `indexes`, `defaults`, `arguments`, `returning`, `upserts`, `rows` |
| 24 | `or` | [OR](#or) between conditions, in WHERE, ON, HAVING, and subqueries, on the tables of `joins`: selects of one table, groups, joins, updates, and deletes. Its sides hold every kind of condition, with NULL, nested ORs, and sides that fail on the rows where another is true. Also the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `ors` |
| 25 | `joins3` | [Joins of three tables or more](#joins-of-three-tables-or-more), up to five, of three tables of its own: inner and left in every order, each table found by a column of any earlier one, and conditions on any of the tables in each ON and in WHERE. The rest is as in `joins`: orders, limits, aggregates, groups, refusals followed by statements in a form that runs, and writes. | `selects`, `changes`, `arguments`, `chains` |
| 26 | `conditional` | [CASE and the functions that give one of their arguments](#case-and-its-functions), `coalesce`, `ifnull`, `nullif`, `iif`, and `if`, in every place that takes an expression, on two tables of its own and on a join of two others. Also fifteen refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `conditional` |
| 27 | `countdistinct` | [`count(distinct x)`](#countdistinct-x) of two tables of its own, over one of them and over their joins, whose columns hold few values, side by side and apart, with NULL and with zeros of both signs. Alone, beside other aggregates and others of its kind, in groups, in HAVING and ORDER BY, and in a scalar subquery of a select and of a write. Also the forms that s4ql refuses, each followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `countdistinct` |
| 28 | `cte` | [A CTE or a subquery in FROM](#a-cte-or-a-subquery-in-from), one to three of them in each other, of two tables of its own and now and then of their joins. A body is plain or has a LIMIT, an aggregate, GROUP BY, or DISTINCT, and so has the select around it. Also the forms that s4ql refuses, most of them followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `cte` |
| 29 | `valuesexprs` | [Expressions in VALUES](#expressions-in-values), of one row and of several, on two tables of its own with indexes and with defaults that are expressions: arithmetic, text, the current time, and `randomblob`, with parameters, NULL, and errors in every place, with RETURNING and both actions of ON CONFLICT, in and out of transactions. Also names that SQLite does not find, and the forms that s4ql refuses, most of them followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `valuesexprs` |
| 30 | `returningexprs` | [Expressions in RETURNING](#expressions-in-returning) of inserts of one row and of several, with and without ON CONFLICT, of updates, and of deletes, in and out of transactions: arithmetic, text, conditions, LIKE, whole numbers of a REAL column in a CASE and in a function, the time, and random bytes, beside columns and `*`. Some values fail for some rows, for all, or before the first. Also the forms that s4ql refuses, each followed by statements in a form that runs. | `selects`, `changes`, `arguments`, `returningexprs` |
| 31 | `like` | [LIKE](#like) and NOT LIKE, with ESCAPE and without, in WHERE, ON, HAVING, GROUP BY, the select list, and subqueries, on two tables of its own: selects of one table, groups, joins, updates, and deletes. The operands are columns of every type, literals, arguments, and computed texts. The texts differ in the case of ASCII and of other letters and hold wildcards, and an escape fails before and after a condition that guards it. Also the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `likes` |
| 32 | `insubquery` | [IN of a subquery](#in-of-a-subquery), IN and NOT IN, in WHERE, ON, and HAVING, alone and inside an OR, on the tables of `joins`: selects of one table, groups, joins, updates, and deletes. Its subqueries give no value, NULL alone, NULL beside values, and values that repeat, and some fail. Also the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `sets` |
| 33 | `keys` | [Primary keys of several columns](#keys-of-several-columns), of two and three columns in another order than those of the table, on two tables of its own beside one with a key of one column. Inserts, upserts, updates of the key, and deletes by it, and queries and joins by the whole key, a part of it, and a range after such a part. Also nine refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `keys` |
| 34 | `textfns` | [The functions and CAST](#the-functions-and-cast): `length`, `octet_length`, `upper`, `substr`, `substring`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `abs`, `round`, `unicode`, `char`, `typeof`, `cast` to four types, and `min` and `max` of several arguments, in every place that takes an expression, on a table with columns of every type and on a join of two others. Also seventeen refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `textfns` |
| 35 | `windows` | [Window functions](#window-functions), `count(*) over ()` and `row_number()`, of two tables of its own, over one of them and over their joins, whose columns hold few values, with NULL and with zeros of both signs. Windows with and without PARTITION BY, one or two in a statement, with ORDER BY and LIMIT, and the count also over groups. Windows in a CTE or a subquery in FROM and around one, such as the latest rows of each group. Also the forms that s4ql refuses, each followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `windows` |
| 36 | `addcolumn` | [ALTER TABLE ADD COLUMN](#added-columns) on two tables of its own, with rows, without, and emptied by the transaction, with every form of a default and with NOT NULL, beside inserts, upserts, updates, deletes, indexes, and queries of the columns that were added. Also the drop of a column, and the forms of ALTER TABLE that s4ql refuses. | `selects`, `changes`, `arguments`, `addcolumn` |
| 37 | `unique` | [Constraints of uniqueness and unique indexes](#uniqueness), one to three on each of two tables beside the primary key, which has one column or two. Inserts, upserts, and updates whose rows meet others on one of them, exchanges of unique values, unique indexes created over rows that break them, and queries by the unique columns. Also seven refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `uniques` |
| 39 | `correlated` | [Correlated subqueries](#correlated-subqueries), scalar, of EXISTS, and of IN, in WHERE, ON, the select list, and SET, alone and inside an OR, on the tables of `joins`: selects of one table, of a join, and of a body in FROM, updates, and deletes. Its subqueries find no row, one, and several, meet NULL on either side, and some fail. Also the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `correlated` |
| 40 | `union` | [UNION ALL and UNION](#compounds) between two to four selects of two tables of its own, with NULL and with rows that repeat within an arm and across arms. An arm is plain or has DISTINCT, GROUP BY, or an aggregate, and reads a table, a join, a body, or nothing. The compound is the statement, a CTE, or a subquery in FROM under a select of any form, with and without ORDER BY and LIMIT. Also errors of an arm behind the rows of another, the errors that SQLite gives for the columns and the ORDER BY, and the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `union` |
| 41 | `foreignkeys` | [Foreign keys](#foreign-keys) of three tables that reference each other, themselves, and now and then in a circle, by one column and by several, to the primary key and to other unique columns, with each action of ON DELETE. Inserts, upserts, updates, and deletes that break a key and that do not, chains of rows, and joins of a child and its parent. Also the parents that s4ql refuses, and ten refusals, each followed by a statement in a form that runs. | `foreignkeys` |
| 42 | `bodyjoins` | [A CTE or a subquery in FROM as a table of a join](#a-body-as-a-table-of-a-join): inner, cross, and left joins of two to four items, tables of its own and bodies of every form, on either side, with a CTE that several items read. The rows of one item have no match, one, or several, and a body has an error that the join may not need. Also the forms that s4ql refuses, each followed by a statement in a form that runs, and writes to the two tables. | `selects`, `changes`, `arguments`, `bodyjoins` |
| 43 | `uniqueorder` | [Orders that must tie no two rows](#orders-by-a-unique-set), on a table with unique constraints and unique indexes of columns that take NULL and of others, and on its joins: a LIMIT of a select, a subquery, a body, a DISTINCT, and an arm of a UNION, and `row_number()`. Each order holds a whole unique set, a part of one, the key, or neither. Also unique indexes that are dropped and made again, and the refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `uniqueorders` |
| 46 | `params` | [Numbered and named parameters](#parameters), by position and by name, on two tables of its own, in selects, joins, correlated subqueries, a CTE, compounds, groups, inserts, upserts, updates, deletes, RETURNING, and texts of several statements. A parameter stands in several places, numbers come in any order and with gaps, and terms are the same only because their parameter is one. Also wrong arguments, and the parameters that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `params` |
| 47 | `insertselect` | [Inserts of the rows of a select](#inserts-of-the-rows-of-a-select) between three tables of its own, often from the table that they write, with a list of columns and without, and with both actions of ON CONFLICT and RETURNING. The select reads a table, a join, a body, or nothing, and has groups, DISTINCT, a window function, or arms. Also errors of the select behind rows that it gave, and the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `insertselect` |
| 48 | `schema` | [Reads of `sqlite_master`](#reading-the-schema) in every form of a select that runs, beside statements that create, drop, index, and alter four tables, whose constraints are drawn anew for each creation. Also writes that choose their rows by the schema, names that are not there, and the forms that s4ql refuses, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `schema` |
| 49 | `json` | [JSON](#json): `->`, and `->>` with a CAST or a test for NULL, in every place that takes an expression, on two tables of documents of its own, over one of them and over their joins, and over documents that are a literal, a parameter, or a string within another document. Some sequences have good documents alone, and the others now and then one that s4ql refuses, or a value of another type. Also texts that are no JSON, and twenty-seven refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `json` |
| 50 | `crossed` | [Two features in one statement](#two-features-in-one-statement), on two tables of its own with columns of every type: a body, a join, DISTINCT, a window, groups, an aggregate, or a write, with an operator that fails, a LIKE, a subquery that may be correlated, an OR, and texts around a lowered length limit. | `selects`, `changes`, `arguments`, `crossed` |
| 51 | `forward` | [Order of the rows](#order-of-the-rows): aggregates, DISTINCT, UNION, `row_number()`, and LIMIT over a body, a compound, a join, and in a correlated subquery, up to three levels deep, on two tables of its own. Their reals add up to another sum in another order, or to an infinity, their integers overflow in some orders alone, and their products are 0.0 and -0.0. Also writes to the two tables. | `forward` |
| 53 | `inlookup` | [Lookups by IN of a list](#lookups-by-in-of-a-list), on the tables of `keys`: selects, joins, subqueries, updates, and deletes whose WHERE has an IN on a column of a key or of an index, with what the choice of the access depends on beside it. The lists have one value and many, twice, in any order, with NULL, and with values that no row has. Also updates that move a row to another value of the list, and errors of the rows that are read. | `selects`, `changes`, `arguments`, `lookups` |
| 55 | `fkupdate` | The tables and statements of `foreignkeys`, with ON UPDATE CASCADE on most keys, and updates that change a value which a key references: of one row and of many, into chains, circles, swaps, NULL, a value that is taken, and to the same value. Also the declarations of ON UPDATE that s4ql refuses, and the updates that it refuses for a cascade, each followed by a statement in a form that runs. | `keyupdates` |
| 56 | `alterrename` | [ALTER TABLE RENAME COLUMN and RENAME TO](#renames) on three tables of its own, whose columns have every role that a name can have, with the names of other tables, columns, and indexes, of keywords, and of another case. Exchanges of two names, a new table under the name of a renamed one, other changes of the schema, and writes and reads by the new and by the old names. | `alterrename` |
| 57 | `alterdrop` | [ALTER TABLE DROP COLUMN](#dropped-columns) on two tables of its own, of columns first, in the middle, and last, with foreign keys and without, and of columns that the key, a constraint, or an index holds. A dropped name is mostly added again, with any type and default. Beside them inserts, upserts, updates, deletes, indexes, aggregates, and queries of the columns that are left. | `alterdrop` |
| 58 | `ordered` | [Rows in an order, and errors after rows](#rows-in-an-order-and-errors-after-rows), on two tables of its own with columns of every type: writes of several rows with RETURNING under each form of a condition, selects and groups that fail at a later row, joins and correlated subqueries with REAL and BLOB, and five refusals, each followed by a statement in a form that runs. | `selects`, `changes`, `arguments`, `ordered` |
| 59 | `inserterrors` | [Errors of inserts](#errors-of-inserts) of one row and of several on two tables, with up to several errors in one text: rows of other numbers of values, a table, a column, a conflict target, or a name that is not there, in rows with a CAST and without. Also the forms of REPLACE, OR IGNORE, and OR FAIL that s4ql refuses, each followed by a statement in a form that runs. | `inserterrors` |
| 60 | `nested` | [Names in a subquery](#nested-names) that SQLite finds in one table, in several, in the statement around, or nowhere, in each clause of a subquery, also after a missing name in a test for NULL; scalar subqueries with GROUP BY and ORDER BY, also without FROM; a `case` in a list of IN in RETURNING; DISTINCT over two tables of one alias and of one expression in two spellings. Also nine refusals, each followed by a statement in a form that runs, where one statement does it. | `nested` |
| 62 | `snapshots` | [Every form of a schema at once](#snapshots), for the snapshots of a database: keys of several columns, constraints of uniqueness before and after the key, indexes whose order is not that of their names, constant and computed defaults, columns added to tables with rows, foreign keys on a column and after the columns, a table without rows, and one with many. Inserts, upserts, updates, deletes, drops, and queries of these. |
| 63 | `bodyanswers` | [Selects over a body whose columns fail](#a-body-whose-columns-fail) for some rows of a table of its own: beside window functions and without them, over the rows of the body and over groups of them, with ORDER BY, HAVING, and LIMIT. Also two aggregates of `randomblob` over the columns of a body, which s4ql refuses where SQLite computes them once. | `selects`, `changes`, `arguments`, `bodyanswers` |
| 65 | `unionorder` | [The order of a UNION beside a UNION ALL](#the-order-of-a-union-beside-a-union-all) and of a join with a UNION ALL, which shows in the zero of a DISTINCT, a group, a MIN, or a MAX, and in a sum of integers that overflows; and groups with a long text that a record has twice. On three tables of its own, with writes to one. | `unionorders` |
| 66 | `insertorder` | [The order of the rows of an insert and of a body](#the-order-of-the-rows-of-an-insert-and-of-a-body): inserts with ON CONFLICT of rows that can meet, and selects over a body whose order shows in the sign of a zero, in a sum, or in its overflow. On four tables of its own. | `insertorders` |
| 67 | `limittext` | [Limits that the text decides](#limits-that-the-text-decides): a LIMIT of a select, a join, a subquery, a body, and a DISTINCT, and `row_number()`, whose WHERE pins columns of a key or a unique set, or whose list shows what the ORDER BY and the pins decide. Each form that is refused, a change at one place, comes before the one that it was made from. | `selects`, `changes`, `arguments`, `limittexts` |
| 68 | `bodychains` | [Chains of bodies](#chains-of-bodies): selects over two to five CTEs and subqueries in FROM, each of which reads the one before it, and inserts of their rows, over data that shows the order: zeros of both signs, integers near the limits, and ties. Also upserts of a table whose keys cascade to one that the select reads. On five tables of its own. | `bodychains` |
| 69 | `orderedsums` | [The order of a sum of reals](#the-order-of-a-sum-of-reals): selects and inserts with a `sum`, an `avg`, or a `total` of reals, of integers, or of both, whose ORDER BY in the call settles the order of the rows, leaves some tied, or is missing. On three tables of its own, with writes to one. | `orderedsums` |
| 70 | `roworder` | [The rows of a select](#the-rows-of-a-select): selects of each form whose rows come in one order for each reason of s4ql's rule, and beside each the select that lacks a part of the reason; and selects in a random order |
| 71 | `access` | [The rules of access](#the-rules-of-access), on the tables of `keys`: selects of a `min` or a `max` that the end of a key can give, of an OR whose sides bound a key, and of columns that one index holds, and beside each the select that comes close to it. Also groups, joins, subqueries, DISTINCT, updates, and deletes by the same conditions. | `selects`, `changes`, `arguments`, `accesses` |

No profile has the slots 38, 44, 45, 52, 54, and 61, which are kept for branches to come, nor 64.

### The fields of a profile

| Field | What it does |
| --- | --- |
| `Weights` | The weight of each kind of statement. A statement is of a kind as often as the weight of the kind is of the sum. |
| `Aim` | The number of statements in four that `Sequence.aim` aims at the tables as the sequence left them. A create table then names a table that is not there, and every other statement names one that is. With 0, the sequence names its tables at random, and many statements meet no table. |
| `Faults` | The areas whose statements have their faults at the full odds. In every other area, `Sequence.fault` gives each fault a quarter as often. |
| `Columns` | The least number of columns of a table. With 2, each table has a column beside its key, for an index that does not hold the key first. |
| `Where` | The number of selects in four that have a WHERE. |
| `Indexes` | With 0, the sequence has no indexes. With 1, it has one or two names of indexes. One WHERE in two of a table with an index is then drawn for the index. With 2, it has two or three names, and three such WHERE in four. More of its indexes hold every column but the key. More of its WHERE pin every column of an index, and the key after them. |
| `Exists` | One create in `Exists` says IF NOT EXISTS, and one drop in `Exists` says IF EXISTS. |
| `Defaults` | With 0, no table has a DEFAULT. With 1, a third of the tables have none, and a third have one on every column. The last third have one on each column one time in two. With 2, every table has one of the last two forms. |
| `DefaultFirst` | With `Defaults`, one table in `DefaultFirst` of two columns or more has a default on its first column and none on its last, and one on each other column one time in two. So a column with a default comes before one without, where `*` of a RETURNING shows the order of the columns of the table. The other tables draw their defaults as `Defaults` says. |
| `DefaultExpressions` | With `Defaults`, one default in `DefaultExpressions` is an expression in parentheses, as `Sequence.defaultExpression` draws it for the type of its column, of literals alone: arithmetic, `\|\|`, `lower`, `hex`, `strftime`, and `randomblob`, also one that fails, gives NULL, or is longer than the length limit. An insert that leaves out its column computes it. |
| `MetDefaults` | With `DefaultExpressions`, one insert in `MetDefaults` of those with a list of columns leaves out the columns whose default is an expression, and gives a key that an insert gave before, as `Sequence.meetDefaults` draws it. An upsert of these sets such a column to its `excluded`. Half of the sequences then open with `draftSequence`. |
| `ValueFirst` | One comparison in `ValueFirst` has its value on the left. |
| `Parameters` | One value in `Parameters` is a plain `?`, which the tests [write as a number or a name](#other-parameters-in-every-profile) in three texts of four. |
| `Around` | One call in `Around[0]` of a statement with a parameter has arguments around those that s4ql supports. So has one call in `Around[1]` of a statement without a parameter. |
| `Others` | One text in `Others` is one of the texts of the list `Others`, in place of a statement. |
| `Mistyped` | One insert in `Mistyped` gives an integer of a column of INT or INTEGER as the real of the same value. |
| `Transactions` | This field is for the test that runs the sequence. One turn in `Transactions` outside a transaction begins one. |
| `Order` | The number of selects in four that have an ORDER BY, as `Sequence.orderColumns` draws it, before [`orders`](#an-order-for-every-select) adds to it. |
| `Limit` | One select in `Limit` has a LIMIT. A select whose ORDER BY is aimed at an index beside one of a range always has one. The area `order` is off if `Order` and `Limit` are both 0. Since 2026-11-30, `Sequence.keyed` ends the ORDER BY of a LIMIT with the primary key, where it lacks it, seven times in eight for a select and fifteen times in sixteen for a subquery and goqite's receive, in the direction that delivers an ORDER BY drawn from the key of an index (`Sequence.keyTurned`), so that s4ql runs it. The rest stays as drawn, but for the selects that [`orders`](#an-order-for-every-select) closes, and s4ql refuses it where its rows can tie. |
| `Keys` | One insert in `Keys` gives the key a value of its own statement (`keyOfStep`), which no other such insert gives. The insert then seldom meets a key that exists, so the tables hold more rows. With 1, every insert does. |
| `Shared` | One create index in `Shared`, of a table of which the sequence keeps an index, holds the first column of that index and then another column. So two indexes of a table begin alike, and one can deliver an order where the other narrows a range. |
| `Aimed` | One select in `Aimed`, of a table of which the sequence keeps an index, has a WHERE and an ORDER BY drawn together for the key of one of its indexes (`Sequence.aimedWhere`): goqite's receive, where two indexes begin alike, or a pin of a column at the start or in the middle of a key and an ORDER BY of the rest of it, one time in two with a range of the next column after a pin at the start. |
| `Ties` | One value in `Ties` of an insert, for a column that is not the key and gets no NULL, is one of two values of its type (`tieValue`). So rows tie on a column of an index and differ in the next, where the order of a key and that of an ORDER BY can part. |
| `Star` | If not 0, all but one in `Star` of the clauses of `Returning` are a `*`. Two changes in three by a value of the key are then by a range from it, where one in three is otherwise, and two deletes in five have no WHERE, where one in five has none otherwise. So more deletes show every column of several rows, whose order a check can judge. |
| `Returning` | One insert, update, or delete in `Returning` ends with a RETURNING, as `Sequence.returning` draws it: `*` one time in three, or all but one time in `Star` if that is not 0, and otherwise one to four columns of the shape of its table. One column in four after the first is an earlier one, which the clause then names twice. One in twelve is any name of a column of the sequence, which the table may not have, a fault of the area. The area `returning` is off with 0. |
| `ByKey` | One update in `ByKey` changes the row of a key, as goqite's receive by id does: its WHERE is the key alone, equal to a value that an insert gave it, and its SET has columns outside the key only. The table must have such a column, and the sequence a value of the key. |
| `KeyLeftOut` | One insert in `KeyLeftOut` with a list leaves out a key that has a default, so that the row gets the default as its key, as goqite's send does. Every other such insert leaves the key out one time in four, as in a profile with 0. |
| `NewKey` | One update in `NewKey` of those that `ByKey` leaves moves the row of a key to a new key: its WHERE is the key alone, equal to a value that an insert gave it, and its SET has the key first, with a value that no insert gives (`keyOfStep` of the statement's own number), and then as many columns as another update has. The sequence must have a value of the key. |
| `EveryRow` | One update in `EveryRow` of those that `ByKey` and `NewKey` leave changes every row of its table: it has no WHERE, and its SET has columns outside the key only, so that an update of a table of several rows gives them all. The table must have a column outside the key. |
| `Subquery` | One select, update, or delete in `Subquery` has scalar subqueries in its WHERE, as `Sequence.subqueries` draws them: one time in six two, and otherwise one. Each is the value of a comparison, and its select is the one that `Sequence.innerSelect` draws. The area `subquery` is off with 0. |
| `Receive` | With `Subquery`, one update in `Receive` of those with subqueries is goqite's receive, as `Sequence.receive` draws it: the key equal to a subquery of its own table, with an ORDER BY and LIMIT 1, and three times in four a pin of another column before it, as goqite's `queue = ?`. It always has a RETURNING: `Sequence.receive` sets `received`, which `Sequence.returning` reads. With `Ties`, three receives in four are of a ready queue: each pin is one of the two values of `Ties`, each bound is closed and holds both, and the ORDER BY is of two columns outside the key, the pinned one first if the update has a pin, so that messages tie where they share the second. The second is one time in two the next column of the aimed ORDER BY, which an index delivers, and otherwise another column, for which the engine may sort. Since 2026-11-30 its ORDER BY ends with the key fifteen times in sixteen, as `Limit` says, so that the messages that tie come in the order of their keys, and s4ql refuses the rest. |
| `SubqueryLimit` | With `Subquery`, one select in `SubqueryLimit` with subqueries and without a LIMIT gets one, as `Sequence.order` draws it: 1 one time in two, and otherwise from 2 to 4. So a select whose LIMIT lets rows through computes its subqueries. One select with subqueries in two also gets a first subquery that gives rows (`Sequence.giving`): the comparison is by =, the subquery gives the column that it is compared with, and its LIMIT 0 becomes 1. The subquery must be of the table of the statement and of a named column, and the table must have the column of the comparison. Three times in four, where it has a WHERE that `Sequence.innerSelect` did not aim, draw for an index, or draw with a fault, and the table is live and has a value that an insert gave its key, `Sequence.matching` then makes that WHERE the key equal to such a value, so that it finds one row, unless a write removed it, and does not fail for a second. Its value is NULL where the column of that row is NULL. |
| `Again` | With `Subquery`, one call in `Again` is the text of the last select, update, or delete with a subquery again, as a prepared statement runs it. Each argument is the same one time in two, and otherwise another value of its Go type, as `Sequence.Like` gives it. An argument of a LIMIT, of the select or of its subqueries, is otherwise an integer from 0 to 4, which s4ql takes (`Sequence.limits`). |
| `TableNames` | The least number of names of tables of the sequence, or 0 for one or two. With 2, a subquery reads another table than its statement as often as its own. |
| `Arithmetic` | One comparison in `Arithmetic` of the WHERE of a select, an update, a delete, and a subquery, and one assignment in `Arithmetic` of the SET of an update, has arithmetic, as `Sequence.arithmeticWhere` and `Sequence.arithmeticSet` draw it. One select in `2*Arithmetic` has in place of its WHERE one comparison that fails for some rows (`Sequence.failingWhere`), and one in `3*Arithmetic` of the others the key equal to a value without a column (`Sequence.keyWhere`). One call in `8*Arithmetic` is a text of `ArithmeticRefused`, which the statement pass refuses. The area `arithmetic` is off with 0. |
| `Several` | One call in `Several` is a text of several statements, as `Sequence.several` writes it. Each statement is one that the sequence writes, drawn with a number of a statement of its own, so each draws as a statement alone does. One time in twelve after the first, it is an earlier statement of the text again. In a profile with RETURNING, one text of three statements or more in four ends in a create table, an update of every row of the table, and an insert with RETURNING (`severalReturning`), so that the count of changes after the last statement differs from the count before it. Between the statements stand the separators of `severalSeparators`, and before and after them those of `severalLeads` and `severalEnds`. The call has `Statements`, the number of statements, and `Each`, whether each is one that s4ql supports; `Supported` is false. The area `several` is off with 0. |
| `TextFunctions` | One comparison in `TextFunctions` of the WHERE of a select, an update, a delete, and a subquery, and one assignment in `TextFunctions` of the SET of an update, has text of `\|\|`, `lower`, and `hex`, as `Sequence.textWhere` and `Sequence.textSet` draw it. One select in `3*TextFunctions` has in place of its WHERE its key equal to a text without a column, or between two such texts (`Sequence.textKeyWhere`), and one in `2*TextFunctions` of the others one comparison of a text at the edge of the length limit (`Sequence.textEdgeWhere`). One call in `8*TextFunctions` is a text of `TextRefused`, which the statement pass refuses. The area `textfunctions` is off with 0. |
| `TextAgain` | With `TextFunctions`, one call in `TextAgain` is the text of the last select, update, or delete with text again, as a prepared statement runs it. Each argument is the same one time in two, and otherwise another, as `Sequence.textLike` gives it: a text of more than 40 bytes or a blob of more than 20 is one byte shorter or longer, so that a text at the edge of the length limit crosses it, and any other argument is another value of its Go type. An argument of a LIMIT stays as it was. |
| `TextShapes` | One table in `TextShapes` has a key of type TEXT, and each other column of type TEXT one time in two. So text meets the key, the indexes, and a column beside it. |
| `Upserts` | One insert in `Upserts` is an upsert, as `Sequence.upsertKey` decides and `Sequence.conflict` writes it, with a key that an earlier insert gave five times in eight where the insert gives its key a value. |
| `Random` | One comparison in `Random` of the WHERE of a select, an update, and a delete, and one assignment in `Random` of the SET of an update, calls `randomblob`, as `Sequence.randomWhere` and `Sequence.randomSet` draw it: for a column of BLOB `randomblob` itself or `hex` of it beside `hex` of the column, for a column of TEXT `hex` of it or goqite's id, and for a column of a number, as a fault, `randomblob`. One call in `8*Random` is a text of `RandomRefused`, which the statement pass refuses. The area `random` is off with 0. |
| `Aggregates` | `Aggregates` selects in four are aggregate selects (`count(*)`, `count(x)`, `min(x)`, `max(x)`, `sum(x)`, `avg(x)`, expressions over aggregate results, repeated aggregates, and values beside aggregates), and scalar subqueries in `SELECT`, `UPDATE`, and `DELETE` include aggregate scalar subqueries, as `Sequence.aggregateResults`, `Sequence.aggregateWhere`, and `Sequence.aggregateSubquery` draw them, with every generated `WHERE` form (including `EXISTS`; `IN` and `NOT IN` are not generated yet) and aggregate-misuse faults. One call in `8*Aggregates` is a text of `AggregateRefused`, which the statement pass refuses. The area `aggregates` is off with 0. |
| `Joins` | With `true`, every call of the sequence comes from `joinSequence`, as [Joins](#joins) says, and the sequence draws from the area `joins` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 in the profile `joins` because the driver check runs a text again through `Sequence.Like`, which draws from `arguments`. |
| `Distinct` | With `true`, every call of the sequence comes from `distinctSequence`, as [DISTINCT](#distinct) says, and the sequence draws from the area `distinct` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the same reason as in `joins`. |
| `CountDistinct` | With `true`, every call of the sequence comes from `countDistinctSequence`, as [count(distinct x)](#countdistinct-x) says, and the sequence draws from the area `countdistinct` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the same reason as in `joins`. |
| `Windows` | With `true`, every call of the sequence comes from `windowSequence`, as [Window functions](#window-functions) says, and the sequence draws from the area `windows` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the same reason as in `joins`. |
| `Time` | With `true`, every call of the sequence comes from `timeSequence`, as [The current time](#the-current-time) says, and the sequence draws from the area `time` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `CTE` | With `true`, every call of the sequence comes from `cteSequence`, as [A CTE or a subquery in FROM](#a-cte-or-a-subquery-in-from) says, and the sequence draws from the area `cte` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Union` | With `true`, every call of the sequence comes from `unionSequence`, as [Compounds](#compounds) says, and the sequence draws from the area `union` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `ForeignKeys` | With `true`, every call of the sequence comes from `foreignSequence`, as [Foreign keys](#foreign-keys) says, and the sequence draws from the area `foreignkeys` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `BodyJoins` | With `true`, every call of the sequence comes from `bodyJoinSequence`, as [A body as a table of a join](#a-body-as-a-table-of-a-join) says, and the sequence draws from the area `bodyjoins` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Schema` | With `true`, every call of the sequence comes from `schemaSequence`, as [Reading the schema](#reading-the-schema) says, and the sequence draws from the area `schema` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `InsertErrors` | With `true`, every call of the sequence comes from `insertErrorSequence`, as [Errors of inserts](#errors-of-inserts) says, and the sequence draws from the area `inserterrors` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Snapshots` | With `true`, every call of the sequence comes from `snapshotSequence`, as [Snapshots](#snapshots) says, and the sequence draws from the area `snapshots` alone. As with `ForeignKeys`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Lookups` | With `true`, every call of the sequence comes from `keySequence.lookup`, as [Lookups by IN of a list](#lookups-by-in-of-a-list) says, and the sequence draws from the area `lookups` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `InsertSelects` | With `true`, every call of the sequence comes from `selectedSequence`, as [Inserts of the rows of a select](#inserts-of-the-rows-of-a-select) says, and the sequence draws from the area `insertselect` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Renames` | With `true`, every call of the sequence comes from `renameSequence`, as [Renames](#renames) says, and the sequence draws from the area `alterrename` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `KeyUpdates` | As `ForeignKeys`, with the cascades of an update, and with the area `keyupdates`. |
| `Forward` | With `true`, every call of the sequence comes from `forwardSequence`, as [Order of the rows](#order-of-the-rows) says, and the sequence draws from the area `forward` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Nested` | With `true`, every call of the sequence comes from `nestedSequence`, as [Nested names](#nested-names) says, and the sequence draws from the area `nested` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Crosses` | With `true`, every call of the sequence comes from `crossedSequence`, as [Two features in one statement](#two-features-in-one-statement) says, and the sequence draws from the area `crossed` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Orders` | With `true`, every call of the sequence comes from `orderedSequence`, as [Rows in an order, and errors after rows](#rows-in-an-order-and-errors-after-rows) says, and the sequence draws from the area `ordered` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Rows` | One insert in `Rows` has several rows, as [Inserts of several rows](#inserts-of-several-rows) says, and one call in `16*Rows` is a text of `InsertRefused`, which the statement pass refuses. The area `rows` is off with 0, as it is in every profile but `inserts`, `mixed` among them. |
| `Ors` | With `true`, every call of the sequence comes from `orSequence`, as [OR](#or) says, and the sequence draws from the area `ors` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `ReturningExprs` | With `true`, every call of the sequence comes from `returningSequence`, as [Expressions in RETURNING](#expressions-in-returning) says, and the sequence draws from the area `returningexprs` alone. As with `Joins`, the area is off without it and in `mixed`, and `Parameters` is 1. |
| `Chains` | The same as `Joins`, for [joins of three tables or more](#joins-of-three-tables-or-more), from the area `chains`. `Profile.OfJoins` reports whether a profile has either field, and `Profile.DrawsJoins` whether a sequence of it has joins that `JoinModel` judges. |
| `Conditional` | With `true`, every call of the sequence comes from `conditionalSequence`, and the sequence draws from the area `conditional` alone. The area is off without it, and it is off in `mixed`. |
| `KeyColumns` | With `true`, every call of the sequence comes from `keySequence`, and the sequence draws from the area `keys` alone. The area is off without it, and it is off in `mixed`. |
| `Sets` | With `true`, every call of the sequence comes from `setSequence`, as [IN of a subquery](#in-of-a-subquery) says, and the sequence draws from the area `sets` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `Correlated` | With `true`, every call of the sequence comes from `correlatedSequence`, as [Correlated subqueries](#correlated-subqueries) says, and the sequence draws from the area `correlated` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `Likes` | With `true`, every call of the sequence comes from `likeSequence`, as [LIKE](#like) says, and the sequence draws from the area `likes` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `TextFns` | With `true`, every call of the sequence comes from `textFnsSequence`, and the sequence draws from the area `textfns` alone. The area is off without it, and it is off in `mixed`. |
| `JSON` | With `true`, every call of the sequence comes from `jsonSequence`, as [JSON](#json) says, and the sequence draws from the area `json` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `UnionOrders` | With `true`, every call of the sequence comes from `orderSequence`, as [the order of a UNION beside a UNION ALL](#the-order-of-a-union-beside-a-union-all) says, and the sequence draws from the area `unionorders` alone. The area is off without it, and it is off in `mixed`. |
| `InsertOrders` | With `true`, every call of the sequence comes from `insertOrderSequence`, as [the order of the rows of an insert and of a body](#the-order-of-the-rows-of-an-insert-and-of-a-body) says, and the sequence draws from the area `insertorders` alone. The area is off without it, and it is off in `mixed`. |
| `BodyChains` | With `true`, every call of the sequence comes from `bodyChainSequence`, as [chains of bodies](#chains-of-bodies) says, and the sequence draws from the area `bodychains` alone. The area is off without it, and it is off in `mixed`. |
| `OrderedSums` | With `true`, every call of the sequence comes from `orderedSumSequence`, as [the order of a sum of reals](#the-order-of-a-sum-of-reals) says, and the sequence draws from the area `orderedsums` alone. The area is off without it, and it is off in `mixed`. |
| `RowOrders` | With `true`, every call of the sequence comes from `rowOrderSequence`, as [the rows of a select](#the-rows-of-a-select) says, and the sequence draws from the area `roworders` alone. The area is off without it, and it is off in `mixed`. No order is added to its selects, as [an order for every select](#an-order-for-every-select) does for those of the other profiles. |
| `BodyAnswers` | With `true`, every call of the sequence comes from `answerSequence`, as [a body whose columns fail](#a-body-whose-columns-fail) says, and the sequence draws from the area `bodyanswers` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |
| `AddColumns` | With `true`, every call of the sequence comes from `addSequence`, and the sequence draws from the area `addcolumn` alone. The area is off without it, and it is off in `mixed`. |
| `DropColumns` | With `true`, every call of the sequence comes from `dropSequence`, and the sequence draws from the area `alterdrop` alone. The area is off without it, and it is off in `mixed`. |
| `Uniques` | With `true`, every call of the sequence comes from `uniqueSequence`, and the sequence draws from the area `uniques` alone. The area is off without it, and it is off in `mixed`. |
| `UniqueOrders` | With `true`, every call of the sequence comes from `uniqueOrderSequence`, and the sequence draws from the area `uniqueorders` alone. The area is off without it, and it is off in `mixed`. |
| `LimitTexts` | With `true`, every call of the sequence comes from `limitTextSequence`, and the sequence draws from the area `limittexts` alone. The area is off without it, and it is off in `mixed`. |
| `Params` | With `true`, every call of the sequence comes from `paramSequence`, as [Parameters](#parameters) says, and the sequence draws from the area `params` alone. The area is off without it, and it is off in `mixed`. `Parameters` is 1 for the reason that `Joins` has. |

`Aim` and `Faults` are what make a focused profile work. Without them, many statements of a sequence meet a table that is not there, or fail for a fault. Focus alone then does not make a rare kind of outcome more frequent. To aim, the sequence keeps a model of its own statements: the tables that are live (`live`), the indexes that it keeps (`indexed`), and the values that it gave each column (`stored`). The model follows the statements as the sequence wrote them, whether SQLite takes them or not.

### Order-sensitive sums

One `aggregates` sequence in three opens with `sumSequence`. It creates `totals`, creates an index that reverses key order, and inserts six rows with one statement. Each of its first five calls has all three statements, as `opening` gives them, since any call can fail or be rolled back. With a statement in each call, `TestSimulation` found no table for much of a run: its callers start together, and take the first calls before the first of them is done. `if not exists` and `on conflict (k) do nothing` let each of them fill gaps after a rollback without changing existing rows. These calls run even with `Several` off. Before every fifth query, an update sets `g` to the 1 that it has, so that a later query of its transaction reads its own writes.

The shuffled queries give pending writes a chance to commit before four more queries read both orders again. The first computes a sum of `r` in key order, an average of it in the reverse, and the `min` and `max` of `r * 0.0`. The second computes both sums in the reverse of the key order, where the integer sum fits. The third computes the integer sum without an order, which overflows since some order does, so its overflow cannot hide the real result. The fourth computes averages of small integers, which have a fraction, where `avg(i)` is too large for one.

### Ties and subqueries of `selectlist`

Half of the sequences of a profile with the area `selectlist` and without `aggregates` open with `tieSequence`. It creates `ties` with six rows, whose columns `a` and `b` hold three values and two, and repeats the setup in one Exec, for a table that a rollback emptied. The shuffled statements after it are four sorts by an alias under which rows tie, and a select, an update, and a delete with two subqueries that fail in different ways. One gives more than one row. The other divides by zero in its WHERE: an EXISTS before it, or a value before or after it, which is the first in one of five. Three selects divide by zero at one row, unless they end before it: a sort by the alias of the division, the division in the list under a LIMIT that ends before that row or after it, and an EXISTS whose WHERE divides. Last come an update and a delete whose EXISTS finds a row of the table that they change, each after the setup. A table of the sequence itself rarely holds these.

### Grouped queries

Half of the `aggregates` sequences that start without `totals` open with `groupSequence`. It draws 10 to 14 rows for `batches` and shuffles them. Its first five calls each have the whole setup, and so has one between every 20 queries, so that most queries meet a full table after a rollback or a timeout. Six rows share a key drawn from integer, real, text, and blob values. Their inputs to `sum` and `avg` stay fixed. The index on `(j desc, g, v desc)` reads them in reverse primary key order, which avoids integer overflow and changes the low bit of the real sum.

Two to four more rows share the same `j` and have NULL in `g`, `h`, `s`, and `b`. Thus `group by j, g order by j desc` gives two groups that tie on `j`, one with several NULLs in the second key column. Another two to four rows have NULL in `j` and distinct values of `g`. They include text keys that differ only in case, with three rows or more a shorter text that is greater than a longer one, blobs that differ by a trailing zero byte, and two spellings of the same REAL value, such as `3.0` and `3e0`. A separate insert checks that s4ql refuses the integer literal `3` for a REAL column.

The seed chooses the grouping columns and their order, WHERE and HAVING conditions, ORDER BY terms and directions, and LIMIT. A WHERE can pin leading columns of the primary key or an index and bound the next column. Other draws use a filter that no key serves, such as `v > 0`, or look up a missing primary key. The generator also targets ties on each index and under a cache sort.

The generator pairs an overflowing `sum(i)` with a query whose `having g is null` excludes the group before the sum. It draws comparisons such as `g > 2` and `s not in ('a', 'z')` alone or on either side of an aggregate condition. Other queries select just the key, order by its alias, combine it with an aggregate, or use a grouped scalar in a read or write. Four take a `min` over NULLs and a `max` of the texts and the blobs, in groups and over all rows. Two group by the blobs alone, with aggregates that never fail, since the blobs that differ by a zero show only as neighbours. Most of the queries with every aggregate add 0.0 to the `min` and the `max` of `v * 0.0`: a group with 0.0 and -0.0 refuses them otherwise, and the whole query with them.

After the shuffle, `groupSequence` appends three checks in a fixed order.

- With all rows present, `group by g having count(*) >= 5 order by g limit 1` skips the NULL group and returns the group of six. Counting the rejected group toward the limit gives no row.
- In the scalar `select sum(i) from batches group by g`, the sum overflows in the second group, or the first with `where g is not null`.
- Each insert into `detail` adds a new largest key. A grouped scalar in a `select` or `delete` reads that key with `order by d desc limit 1`. After the third and fourth inserts, a separate `delete` also tests the error at the second group without a limit.

After the column queries come those of `namedGroups` and of `spoolSequence`. The first two of `spoolSequence` group by `k` or `k + 1`, one row per group. Each draws its score from `min(k)`, `max(k)`, and `sum(k)`. The first orders scores ascending and keys descending. The second reverses both directions. The groups arrive in the order of their key, so in both queries the worst score arrives first. After the first two or three groups fill the limit, every later group displaces a winner, but for the first term below. Two draws in three put `count(*)` or `count(g)` before the score. Every group ties in `count(*)`, and `count(g)` has the two values 0 and 1, so the score, as a later term, has to displace the winner among groups that tie. The key cannot do that: among groups that tie on every other term, the first to arrive is also the best.

The remaining queries group by arithmetic, comparisons, NULL tests, IN lists, concatenation, and calls to `lower`, `hex`, and `strftime`, alone or beside another term. They order by keys, aggregates, aliases, and expressions such as `sum(k) + (g + 1)`. The format `s || '%%'` gives the text of the row followed by one percent sign whatever the time of the statement. The last three calls use a grouped scalar with HAVING, an aggregate sort, and LIMIT 1 in a SELECT, UPDATE, and DELETE.

`namedGroups` in `names.go` adds queries whose GROUP BY and ORDER BY use the alias or the position of a result column, with aliases that are columns of the table too, positions outside the list, also in GROUP BY and ORDER BY at once, and aggregates in GROUP BY. Two of them sort by columns that no index has first, so that a name read wrongly shows in the order of the rows, and not in the access. They have `Call.Names` set, as the [joins](#joins) of names do. Six more come from `spelledBatches`, of the next section.

`PlanGroups` uses the keys present at the time of the call. For column groups ordered only by columns or left unordered, `GroupPlan.Groups` asks SQLite for one group at a time in [the order of the scan](../../../../docs/roadmap.md#order-of-rows-and-expressions), in which the terms that ORDER BY leaves out ascend. It distinguishes NULL from false in HAVING and uses a separate rank on `lower(s)` to detect two returned text groups that differ only in case.

For a computed grouping term or an aggregate in ORDER BY, `GroupPlan.spool` expects literal arguments. It checks for division by zero in grouping terms in forward access order, and knows no error in the argument of an aggregate, so the sequences sort no groups by an aggregate whose argument can fail (`orders.spoolsUnmodelled`). It then gives SQLite the original select list over an ordered subquery with `limit -1` to prevent flattening. It appends omitted grouping terms to ORDER BY, ascending. A unary plus keeps each added term from matching a result column, which could change the sign of a zero.

A rollback can change the inputs. `GroupKinds` counts a WHERE that excludes an input and a HAVING that removes a group while keeping another. For aggregate HAVING the probe keeps the grouping predicates, compares the number of groups before and after the aggregate predicates, and checks for NULL in the rejected groups. The checks require a rejection on computed groups, on ranked column groups, and before an aggregate sort whose LIMIT cuts the result. Separate queries check both signs of zero, a sum that changes with input order, and overflow that HAVING prevents.

SQLite's `dense_rank()` ranks each ORDER BY term separately. Only the first unequal term decides a pair of groups. A returned group can beat a group outside the limit. `GroupScalarKinds` counts scalar outcomes and `RankedScalarKind` requires the scalar's aggregate sort to decide between groups under the limit. For LIMIT 0, `GroupLimitZero` checks for a skipped division by zero in a grouping key under an aggregate sort or in constant HAVING. `GroupRefusal` counts refusals of a position, `randomblob`, a constant, a bare column, or an alias.

All four checks require `later group enters top N`. With one grouping term, its dense rank gives the group's arrival number, counting from the other end for a descending key. From these numbers `GroupResult.displacements` replays the top N. The kind counts a returned group that displaced another, for `limit N` with N above one. `later term displaces a group`, which all four checks also require, counts one that tied with the displaced group on the first term, for any N.

### One column in several writings

SQLite takes `t.n` and `n` for one term of GROUP BY. `spelledGroups` in `spelled.go` draws grouped selects that write a column with its table and without, in the select list, GROUP BY, HAVING, ORDER BY, and aggregates, alone, inside an expression, by an alias, and by a position. It serves four profiles:

- **`aggregates`** has six in each opening of `batches` (`spelledBatches`), with and without an alias of the table.
- **`selectlist`** has one call in 16, over the columns of its tables, whose names have capitals and quotes (`Sequence.spelledSelect`). It draws them from a stream of its own.
- **`joins` and `joins3`** group by `p`, which `posts` alone has, and by `g`, which both tables have and which therefore needs its table (`spelledJoin`). One in 16 leaves the table of `g` out, which is SQLite's error. One in twelve has an alias `p` of an aggregate beside `group by p`, which is the column. One in twelve groups by the `g` of one table and selects that of the other, which stays a refusal, followed by the statement that groups by both.

One term in 16 stands twice in GROUP BY, which s4ql refuses and SQLite takes. `NameKinds` says in which clauses a statement writes a grouping term in another way than GROUP BY does.

### Joins

A sequence of `joins` does not go through the `Generator`. `joinSequence` in `joins.go` writes each call as text. `newJoinSequence` draws the tables once, and `joinSequence.next` draws each call.

- **Tables.** `authors (k, g, h, s, t)` and `posts (k, p, g, h, s, t)`. `k` is the primary key, `h` takes no NULL, `s` and `t` are text, and the rest are integers. A post belongs to an author by `p`, and both tables have `g`, so a row of one table has no match, one, or several in the other.
- **Rows.** The setup inserts 4 to 6 authors and 7 to 10 posts. The first author has NULL in `g`. The first post has NULL in `p` and in `g`, and the second has a `p` that no author of the setup has. `h` is 1 to 4, or one time in twelve 0, which `6 / h` divides by, or one time in twelve a value that `h + 2` and `h * 3` overflow. One post, and one author in one sequence of two, has a `t` of 640 bytes. Two of them are longer than `LengthLimit`, so a joined row reaches the spool's check of the length and the statement's budget.
- **Indexes.** `posts_g` and `posts_p` in one of several forms each, with a second column or a descending one; `posts_s` in one sequence of two; and `authors_g` in two of three. `Sequence.IndexNames` gives them, for the paths that a test forces.
- **Setup again.** The sequence opens with the statements of the setup, one call each (`Sequence.OpeningLen`). Each says `if not exists` or `on conflict (k) do nothing`, and one call in 24 runs all of them again in one text, since a transaction can roll back any part of the setup.
- **Writes.** Four calls in 24 insert a row, update `g`, `h`, or `p`, or delete a row, by a key from 1 to 12.
- **Joins.** Every other call is a join (`joinDraw`). Five in nine say `left join`, and the rest `join`, `inner join`, or `cross join`. Half read `authors` and then `posts`, and the rest `posts` and then `authors`, or one table with itself. A join of a table with itself has the aliases `x` and `y`, and two in three of the others have them. Every column has its table or alias before it, but in the joins of the next item.
  - `joinDraw.lookup` draws the condition that the key or an index of the right table serves: equal to a column of the left row, to a `?`, to a constant, or to a scalar subquery; `is null`; two columns of an index; or a pin and a bound, from the left row or a constant.
  - `joinDraw.condition` draws none to two more conditions for ON and none to two for WHERE: on the left table, on the right table, on both, between values (`1 = 0`, `null = 1`, `? = ?`, a scalar subquery, `exists`), with a constant that can fail (`6 / ?`), with a scalar subquery that often finds two rows, and with arithmetic, `hex`, and `lower`, some of which fail. A condition of ON in a left join can name the left table alone. A condition of WHERE on the right table can keep the row of NULLs (`is null`) or reject it. One inner join in five has its lookup in WHERE. One join in seven has a guard in one clause and a condition that fails without it in the other, so that the order of ON and WHERE decides the error.
  - `joinDraw.output` draws the rest. One join in twelve computes aggregates alone. Two in twelve group by one or two terms, one time in three with HAVING, and three times in four with an ORDER BY: of the terms, some with a LIMIT, of `count(*)`, or of the alias `n`. The others have a select list of columns, stars, and expressions that can fail, and most of them an ORDER BY: one that the loops deliver, one that is sorted, or one of an alias, with a LIMIT one time in three where it names both keys.
- **Names.** One join in three is drawn for its names (`joinDraw.named` in `names.go`), and its `Call.Names` is set, so that the tests count what `NameKinds` and `NameErrorKind` say of it. One in five of these is a select of `posts` alone with a `*` and an alias beside it. Where the alias comes after the `*`, one in two orders by it first, since a column of the `*` can have its name. In the others `joinDraw.positions` writes terms of GROUP BY and ORDER BY by the position or the alias of a result column, some of whose aliases are columns too, and one time in two `p`, which `posts` alone has, has no table before it. In one of four, `joinDraw.misname` puts names that both tables have, or none, and positions outside the list into one to three clauses, so that SQLite's error says which clause it reads first. One call in twelve is a [group whose clauses write one column in several ways](#one-column-in-several-writings), in the profile `joins3` too.
- **Two directions.** One join in ten is of `posts` with itself and reads the outer rows in the order of the key and the inner ones in the other, by an index, two in three of them with a LIMIT that ends the join within the rows of the inner table (`joinDraw.turned`).
- **Refusals.** One join in seven of the others becomes one that s4ql refuses (`joinDraw.refused`). The call has `Refusal`, a name for the reason, and `Form`, the name of the form in [`stmt.Refusals`](../refusals.go) that the message must give. The sequence puts a statement that says the same in a form that runs in its queue, as the next call, with the reason in `Follows`. `Call.JudgeRefusal` requires the form in the message, and that the engine does not refuse the call that follows.

  | `Refusal` | The join | The calls that follow |
  | --- | --- | --- |
  | `create an index` | `b.h = a.k`, which no key of `b` serves | A create index on `b (h)`, the same join, and a drop index. The create index can fail, so this join alone may still be refused. |
  | `write the tables in the other order` | The same, as an inner join | The join with its tables swapped |
  | `swap the tables and write LEFT JOIN` | `right join` | The left join of the swapped tables |
  | `FULL join` | `full join` or `full outer join` | None |
  | `move the equality into ON, or write JOIN` | A left join whose WHERE alone has the equality on `b.k` | The left join with the equality in ON, and the inner join |
  | `pin the first column of a key` | A bound on `b.k` without a pin | The join with `b.k = a.g` before the bound |
  | `compare the key with a column alone` | `b.k = a.k + 1` | `b.k = a.h` |
  | `order by both keys` | `limit 3` with no ORDER BY, or with one key | `order by a.k, b.k limit 3` |

To add a shape of join, draw it in `joinDraw` from the stream that `next` is given. Only the digests of `joins`, `or`, and `like` change, since `orDraw` and `likeDraw` each hold a `joinDraw`. The model below must hold the shape: `PlanJoin` gives an error for a statement that it does not model, and each check fails on that error. To add a refusal, add a case to `joinDraw.refused` with its `Refusal`, its `Form`, and the call that follows.

### Joins of three tables or more

A sequence of `joins3` is a `joinSequence` too, with `chained` set. `chains.go` has what differs from [Joins](#joins): `newChainSequence` draws the tables, and `chainDraw` draws each join.

- **Tables.** `authors` and `posts` as above, and `notes (k, p, g, h, s, t)` with 6 to 9 rows, whose `p` is the key of a post. The first note has NULL in `p`, and one note has a `t` of 640 bytes. `notes_p` and `notes_g` are indexes in one of several forms each. One write in three is to `notes`.
- **Joins.** Five statements in twelve are one of the three forms of the next item. Of the others, seven in ten have three tables, two have four, and one has five. The first three tables come in one of seven orders, three of which have a table twice, and those after them are any. Half of the joins say `left join`. The aliases are `x`, `y`, `z`, `w`, and `v`. One statement in three has none, unless it has a table twice.
  - `chainDraw.compose` finds each table by a condition of `joinDraw.lookup` with an earlier table, mostly the one right before it, and sometimes by a column of each of two tables. Each ON has none or one more condition: on its table, on an earlier one, or on both, on earlier tables alone, or on three tables. One inner join in ten has its lookup in WHERE. WHERE has none to two conditions.
  - One statement in five has two conditions on one table, in two places drawn from the ONs and WHERE. One of them can guard an error of the other, so the order of evaluation decides the error.
  - One statement in four is drawn for its names (`chainDraw.named` in `names.go`), as in [Joins](#joins). It writes `p` without its table where only one table of the join has it. A wrong name can stand in two ONs, since the order of the ONs decides which one comes first.
  - `chainDraw.output` draws the select list and what follows WHERE, as `joinDraw.output` does. ORDER BY names the first keys, every key in the order of the tables or in another, or other columns. A LIMIT comes only with every key.
- **Three forms that the draws above rarely give,** each of `authors`, `posts`, and `notes`:
  - `chainDraw.delivered` finds several rows in each table after the first by an index, and orders by the three keys, mostly with two directions among the inner ones, so that the loops can give the order.
  - `chainDraw.guarded` has in the last ON a condition on an earlier table that fails for some of its rows, which a condition of the ON before it leaves out.
  - `chainDraw.untold` orders by the column that a left join looks up alone, under a LIMIT, and a WHERE ties the first key to the row that it finds. s4ql refuses it unless the sequence adds more terms.
- **Refusals.** One of the other joins in five becomes one that s4ql refuses (`chainDraw.refused`), as in [Joins](#joins). Before the fault goes in, the first table finds every other one by its primary key, so that the tables after it can change places. The names of these refusals start with `chain: `.

  | `Refusal` | The join | The calls that follow |
  | --- | --- | --- |
  | `create an index` | The last table is found by its `h`, which no key serves | A create index, the same join, and a drop index |
  | `write the first two tables in the other order` | The second table is found by its `h` from the key of the first | The join with the two swapped |
  | `move the condition into WHERE` | An inner ON has a condition on the third table beside its lookup | The join with the condition in WHERE |
  | `join the later table of an inner ON first` | An inner ON has only a lookup by the third table | The join with the third table before the second |
  | `join the later table first` | A left ON has a condition on the third table | The same |
  | `move the equality of WHERE into ON, or write JOIN` | A left join whose lookup is in WHERE | The left join with the equality in its ON, and the inner join |
  | `move the equality of a later ON into its own, or write JOIN` | A left join whose lookup is in the ON of the inner join after it | The same two |
  | `pin the first column of a key` | A bound on the key of the last table without a pin | The join with a pin before the bound |
  | `compare the key with a column alone` | The key of the last table equals a sum of two earlier columns | The join with a column in place of the sum |
  | `join the first tables alone` | Nine tables | The join of the first eight |
  | `write the tables without parentheses` | The second and the third table in parentheses | The join without them |
  | `RIGHT join` | `right join` as the last join | None |
  | `order by every key` | `limit 3` with no ORDER BY, or with one that leaves out a key | The join with every key in ORDER BY |

To add a shape or a refusal, follow the steps of [Joins](#joins) in `chainDraw`. Only the digest of `joins3` changes, unless the change is in `joinDraw`, which both profiles draw from.

### The model of joins

`JoinModel` in `joinmodel.go` is the oracle of the joins. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` all judge a join through it, by [the rules of order](../../../../docs/roadmap.md#order-of-rows-and-expressions). It excuses nothing: it writes each join again so that SQLite runs the loops of the engine, and then compares everything. It holds any number of tables: `JoinModel.loops` has one `joinLoop` for each table after the first.

- **`PlanJoin` computes first what the engine computes before any row,** each through a `JoinQuery` on SQLite: the constants of WHERE and then of ON, the subqueries in the order of the text, and the outcome of each condition between values. An error among them is `JoinModel.Failed`, the error of the statement. An `exists` that finds nothing becomes a false constant. A condition between values that is not true, outside the ON of a left join, sets `Empty`: the statement reads no row. One with a scalar subquery counts at its place in the text, and so does every one in the ON of a left join. SQLite would test such a condition before the loops, so the model writes it as `(a.k is null or c)`, with the key of the outer table, which is never NULL.
- **Names and positions are resolved before.** `Named` gives a select with each alias and position of its GROUP BY and ORDER BY written as the column or the expression that it stands for. It reads the columns of the tables, and does not use what the pass and the engine resolved. The models, the rules of a select of one table, and the driver check all read the select that it gives.
- **It then chooses the accesses.** `JoinModel.lookup` gives each `joinLoop` its `access` from the conditions that can serve the lookup, and `JoinModel.access` gives `Outer` by `ChosenAccess` from the conditions on the outer table alone. `Order` says whether the loops deliver the ORDER BY or a sort does. `Refusal` gives the message for an ON that names a later table, for a join without a lookup, with the first table that lacks it, and for a LIMIT whose rows can tie, by [`InOrder`](#an-order-for-every-select).
- **`JoinModel.nest` writes the loops for SQLite through `NestedLoops`,** which the hand-written tests of `internal/engine/join_test.go` use too. Each table is a subquery in the order of its access and its direction, with `limit -1`, which keeps the order. The tables are joined by `left join`. The conditions of the lookup come first in ON, because the engine never sees a pair that fails them. Each condition of WHERE is under `coalesce(c, 0)`, which hides from SQLite that NULL fails it, so that SQLite keeps the left join and tests ON first. An inner join is the same left join without its rows of NULLs, with WHERE before ON, and the ON of each inner join in the order of the text: SQLite ends an inner join at the first outer row where the inner table is empty, and the engine tests the conditions on the outer table for every row of it.
- **`JoinModel.expression` raises the engine's errors.** Where s4ql fails and SQLite does not, for a division by zero and an integer overflow, the operator is a `case` that calls `json_extract('{}', …)` with the error as its path, with the operator and its offset in the text. SQLite raises it only when that branch runs. So an error of another operator of the statement is a difference. It writes each operand of an integer operator three or four times, so `PlanJoin` refuses an expression of more than `maxLeaves` values. `PlanJoin` also refuses a subquery that groups, computes, or gives another type than integer, text, or NULL. `FuzzSQL` then compares the statement with SQLite directly, and the profile draws none of them.
- **`JoinModel.Query` adds the rest:** the select list, GROUP BY and HAVING, the ORDER BY of a sort followed by the order of the loops, in which rows that tie stay, and the LIMIT.
- **`JoinModel.Judge` compares an outcome of the engine with SQLite's.** The loops run forward, but where they deliver the ORDER BY backward. It compares the refusal by the rules, which must come before any row, the error, the rows in their order, and the rows before an error. It names a difference by the kind of the join, its order, and what differs, such as `left join in sorted order without some rows`, or by `chain of joins` in place of the kind for three tables or more, and the symptoms of the planted bugs are these names. `JoinModel.judgeEvent` then compares the event: `statement.access`, `statement.index`, `statement.order`, `statement.join.kind`, `statement.join.access`, `statement.join.index`, `statement.order.unique`, and, for a statement that read all its rows, `statement.join.unmatched`, `statement.spool_rows`, and, for three tables or more, `statement.join.table_lookups`, which a join of two tables must not have. It does not compare `statement.join.table`, `statement.join.lookups`, and `statement.spool_bytes`, and no rows of the spools of a grouped join.
- **A forced path is given as `forced`.** `Access{Full: true}` is a scan of the whole outer table, where an `exists` that finds nothing counts at its place in the text. `Access{Index: name}` is a scan by that index, of the range that the conditions fit, and of no row beside a NULL pin.

`judgeJoin` in `internal/engine/join_test.go` calls the model for the three tests of the engine. It also runs the text itself on SQLite and compares the rows in their order, so that the model cannot drift from the text, and calls `Call.JudgeRefusal`. The driver check calls the model in `pair.joinOutcome`, without a forced path, and reads up to the first row for a `QueryRow` (`JoinOutcome.First`).

To change a rule, change the model and add a case to `joinmodel_test.go`. `JoinModel.kinds` counts what a join of two tables reached, and `JoinModel.chainKinds` what one of more reached, by asking SQLite about the loops: a kind for a new shape goes there, and then into a file of kinds of each test, with its floor.

### DISTINCT

A sequence of `distinct` does not go through the `Generator` either. `distinctSequence` in `distincts.go` writes each call as text, and `newDistinctSequence` draws the tables once.

- **Tables.** `items (k, g, h, s)` and `owners (k, g, s)`. `k` is the primary key, `h` takes no NULL, `s` is text, and the rest are integers.
- **Rows.** The setup inserts 9 to 14 items and 3 to 5 owners. Each column but the key holds a few values and, but for `h`, NULL, so most lists repeat a row. The first two items are equal but for the key, and the third has NULL in `s`. `h` is -1 to 2, and one time in 24 the largest integer: `h * 0.0` gives zeros of both signs, `6 / h` divides by zero, and `h + 2` overflows.
- **Indexes.** `items_g` in one of five forms, with a second column or a descending one; `items_h` in two sequences of three; `items_s` in one of three; and `owners_g` in one of two.
- **Setup again.** As for [joins](#joins), the sequence opens with the setup, one call each, and one call in 24 runs all of it again.
- **Writes.** Three calls in 24. One in six of them finds its rows by a scalar subquery with DISTINCT.
- **Refusals.** Two calls in 24 are statements that s4ql refuses (`distinctSequence.refused`), with `Refusal` and `Form`, and a statement in a form that runs comes next, with `Follows`.
- **Statements.** Every other call is a `select distinct` (`distinctDraw`), one in four of them over a join of the two tables, inner or left.
  - `distinctDraw.results` draws the list: a star, a value alone, the columns that begin an index in any order, which the key then holds side by side, or one to three columns and expressions. The columns of an index sometimes have the key and an expression that can fail beside them, so that rows come before an error.
  - `distinctDraw.condition` draws none to two conditions, among them `exists` of a DISTINCT, and scalar subqueries that have one row by their DISTINCT alone.
  - `distinctDraw.order` draws the ORDER BY of terms of the list: none, some of them, or all of them in any order and direction, and a LIMIT three times in five where the order is total.

| `Refusal` | The statement | The call that follows |
| --- | --- | --- |
| `add the term to the list` | ORDER BY a column outside the list | The same with the column in the list |
| `group and order by min` | The same | GROUP BY the list, ORDER BY `min` of the column |
| `order by the whole list` | `limit 2` with no ORDER BY | ORDER BY both columns of the list |
| `add the rest to the order` | A LIMIT under an ORDER BY without the expression of the list | The same with the expression in ORDER BY |
| `add the key to the order` | `*` with a LIMIT under an ORDER BY without the key | The same with `k` in ORDER BY |
| `leave out DISTINCT beside GROUP BY` | DISTINCT with GROUP BY of the listed column | The same without DISTINCT |
| `leave out DISTINCT beside an aggregate` | `select distinct count(*)` | `select count(*)` |
| `leave out DISTINCT beside randomblob` | `randomblob` in the list | None |

Another draw of `distinctSequence.refused` gives `select count(distinct x)`, which runs, and then the `select distinct x` of the values that it counts.

To add a shape, draw it in `distinctDraw`, and make the model below hold it: in this profile, each check fails on a statement that `PlanDistinct` does not model.

### The model of DISTINCT

`DistinctModel` in `distinctmodel.go` is the oracle of DISTINCT, for the same four checks as the [model of joins](#the-model-of-joins). It shares nothing with the DISTINCT of SQLite or of the engine: SQLite gives the rows that the statement visits, and Go drops the duplicates.

- **`PlanDistinct` takes DISTINCT, ORDER BY, and LIMIT away,** and gives the rest to a `JoinModel`, which computes the values and the subqueries first, raises the errors of the engine, and runs the loops of a join. A statement over one table is a model of one table.
- **`DistinctModel.refuse` gives the refusal of a LIMIT** by [`InOrder`](#an-order-for-every-select), and `DistinctModel.result` that of an ORDER BY outside the list, each with its offset.
- **`DistinctModel.choose` chooses the access to one table** by the [rules of access](../../../engine/README.md#the-rules), where a key delivers the order only if it also holds equal rows side by side (`DistinctModel.delivers`).
- **`DistinctModel.Outcome` gives the result.** It reads the visited rows in the order of the access, keeps the first of each group by `compareDistinct`, and stops at the LIMIT where the key delivers the order. Otherwise it sorts by the ORDER BY and then by the rest of the list, ascending, and an error of any row comes alone.
- **`DistinctModel.Judge` compares the refusal, the error, the rows in their order, and the rows before an error.** It names a difference as `DISTINCT over a left join in sorted order without some rows`, and the symptoms of the planted bugs are these names. `another row of a group` is a zero of the other sign. `DistinctModel.judgeEvent` then compares `statement.order`, `statement.distinct.rows`, `statement.order.unique`, the access and the index of a statement over one table, and `statement.spool_rows` where every row was read, at most as many as the LIMIT.

`judgeDistinct` in `internal/engine/distinct_test.go` calls the model for the three tests of the engine, and also compares the rows with those that SQLite gives for the text, in their order. The driver check calls it in `pair.joinOutcome`. A DISTINCT outside the profile, of `selectlist` or of `FuzzSQL`, goes to `pair.checkDistinct` in the tests of the engine: the model judges it if it holds it, and otherwise its rows are compared with SQLite's in their order.

To change a rule, change the model and add a case to `distinctmodel_test.go`. `DistinctModel.kinds` counts what a statement reached.

### count(distinct x)

A sequence of `countdistinct` does not go through the `Generator` either. `countDistinctSequence` in `countdistincts.go` writes each call as text, and `newCountDistinctSequence` draws the tables once.

- **Tables.** `sales (k, g, h, s)` has 12 to 19 rows and `shops (k, g, s)` three to five. `g` and `s` have few values and NULL, so a group repeats values, side by side and apart. `h` has numbers of both signs, so `h * 0.0` gives both zeros, and sometimes the largest integer, so `h + 1` overflows. `sales_g` is always there, and other indexes sometimes.
- **Writes.** Three calls in 24. One in six of them finds its rows by a scalar subquery with a `count(distinct x)`.
- **Refusals.** One call in 24 is a statement that s4ql refuses (`countDistinctSequence.refused`), with `Refusal` and `Form`, and a statement in a form that runs comes next, with `Follows`.
- **Statements.** Every other call is a select with a `count(distinct x)` (`countDistinctDraw`), one in four of them over a join and three in five with GROUP BY. The `count(distinct x)` is in the list, in HAVING, or in ORDER BY, also without GROUP BY, and sometimes an operand, such as a divisor that is zero for a group with one value.

| Reason of a refusal | Statement | The statement that follows |
| --- | --- | --- |
| `add the values` | `sum(distinct x)` | `select distinct x` |
| `average the values of a group` | `avg(distinct x)` with GROUP BY | `select distinct` of the grouping term and `x` |
| `add the values of total` | `total(distinct x)` | `select distinct x` |
| `join the values` | `group_concat(distinct x)` with GROUP BY | `select distinct` of the grouping term and `x` |
| `leave out DISTINCT in min and max` | `min(distinct x)` or `max(distinct x)`, beside a `count(distinct x)` | The same without DISTINCT in the first |
| `leave out DISTINCT before a count` | `select distinct count(distinct x)` | `select count(distinct x)` |
| `leave out DISTINCT before a count of groups` | The same with GROUP BY of a listed column | The same without the first DISTINCT |

To add a shape, draw it in `countDistinctDraw`, and make the model below hold it: in this profile, each check fails on a statement that `PlanCountDistinct` does not model.

### The model of count(distinct x)

`CountDistinctModel` in `countdistinctmodel.go` is the oracle of `count(distinct x)`, for the same four checks. SQLite gives the rows that the statement visits, in the order in which s4ql visits them, and Go computes the rest: the groups, every aggregate, HAVING, the select list, and the order.

- **`PlanCountDistinct` keeps the tables and the WHERE** in a `JoinModel`, as the model of DISTINCT does. It has the subqueries compute their values first.
- **`CountDistinctModel.outcome` gives the result.** It computes the arguments of a group row by row, in the order of the aggregates, and counts the values that differ. An error ends the result where s4ql gives it: after the groups before it where the groups stream, and before every row where a spool sorts them.
- **`CountDistinctModel.Judge` compares the refusal, the error, the rows in their order, and the rows before an error.** It names a difference as `count(distinct x) over groups of a table with a higher count`. The symptoms of the planted bugs are these names.
- **`CountDistinctModel.judgeEvent` compares the event:** the access, the order, and `statement.spool_rows`, which has the most values held at once (`CountDistinctModel.held`), the rows sorted by their groups, and the groups that were sorted.

To change a rule, change the model and add a case to `countdistinctmodel_test.go`. `CountDistinctModel.kinds` counts what a statement reached.

### Window functions

A sequence of `windows` does not go through the `Generator` either. `windowSequence` in `windows.go` writes each call as text, and `newWindowSequence` draws the tables once.

- **Tables.** `laps (k, g, h, s)` has 11 to 18 rows and `crews (k, g, s)` three to five. In half of the sequences both have a column `m` too, and most `k` have two rows. The key of `laps` is then `(m, k)`, in another order than its columns, and that of `crews` is `(k, m)`, so a window over their join needs four key columns. The keys are in the order of no column, so a number in the order of the key, of a column, and of arrival are three different numbers. `g` and `s` have few values and NULL, so windows tie on them and a partition of NULLs is common. `h` has numbers of both signs, so `(h - 1) * 0.0` gives both zeros, and sometimes the largest integer, so `h + 1` overflows. `laps_g` is always there, and other indexes sometimes.
- **Writes.** Two calls in 36.
- **Refusals.** Three calls in 36 are a statement that s4ql refuses (`windowSequence.refused`), with `Refusal` and `Form`, and a statement in a form that runs comes next, with `Follows`.
- **The tables again.** One call in 36 is the text that set up the tables, several statements in one.
- **Bodies.** Ten calls in 36 are a select over a CTE or a subquery in FROM (`newWindowBody`), where one of the two has a window function:
  - The first rows of each group: a body with `row_number() over (partition by ... order by ...) as rn`, and around it `rn = 1`, `rn <= 3`, `rn > 1`, or `rn = ?`, alone or with another condition, with or without ORDER BY and LIMIT, or with GROUP BY, an aggregate, or DISTINCT. The body reads `laps`, a join, or the first rows of `laps`, which are a body of their own, or it has a LIMIT itself.
  - A page: `count(*) over () as total` in the body, also over its groups, and a LIMIT or a condition around it.
  - A `row_number()` or a `count(*) over ()` around a body with GROUP BY or a plain one, also with an expression of the body as its partition, by whose alias and the number a LIMIT orders.
- **Statements.** Every other call is a select with a window function (`windowDraw`), one in four of them over a join and one in seven with GROUP BY.
  - **Rows** (`windowDraw.rows`). A select has a `count(*) over ()`, a `row_number()`, or both. Half of those with a number have a second one, with the same window or another. A window (`windowDraw.window`) has up to two terms of PARTITION BY, and up to two of ORDER BY before the primary keys, each a column or an expression, in either direction. ORDER BY is absent, the alias of the number with or without its partitions, the order of the window, another alias, the keys, or a column that ties. Half of the total ones have a LIMIT.
  - **Groups** (`windowDraw.groups`). One or two grouping terms and aggregates stand beside one `count(*) over ()` or two, one in three with HAVING.
  - **Names.** One in four of the terms of ORDER BY and GROUP BY that the select list has is written as its position (`windowDraw.positions`). One select over rows in eight has a `*` too, of all tables or of `crews`, before the list or after it. Before it, only the tables tell which result column a term is.

| Reason of a refusal | Statement | The statement that follows |
| --- | --- | --- |
| `compute another window function in the application` | `lag`, `rank`, `dense_rank`, `ntile`, or `first_value` | The rows in the order of the window |
| `compute a running sum in the application` | `sum(h) over (order by ...)` | The rows in the order of the window |
| `select an aggregate over a partition with GROUP BY` | `max(h) over (partition by x)` | `max(h)` with GROUP BY `x` |
| `write the window in OVER` | A window with a name | The same window in the parentheses of OVER |
| `leave out the frame` | `row_number()` with a frame | The same without the frame |
| `give the window an ORDER BY` | `row_number() over ()` | The same with ORDER BY the key |
| `end the ORDER BY of the window with the key` | A `row_number()` whose order can tie | The same with the key as the last term |
| `end the ORDER BY of the window with every column of the keys` | The same over a join | The same with the rest of both keys as the last terms |
| `end the ORDER BY of the window with the rest of the key` | A `row_number()` whose order has one of the two columns of a key | The same with the other |
| `end the ORDER BY of a LIMIT with the key` | A LIMIT under an ORDER BY that can tie, beside a window | The same with the key as the last term |
| `end the ORDER BY of a LIMIT with the rest of the key` | The same with one of the two columns of the key in ORDER BY | The same with the other |
| `put NULL last with a term` | NULLS LAST in a window | The same with `x is null` before `x` |
| `compute with the number around it` | `row_number() over (...) - 1` | The number in a subquery in FROM, and the expression around it |
| `filter around a number` | `row_number() over (...) = 1` in WHERE | The same subquery, and `rn = 1` around it |
| `run a subquery of IN with a number first` | A `row_number()` in the subquery of IN | The subquery alone |
| `order by the alias of the number` | A `row_number()` in ORDER BY | The number in the list, and ORDER BY its alias |
| `leave the count out of ORDER BY` | ORDER BY the alias of a `count(*) over ()` | The same without that term |
| `number the groups around them` | `row_number()` with GROUP BY | The groups in a subquery in FROM, and the number around it |
| `number the groups, and compute with the number, around them` | `row_number() over (...) - 1` with GROUP BY | The groups in a subquery in FROM, their numbers in one around it, and the expression around that |
| `drop the duplicates around a count` | DISTINCT with `count(*) over ()` | The count in a subquery in FROM, and DISTINCT around it |
| `end the ORDER BY of a window over a body with its key` | A `row_number()` around groups whose order can tie | The same with the grouping term as the last term |
| `list the key of a body for a window over it` | The same, and the body does not list its grouping term | The body with the term, and the window with it too |
| `leave out DISTINCT before a number` | DISTINCT with `row_number()` | The same without DISTINCT |

To add a shape, draw it in `windowDraw` or `newWindowBody`, and make its model hold it: in this profile, each check fails on a statement that neither `PlanWindow` nor `PlanBody` models.

### The model of window functions

`WindowModel` in `windowmodel.go` is the oracle of the window functions, for the same four checks. SQLite gives the rows that WHERE leaves, in the order in which s4ql visits them, and Go numbers and counts them, orders them, and computes the select list. It shares nothing with the window functions of SQLite or of the engine.

- **`PlanWindow` keeps the tables and the WHERE** in a `JoinModel`, as the model of DISTINCT does. For a select with GROUP BY, `planGroups` keeps two `CountDistinctModel`: one of the statement, and one of it without its LIMIT, whose groups are those that `count(*) over ()` counts.
- **`listedOut` resolves the names first,** with `Named`, and writes each `*` as its columns.
- **`WindowModel.refuse` gives the refusal** of a window whose order can tie, and then that of a LIMIT whose order can. `WindowModel.order` decides whether an ORDER BY is total: it names each primary key, or a number and the terms of its PARTITION BY, each a plain column or an expression that ORDER BY has too.
- **`WindowModel.outcome` gives the result.** It sorts the rows once for each window, numbers them, sorts them by ORDER BY, applies the LIMIT, and computes the select list. An error in WHERE or in a term of a window comes before every row, and one in the select list after the rows before it.
- **`WindowModel.Judge` compares the refusal, the error, the rows in their order, and the rows before an error.** It names a difference as `window function over a table with other numbers` or `window function over groups of a table with a higher count`. A row that comes more often than the statement without its LIMIT gives it is `a row given twice`, unless that statement fails. The symptoms of the planted bugs are these names. The refusal of a window that can tie must stand at the window.
- **`WindowModel.judgeEvent` compares the event:** the access, the order, `statement.windows`, `statement.windows.rows`, and `statement.spool_rows`, which has the rows of the sort of each different window and those of the last spool.

[`BodyModel`](#the-model-of-a-body) judges a select with a body and uses this model for its segments: `PlanWindow` for one over a table or a join, and `planWindowOver` for one over the rows of another segment, which SQLite reads as a list of values.

To change a rule, change the model and add a case to `windowmodel_test.go`. `WindowModel.kinds` counts what a statement reached.

### The current time

A sequence of `time` does not go through the `Generator` either. `timeSequence` in `times.go` writes each call as text.

- **Times.** Each call has a time, `Call.At`, at which a test sets both clocks. `timeSequence.advance` moves it before each call: to the last millisecond of a second, a minute, an hour, or a day more often than not, so that a clock that moves by a millisecond within the statement gives another text at its second read. A sequence starts at one of `timeStarts`, some of them in years before 0. A time is never out of range, where s4ql gives an error and SQLite NULL. The hand-written tests and the evaluator's differential test cover those.
- **Tables.** `events (k, at, day, hms, sec, jd, s)` has a column for each class of form, and `latest (at, n)` has a time as its key. Each column that holds a time has a default that reads it, and the indexes are on those columns. The sequence opens with the setup, one call each, and writes parts of it again later, since a transaction can roll it back.
- **Calls.** Inserts that leave the defaults to be computed, upserts, updates, and deletes, many with RETURNING; and selects with the time in the select list, WHERE, ON, HAVING, an aggregate, a subquery, and a list of IN. A condition may read the time on both sides, once in a subquery. Some expressions overflow or divide by zero.
- **Refusals.** Three calls in 32 are a form that s4ql refuses (`timeSequence.refused`), with `Refusal`, `Form`, and the calls that follow it, as for [joins](#joins). One of its forms, an update that returns a time, runs since RETURNING takes the time, and keeps its place so that no seed moved.

To add a form, add it to `timeDraw.form` under the class of its value. `TimeKinds` names each function in its place, and `InstantKind` the edge of the calendar at which a call ran.

### Inserts of several rows

An insert of the profile `inserts` goes through the `Generator`, as an insert of every profile does. The hook `Generator.MoreRows`, which is `Sequence.moreRows`, gives the rows after the first, all from the stream of the area `rows`.

- **How many.** One insert in `Profile.Rows` has from one to five more rows, and one of those in 16 has 30 more, whose RETURNING is longer. `Rows` is 1 in the profile `inserts`, so every insert there has several rows.
- **The key of a row.** In 16 draws, eight are a key that no row has, three the key of an earlier row of the statement, three a key that an insert gave the table, and two any value of the type. So rows meet each other and the table.
- **The other values.** NULL one time in five where the column takes it, the value of the row before one time in five, and otherwise a value of the type of the column.
- **The faults,** each in a row after the first: NULL in any column and a value of any type, each one time in 16; and a value more or less, and a text or a blob longer than `LengthLimit`, each one time in 40.
- **The forms that s4ql refuses.** One call in `16*Rows` is a text of `InsertRefused`: the forms of `insert or`, REPLACE, VALUES in a compound, DEFAULT VALUES, VALUES as a statement, and WITH before an insert. The call has its `Refusal` and `Form`, and `Call.JudgeRefusal` requires the form in the message, as for a join. No call follows it.

### The model of an insert of several rows

By [the rule](../../../../docs/roadmap.md#order-of-rows-and-expressions), an insert of several rows does what inserts of its rows do, one after another. `insertrows.go` has SQLite run exactly those.

- **`InsertRows` writes the insert of each row alone,** with the list, the ON CONFLICT, and the RETURNING of the statement, and with the arguments of the row and of what stands behind the values. `InsertRow.Shift` moves an offset behind the values from the one text to the other.
- **`WalkInsert` runs them in a savepoint, which it rolls back.** It gives an `InsertWalk`: the rows of RETURNING in the order of the text, the count of changes, how many rows DO UPDATE changed, the row that failed and its error, and how many rows met an earlier one of the statement. Where s4ql fails on a row and SQLite does not, as for a division by zero in DO UPDATE, the caller's `stop` ends the walk at that row.
- **It holds no error that comes before the first row,** such as a refusal or a default that fails. The rules of an insert of one row judge those, and `TypeRule` reads every row.

The tests of the engine judge every insert of several rows by the walk (`pair.judgeWalk` in `internal/engine/insertrows_test.go`). The driver check compares the whole statement with SQLite, and uses the walk to count what it reaches and to find the row at which an operator of DO UPDATE fails.
### A CTE or a subquery in FROM

A sequence of `cte` does not go through the `Generator` either. `cteSequence` in `ctes.go` writes each call as text.

- **Tables.** `items` and `owners`, each with the integers `k`, its primary key, `g`, and `h`, which takes no NULL, and the text `s`. The setup inserts 7 to 12 items and 3 to 6 owners. The columns hold few values, so groups have several rows. An `h` is now and then 0, so that `6 / h` fails, or the largest integer, so that `h + 1` does.
- **Calls.** After the setup, one call in 26 is the setup again in one text, two are writes, two are refusals, and the rest are selects (`cteDraw`).
- **Chains.** A select has one to three bodies, each a CTE or a subquery. The innermost select reads a join one time in six, half of them of three tables, where the third is one of the two again, and no table one time in ten of the rest. One CTE in three has a list of names, some with the names of its columns moved one place on. A CTE that another body reads can have the name of the other table.
- **Levels.** Each select of a chain (`cteDraw.level`) is plain in 9 draws of 16, has GROUP BY in four, DISTINCT in two, and an aggregate alone in one. It has conditions, expressions, and values of its own, some of which fail. A LIMIT comes only with a total order. A select around a body with a LIMIT has no ORDER BY of its own in half of the draws, so that the order of the body shows.
- **Forms of other profiles.** One condition in five is an OR of two or three sides (`cteLevel.condition`), one expression in four is a CASE, `coalesce`, `nullif`, or `iif` (`cteLevel.choice`), and half of the `count` of a column has DISTINCT.
- **A division behind a condition.** One body in three that has the column `h` leaves out the rows where it is 0, and most selects around it then divide by it, so that the order of the two conditions shows.
- **Refusals.** `cteSequence.refused` has nine kinds, with `Refusal` and `Form`: a LIMIT under an order that can tie, with the key shown, not shown, and of groups; an ORDER BY without LIMIT in a body; RECURSIVE; a hint of MATERIALIZED; a CTE that nothing reads; a compound as the value of a scalar subquery; and a CTE in a subquery. A call in a form that runs comes next, with `Follows`, but for the compound.
- **A body beside another table.** Three draws in twelve of `cteSequence.refused` are a join of two or three items of FROM, one or more of them bodies, from `drawBesides` in `besides.go`. The items read `items`, `owners`, and `notes`, a third table with the key `n`, the integer `item`, and the text `mark`. One of the three has plain bodies, and clauses that name columns, literals, and arguments alone. The others also have bodies of any other form, computed values around them, and names without their table, and one of these always has a value in the list of a body after LEFT JOIN, which a merge can get wrong. One plain body in three with the column `h` leaves out the rows for which `h + 1` fails, and a condition around it may compute that. Whether s4ql runs such a join depends on the indexes of its tables, so its call has neither `Refusal` nor `Supported`. [`BodyJoinModel`](#the-model-of-a-join-of-bodies) judges it.

- **Two forms that the chains rarely give.** One call in 26 is `cteDraw.limitedGroups`, whose condition mostly leaves out a group or a row of a DISTINCT that the LIMIT of the body takes. One is `cteDraw.failingRow`, a body without a table whose value fails for an argument of 0.

To add a shape, draw it in `cteDraw.level`, and make the model below hold it: in this profile, each check fails on a statement that `PlanBody` does not model.

### The model of a body

`BodyModel` in `bodymodel.go` is the oracle of a CTE or a subquery in FROM, for the same four checks as the [model of joins](#the-model-of-joins). SQLite never sees a body, so it can move no condition into one and no error out of one.

- **`PlanBody` cuts the chain into segments,** the selects that are merged into one, by a rule of its own (`mergesBody`). It shares nothing with `Select.Merge` or with the engine's `Body.merges`.
- **`BodyModel.run` has SQLite give the rows of a segment,** which it writes as one select over its table, in the order in which s4ql visits them, as `JoinModel` and `DistinctModel` do. The rows up to the first error are the literal rows that the next segment reads.
- **`BodyModel.Outcome` runs the segments,** the innermost first, and gives the result of the last.
- **`BodyModel.Judge` compares the refusal, the error, the rows in their order, and the rows before an error.** It names a difference as `a select over a streamed body without some rows`, and the symptoms of the planted bugs are these names. `BodyModel.judgeEvent` then compares how each body ran, the rows that the streamed ones gave, the access, the order, and the window functions with the rows that they saw.
- **It does not hold** a blob in the rows of a body, EXISTS in a select list, two columns of one name, and the engine's limit of 1,000 terms for a merged expression.

`judgeBody` in `internal/engine/body_test.go` calls the model for the three tests of the engine, and also compares the rows with those that SQLite gives for the text, in their order. The driver check calls it in `pair.joinOutcome`. To change a rule, change the model and add a case to `bodymodel_test.go`. `BodyModel.kinds` counts what a statement reached.

### Inserts of the rows of a select

A sequence of `insertselect` does not go through the `Generator` either. `selectedSequence` in `insertselects.go` writes each call as text.

- **Tables.** `posts` and `copies` both have the key `k` and the columns `g`, `h`, and `s`. `copies` also has a unique column, and defaults that are expressions. `totals` has the key `(g, s)`, as groups have. The columns hold few values and NULL, so that rows meet each other and those of the table, and an `h` of 0 makes a division fail on some rows.
- **Calls.** After the setup, of 26 calls one is the setup again in one text, five are writes, one is a refused form, two are inserts whose select divides by zero at one of the rows (`selectedSequence.failing`), and 17 are other inserts of a select. A delete follows an insert that can make a table grow without end.
- **The insert.** Two in three have a list of columns, in any order and with some left out. One in two has an ON CONFLICT, two of three of these with DO UPDATE, and one in two a RETURNING.
- **The select.** Of 20, one has no FROM, two are compounds, two have groups, two DISTINCT, and 13 give the rows, some beside a window function. It reads a table, a join, or a body, whose WITH stands before the insert or before the select. A WHERE over tables alone can have a correlated EXISTS or IN of a subquery. One in two has an ORDER BY, a third of these with a LIMIT.
- **WHERE TRUE** stands before an ON CONFLICT where SQLite needs it. One time in 24 it is missing, for the syntax error.
- **Refusals.** Six kinds, with `Refusal` and `Form`, and a call in a form that runs comes next, with `Follows`: a result column that needs a CAST, a window function that does, a LIMIT without ORDER BY, VALUES in a compound, INSERT OR IGNORE, and an ORDER BY without LIMIT in a body.

A compound before an ON CONFLICT is ordered by every column eleven times in twelve, and so are the rows of a select with RETURNING. The others show the refusal of an order that the text leaves open.

### The model of an insert of the rows of a select

`PlanSelected` in `insertselectmodel.go` is the oracle of these inserts, and `SelectedPlan.Judge` says what differs. The model never has SQLite run the insert as written; the checks of the engine do that beside it.

- **The refusals** come first, and then what the insert computes once before the select, as for a row of NULL. `SelectedPlan.meets` gives that of an ON CONFLICT whose rows can meet in an order that nothing decides, from the text and the schema.
- **The select** is judged by the model of its form: `PlanJoin`, `PlanBody`, or `PlanCompound`.
- **Its rows are then an insert of VALUES** of arguments, which [`ValuesPlan`](#the-model-of-expressions-in-values) judges. A `SelectedOutcome` holds the rows and the error of the select, that plan, and the table after the insert.
- **`Judge` compares** the error, the rows of RETURNING, the count of changes, `statement.insert.rows` and `statement.insert.failed_row` of the event, and the table after the insert.
- **`ErrSelectNotHeld`** is for a select that no model holds, such as one with CAST AS TEXT, and for a RETURNING with an expression without a column, such as `1 + 2`. The caller compares such an insert with SQLite alone.

To change a rule, change the model and add a case to `insertselectmodel_test.go`.

### Compounds

A sequence of `union` does not go through the `Generator` either. `unionSequence` in `unions.go` writes each call as text.

- **Tables.** `notes` and `tags`, each with the integers `k`, its primary key, `g`, and `h`, which takes no NULL, and the text `s`. The setup inserts 4 to 7 notes and 3 to 6 tags. The columns hold few values and NULL, so that a row is there twice in one arm and in two. An `h` is 0 one time in nine, so that a division by it fails now and then. Each table has an index on `g`, and two times in three `notes` has one on `h`.
- **Calls.** After the setup, one call in 25 is the setup again in one text, two are writes, two are refusals, one is a compound that SQLite refuses (`unionSequence.failed`), two have a last arm that can divide by zero, behind the rows of the others (`unionSequence.divided`), and one has integers and reals in one column (`unionSequence.mixed`). The rest are compounds of `unionDraw.statement`.
- **Arms.** A compound has two arms in four draws of seven, three in two, and four in one. Half of them have UNION ALL alone. The rest have UNION, a third of these mixed with UNION ALL. Of 20 arms, eight are plain, two have DISTINCT, three GROUP BY, and one is an aggregate. Three read a join of two or three tables, one a body, one no table, and one a compound of its own.
- **Columns.** The arms have one to three columns of integers, texts, or reals, the same types in each arm. A real is an integer times a real, or one of the products and literals that are 0.0 and -0.0. Joins and DISTINCT have none, since their models hold none.
- **Bodies.** One statement in four has a CTE that several arms can read. Half of the compounds are a body, under a select with conditions, ORDER BY and LIMIT, DISTINCT, GROUP BY and HAVING, an aggregate, or an expression. One such select in five (`unionDraw.alike`) shows the same in every row, a constant or a column that its WHERE pins. It needs no ORDER BY, which would sort the rows of a UNION ALL before the statement gives them. The others are the statement, with an ORDER BY in some, and a LIMIT in some of these. A term is a position, the name of a result column, or the column of the first arm that it is, with its table or without, also where an alias hides it.
- **Refusals.** `unionSequence.refused` has thirteen kinds, with `Refusal` and `Form`, and a call in a form that runs comes next, with `Follows`:
  - INTERSECT and EXCEPT, each followed by groups and by IN or NOT IN.
  - A LIMIT without an ORDER BY, and one under an ORDER BY that can tie.
  - Several types in a column under UNION, under ORDER BY, and in a body, where they also stand in one arm.
  - An ORDER BY without LIMIT in a body, a compound in EXISTS, and VALUES as an arm.

  The engine gives the refusals of LIMIT and of types, since they need the tables. The statement pass takes those texts, so their calls are `Supported`.

`TestSequence_unions` checks that the sequences hold compounds as a statement, as a CTE, and as a subquery, 500 times each at least, and that every kind of refusal and what follows it comes. To add a form of arm, draw it in `unionDraw`, and make the model below hold it: in this profile, each check fails on a statement that `PlanCompound` does not model.

### The model of a compound

`CompoundModel` in `compoundmodel.go` is the oracle of UNION ALL and UNION, for the same four checks as the [model of a body](#the-model-of-a-body). SQLite never sees the compound, so it can move no condition into an arm and no error out of one.

- **Each arm runs alone in SQLite,** as `BodyModel` writes a select. An arm that several places read runs once (`CompoundModel.made`).
- **The model puts the rows together in Go:** arm after arm up to the first error, each row once for a UNION, and up to the LIMIT. Of rows that are equal, a UNION shows that of the last arm after a UNION that has it, and the first of them within the arm (`lastArms`). SQLite sorts the rows for an ORDER BY, and reads them as literals (`CompoundModel.sort`). It also sorts the rows of a body with an arm after a UNION ALL that comes after a UNION (`mixes`), by every column.
- **A select around the compound** reads literal rows, as one around a streamed body does.
- **`CompoundModel.Judge` compares the refusal, the error, the rows in their order, the rows before an error, and the event:** the arms, their tables, the rows that each gave, and the rows that a UNION compared. It names a difference as `a compound select with rows too many`, and the symptoms of the planted bugs are these names.
- **It does not hold** the access of the arms, which the tests of `compound_test.go` in `internal/engine` pin.

`judgeCompound` in `internal/engine/compound_test.go` calls the model for the three tests of the engine, and also compares the rows with those that SQLite gives for the text. The driver check calls it in `pair.joinOutcome`. To change a rule, change the model and add a case to `compoundmodel_test.go`. `CompoundModel.kinds` counts what a statement reached.

### A body as a table of a join

A sequence of `bodyjoins` does not go through the `Generator` either. `bodyJoinSequence` in `bodyjoins.go` writes each call as text.

- **Tables.** `teams` and `lines`, each with the integers `k`, its primary key, `g`, and `h`, which takes no NULL, and the text `s`, and `lines` also with the integer `p`. The setup inserts 3 to 6 teams and 5 to 10 lines. The columns hold few values and NULL, so that a row of one side has no match, one, or several. An `h` is 0 one time in ten, so that a division by it fails now and then. `teams` has an index on `g`, and `lines` one on `p` and one on `g`, each of a shape that the seed draws.
- **Calls.** After the setup, one call in 25 is the setup again in one text, two are writes, two are refusals, three join the children of a row (`children`), and one joins a body with an error that the join may not need (`unread`). The rest are joins of `bodyJoinDraw.statement`.
- **Items.** A join has two items in four draws of seven, three in two, and four in one. One of them is a body, and each other is one time in three. One later item in five reads a CTE of an earlier item again. Two bodies in five are a subquery, and the others a CTE, some with a list of names and some with the name of `teams` or `lines`, which hides the table.
- **Bodies.** Of 24 draws, six are plain, two compute a value, five have GROUP BY, some with HAVING, two are an aggregate alone, two have DISTINCT, two a LIMIT under a total order, two a UNION or UNION ALL, and two a window function. The last has no table in half of the draws. A form that its rows do not allow, such as a LIMIT without a total order, becomes a body with a computed value. One body in seven reads another body.
- **A join in a body.** One join in eight becomes a body itself (`bodyJoinDraw.nest`), a subquery or a CTE, which shows some of its columns and values. Half of these are read alone, and half are joined with a table, with another body, or with themselves.
- **The join.** Three joins in seven are left joins. An ON compares a column of the item with one of an earlier item, and at times a second, or with a constant, or is `1 = 1` for a body of one row. One in three has a further condition, on any item up to its own. One inner join in sixty has `1 = 0`.
- **Around the join.** One select in four has GROUP BY or an aggregate. The others list columns, expressions, `*`, or the `*` of one item, some with DISTINCT, whose ORDER BY has some of the listed columns, or with a `row_number()`, and with ORDER BY and LIMIT. The conditions divide, compute, and have an OR, a scalar subquery, or IN of a subquery. Some statements are refused for a LIMIT whose order can tie, or for a lookup that no index serves, and the model below knows which.
- **Children of a row.** `children` joins `teams` to a body over `lines` by an inner or a left join: rows numbered within each parent or over all, the first by an order, those that pass a condition, or the distinct ones. No ORDER BY goes further than the key of `teams`, so the order of the children is that of the body.
- **Refusals.** `bodyJoinSequence.refused` has seven kinds, with `Refusal` and `Form`, and a call in a form that runs comes next, with `Follows`:
  - A LIMIT over a body that does not show its key, one over a body whose groups the ORDER BY leaves out, and a `row_number()` over a body that does not show its key.
  - A body without an equality, as a CTE and as a subquery without an alias.
  - A body of one row before a table, without ON, and a RIGHT JOIN.

  The engine gives the first five, since they need the plan of the bodies. The statement pass takes those texts, so their calls are `Supported`. One draw in eight is no refusal but a body that names a table of the join, for which SQLite has an error too.

`TestSequence_bodyJoins` checks that the sequences hold bodies as the first item, as a later one, on the right of a left join, and in several places, 500 times each at least, and that every kind of refusal and what follows it comes. To add a form of body, draw it in `bodyJoinDraw.body`, and see that the model below holds it.

### The model of a join of bodies

`BodyJoinModel` in `bodyjoinmodel.go` is the oracle of a join with a body, for the same four checks as the [model of joins](#the-model-of-joins). SQLite never sees a body beside another table, so it can move no condition into one and no error out of one.

- **`PlanBodyJoin` writes the join again.** It puts the tables of the merged bodies in their place, with their conditions where s4ql has them, by a rule of its own (`BodyJoinModel.holds`). It shares nothing with `Select.MergeItem` or with the engine's `Body.mergesInto`.
- **`CompoundModel` gives the rows of each other body** as a statement of its own, and those of a CTE that several places read once (`BodyJoinModel.compute`).
- **`JoinModel` judges what is left, a join of tables.** A `JoinTable` with a `Body` is literal rows, with a first column `s4ql_seq` that numbers them and is their primary key. The `JoinBody` says which columns tell the rows apart, which of them the body does not show, whether two of its rows can be equal in them, as those of a `union all`, and whether it has one row at most.
- **`BodyJoinModel.Judge` compares the refusal, the error, the rows in their order, the rows before an error, and the event:** how each body ran, the rows that were held, and that the statement read no more rows than the tables of the bodies have when each body is computed once, where the join looks up no table (`readsAtMost`). It names a difference as `join of a held body without some rows`, and the symptoms of the planted bugs are these names.
- **It does not hold** DISTINCT or a window function around the join, a body that joins a body, IN of a subquery in a body that is not merged or beside a window function, a body with two columns of one name or with a value that is neither an integer nor a text, and the `*` of a table in an arm. Its callers compare such a statement with the rows that SQLite gives for the text, and count it.

`judgeBodyJoin` in `internal/engine/joinedbody_test.go` calls the model for the three tests of the engine, and also compares the rows with those that SQLite gives for the text, in their order. The driver check calls it in `pair.joinOutcome`. To change a rule, change the model and add a case to `joinedbody_test.go`. `BodyJoinModel.kinds` counts what a statement reached.

### Reading the schema

A sequence of `schema` does not go through the `Generator` either. `schemaSequence` in `schemas.go` writes each call as text.

- **Tables.** The table `names` holds names of objects, a kind, and a column called `sql`, which the reads join with `sqlite_master` and the writes change. The setup also creates three of the four tables `s1`, `S_2`, `"s 3"`, and `"it's ""4"""`. Each creation draws the key, of one column or two, and none to four constraints of uniqueness before and after it, since their places number the indexes that SQLite makes.
- **Calls.** Of 40 calls after the setup, 15 change the schema: they create or drop a table or an index, or add a column. An index can have the name of a table, or that of the index of a constraint. Two are writes, two refusals, and one names a column or a table that is not there. The other 20 read `sqlite_master`: by name, by type, and by table, alone, in a join with itself and with `names`, in EXISTS, IN, and a correlated count, in GROUP BY and DISTINCT, in a CTE, a subquery in FROM, and a compound. Half of the selects in the order of the names have a name as their bound alone, most often that of an object that is there (`schemaDraw.bound`). One hides it behind a CTE of its name, one gives its columns the aliases `sql` and `rootpage` and orders by them, and one gives its alias to the table of a subquery, whose missing column is then the outer one. The refused PRAGMAs name an object in another case of its letters now and then.
- **Refusals.** `schemaDraw.refused` has 15 kinds, with `Refusal` and `Form`. A call in a form that runs comes next, with `Follows`, where there is one.
- **No model of its own.** `SchemaColumns` and `SchemaIndexes` describe `sqlite_master` to the models of [joins](#the-model-of-joins), [bodies](#the-model-of-a-body), [compounds](#the-model-of-a-compound), and [DISTINCT](#the-model-of-distinct), which judge its reads as those of any table. SQLite gives them its own rows of the schema.

`ChangesSchema` tells the checks after which text of any profile to compare the whole of `sqlite_master` with SQLite's. `TestSequence_schema` checks that the sequences reach every form, every refusal, and what follows it.

### OR

`orSequence` in `or.go` writes the calls of the profile `or`, on the tables, the rows, and the setup of a [`joinSequence`](#joins). Of 24 calls, one is the setup again, three are writes, and the rest are statements with an OR (`orDraw`). Of 26 of those:

- **Nine are selects of one table,** some with an ORDER BY and a LIMIT.
- **Six are joins,** inner and left, with an OR in ON, in WHERE, or in both, beside a condition that serves the lookup.
- **Five are updates and deletes,** one in three of them a delete, and one in three with RETURNING.
- **Three are grouped,** two in three of them with an OR in HAVING.
- **One is refused,** and the next call says the same in a form that runs.
- **One has a side that fails** for one row, or for each, before a side that is true for every row, in a sorted order (`orDraw.failingSide`).
- **One is a left join** in a sorted order whose WHERE has an OR of a condition on the outer table and one on the inner (`orDraw.outerSide`).

The conditions come from four functions:

- **`orDraw.leaf` draws one condition:** a comparison with a constant, a `?`, or a column, a test for NULL, IN, a condition between values, EXISTS, a scalar subquery, some with an OR of their own, and expressions. Some of them fail: a division, an overflow, a text too long, and a subquery that finds two rows.
- **`orDraw.or` joins two or three sides.** One side in three has a second condition, and one in five a nested OR, up to two levels deep.
- **`orDraw.guarded` draws one OR in five** so that a side fails on the rows where another is true. The true side is first four times in five, and no row fails then. Otherwise it is second, and one does.
- **`orDraw.constant` draws an OR between values,** which decides for the whole statement.

`orDraw.conditions` puts an OR before or after a condition that serves an access, or leaves it alone.

| `Refusal` | The call that follows |
| --- | --- |
| `write the opposite operator` | The comparison without its NOT, with the opposite operator |
| `write the opposite of each condition` | The conditions without the NOT, each turned round |
| `write OR as a condition of its own` | The OR as a condition |
| `write one join for each side of the OR` | The join of each side, the second without the pairs that the first gives |

### OR in the model

[`JoinModel`](#the-model-of-joins) judges every generated select with an OR, and `OrWrite` every update and delete. The code is in `ormodel.go`.

- **A select of one table** is a model without a join. `JoinModel.outerSelect` writes it, and its differences are named `select of one table …`.
- **Each OR is a CASE.** `JoinModel.writeSides` writes the sides as branches in the order of the text, and the conditions of a side in turn, so SQLite evaluates them in the engine's order and stops where the engine does.
- **What only a reached condition raises, the text raises there.** The model computes the constants and the subqueries inside an OR once. For one that fails it writes `json_extract` with a bad path in its place, which SQLite computes only on a row that reaches it, as for the engine's own errors of an operator.
- **`early` computes the concatenations** of literals and arguments alone first, whose error comes before any row, and `reaches` says whether an OR between values is tested.
- **Groups before an error** are those that come before the group that fails, each computed alone in the order of the groups (`groupsBefore`), since SQLite can give the error before them. A group ends before the first row of the next one meets `where`. A computed term of `group by` or an order by an aggregate reads every row, or every group, first.
- **`PlanOrWrite` plans a write as the select of its keys,** and an update that computes a value as the select of those values. `OrWrite.Judge` takes only the error of the first row that fails, read forward, and compares the access and the index. An update in one pass computes a value before it reads the next row, and another after it has read them all, by the [roadmap's rule](../../../../docs/roadmap.md#order-of-rows-and-expressions). Then the rows changed must be those of the write in SQLite. Where SQLite fails in its own order of the sides, the test runs `OrWrite.Keyed` there instead, the write by those keys.

`TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` use both, and `FuzzSQL` uses the model where it holds the statement. `Leaves`, `HasOr`, and `OrTable` are the helpers that tests outside the package need.

### Expressions in RETURNING

`returningSequence` in `returningexprs.go` writes the calls of the profile `returningexprs`. Each call has a time of its own, as for [the current time](#the-current-time).

- **Tables.** `notes (k, n, m, r, s, u, b, at, id)` has a column of each type, a default of `strftime`, and one of `randomblob`. `tags (name, n, seen, b)` has a text as its key. One call in five is on `tags`. The sequence opens with the setup and two inserts.
- **Calls.** Of 34, 13 are inserts with RETURNING, two upserts whose DO UPDATE mostly stores a zero times a negative number (`returningDraw.negated`), eight updates, five deletes, two the setup again, two refused forms, one a select of a whole table, and one an insert without RETURNING. One insert in two has two to five rows, and three in five have ON CONFLICT, of which one in four has only keys that the table mostly has. One statement in eight runs through Exec.
- **The clause** has one to four result columns, at least one of them more than a column or `*`. It draws arithmetic, text, conditions, LIKE, `case` and the functions that give one of their arguments, the time, and random bytes, beside columns, `t.c`, and `*`, with aliases and parameters.
- **`returningDraw.failing` writes a value that fails,** in one clause in five: for some rows, for all, or before the first. It divides by zero, overflows, gives a real that is not finite, passes a bad length to `randomblob`, gives a LIKE a bad escape character, or makes a text at the edge of the length limit.
- **A whole REAL.** The column `r` stores whole numbers too. `returningDraw.wholeReal` puts it in a `case` or a function: as it is in a delete, which gives the real, and as `r + 0.0` elsewhere.
- **Refusals.** `returningSequence.refused` draws a scalar subquery two times in eight, a REAL column in a `case` or a function of an insert or an update two times, and else an EXISTS, `notes.*`, a modifier of the time, or a fault that SQLite refuses too. After a form that only s4ql refuses come calls in a form that runs.

To add a value, add it to the function of its type, such as `returningDraw.integer` or `returningDraw.text`. A function that the select list learns goes there. `returningDraw.choice` writes `case` and the functions that give one of their arguments.

### The model of RETURNING

SQLite computes RETURNING row by row in the order of s4ql, so it is the oracle itself, but for the errors that only s4ql has. `PlanReturning` in `returningmodel.go` writes the statement again as a `ReturningWrite`, which raises them:

- **`Text`** has a test for each such error, which raises it through `json_extract` with a bad path that names the operator and its offset. SQLite's answer to `Text` is the order of the rows, the values, the first error, and what the tables hold.
- **`Lengths`** has the length of each value in its place. It tells a value that is too long, which both refuse, from a record of RETURNING that is too long, which only SQLite refuses.
- **`Early`** is the error of a value that is computed before the first row, and `Stricter` is set where it is of SET, or of a constant of WHERE with a call, in a list, or beside another condition, which SQLite can compute later or not at all.
- **`Untaken`** is set where an operand that a `case` or a function takes for some rows only has a concatenation without a column. SQLite computes it before the first row, so it alone can fail there with `string or blob too big`, and `Text` keeps it where a row takes it.
- **`HoldsReturning` says which statements it holds.** It leaves out a subquery whose value depends on the order of its rows, very deep expressions, and a constant part that can fail where s4ql and SQLite compute it at different times: in DO UPDATE, in an OR, beside a column in SET or WHERE, and in some lists of IN. The profile writes none of these.
- **`ReturningDraws`** gives how often `randomblob` must draw, and `ReturningRefusals` the refusals of a type, with that of `WholeRealRule`.

`judgeReturning` in `internal/engine/returning_test.go` compares the engine with it, and `returningOutcome` in `drivercheck` the driver.

### Expressions in VALUES

`valuesSequence` in `valuesexprs.go` writes the calls of the profile `valuesexprs`, with the times and the forms of the time of [`timeSequence`](#the-current-time). The table `v` has a column of each type, an integer key, and two indexes, and `w` a key of text. A seed draws their defaults, among them ones that read the time, that draw, and that fail. Of 24 calls, two are the setup again, one is an insert that SQLite does not prepare, one is a form that s4ql refuses, six are deletes, updates, and selects of what the inserts stored, and the rest are inserts with expressions (`valuesDraw.insert`), of which one in eight gives NULL for both columns of `v` that can have a default of a number (`valuesDraw.nulled`).

- **The rows.** Three inserts in seven have one row, and the others two to four. The keys are few, from 1 to 16, and most are computed, so rows meet each other and those of the table. The key is the last value in one insert of `v` in four.
- **A value** is an expression of its column's type three times in four, and a literal or a parameter otherwise. One in 48 is of another type, and one argument of arithmetic in 64.
- **What fails.** Additions at the edge of 64 bits, divisions by an argument that can be 0, reals that overflow, lengths of `randomblob` that can be 0, texts longer than `LengthLimit` made of shorter ones, and NULL from an argument or from `strftime('%Q')`.
- **ON CONFLICT.** One insert in five has DO NOTHING, and two in five have DO UPDATE, whose SET reads `excluded` of the columns that the insert computes.

### The model of expressions in VALUES

`PlanValues` in `valuesmodel.go` plans an insert with an expression in VALUES by s4ql's rule, and `ValuesPlan.Judge` says what differs. SQLite computes each expression alone, and `ExpressionFailure`, the model of evaluation errors, says whether s4ql gives its value. The plan then writes the insert again with a `?` in place of each expression, of the same length so that no offset moves, binds the values, and lets [`WalkInsert`](#the-model-of-an-insert-of-several-rows) run its rows.

- **The order** is that of the rule: the refusals of every row; the expressions, the literals, and the defaults of the first row; the parts of DO UPDATE without a column; with RETURNING and several rows, the expressions and the record of every row; and then each row in turn. The first that fails is what the insert must give, with the operator and the offset of an evaluation error, and the number of the row in its event.
- **The original text checks the plan.** Where the plan ends in no evaluation error, SQLite runs the text of the insert too, in a savepoint, and must give the same rows, count, and error. Otherwise `PlanValues` fails, since the model is then at fault. The `randomblob` of the tests gives bytes that depend on the length alone, so this holds for an expression that draws too.
- **`Draws`** is how often the insert draws random bytes, in VALUES and in the defaults.
- **`ErrNotHeld`** is for DO UPDATE with a literal near the length limit. The caller compares such an insert with SQLite alone.

The tests take an insert with an expression of any other profile to the model too, such as a text of `other` that SQLite takes.

### IN of a subquery

`setSequence` in `insubquery.go` writes the calls of the profile `insubquery`, on the tables, the rows, and the setup of a [`joinSequence`](#joins). Of 24 calls, one is the setup again, three are writes, and the rest are statements with IN of a subquery (`setDraw`). Of 24 of those:

- **Nine are selects of one table.**
- **Six are updates and deletes,** one in three of them a delete, and one in three with RETURNING. One in 16 has a subquery with a join that the rules refuse without an index on `h`. One in three of the others has a subquery that reads the table that the write changes, and would find other rows if it were read again.
- **Four are joins,** with the subquery in ON two times in three, in WHERE, or in both. One in three has a third table, with a subquery in its ON two times in three.
- **Three are grouped,** two in three of them with the subquery in HAVING. One in five has a sum that overflows for a group of two values, also one that HAVING leaves out, and its HAVING is then the subquery alone, on the grouping column.
- **Two come from `setDraw.refused`.** Three in four of them are refused, and the next call says the same in a form that runs. The others have a correlated IN or NOT IN, which runs, and the next call is a join with the same rows.

The parts come from three functions:

- **`setDraw.integers` and `setDraw.texts` draw the subquery:** plain, with WHERE, without a row, of NULL alone, of aggregates, with GROUP BY and HAVING, with DISTINCT, with ORDER BY and LIMIT, with ORDER BY alone, also by a result column, of a join, of expressions, and with CASE or a function that chooses. One in five is of text. One statement in four may hold a subquery that fails. One in 60 has several columns.
- **`setDraw.set` draws the condition.** Two in five are NOT IN. The left side is a column, an expression, also of CASE or `coalesce`, a `?`, a literal, or a scalar subquery.
- **`setDraw.tested` leaves three conditions in four alone** and puts the others inside an OR. Of the statements that may fail, one in eight has a subquery that fails, in an OR that no row reaches in two of three. Of their other ORs, one in three has a text around the longest length.

| `Refusal` | The call that follows |
| --- | --- |
| `write one IN for each SELECT` | Two INs joined by OR |
| `write one NOT IN for each SELECT` | Two NOT INs joined by AND |
| `write the values of VALUES in the list` | IN of the list, in an OR with a subquery of no row |
| `write the value in the list` | The same |
| `name the column of the table` | `in (select k from authors)` |
| `leave out an ORDER BY that decides nothing` | The subquery without its ORDER BY |

### IN of a subquery in the model

[`JoinModel`](#the-model-of-joins) judges every generated select with IN of a subquery, [`DistinctModel`](#the-model-of-distinct) one with DISTINCT, and `OrWrite` every update and delete. The code is in `insubquerymodel.go`.

- **Each subquery is planned as a statement of its own** (`JoinModel.plans`), by another `JoinModel` or `DistinctModel`. So its refusals, its errors, and its access are those that the statement would have.
- **The values become a list.** `JoinModel.set` takes them from SQLite and writes them in place of the subquery, or `(select 1 where 0)` where there is none. In an OR, a subquery that fails becomes the `json_extract` that [an OR](#or-in-the-model) has for one. In HAVING, `or count(*) < 0` follows the list: SQLite tests a condition with a list alone on the rows, and one with a subquery on the groups.
- **SQLite's own answer is compared too.** The verdict of the model does not use SQLite's IN of a subquery. The tests of the engine also run the statement as written in SQLite, and compare its rows and changes with the engine's where both succeed. A select that succeeds in the engine and fails in SQLite is a difference too, but for `string or blob too big` where the select has an OR: SQLite computes a long text there before it tests the subquery. So neither the model nor the text can drift from the other.
- **Several columns** are SQLite's error, which the model holds in `JoinModel.wide`.
- **`JoinModel.setEvent` checks the event:** `statement.in.values`, `statement.in.null`, and the values in `statement.spool_rows`.

`HasSet` tells whether a statement has IN of a subquery. `FormOf` gives the prefix of the kinds of a statement with one, with a LIKE, or with an OR. To change a rule, change the model and add a case to `insubquerymodel_test.go`.

### Correlated subqueries

`correlatedSequence` in `correlated.go` writes the calls of the profile `correlated`, on the tables, the rows, and the setup of a [`joinSequence`](#joins). Of 24 calls, one is the setup again, three are writes, and the rest are statements with a correlated subquery (`correlatedDraw`). Of 24 of those:

- **Ten are selects of one table,** with the subquery in WHERE or in the select list.
- **Six are updates and deletes,** two in five of them a delete, and one in three with RETURNING. Three updates in five have the subquery in SET, where it reads the other table.
- **Four are joins,** one in four with a third table, with the subquery in ON two times in four, in WHERE, or in the select list.
- **Two are selects of a CTE or a subquery in FROM.**
- **Two are refused,** and the next call says the same in a form that runs.

The parts come from these functions:

- **`correlatedDraw.tie` draws the condition that ties the subquery to the statement:** most often an equality that a key or an index serves, and otherwise a range, `<>`, a sum, an OR, or two columns.
- **`correlatedDraw.tied` adds other conditions:** a comparison with a constant or a `?`, one with the second table of a join, and one that divides by zero for some rows.
- **`correlatedDraw.inner` draws the table of the subquery.** Its name is `q` or its own, which can hide that of the statement.
- **`exists`, `scalar`, `text`, and `in` draw the subquery itself,** with aggregates, GROUP BY, DISTINCT, ORDER BY with LIMIT, and for IN also a join.
- **`bare` leaves the table out of the names of the subquery's own columns** in the WHERE of one in four called `q`. The statement often has columns of those names too, which the names then hide.
- **`tested` and `conditions` put it in a condition,** one time in five inside an OR, and `values` puts it in the select list.

Three statements in four are calm, which means that no subquery of theirs is drawn to fail.

| `Refusal` | The call that follows |
| --- | --- |
| `run the outer of two levels for each row` | The rows of the statement, and the outer subquery alone for two of them |
| `write IN for EXISTS of a join` | `1 in (select 1 ...)` with the rest of the subquery |
| `write NOT IN for NOT EXISTS of a join` | `1 not in (select 1 ...)` with the rest of the subquery |
| `compute with the alias of a subquery in FROM` | The select of the subquery with an alias, in FROM, and the expression around it |
| `compute in the subquery of SET` | The expression in the select list of the subquery |
| `write HAVING as WHERE over a subquery in FROM` | The grouped select in FROM, with the condition in the WHERE around it |
| `write EXISTS in HAVING as WHERE over a subquery in FROM` | The same with EXISTS |
| `write the groups as a subquery in FROM` | The grouped select in FROM, with the subquery in the select list around it |
| `write DISTINCT over a subquery in FROM` | The select without DISTINCT in FROM, and `select distinct *` around it |
| `select the subquery with an alias and order by it` | The subquery as a result column, and ORDER BY its alias |
| `write the expression of the alias` | The column in place of its alias |
| `select the values first and write CASE` | Two calls: the select of the keys and the values, and the update with a CASE of them |
| `leave out a column of the statement in ORDER BY` | The subquery without that term |
| `write the first row for DISTINCT of a column of the statement` | ORDER BY the key and LIMIT 1 in place of DISTINCT |

### Correlated subqueries in the model

[`JoinModel`](#the-model-of-joins) judges the selects, and `OrWrite` the updates and deletes, the values of SET among them. The code is in `correlatedmodel.go`.

- **Each subquery is a statement of its own,** with an argument in place of each column of the statement. `JoinModel.planLaterals` plans it, and `computeLateral` runs it in SQLite once for each combination of the values of those columns, up to 400 combinations.
- **The values become a CASE** over the combinations, and the model's query has it in place of the subquery. SQLite therefore runs no correlated subquery there.
- **An error of a run is raised where a row reaches it,** by the `json_extract` that [an OR](#or-in-the-model) has for one. The model also holds the side of a comparison that is computed first, whose NULL leaves the subquery out, and the errors of a select list after a sort.
- **`JoinModel.lateralEvent` checks the event:** `statement.subqueries.runs`, for a select of one table without LIMIT and without a subquery inside an OR. It makes no claim about `statement.spool_rows` where a run can keep rows of its own.
- **SQLite's own answer is compared too,** where the statement as written succeeds in both. A statement that the model does not hold, with a DISTINCT or a body in FROM, has that comparison alone.

`Correlated` tells whether a statement has a correlated subquery, and `Lateral` also takes a NOT EXISTS and a subquery as the value of a result column or of SET, which came with it. `IsCorrelatedRefusal` tells whether a message is a refusal of a subquery for a name of the statement. To change a rule, change the model.

### LIKE

`likeSequence` in `like.go` writes the calls of the profile `like`. It holds a [`joinSequence`](#joins) for its setup and its queue, with two tables of its own, `words` and `marks`. Each has an integer key `k`, the integers `g` and `h`, the texts `s` and `t`, a pattern `p`, an escape character `e`, a real `r`, and a blob `b`, in seven to ten rows. `g` has an index in each table, and `s` in half of the sequences. The texts and the patterns are few and made to meet: texts that differ in the case of an ASCII letter and of another one, that hold a wildcard, and that are empty, and patterns that tell them apart.

Of 24 calls, one is the setup again, three are writes, and the rest are statements with a LIKE (`likeDraw`). Of 24 of those:

- **Eight are selects of one table,** with a LIKE in WHERE, in the select list, or in both, some with an ORDER BY and a LIMIT.
- **Five are joins,** inner and left, with a LIKE in ON, in WHERE, or in both, beside a condition that serves the lookup.
- **Five are updates and deletes,** one in three of them a delete, and one in three with RETURNING.
- **Four are grouped,** with a LIKE in WHERE, in HAVING, or as the key of GROUP BY.
- **One is refused,** and the next call says the same in a form that runs.
- **One is a select in the order of the key** whose pattern has a `_` for a letter of two bytes (`likeDraw.ofOneCharacter`).

The conditions come from five functions:

- **`likeDraw.like` draws one LIKE,** one time in three a NOT LIKE. The pattern is a literal or an argument, the column `p` of the row, with the column `e` as its escape character or without, a computed text, or a value of another type. Some patterns have a `\` with ESCAPE `'\'`, with another escape character, or with none, and some have an escape character that is a wildcard or a letter of the pattern. In a statement that is not calm, some have an escape that fails: the empty text, `'ab'`, a number, or the column `e`.
- **`likeDraw.tested` draws what it tests:** most often the text `s`, and otherwise a column of another type, the pattern `p`, a call, a concatenation, or arithmetic.
- **`likeDraw.constant` draws a LIKE between values,** which holds for every row or for none, or fails.
- **`likeDraw.guarded` draws a LIKE whose escape fails for some rows,** beside a condition that leaves these rows out, joined by AND or by OR. The condition stands first, and no row fails. In a statement that is not calm it stands second one time in five, and a row can fail.
- **`likeDraw.conditions` draws a WHERE or a part of ON:** one LIKE or two, one between values, a guarded one, one in an OR, or one in the WHERE of a scalar subquery or of an EXISTS, and beside them conditions that can serve an access.

Three statements in four, and every grouped one, are calm (`likeDraw.calm`): no escape of theirs fails, so that most statements give rows.

| `Refusal` | The call that follows |
| --- | --- |
| `write NOT LIKE` | `s not like 'a%'`, for `not s like 'a%'` |
| `write LIKE as a condition of its own` | `s like 'a%'`, for `(s like 'a%') = 1` |
| `write the operator for the function` | `s like 'a\%%' escape '\'`, for `like('a\%%', s, '\')` |
| `write LIKE for GLOB` | `s like '_%b'`, for `s glob '?*b'` |
| `write the range of a prefix` | `s >= 'ap' and s < 'aq'`, for `s glob 'ap*'` |
| `leave COLLATE out` | `s like 'A%'`, for `s like 'A%' collate nocase` |
| `give the value of a subquery as an argument` | `s like ?`, for `s like (select max(p) from marks)` |

To add a shape, draw it in `likeDraw` from the stream that `next` is given. Only the digest of `like` changes.

### LIKE in the model

[`JoinModel`](#the-model-of-joins) judges every generated select with a LIKE, and `OrWrite` every update and delete, as for [OR](#or-in-the-model). The code is in `likemodel.go`.

- **SQLite computes each LIKE itself.** The model writes the LIKE into its query as the statement has it, so the rows and the two errors of LIKE are SQLite's own.
- **The order of the operands is the engine's.** SQLite computes the pattern before the operand before LIKE, and the engine computes them in the order of the text. Where the pattern or the escape character is computed, `likeText` writes a CASE over the `typeof` of each operand first, which is never NULL, so that SQLite computes them in the order of the text and the first error is the engine's.
- **`likeConstants` checks a pattern and an escape character without a column** as the engine does, before the rows, or in an OR where a row reaches the LIKE. SQLite computes `null like p escape e` for it, with NULL for an operand of the row. `LikeConstants` gives the same texts for the checks that run without the model.
- **An engine that succeeds where one of the texts of `LikeConstants` fails is wrong,** whatever SQLite gives for the statement. `judgeJoin`, `checkFilterWrite`, and `judgeValues` say so.
- **`holdsLike` refuses what the model cannot hold:** a column of REAL or BLOB outside the operands of a LIKE and the select list. Elsewhere the model has the texts and the integers of joins alone.
- **`likeKinds` and `likeShapes` count** what each LIKE reached and how it is written: the rows that it lets through, leaves out as NULL, or alone leaves out, its place, and the type of each operand.

The same four tests use it. `HasLike`, `HasFilter`, and `FilterWord` are the helpers that tests outside the package need: a statement with an OR or a LIKE is one with a filter, and its kinds are counted under the word of its filter.

### Order of the rows

A sequence of `forward` writes each call as text (`forwardSequence` in `forward.go`). Its statements are those whose answer depends on the order in which their rows are read. s4ql reads such rows forward, so each has one answer.

- **The two tables,** `ledger` and `rates`, have the same columns. A sequence takes the reals of its rows from one of four sets. In two, small numbers stand beside large ones that cancel out, one set is of prices, and one overflows to an infinity in some orders. The integers are such that a running total overflows in some orders. An `h * -0.0` gives a zero of either sign.
- **A body** is a DISTINCT, a compound, groups, a window function, a LIMIT, a join, or another body. An aggregate, with and without GROUP BY, a DISTINCT, or a LIMIT reads it. The other statements are compounds of zeros, joins, and correlated subqueries that aggregate. A third of the groups are by an `h * -0.0` of the body, beside `min` and `max`. One body in six has a constant beside them, and one group in twelve is an arm of a compound.
- **Statements with one aim** (`forwardDraw.aimed`, about one select in four) have few clauses: a sum of a whole body of each kind, mostly in one group of every row, whose order then decides it more often than that of the few rows of a `g`; a sum of a body with a `row_number()`; a count of a body under a LIMIT; a condition on the key of a merged body; and a compound whose last arm fails, or is refused.
- **One select in twelve is a UNION of two arms of zeros under a LIMIT of one row,** in which the two zeros are one row. Another form, with a UNION ALL and a longer LIMIT too, is one in 24.
- **The sums of one select are all of reals or all of integers.** For an overflow in both, SQLite and s4ql name another one first.

The models of joins, bodies, compounds, and correlated subqueries judge the statements. They take reals for this profile, with every bit of a sum. `BodyModel.depends` and `CompoundModel.kinds` tell whether another order of the rows would give another answer, by giving the model the rows in reverse, and the checks count it: `answer that another order changes: aggregate over UNION`. So the counts say that a form is not only written but would show a wrong order.

`TestSequence_forward` checks that the sequences hold each form. To add one, draw it in `forwardDraw.statement` or `forwardDraw.body`.

### An order for every select

s4ql refuses a select whose rows can come in more than one order, as [the engine's README](../../../engine/README.md#the-order-of-the-rows) says. Three files here belong to that rule:

- **`ties.go` judges a select against the rule.** `Tied` reports whether two rows can be equal in every term of the ORDER BY and still differ, by the text and the tables alone. It is written in another way than the engine's rule: it takes two such rows, notes the columns that must have one value in both, and applies a list of rules until none adds a column. An error means that it does not hold the statement. `OpenRefusal` gives the message of the refusal with its offset, `OpenUnordered` or `OpenTied`, or `""`. `TiedBySigns` reports whether the rows tie only as `0.0` and `-0.0`. `InOrder` is the same test for the rows under a LIMIT, and also gives the unique indexes that the order needs.
- **`orders.go` gives the generated selects an order.** `Sequence.Next` passes each call through `orders.call`, which follows the changes to the tables and the indexes in the texts (`orders.note`). To a select whose rows can tie, it adds terms that leave none tied: the grouping terms, a key of each table, or the result columns by number or name. They come in any order, one in three descending, and half of the time as few as it takes. It leaves one such select in eight as it is, and one in four with a LIMIT, and at times it takes one term too many away, so that the checks meet the refusal. One in 32 without an ORDER BY gets `order by random()`, and so do most that no such terms close. A call with `Typed`, or with a `Form` that names LIMIT or ORDER BY, stays as drawn, and so does a LIMIT whose `Refusal` the profile means. `InTotalOrder` closes the text of a test in the same way, without a draw.
- **`randomorder.go` finds the random orders.** `OrderedAtRandom` reports whether a text is a select with `order by random()`. The checks compare the rows of such a select as a multiset, and those of every other in their order.

`ties_test.go`, `orders_test.go`, and `randomorder_test.go` have a table of cases for each. To change the rule, change `Tied` as well as the engine, and add a case.

### Each profile runs on seeds of its own

A test runs each profile on the seeds `p.Seed(0)`, `p.Seed(1)`, and so on, and keeps a tally for each profile. So a new profile runs on seeds that no other profile has. The other profiles write the same sequences as before, and their tallies do not move.

A profile is only added at the end of `Profiles`, or at its place among the others for a slot that none has. No profile is removed or moved. The slot of a profile is its place in the list, but `CTE`, `ValuesExprs`, `ReturningExprs`, `Like`, `InSubquery`, `Keys`, `TextFns`, `Windows`, `AddColumns`, `Unique`, `CorrelatedSubqueries`, `Union`, `ForeignKeys`, `BodyJoins`, `UniqueOrder`, `Params`, `InsertSelect`, `Schema`, `JSON`, `Crossed`, `Forward`, `InLookups`, `KeyUpdates`, `AlterRename`, `DropColumns`, `Ordered`, `InsertErrors`, `Nested`, `Snapshots`, `BodyAnswers`, `UnionOrder`, `InsertOrder`, `LimitText`, `BodyChain`, and `Accesses` set their own, 28, 29, 30, 31, 32, 33, 34, 35, 36, 37, 39, 40, 41, 42, 43, 46, 47, 48, 49, 50, 51, 53, 55, 56, 57, 58, 59, 60, 62, 63, 65, 66, 67, 68, and 71, since they were built side by side. The seeds of a profile are those of its slot. If a profile moves, it gets other seeds, and every number that is pinned for it moves. There are three times `Slots` slots, more than the profiles, so a new profile takes a slot that is free. Pieces of work that are built side by side each name a slot of their own, so that none takes the slot of another when they are merged in another order.

A seed whose slot is free writes a sequence of `mixed`. When a profile takes the slot, the seed writes a sequence of that profile. The tests that pin numbers take their seeds from `Profile.Seed`, so they run no such seed.

### Keys of several columns

A sequence of `keys` does not go through the `Generator` either. `keySequence` in `keys.go` writes each call as text. `lines` has a key of two or three columns and `links` one of two, of integers and texts, and `owners` one of one column. Each sequence shuffles the columns of each table and those of its key, so the two orders differ in most.

- **The values are few,** 1 to 4 for an integer and six texts, so that rows share the first columns of a key, and an insert meets a key that exists.
- **`keyDraw.conditions` draws the shapes of an access:** every column of the key, the first of them, those with a range on the next, a later column alone, and `in`.
- **`keyDraw.join` joins two of the tables, or all three one time in three.** It looks up each table after the first by every column of its key or by the first ones, from columns of the tables before it and from values.
- **`keyDraw.twins` is one join in eight:** a table with itself in the order of its key. A third are by every column of the key, so that a lookup that takes the first row with the first column of the key loses a row. The others are by the first column, so that a row finds several.
- **A third of the selects with a DISTINCT** are of the first column of the key over every row, in its order.
- **`keyDraw.refused` draws a form that s4ql refuses** and queues a statement in a form that runs.

`JoinModel` judges each query, also one of a single table, but one with DISTINCT or `count(distinct x)`, which have models of their own. The checks compare the writes with SQLite as they do for every profile.

### Added columns

A sequence of `addcolumn` does not go through the `Generator` either. `addSequence` in `addcolumns.go` writes each call as text, for the tables `c` and `E`, and follows which columns each table has as if every statement succeeded.

- **Of 40 calls, ten add a column,** two drop a column or are a form that s4ql refuses, twelve change rows by an insert or an update, three delete some, one empties the table and then adds a column that only an empty table takes, two create the table again, one drops it, two create an index on an added column or drop it, and seven read.
- **A column** has a default that is a literal one time in two, and else none, NULL, or an expression, each with NOT NULL and without. One in sixteen has a name that the table has, and a few are a key or have a default that is not constant.
- **The names are eight, and their first letter says the class,** so a column that is dropped with its table comes back with another default, and the two tables have columns of one name.

SQLite reads the older rows by the same rule on both sides of a comparison: the rows of the oracle and those of the cache are padded by the same code. Two things check it from outside.

- **The model.** `RuleOfAdd` in `addcolumnmodel.go` gives what a statement does from what the database holds, in Go: the first error in SQLite's order, the refusal of an emptied table, and the value that each older row has. `TestRuleOfAdd` holds it to SQLite for each column on each table.
- **The twin.** The oracle holds a second database. Where the first adds a column, the twin makes the table with the column from the start and fills it again from its own rows, with the value of the model. It then runs every statement of the sequence, and must give the same.

### Uniqueness

A sequence of `unique` does not go through the `Generator` either. `uniqueSequence` in `unique.go` writes each call as text. `users` and `seats` have one to three sets of unique columns each beside the primary key, some of which share a column: constraints on a column, constraints after the columns, before the primary key or after it, and unique indexes. The column `k` of the key is `int` or `integer`, since SQLite makes the index of a key of one `integer` column last. Each sequence shuffles the columns.

- **The values are few,** six for a unique column, with NULL one time in five where the column takes it, so many writes meet a row that has their values. About one insert in five has two rows that meet each other.
- **`uniqueDraw.conflict` draws every clause of an upsert:** DO NOTHING without a target, and DO NOTHING and DO UPDATE on the key and on each set, whose SET now and then gives the row another key or other unique values.
- **`uniqueDraw.chain` writes an update that depends on its order:** it gives each of two rows the values of the next. It fails in one order of the two rows and runs in the other, and the index `users_n`, if the table has it, gives them in another order than the key does.
- **`uniqueDraw.swap` exchanges values** through ones that no row has, or gives the values of a deleted row to a new one, in one call of several statements. In a transaction, the commit then holds rows that take each other's values.
- **`uniqueDraw.index` drops a unique index and creates it again,** which fails where two rows have its values by then. It also drops the index of a constraint, which SQLite refuses.
- **`uniqueDraw.refused` draws a form that s4ql refuses** and queues a statement in a form that runs.

`JoinModel` judges each query, as for `keys`. SQLite judges the writes. An update that sets a unique column (`SetsUnique`) changes its rows in the order that the rules of s4ql give, and the checks make SQLite change them in that order.

### Foreign keys

A sequence of `foreignkeys` does not go through the `Generator` either. `foreignSequence` in `foreignkeys.go` writes each call as text. `firms`, `units`, and `staff` have the same columns, in an order that each sequence shuffles, and up to three keys each, of one column or two. Each key references the table itself or one that was created before it. In one sequence of three, an added column of `firms` references `units`, which closes a circle.

- **The rows are few,** six in each table, and their columns hold the numbers of rows, so that many writes find their parent and many do not. A column of a key takes NULL now and then.
- **`foreignDraw.insert` writes rows that need each other** in one statement, in any order, and `foreignDraw.conflict` draws the clauses of an upsert.
- **`foreignDraw.update` sets columns that reference, that are referenced, and both,** and now and then those of no key.
- **`foreignDraw.several` writes a text of several statements:** a chain of rows and its delete, and the move of the children of a row to another.
- **`foreignDraw.schema` drops a parent, a child, or the unique index that a key needs,** and creates `others` and `extras` with a key that no parent serves. What s4ql refuses there depends on the tables of the moment.
- **`foreignDraw.refused` draws a form that s4ql refuses** and queues a statement in a form that runs.

`KeyRefusal` is the rule for the statements on the schema. It reads the tables through `ForeignSchema`, which each check implements on SQLite. SQLite judges the writes.

### Dropped columns

A sequence of `alterdrop` does not go through the `Generator` either. `dropSequence` in `dropcolumns.go` writes each call as text, for the tables `parts` and `Crates`, and follows which columns each table has as if every statement succeeded.

- **Each table has three to six columns besides its key,** in an order that the sequence shuffles, with the key anywhere among them. Now and then a `unique` holds one or two, or a `foreign key (...)` after the columns one, and up to two indexes hold others. Up to three reference the table `hub`, or the key of their own table, many with an action, so that the actions of the keys that are left are checked too.
- **Of 52 calls, eleven drop a column,** four create an index, drop two columns that it does not hold, and add the second one again with its type (`dropDraw.dropSeveral`), four add one, seven insert, five update, three delete, two delete from `hub`, one inserts into it, two create an index or drop one, one drops the table and makes it again, one runs the setup again, and eleven read.
- **Of 24 drops, one names a column that is not there,** one the key, one a column that was dropped before, and one a column of `hub`. The others mostly name a column that nothing holds or an index does. Where an index does, the drop of each index and the same drop again mostly follow.
- **After half of the drops comes an `add column`,** mostly of a dropped name, with any type and any default, now and then in the same text, and then a read of the table. An index of the columns that are left follows one drop in three, since the drop has moved their positions.

`RuleOfDrop` in `dropcolumnmodel.go` gives in Go what a statement does: SQLite's error, s4ql's refusal beside the error that SQLite gives there, or the position of the column that goes. `TestRuleOfDrop` holds it to SQLite. The checks compare the rows before and after a drop, so that each row keeps its other values.

### Errors of inserts

A sequence of `inserterrors` does not go through the `Generator` either. `insertErrorSequence` in `inserterrors.go` writes each call as text. `e` has a key, a column that is NOT NULL or not, with a default or without, a text, and a unique column, and `f` a key of text. `nope` is never there.

- **`insertErrorDraw.wrong` puts an error into the text** at the odds of its place, and notes its name in `Call.Errors`. A text can have several, so the check sees which SQLite gives. The errors are in the numbers of values, the table, the list of columns, the names in VALUES, the number of values against the columns, the conflict target, DO UPDATE, and RETURNING. A first row has more than 2,000 values now and then.
- **A value is a CAST** in some rows and inside another expression in others, because a CAST in the first row changes the order of the errors.
- **`insertErrorSequence.refused` draws one of the refused forms of INSERT,** and queues the insert in a form that runs.

SQLite judges the error, with its text, its codes, and its offset. `InsertErrorKinds` counts each error by what else was wrong in the text.

### Snapshots

A sequence of `snapshots` does not go through the `Generator` either. `snapshotSequence` in `snapshots.go` writes each call as text. It aims at what a database holds, not at what a statement can say, so its statements are plain and its tables are not.

- **`stock` has ten columns,** two of each type, in an order that each sequence shuffles. Its key has one to three of them, in another order than the table's. Up to four constraints of uniqueness come before or after the key, and any column can have `not null` and a default, constant or computed.
- **`moves` references `bins`,** by its key and by a unique column, and itself, with each action of ON DELETE.
- **`bulk` gets 10 to 39 rows at a time,** so that a snapshot with small parts has many of them. `blank` rarely has a row.
- **`snapshotDraw.addColumn` adds columns to tables with rows,** mostly with a default, which the rows there read from then on.
- **The values are edges of their types,** such as the largest integer, an empty blob, and a text with a quote.
- **The setup comes again now and then,** since a table can be dropped, and a transaction rolled back.

SQLite judges the writes as for `foreignkeys`. What makes the profile one of snapshots is in the checks: see [the README of the engine](../../../engine/README.md).

### Orders by a unique set

A sequence of `uniqueorder` does not go through the `Generator` either. `uniqueOrderSequence` in `uniqueorders.go` writes each call as text. `people` and `rooms` have unique constraints and unique indexes of one column or two, some of which take NULL, in a drawn order of the columns, and indexes that are not unique.

- **The values are few, and three in five of a column that takes NULL are NULL,** so an order that holds a unique column with NULL, or the first column of a pair, ties rows in most tables.
- **`orderedDraw.terms` draws the order of each table:** a whole unique set, its first column, the columns of a set that a body shows where it hides another, the key or a part of it, or any column, with other columns beside it.
- **The bodies are of a table or a join, one in five with DISTINCT,** and a SELECT DISTINCT reads a table, a join, or a body. The subquery of a select can be a join too, which `JoinModel` judges.
- **A join in four, and more under a `row_number()`, aims at an order that needs two indexes:** `people` left join `rooms`, ordered by a unique set of each where the table has one without NULL (`uniqueOrderDraw.whole`). The set of `rooms` does not tell the people without a room apart.
- **`orderedDraw.ordered` draws an order that can tie and one that cannot.** An order that can tie comes as a call with `Refusal`, and then with the key, or with a unique set without NULL that no DROP INDEX takes away.
- **Six calls in 42 are a SELECT DISTINCT,** one in three of a join.
- **A unique index is dropped, made again, and made without UNIQUE.** A statement that needs it comes before and after with `followsDropped`. A roll back can bring the index back, so that one may run as well.

`JoinModel`, `DistinctModel`, `WindowModel`, `BodyModel`, and `CompoundModel` judge the queries. They take the unique indexes from the database of the oracle (`TableIndex.Unique`) and ask [`InOrder`](#an-order-for-every-select) whether the order under a LIMIT is total, and `TellsApart` for that of a window. Each compares the refusal with that of the rules, and gives the indexes that the event must name: those without any one of which the order can tie.

### Limits that the text decides

`limitTextSequence` in `limittexts.go` writes each call of `limittext` as text, over `lines`, with the key `(g, d, k)`, unique sets with and without a column that takes NULL, and the REAL `r`, and `stock`. The column `t` of `lines` differs in every row, so a statement that shows it shows which of the tied rows it took.

- **A statement starts as one that the rules decide.** `decide` takes a unique set and pins some of its columns in the WHERE and puts the rest in the ORDER BY (rule 1), or lists only what the order and the pins fix (rule 2).
- **`loosen` changes it at one place,** where the rows can tie then: a pin becomes IS NULL, IN of one value, a side of an OR, a range, or a comparison of two columns, it goes to the ON of a left join, a column of the set is left out, or the list gets a column that is not fixed, or a REAL. The changed statement comes as a call with `Refusal`, and the one that it was made from follows it.
- **A correlated subquery that is refused comes again with a column of the statement around it as its list** (`limitDraw.showing`), as a result column, on a side of a comparison, or for IN. That column is the same in all rows of the subquery, so it runs. Nothing is drawn for it, so the rest of the sequence is as it was without it.
- **Two joins in three are left joins,** and a pin of a left join goes to its ON one time in three when `loosen` changes it, which pins nothing there.
- **The generator states the rules itself.** `decided` works on what was drawn, not on the text, so a call with `Decided` that is refused fails the check, and so does one with `Refusal` that runs. `JoinModel`, `DistinctModel`, `WindowModel`, and `BodyModel` judge the same from the text, by `ties.go`, and by `limitmodel.go` for a scalar subquery, and the engine by `pins.go`: several writings of the rules.
- **`Call.Decided` says what decides the statement,** and names the kind that the run counts when it succeeds.

### Lookups by IN of a list

A sequence of `inlookup` has the tables of [`keys`](#keys-of-several-columns), with more rows of `owners` and an index or two on it, and `keySequence.lookup` in `lookups.go` writes its calls. `lookupDraw` embeds `keyDraw`, whose hook `where` gives it the conditions of each statement.

- **`lookupDraw.in` draws the list:** one to five values, eight, or twenty, in any order, some of them twice, NULL, and values that no row has, each a literal, an argument, or a constant that is computed.
- **`lookupDraw.conditions` draws what the choice depends on:** IN on the first column of a key, after columns that `=` holds, and before one with `=` or a range; two INs, on one column or on two; `=`, a range, or `not in` on the column of the IN; and a division, whose error a row that the IN leaves out does not give.
- **`lookupDraw.along` orders by the columns of the key or of an index that has the column of the IN,** or by their reverse, now and then under a LIMIT, so that the order comes from the lookups and no sort hides it.
- **`lookupDraw.rows` looks up four to eight keys of `owners`,** in the order of another column.
- **`lookupDraw.update` moves rows to another value of the list,** which a loop that reads while it writes would meet again, and `lookupDraw.insert` writes upserts with an IN in the WHERE of DO UPDATE.

`ChosenAccess` and `JoinModel` judge each query, and `LookupKinds` names what a statement and its event reach. `TestDifferential` and `TestConn_differential` also compare each query with the same one by a scan of every row in the engine.

### The rules of access

A sequence of `access` has the tables of [`inlookup`](#lookups-by-in-of-a-list), an index on each that holds two columns outside the key, and more rows with NULL. `keySequence.access` in `accesses.go` writes its calls, and `accessDraw` embeds `lookupDraw`.

- **`accessDraw.end` draws a `min` or a `max`** of a column of an index, after columns that `=` holds, with a range on it, with NULL at its end, and with a condition that the index does not decide. One that comes close has another aggregate, a GROUP BY, a DISTINCT, or a computed argument.
- **`accessDraw.ranges` draws an OR of ranges of one column:** two to four sides, each an `=`, an IN, a range with one bound or two, or `is null`, that overlap, touch, hold each other, or hold nothing. One that comes close has a side of another column or none of the key.
- **`accessDraw.covered` draws a select of the columns of an index and the key,** and now and then one column more, in the list, the WHERE, or the ORDER BY.
- **Conditions that divide by a column** stand beside each of these, so that which rows are read decides whether the statement fails.

`ChosenAccess`, `Ends`, and `JoinModel` judge each query, and `AccessKinds` names what a statement and its event reach. `TestDifferential` and `TestConn_differential` also compare each query with the same one by a scan of every row in the engine.

### Parameters

A sequence of `params` does not go through the `Generator` either. `paramSequence` in `params.go` writes each call as text, on the tables `p` and `q` of five rows each. The profile has what no other sequence can say with a plain `?`.

- **Of 20 calls, twelve are one statement,** one a text of two or three statements, three have wrong arguments, two are refused, one runs a statement of the setup again, and one reads the table `p`.
- **`paramDraw.statement` draws the statement with a place for each parameter.** Two times in three an integer is a parameter that the statement has already, so one parameter stands in several clauses, in a subquery that reads the row around it, and in both arms of a compound. Some statements give an error of SQLite, or of the evaluation, or for the type of an argument (`Call.Mistyped`).
- **`paramDraw.lastInside` ends the statement with its subquery,** which reads the row around it and has the last parameter.
- **The text has two forms.** `Call.Src` has a plain `?` at each place, which the rules and SQLite judge, and `Call.Typed` is the same statement with numbers or names, which the engine runs.
- **`paramDraw.group` draws terms that are the same only because their parameter is one,** as in `select n + ?1, count(*) from p group by n + ?1 order by n + ?1`. No statement of plain `?` says this, so `Typed.Direct` is set, and the checks compare with SQLite's answer to the text itself.
- **`paramDraw.wrong` draws wrong arguments:** too few or one too many, no argument of a name, an argument of another name or of a name in another case, a name twice, arguments with and without names, and names for numbers. `Call.Wrong` is the exact error, `Call.Fault` says what is wrong, and `Call.Named` has the names.
- **`paramDraw.refused` draws a parameter that s4ql refuses** and queues a statement in a form that runs.

| `Refusal` | The parameter |
| --- | --- |
| `write one kind` | A parameter of another kind than the others |
| `write the number without 0` | `?01` |
| `write : for #` | `#a` |
| `write a name of ASCII letters` | A name with another character |
| `write numbers for names of digits` | `$2` before `$1` |

To add a form, draw it in `statement`, or for a refusal in `refused`. Only the digest of `params` changes.

### Other parameters in every profile

Every other sequence writes a plain `?`. `Retype` in `typed.go` writes such a text with numbers or names, so that every profile also checks those, and no rule or model has to know them.

- **Three texts in four are rewritten,** by a hash of the text and a salt, so no draw of a sequence moves. The two instances of a pair have different salts, and so can run one statement with other parameters.
- **`Typed` is what `Retype` gives:** the text `Src`, the order of the arguments (`Takes`), and their names. The kinds, `TypedKinds`, are `numbered`, `named by name`, and `named by position`.
- **Numbers come in any order,** and one text in three with numbers has one that no parameter has. Names differ in their case alone, and one is the start of another. Some are names of digits, in the order of the text.
- **Two parameters become one** where their arguments are the same value and one query compares both with the same column, or they are values of one column of the rows of an insert, so that a refusal of the argument for its type says the same of both. They stay two everywhere else, and where SQLite compares terms, as in the select list and GROUP BY, and in a text with a CTE or a subquery in FROM.
- **A statement with refused or miscounted arguments** gets each parameter once, in order and by position (`strict`).
- **`Typed.Message`, `Typed.Text`, and `Typed.Offset` turn an answer back** into that of the plain text: an error, its offset, and an annotation. So every rule judges the plain text. What a message says wrong of the parameters stays in it, so the rule fails: an argument by its number where it has a name, or another first parameter without an argument. `TestTypedOf` in the engine checks this.
- **The oracle also prepares the typed text,** and compares the count and the names of its parameters with SQLite's (`oracle.checkTyped`).

The differential tests and the simulation of the engine rewrite the calls through `typedOf`, and the driver check through `pair.typed`.

### Renames

A sequence of `alterrename` does not go through the `Generator` either. `renameSequence` in `renames.go` writes each call as text, for the parent `p`, its child `c`, and `E`, which references itself. It follows the names as if every statement succeeded and no transaction was rolled back, and one call in ten creates the parent and a table again under their first names, so that a wrong guess does not last.

- **The columns have every role that a name can have:** in the key, in a `unique` constraint and a unique index, in an index, with a default, in a foreign key, and in the columns that one references.
- **`renameDraw.other` draws the new name:** another case, a name of its own, a quoted one with a space, a keyword or a letter that is not ASCII in quotes, or the first name of another column, table, or index, which often still has it. A name that is not the first goes back to it more often than not.
- **`renameSequence.exchange` gives two columns or two tables each other's names,** by three renames, mostly in one text, and `renameSequence.reused` creates another table under the name of a renamed one. In a transaction, any other order of these gives other names.
- **`renameDraw.use` follows a rename with what the role of the column does:** an insert that leaves it out, a conflict on it, or a condition that its index serves.
- **`renameSequence.alone` makes a fourth table `w`** with an index, a unique set, and a default, and renames it or a column in the same text. Two of the three statements that need these by the new name follow. It runs whatever the names of the other tables are.
- **One statement in twelve names a table by the name before,** and one in sixteen a column.
- **Every name is of one class in every table,** integers or texts, so that a value fits where a name is not of the column that the sequence follows.

`RuleOfRename` in `renamemodel.go` is the model: the first error in SQLite's order, and the names after the statement. The checks compare the engine and SQLite with it, and then the names and the rows that SQLite holds. `JoinModel` judges each query, as for `keys`, and SQLite the writes, as for `foreignkeys`.

A sequence of `fkupdate` comes from `foreignSequence` too, with `updates` set.

- **The keys come in any order, as those of `foreignkeys` do,** with their column or after the columns, and the first table gets one by ALTER TABLE now and then. The rows that a cascade leaves can depend on SQLite's order of the keys, which s4ql follows.
- **`uncross` leaves ON UPDATE CASCADE out of a key with which another would give a column the values of two columns,** which s4ql refuses. `foreignDraw.schema` declares such a pair on purpose, and `KeyRefusal` judges it.
- **`foreignDraw.change` updates a column that a key with ON UPDATE CASCADE references,** in one row, in some, or in all, mostly by a number, so that the new value of one row is often the old value of the next.
- **`CascadeKinds` names what the cascades of an update can do,** from the keys of the tables. The checks count them only for an update that cascaded.

### Nested names

A sequence of `nested` does not go through the `Generator` either. `nestedSequence` in `nested.go` writes each call as text, on the tables of `joins` and on `tags`, whose columns have names of their own.

- **`nestedDraw.named` puts one name in one clause of a subquery of IN over a join:** the list, an expression of it, ON, WHERE, GROUP BY, HAVING, or ORDER BY. `nestedDraw.name` draws whether two tables have it, one, the statement alone, or none. Most subqueries also name a column of the statement with its table. One in three with a wrong name also orders or groups by a column of the statement, which s4ql refuses after SQLite's error of the name.
- **`nestedDraw.pending` puts a missing name in a test for NULL,** after which SQLite goes on to some of the names behind it: in NOT EXISTS, EXISTS, IN, values, and, beside a column of the statement, LIKE and GROUP BY.
- **`nestedDraw.grouped` draws a scalar subquery with GROUP BY and ORDER BY,** most often in a statement without FROM.
- **`nestedDraw.returned` draws a RETURNING with a branch that fails and that no row takes.**
- **`nestedDraw.distinct` draws the two forms of DISTINCT,** and one in a subquery of IN whose list and ORDER BY repeat an expression with a column of the statement. `nestedDraw.refused` draws two such expressions that differ in the table of one name, which are one term where the subquery has no such column.
- **`nestedDraw.refused` draws a form that s4ql refuses** and queues a statement in a form that runs, where one statement does it.

There is no model. No statement of the profile fails for a row, and s4ql refuses the selects whose rows can tie. So for the others SQLite's answer is the only right one, and the checks compare the error with its offset, the rows, the count of changes, and the event. `Call.NestedKind` names what a statement reached, by its form and its end.

### Two features in one statement

The other profiles draw what their model holds, so where two features meet, few of them drew anything. `crossed` draws what no model holds. `crossedSequence` in `crossed.go` writes each call as text, on `goods`, with a column of each type, and `parts`.

- **The form is drawn first** (`crossedDraw.query`, `crossedDraw.write`): a select, a join, a left join, a body in FROM, `distinct`, a window, groups, an aggregate, or a subquery, or an update or a delete. `CrossedForm` names it, and each check requires each form with rows, an error of evaluation, `string or blob too big`, and a refusal.
- **Its WHERE has one to three conditions,** each an AND or an OR of others, to a depth of two (`crossedDraw.condition`). One in several fails for some row (`crossedDraw.failing`): a division, a sum, a product, a long text, `like` with a wrong ESCAPE, an IN of a list, `abs`, `case`, or `coalesce`. Others never fail, so what stands before and behind an error differs from one statement to the next. One WHERE in fourteen has a comparison that the types refuse.
- **The columns hold what makes them fail:** many zeros and NULLs, 1e308, and now and then a text of which two are longer than `LengthLimit`.
- **A write fails after its first rows** where one row in several has a long text and the SET adds another, and the WHERE is absent or true for most. One update in six makes a text that is too long for the keys above 2 alone, so that it fails after the keys 1 and 2 where the table still has them.
- **Four statements in ten come from a second stream,** so that a change of theirs leaves the others as they are. They read `zeros` too, whose reals are often `0.0` or, [times their sign](#the-two-zeros), `-0.0`:
  - joins of two bodies with a window function (`crossedDraw.bodies`), whose values fail for some row, so that a column that the window does not carry loses an error,
  - joins with a `union all` (`crossedDraw.unions`), whose equal rows differ in the sign of a zero alone, under a LIMIT, a `row_number`, DISTINCT, GROUP BY, an aggregate, or a UNION, also through a compound and a body around it, and one in four of them with a first row that finds its row in the second arm alone (`crossedDraw.armsLate`),
  - groups by a difference that can be `-0.0` or not, and by a column of a body that fails for one row of the group (`crossedDraw.groups`), beside calls of `min` and `max` of which one decides on the row, also of one value under two names of a body that joins tables (`crossedDraw.twoCalls`),
  - groups by such a column without a `min` or a `max`, over a body with a DISTINCT, a `row_number`, an ORDER BY, a GROUP BY, or a `union all`, whose first row then decides (`crossedDraw.firsts`), one in three of them over a DISTINCT or an ORDER BY with a LIMIT alone,
  - a DISTINCT of a zero, or the first of those that tie under a LIMIT, over a body (`crossedDraw.signs`),
  - groups by two names of one value (`crossedDraw.records`), whose text SQLite's record has twice.
- **Their refusals and answers have rules of their own:** `UnionJoinRefusals`, `ExtremeCallRefusals`, `ComputesGroups`, and `GroupsRepeated`.

### The two zeros

Every check compares zeros to the bit, and says when s4ql must fail for one.

- **Both zeros reach every profile with a REAL column.** A stored value is 0.0. `signs.go` gives a table a column `sg` of 1 and -1, and a select reads the real times it. Now and then a write brings a -0.0, as a literal, an argument, or a computed value.
- **A write of -0.0** (`negativezero.go`): `NegativeZeroChecks` gives each REAL column of a `create table` and an `add column` a CHECK that fails for -0.0, so SQLite itself says when the write fails, at which row, and for which column. `WithoutNegativeZeroChecks` takes them out of a text that SQLite gives back.
- **A zero that the order decides** (`openzero.go`): `OpenZerosOf` writes the statement so that SQLite reads each table, body, and arm in another order (`OpenZeros.Text`). `OpenZeros.Judge` runs a number of those, and says that the failure is due where two of them give rows that differ in the sign of a zero alone. A run that s4ql fails for gets up to 20,000 orders, any other one 4, and a write in the differential test of the engine 24. It is unsure for a `do update` with a subquery, whose text holds no order.

### The order of a UNION beside a UNION ALL

`unionorder` draws selects whose answer is that of one order of the rows that they read, or of every order. `orderSequence` in `unionorders.go` writes each call as text. Its table `m` has zeros of both signs and integers of which two overflow, and no index, so SQLite has one order for its rows.

- **Eleven statements in twenty-four read a compound with a UNION ALL after a UNION** (`orderDraw.mixed`), whose rows SQLite sorts in a body: through DISTINCT, `min`, `max`, `group by`, a `sum`, or a UNION. One in five of them is the statement itself. An arm can be a group by `z * 0.0` beside `max(k)`, whose zero the sort of the arm decides.
- **Six read a body with a join of a UNION ALL** (`orderDraw.joined`), mostly for the `sum` of its integers.
- **Four group by a long text** (`orderDraw.repeated`), under two names, or twice in the list and in the ORDER BY. The groups of `texts` can come out of an index in another order than that of the ORDER BY.
- **The others are writes to `m`.** `OrderForm` names the form of a select for the counts.
- **A check judges each by its text,** as it does those of [two features](#two-features-in-one-statement) (`Profile.JudgedByText`). `AddingCalls` says which sums s4ql adds in any order, and `AnyOrder` writes each of them so that SQLite fails where some order overflows. `SortsApart` writes the ORDER BY so that SQLite sorts the groups for it, and `Unordered` leaves it out. Rows of ordered groups for which SQLite has `string or blob too big` with the ORDER BY alone fail the check, where another sort lets them pass.

### The order of the rows of an insert and of a body

`insertorder` draws statements whose answer, or whose table, is that of one order of rows. `insertOrderSequence` in `insertorders.go` writes each call as text, on a table `m` whose rows share the values of `g`. In one sequence of four, `m` has an index, by which SQLite can read it. `m` then has no zeros of both signs and no numbers whose sum follows their order, so that the order shows in the rows that meet alone.

- **Thirteen calls of twenty-four are an insert with ON CONFLICT** (`orderDraw.insert`, and `orderDraw.moved`, whose DO UPDATE sets a unique column of rows that differ in it) of the rows of a table, a UNION, or a UNION ALL, into a table with one unique set or two. One in 24 of them reads a UNION ALL that gives its rows twice, with a `randomblob` in the WHERE and sometimes in the list too. A read of the table follows each, and then a delete, since the rows that are there would hide the order of the next.
- **Eight are a select over a body** (`orderDraw.settled`) with a `row_number()`, a DISTINCT, a GROUP BY, or a compound of them, which shows the order of its rows in a `min`, a `max`, a sum, a DISTINCT, or a group. The others are writes to `m`.
- **`InsertOrderForm`** names the form for the counts.
- **A check judges each by its text,** as for `unionorder`. `MeetRefusal` says which insert s4ql refuses since two rows can meet in an order that nothing decides, and `Meets` whether a message is that refusal. An insert that is refused without a reason fails the check, and so does one that runs with one. `OpenRefusal` does the same for RETURNING.

### Chains of bodies

`bodychains` draws the compositions that a rule for one body does not see. `bodyChainSequence` in `bodychains.go` writes each call as text, over a table `m` with a zero of each sign and integers whose sum overflows in some order, and a table `p` with a key of two columns.

- **A chain** (`bodyChainDraw.chain`) has mostly two to five bodies, some longer. Each reads the one before it, or a table, and is a selection, a DISTINCT, a GROUP BY, a window function, a join, a compound, or an ORDER BY with a LIMIT. It is a CTE or a subquery in FROM. The select around it shows the order of the rows in a `min`, a `max`, a DISTINCT, or a group, or adds them.
- **Two selects of five are over groups** (`bodyChainDraw.known`) whose order SQLite takes from what stands around or in them, or cannot: over an ordered body behind another or behind a join, beside a condition or an EXISTS, over the arms of a UNION ALL, and beside a window function in an arm. Each planted bug of that order has a draw of its own.
- **An insert** writes the rows of such a select into `d`, some of them with ON CONFLICT and with rows that a zero alone tells apart.
- **An upsert of `parents`** (`bodyChainDraw.cascading`) sets the column that `children` references with ON UPDATE CASCADE, from a select that reads `children` or not.
- **`BodyChainForm`** names the form and the number of bodies for the counts.
- **A check judges each by its text,** as for `insertorder`. `BodiesTiedRefusals` says where s4ql may refuse a LIMIT over a body, since its rows can tie, and `CascadeRefusals` which upsert it refuses.

### The order of a sum of reals

`orderedsums` draws the calls whose rows must come in one order. `orderedSumSequence` in `orderedsums.go` writes each call as text. The reals of `prices` and `parts` are 1e100, 1e60, their negatives, 1.0, and 3.0, beside zeros of both signs, NULLs, and integers near the limits.

- **The reals stand in an order that shows** (`turningReals`): they add up to another sum from the last key to the first. SQLite's sum is compensated, so two thirds of the orders of the six give the same one both ways, nine in ten orders of five do, and every order of four. The six are one group of `prices`, `g = 1`, and mostly one of `parts`.
- **One insert fills each table,** so that the calls of a caller are mostly selects. When it comes again, it undoes the writes between.
- **An insert of sums** empties its table after a select of it. One in four runs again before that, and meets the keys of the first.

- **A call** (`orderedSumDraw.call`) mostly has an ORDER BY that ends in the key or orders by the summed REAL itself. One in several leaves rows tied, or has no ORDER BY, and is refused for reals.
- **It stands in every place that has one:** the list, HAVING, ORDER BY, a scalar subquery, a correlated one, a body, a join, a select with `count(*) over ()`, and an insert.
- **`OrderedSumForm`** names the place for the counts.

### The rows of a select

`roworder` draws the selects of the rule that the rows of a select come in one order. `rowOrderSequence` in `roworders.go` writes each call as text over two tables, `cards` with the key `k` and `marks` with a key of two columns, whose other columns tie, and whose reals are mostly zeros of both signs.

- **A select** (`rowOrderDraw.ordered`) has an ORDER BY from one of two lists: the orders that leave no two rows tied, and those that lack a part of the reason, such as a term of the key or of GROUP BY, or a result column of a DISTINCT. One in sixteen has none. One in four has a LIMIT.
- **The reasons** are those that `docs/todo/row-order.md` lists: a key, a unique column that a condition keeps from NULL, a column that a condition pins, an equality of a join, the ON of a left join, the groups, the columns of a DISTINCT and of a compound, and the number of a `row_number()`. The text of a tied select says which part it lacks.
- **The numbers of two zeros** (`rowOrderDraw.numberedZeros`): a `row_number()` over a UNION ALL whose equal rows differ in the sign of a zero, at the statement, in a body, and over a join, beside the zero or beside a value that is the same for both.
- **Draws of `randomblob` over equal rows** (`rowOrderDraw.redrawn`): in a WHERE or an ON, which leave the rows that pass the same, and in the list or the ON of a left join, which can tell them apart.
- **Equal rows that only a `randomblob` tells apart** (`rowOrderDraw.drawnTies`): one select in fifteen, whose ORDER BY has every other column, and which is refused.
- **`RowOrderForm`** names the form for the counts.
- **A check judges each by its text,** in every profile that draws a sum. `AddingCalls` in `callorders.go` lists the calls that add, and says of each whether it can be a real and whether its rows have one order. It decides the second by asking whether a LIMIT under the same ORDER BY would be settled (`AddingCall.Limit`), by rules of its own. A call of reals that can tie must be refused with `AddingCall.Refusal`, and no other call may be. What runs is compared with SQLite in every bit.
- **`AnyOrder`** writes a sum of integers whose order is open so that SQLite fails where some order of its rows overflows. **`Reordered`** turns the ORDER BY of the calls or leaves it out, by which a check counts the statements whose answer the order decides.

### Rows in an order, and errors after rows

`ordered` aims at the order of the rows, and at those before an error. `orderedSequence` in `ordered.go` writes each call as text, on `items`, with a column of each type, and `notes`, whose `item` is the key of one. Both have six rows or more, so that most statements reach several.

- **A write with RETURNING** (`orderedDraw.returning`) has a WHERE with an OR, a LIKE, IN of a subquery, a correlated subquery, an expression, or a plain comparison, which holds for several rows and leaves some. An insert has its keys in no order. `OrderedForm` names the form, and each check requires each with several rows.
- **A select that fails** (`orderedDraw.failing`) has an operator that fails for a row in the middle, with and without ORDER BY and LIMIT.
- **A select of groups** (`orderedDraw.groups`) has a division by an aggregate, or a sum with one, that fails for one group of several. Where the groups are streamed, those before it come first; where an ORDER BY of an aggregate sorts them, the error comes alone, and under a LIMIT only if the group is among the best so far when it arrives (`GroupResult.spoolResults`).
- **A join or a correlated subquery** (`orderedDraw.typed`) shows REAL and BLOB columns, which `JoinModel` holds. One in six of these shows the BLOB beside a count of a correlated subquery.
- **`Call.Lookup`** names the index that a call needs, since a table that comes back in a transaction can lack it. `Call.Unserved` then takes the refusal that names that index, and no other.

### The whole message of a refusal

A model gives the message of a refusal without its offset, and `refusedWith` in `refusals.go` compares the whole of it, but for the case of the names and their quotes. A call that a sequence draws for its refusal has the name of the form in `Call.Form`, which `RefusedForm` finds for a message in [`stmt.Refusals`](../refusals.go). `NameRefusal` gives the one refusal of a name that comes first, among those of all subqueries and of the statement around them, as the engine picks it.

### The judge of a text

`Raise` in `raised.go` reads any statement that the parser takes, and lists the operators in it that can have an error in s4ql where SQLite gives a value, NULL, or another error. `Raised.Text` writes the statement again with each of them, or some, in a `case` that raises: SQLite then runs the statement and says whether a row reaches the operator with such a value. The conditions of a WHERE stand in a `case` as well, so that SQLite tests them in the order that s4ql has. The rest of the text stays as it is, so it needs no model of the features in it.

- **`RaisedForm`** says which operators raise, and what else SQLite must do as s4ql does: test the conditions with one value for the statement first, read each row of an EXISTS, or run a subquery before the rows. An operator that does not raise gives NULL where it fails, which gives the rows that a query may show before its error.
- **`Raised.Dues`** gives the texts that each fail where one operator does for a row that s4ql can come to, in any order of reading, and `Raised.Alone` that of an operator without a column, which s4ql computes before any row.
- **`Raised.Only`** gives a statement whose texts raise one error alone, where an operator can have several: `->` fails for a document that is JSON5 in one row and for one with a name twice in the next.
- **`Raised.Demands`** gives the texts that each fail only where s4ql must fail, in whatever order it reads: each condition that can fail for the rows for which the others are true, and the result columns for the rows that the statement gives.
- **`Raised.Keyed`** puts the terms of the ORDER BY behind the result columns, and a mark on each row that s4ql fails to compute. With `RaisedForm.Failing`, a row that a condition of the WHERE fails for is there too, so that a row behind it in the order is seen to come too late. `Strays` compares the rows of s4ql with that, in order, where ties can come in any.
- **It says that an error is due, and not that it is due first.** The models of the other profiles know the access and its direction, and say that too.

### CASE and its functions

A sequence of `conditional` does not go through the `Generator` either. `conditionalSequence` in `conditional.go` writes each call as text. `goods` has columns of three types whose values are often 0 and NULL, `parts` and `owners` are the tables of a join and have no REAL, and the setup comes again now and then.

- **`conditionalDraw.choice` draws one form of a type,** with operands up to three deep. An operand is a column, a literal, a `?`, another form, or an expression that can fail, such as `6 / g`. So an operand that is not taken often fails where one that is taken does not. One form in some mixes integers with reals, in the places that take both, and one of numbers in twelve has a `-` before it.
- **What a form stands in is drawn too:** a sum of integers and reals inside another expression, a condition that is a term of `group by` and again inside a form, a comparison with NULL, and in `do update` a condition of several without a column.
- **The draw follows the statement pass.** The generator redraws an expression that the place would refuse, such as one without a column in `group by`, so that a refusal comes only from `conditionalDraw.refused`, which draws its fifteen.
- **The oracle.** SQLite runs a `case` as s4ql does, so the rules of the other profiles judge the statements. What is new is when an operator is computed: `ComputedWhere(root, n, args)` gives a condition in SQL that is true where the tree `root` computes its node `n`, and `Quirk` of `n` counts only with it. So an error of the engine from an operand that the row does not take is justified by no row, and one that is due is missed by none. `Once` says which nodes are computed before any row.
- **`JoinModel` writes a `case` with each operand guarded** as it guards every operator, so SQLite raises the engine's error only where it takes the operand.
- **`Sequence.NextOfColumns`** leaves out a statement of `conditional` of one table that compares two values without a column. The simulation and the driver's check draw by it, since the rules for one table do not read such a condition.

To add a form, draw it in `choice`, give its `Always` and `Choices` in `internal/sql/stmt`, and its conditions in `ComputedWhere`. Only the digest of `conditional` changes.

### The functions and CAST

A sequence of `textfns` does not go through the `Generator` either. `textFnsSequence` in `textfns.go` writes each call as text. `texts` has a text of characters of one to four bytes, a blob that holds text, a blob of any bytes, two integers, and a real. `words` and `marks` are the tables of a join, and have no REAL and no BLOB, since `JoinModel` has none. The setup comes again now and then.

- **`textFnsDraw.function` draws a call of a type,** with calls up to three deep as its arguments, so the generator never draws a type that a function refuses, but for one parameter in fifteen, whose argument has any type. The refusals come from `textFnsDraw.refused`.
- **A call fails only in a statement that is drawn to be fallible,** one in three: a cast to text of bytes that are no text, `char` of 0 or of half a surrogate pair, a cast to real of `'1e999'`. In another statement every row counts.
- **`textFnsDraw.edge`** draws texts within three bytes of `LengthLimit`, and `abs` of the smallest integer.
- **The oracle.** SQLite runs each function as s4ql does, so the rules of the other profiles judge the statements. `functions.go` holds what is new: the types that the rule of exact types gives each place, the condition in SQL that is true where a call gives a value that s4ql refuses (`functionQuirk`), and the one where its text is too long (`functionTooLong`). SQLite fails for `abs` of the smallest integer itself, so `ExpressionText` keeps that integer from it, and `Failure.Own` gives the message that both must give.
- **`JoinModel` holds the functions of `cannotFail`,** and hands every other statement to the comparison of the rows with SQLite's.

To add a function, draw it in `function`, and give its types in `resultTypes` and `computedRefusals`, its quirk in `functionQuirk`, and its length in `functionTooLong`. `CountFunctions` counts it by its name. Only the digest of `textfns` changes.

### JSON

A sequence of `json` does not go through the `Generator` either. `jsonSequence` in `json.go` writes each call as text. `docs` has a document or NULL in `d`, a document that holds another in a string in `j`, and an integer, a text, and a real beside them. `tags` has a document in each row and the key of a row of `docs`, and is the other table of the joins. The setup comes again now and then.

- **The documents are objects whose names say the type of the field:** `a` a string, `n` an integer or a boolean, `r` a real, `b` a boolean, `l` an array, and `o` an object, beside `"a b"` and `"a.b"`, whose paths need quotes. A field is null or missing now and then. The space between the tokens varies, and so do the escapes and the spelling of the numbers.
- **Two sequences in five are good:** every document is strict, and every field has the type of its name. No expression over them can fail, so the calls have `Call.Sound`, but for those of `malformed`, `refused`, and `wide`, and the checks accept no error of evaluation there. Only a good sequence draws groups, DISTINCT, window functions, subqueries, compounds, OR, and RETURNING.
- **The other sequences** have now and then a document of JSON5, one with a name twice, an unpaired surrogate, or NUL in a name, and a value of another type, beyond 64 bits, or infinite as a real.
- **`jsonDraw.malformed`** reads the text column `s` as a document, or a parameter that is no JSON, for which SQLite fails too.
- **`jsonDraw.wide`** casts a number beyond 64 bits, or one with a fraction, to an integer, from a document of its own. s4ql fails where SQLite gives an integer.
- **`jsonDraw.refused`** draws one of twenty-seven forms that s4ql refuses, and the next call says the same in a form that runs.
- **The oracle is SQLite.** `jsonQuirks` in `jsonrule.go` gives, for each operator, the condition in SQL under which each kind of error is due. `json_valid` and `json_tree` judge the document, through `jsondoctest.Reason`, and `json_type` and `typeof` the value. `JSONKinds` are the five kinds of error that `->` and `->>` alone give, and `KindsOf` those that a node can give.
- **The models hold no JSON,** so the checks compare the rows of a select with SQLite's directly. `JoinFailure` judges the errors of a join: SQLite's own value of the operator must show each error that comes, and none that does not. `HoldsReturning` leaves a write with JSON to the same comparison.

To add a form, draw it in `jsonDraw`, and give its errors in `jsonQuirks`. `CountJSON` counts it by its operator and its place. Only the digest of `json` changes.

### A body whose columns fail

A sequence of `bodyanswers` does not go through the `Generator` either. `answerSequence` in `bodyanswers.go` writes each call as text. The column `v` of its table `marks` holds the smallest integer, which `abs` fails for, zeros, which `6 / v` fails for, and NULL. The columns `a` and `b` of a body compute from it, so a select fails if it computes one for the wrong row, and gives rows if it computes too few.

- **`answerDraw.rows`** names `a` and `b` in every place that decides whether they are computed: alone in the select list, inside `coalesce`, `iif`, or CASE, in ORDER BY, in the terms of a window, and nowhere. Most have one window function or two, and some have two that differ only in the spelling of a `cast`. The body reads the table, a join of two, or another body.
- **`answerDraw.groups`** groups by an expression that reads one, whose value comes from the row that stands for the group. In some, the list has a `min` over `b`, one over the text of `b`, and a `max` between them, of which SQLite's own comparison says which decides on that row.
- **`newDrawsDraw`** draws two aggregates of `randomblob`. `SharesDraw` writes the values of the body in place of its names, and says whether SQLite then has one aggregate for both. The call must be refused then, and gives SQLite's rows if not. The rows of SQLite must not show two draws where `SharesDraw` finds one.
- **The oracle** is [the model of a body](#the-model-of-a-body). `bodySegment.carry` finds the columns that a window function has computed, by a walk of its own that shares nothing with `Select.Merge`, and the model computes them for the rows that it visits. The checks also compare the rows with those that SQLite gives for the text.
- **The driver check** runs writes again with other arguments, so a length of `randomblob` can be NULL, below 1, or too big there. SQLite judges such an error too, by a text that fails where a length does not fit.

To add a form, draw it in `answerDraw`. `CountAnswer` counts it. Only the digest of `bodyanswers` changes.

## Streams

Each area draws its random numbers from a stream of its own. The areas are constants in `profile.go`:

| Area | What it draws |
| --- | --- |
| `names` | The names of the tables and the columns of the sequence, and their spellings. |
| `plan` | Which statement comes next, and the name of its table or its index. |
| `tables` | The shape of a table, and the columns of a create table that differ from the shape. |
| `inserts` | The list and the values of an insert, and its faults. |
| `selects` | The select list and the WHERE of a select. |
| `changes` | The assignments of an update, and the WHERE of an update and a delete. |
| `indexes` | The names of the indexes, the columns of a create index, and the WHERE that an index serves. |
| `exists` | Whether a create or a drop says IF NOT EXISTS or IF EXISTS. |
| `defaults` | The defaults of a shape, those of a create table that differ, and their expressions, and whether an insert leaves out a column with a default. |
| `valuefirst` | Whether a comparison has its value on the left. |
| `arguments` | Whether a value is a parameter, and the arguments around those of a call. |
| `order` | The ORDER BY and the LIMIT of a select, and an argument of the LIMIT that s4ql refuses. |
| `returning` | Whether an insert, an update, or a delete has a RETURNING, and its columns. |
| `subquery` | Whether a select, an update, or a delete has a scalar subquery, and its select. Also goqite's receive, a text that runs again, and an argument of the LIMIT of a subquery that s4ql refuses. |
| `arithmetic` | Whether a comparison of a WHERE or an assignment of SET has arithmetic, and its expressions. Also the texts of `ArithmeticRefused`. |
| `textfunctions` | Whether a comparison of a WHERE or an assignment of SET has text of `\|\|`, `lower`, and `hex`, and its expressions. Also a text that runs again, and the texts of `TextRefused`. The area is named after its piece of work, because `text` is the name of the area below. |
| `upserts` | Whether an insert is an upsert, the value of its key, and its ON CONFLICT clause: its target, its action, the assignments of `set` and their values, and the conditions of its `where`. |
| `random` | Whether a comparison of a WHERE or an assignment of SET calls `randomblob`, and its length. Also the texts of `RandomRefused`. |
| `aggregates` | Whether a select computes aggregates, its select list and aliases, whether its WHERE has `EXISTS` or an aggregate-misuse fault, misused aggregates in non-aggregate statements, and the texts of `AggregateRefused`. |
| `joins` | Every call of a profile of [joins](#joins): the rows and the indexes of its two tables, and each join, write, and refusal. |
| `distinct` | Every call of a profile of [DISTINCT](#distinct): the rows and the indexes of its two tables, and each select, write, and refusal. |
| `countdistinct` | Every call of a profile of [count(distinct x)](#countdistinct-x): the rows and the indexes of its two tables, and each select, write, and refusal. |
| `windows` | Every call of a profile of [window functions](#window-functions): the rows and the indexes of its two tables, and each select, write, and refusal. |
| `time` | Every call of a profile of [the current time](#the-current-time): its time, the defaults and the indexes of its two tables, and each statement and refusal. |
| `cte` | Every call of a profile of [a CTE or a subquery in FROM](#a-cte-or-a-subquery-in-from): the rows and the indexes of its two tables, and each select, write, and refusal. |
| `union` | Every call of the profile of [compounds](#compounds): the rows and the indexes of its two tables, and each select, write, and refusal. |
| `bodyjoins` | Every call of the profile of [joins of bodies](#a-body-as-a-table-of-a-join): the rows and the indexes of its two tables, and each join, write, and refusal. |
| `schema` | Every call of the profile of [reads of the schema](#reading-the-schema): the constraints of its tables, and each change, read, write, and refusal. |
| `insertselect` | Every call of the profile of [inserts of the rows of a select](#inserts-of-the-rows-of-a-select): the rows of its three tables, and each insert, write, and refusal. |
| `forward` | Every call of the profile of the [order of the rows](#order-of-the-rows): the rows and the indexes of its two tables, and each select and write. |
| `rows` | Whether an insert has several rows, and the rows after the first with their faults. Also the texts of `InsertRefused`. |
| `ors` | Every call of the profile of [OR](#or), its two tables and the writes to them included. |
| `returningexprs` | Every call of the profile of [expressions in RETURNING](#expressions-in-returning): its time, its two tables, and each statement and refusal. |
| `chains` | The same for a profile of [joins of three tables or more](#joins-of-three-tables-or-more). |
| `conditional` | Every call of a profile of [CASE and its functions](#case-and-its-functions): the rows and the indexes of its tables, and each query, write, and refusal. |
| `keys` | Every call of a profile of [keys of several columns](#keys-of-several-columns): the tables, their rows and indexes, and each query, write, and refusal. |
| `sets` | Every call of the profile of [IN of a subquery](#in-of-a-subquery), its two tables and the writes to them included. |
| `likes` | Every call of the profile of [LIKE](#like), its two tables and the writes to them included. |
| `correlated` | Every call of the profile of [correlated subqueries](#correlated-subqueries), its two tables and the writes to them included. |
| `textfns` | Every call of a profile of [the functions and CAST](#the-functions-and-cast): the rows and the indexes of its tables, and each query, write, and refusal. |
| `json` | Every call of a profile of [JSON](#json): the documents and the indexes of its tables, and each query, write, and refusal. |
| `bodyanswers` | Every call of a profile of [selects over a body whose columns fail](#a-body-whose-columns-fail): the rows and the indexes of its table, and each query and write. |
| `addcolumn` | Every call of a profile of [added columns](#added-columns): the tables, their rows and indexes, and each ALTER TABLE, query, write, and refusal. |
| `alterdrop` | Every call of a profile of [dropped columns](#dropped-columns): the tables, their rows and indexes, and each ALTER TABLE, query, and write. |
| `lookups` | Every call of a profile of [lookups by IN of a list](#lookups-by-in-of-a-list): the tables, their rows and indexes, and each query and write. |
| `alterrename` | Every call of the profile of [renames](#renames): the tables, their rows and indexes, and each rename, other change of the schema, query, and write. |
| `uniques` | Every call of a profile of [uniqueness](#uniqueness): the tables, their rows and unique indexes, and each query, write, and refusal. |
| `uniqueorders` | Every call of the profile of [orders by a unique set](#orders-by-a-unique-set): the tables, their rows and unique indexes, and each query, write, and refusal. |
| `limittexts` | Every call of the profile of [limits that the text decides](#limits-that-the-text-decides): the tables, their rows and indexes, and each query, write, and refusal. |
| `params` | Every call of the profile of [parameters](#parameters): the rows of its two tables, and each statement, its arguments, and each refusal. |
| `several` | Whether a call is a text of several statements, how many, which, and what stands before, between, and after them. |
| `others` | The texts of `Others`. |
| `text` | How a statement is written: its gaps, the case of its keywords, the spelling of its literals and operators, and its semicolons. |

A stream is seeded in one of two ways:

- **By statement** (`Sequence.stream`, a `stepStream`). The stream is seeded from the seed, the name of the area, and the number of the statement in the sequence. It starts anew at each statement. Most draws come from such a stream.
- **By thing** (`Sequence.entity`). The stream is seeded from the seed, the name of the area, and a name, such as the name of a table. The names of the sequence, the names of its indexes, and the shape and the defaults of each table come from such a stream.

The `Generator` of a sequence has the stream of `text` as its `Rand`. It has four more streams, which are not exported: `plan`, `clause` for the area `exists`, `params` for the area `arguments`, and `turned` for the area `valuefirst`. In a generator without a sequence, the four are its one `Rand`.

Four things follow:

- **A draw more or less in one statement moves no number of another statement.**
- **A draw more or less in one area moves no number of another area,** also in the same statement.
- **The shape of a table does not depend on which statement names the table first.**
- **What a test draws for itself comes from `Sequence.Stream(name)`.** Examples are the transactions of `TestConn_differential`, the restarts of `TestDifferential`, and the calls of the driver check (`Sequence.Stream("calls")`). The stream gives the same numbers for the same seed and name, whatever the sequence draws. So the test moves no statement.

### The limit of the streams

The stream of a statement gives the same numbers, whatever the earlier statements drew. The text of the statement can still depend on them. A statement reads what earlier statements left in the model of the sequence:

- the values in `stored`, from which the conditions of a WHERE draw
- the tables in `live`, at which `Sequence.aim` aims
- the indexes in `indexed`, which decide whether a WHERE is drawn for an index
- the last call with a subquery, in `again`, which `Profile.Again` runs again
- the last call with text, in `textAgain`, which `Profile.TextAgain` runs again

So a change to the inserts can change the text of a later select, although the select gets the same numbers. A text of `Others` in place of a statement changes later statements too, because the statement whose place it takes never stores its values.

A call also says which edges of the length limit the generator wrote a text of its statement for, in `Call.TextEdges`, which `textEdges` gathers while the statement is written. It holds the length of each such text, so that a test counts an edge only where the generator meant it, and is empty for a call that runs an earlier text again. It is no state between calls, and the digests do not read it.

`TestNewSequence` shows the stronger claim for two areas that store nothing, `exists` and `valuefirst`. Other numbers for such an area change no statement outside the area.

### An area that is off

The stream of an area that a profile has off panics at a draw (`offStream`). `TestNewSequence` runs 300 calls of 20 seeds of each profile, so a draw from an area that is off fails the test. That is what makes "off" mean "draws nothing".

## The proof and the pins

Two sets of numbers pin the sequences: a digest for each profile, and the counts of what each run reaches.

### The digests

`TestNewSequence` in `profile_internal_test.go` pins a digest for each profile. It hashes the texts, arguments, and calls of the first 200 steps of the first three seeds. For `aggregates` it also hashes `Aggregates.Seed(6)` and checks that this sequence opens with `batches`.

A change to the generator of an area can change the digest of a profile only if the profile has the area on. So the digests that change tell which profiles a change reaches. Recount those profiles with `make recount PROFILES=<their names>`: see [The recount](#the-recount). A digest covers only the first seeds of a profile, so a rare draw can change the later sequences of a profile and leave its digest as it is. If the draw that you changed is rare, recount every profile that has the area on.

If the digest of a profile changes that has the area off, the change reaches more than its area. Find the cause before you put the new digest in the test.

### What a run reaches

Each generated test counts kinds of outcome for each run. A run is the sequences of one profile, and has its name, such as `json`. In the simulation, a run is the seeds of one cell, named by its environment and its profile, such as `hammer/json`. `stmttest.Reached` checks the counts against the files of the test, in `testdata/reached/<Test>/` of its package:

| File | What it holds | Who writes it |
| --- | --- | --- |
| `<run>.tsv`, such as `json.tsv` or `hammer/json.tsv` | What the run reached of each kind at the last recount | The recount |
| `shared.kinds` | The floors of the kinds that several profiles reach, each for all runs together | You |
| `<profile>.kinds`, such as `json.kinds` | The floors of the kinds that only this profile reaches. In `TestSimulation`, a floor is for the cells of the profile in all environments together. | You |
| `turns.kinds`, in `TestSimulation` alone | The floors of the kinds of the environment `turns`, each for its cells together | You |

So a change of what one profile draws changes the files of that profile, and no other. No file holds a sum: the test adds up what several runs reach together.

**A row of a `.tsv` file** is a count, a least number, and a kind, with tabs between them. The least number is one of three:

- A number is a third of the count, rounded down. The run must reach the kind at least so often.
- `=` pins the count exactly. The run must give the kind as often as the row says, and a run without a row must not give it. `Reached.Exact` names the exact kinds. In the differential tests of the engine and in the driver check, they are the kinds that begin with `excused: `, which count the texts that the test does not compare with SQLite. The driver check leaves out the excuse of an evaluation error, which has a floor. In the simulation, they are the three kinds of integrity checks of the caches.
- `-` stands beside a count of 1 or 2. It requires nothing of the run. The count only adds to what the runs reach together.

Do not edit a `.tsv` file by hand. A least number that is not a third of its count fails the check, and so does a row of a kind that is neither required nor exact.

**A line of a `.kinds` file** is a least number, a tab, and a kind. A line that begins with `#` is a comment. The recount never writes these files, so a floor falls only with a change that a reviewer sees in the diff. If a change of the generator makes a kind rarer on purpose, lower its number by hand, and say why in a comment with the date. A file of kinds holds one kind at least, no kind twice, no exact kind, and no kind that `shared.kinds` holds too. Each least number is 1 at least.

Two rules keep the rows and the kinds together:

- **A run that reaches a required kind three times needs a row of it.** So a kind that is new in `shared.kinds` fails for each profile that reaches it, until that profile is recounted too.
- **A kind in `<profile>.kinds` is one that no other profile reaches three times.** If a change makes another profile reach it, move its line to `shared.kinds`, and recount that profile. A recount and a run of all profiles say so.

What several runs must reach together has these rules:

- **The runs of a file of kinds must reach the floor of each of its kinds,** and at least a third of what their `.tsv` files add up to.
- **The `.tsv` files must add up to three at least for a required kind.** A third of less requires nothing. The message says how often each run reaches the kind.
- **The cells of an environment must reach each kind of their rows** at least a third as often as their files add up to.
- **These are checked only if all the runs that they need ran.** A run of `json` alone checks the rows of `json` and the floors of `json.kinds`, and leaves out those of `shared.kinds`.

`TestReachedFiles`, in the engine and in the driver check, checks the files without running a sequence. Every run must have its file, with a row that requires something. No file may be left of a profile that is gone. The files together must satisfy every floor. So a profile that is added without a recount fails there, and so do two branches that each lower a part of the same total.

Remove a kind from a file of kinds only if it is pinned somewhere else, and say where in the commit.

The directories of `TestDifferential`, `TestConn_differential`, and `TestSimulation` are in `internal/engine/testdata/reached/`. That of the driver check, `TestGenerated/`, is in `internal/sqlite/crosscheck/drivercheck/testdata/reached/`.

The driver check, `TestGenerated`, runs as many sequences of each profile as `generatedOf` says. It has no slow run: it runs in full and checks its counts in every run, also under the race detector. Two kinds are not in its files of kinds, because no profile reaches them three times in its run:

- "reached: value on the left of != finds rows"
- "reached: WHERE with a column that the table does not have under IS NULL or IS NOT NULL, alone no such column"

`TestGenerated` requires each of the two once over all profiles. `TestDifferential` of the engine requires both by profile.

A third kind left the files with the generated checks of arithmetic of 2026-11-25: "reached: insert of NULL beside a value of another type NOT NULL constraint failed". `mixed` reached it three times before them and reaches it once since. `TestGenerated` no longer requires it, and `TestDifferential` does.

Three kinds of `cte` left the files when the profile began to draw OR, CASE, and `coalesce`, which made them rarer. `TestConn_differential` no longer requires "reached: cte: condition that drops rows of a streamed body with DISTINCT" and the same with "no clause", and `TestGenerated` no longer requires "reached: cte: error over a streamed body: s4ql: integer overflow". `TestDifferential` requires all three.

A fourth kind left the files with the workload of text of 2026-11-26: "reached: insert with two faults: a value of another type". The texts of `mixed` move its inserts, so `mixed` reaches the kind twice, as `order`, `arithmetic`, and `several` do, and no profile reaches it three times. `TestGenerated` requires it once over all profiles, and `TestDifferential` by profile.

Only `mixed` has every area on, so only `mixed` reaches what lies where two areas meet that no focused profile has on together. Two kinds count such a meeting, so that fewer sequences of `mixed` show in the totals: "insert that leaves out a column with a default that an index holds ok", where the index must hold the default, and "value on the left on a table that a create table if not exists found". `TestDifferential`, `TestConn_differential`, and `TestGenerated` require both. In `TestDifferential` and `TestSimulation`, `mixed` runs two thirds of the sequences or seeds that the one sequence of all areas ran before the profiles: 200 of 300, and 100 of 150. In `TestConn_differential` it runs 40 of 60. In `TestGenerated` it runs 128 of 250, the most that the time of its package allows.

### The recount

After a change of the generator, recount the profiles whose digest changed, by their names, joined by commas without spaces:

```
make recount PROFILES=json,windows
```

It runs these profiles alone, in `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver check's `TestGenerated`. It writes the `.tsv` files of their runs, and lists the files that changed. The files of the other profiles stay as they are, and give their part of the totals.

A change of the engine or of what a test counts moves no digest. Recount every profile then, with `make recount`. It also counts `TestDifferential_defaults`, which has no profiles.

A test writes no file if one of its sequences or another of its checks fails, if a total falls below its floor, or if nothing would be required of a run. `make` then stops, so a failure in the engine leaves the driver check without a recount. If a total falls below its floor, the message says how often each run reaches the kind. Find out why, or lower the floor by hand, and recount again.

Then read the diff. It holds the `.tsv` files of the profiles that you named, and the `.kinds` files that you edited. If an exact count changes, say why in the commit. If a merge conflicts in a `.tsv` file, recount its profile on the merged tree.

To recount one test, run what `make recount` runs for it. Run `TestGenerated` from `internal/sqlite/crosscheck`:

```
S4QL_RECOUNT=1 S4QL_PROFILES=json go test -count=1 -run '^TestDifferential$' ./internal/engine/
S4QL_RECOUNT=1 S4QL_PROFILES=json go test -count=1 -run '^TestGenerated$' ./drivercheck/
```

`S4QL_TEST_SHARD=i/n` in place of `S4QL_PROFILES` recounts the profiles of a shard. Without `S4QL_RECOUNT`, either variable limits the check to these profiles.

A recount needs every sequence of the profiles that it counts. Do not pass `-short`, `-race`, or `-asan`, keep the flags of the test at their defaults, and do not set `S4QL_ENGINE_SIM_SEEDS`. In every other run, the tests of the engine run fewer or other sequences and cannot count. `S4QL_RECOUNT=1` then fails the test (`noRecount`), and writes nothing.

## Add a statement or an option to an area

1. Put the draw in the hook of the area in `sequence.go`, on the stream of the area. The table after these steps gives the stream of each hook.
2. If `Generator` itself must draw for the option, give it a stream for the area, as `clause` and `turned` are. Set the stream in `newSequence`.
3. Run `go test ./internal/sql/stmt/stmttest/`. The digests of the profiles that have the area on change.
4. Make sure that no other digest changes. Then put the new digests in `TestNewSequence`.
5. If the tests need a rule for the answer, or names for the cases, add a function to `rule.go`. Add a table test for it to `rule_test.go`. `WhereCases`, `ValueFirstCases`, and `IndexRule` are examples.
6. Count the new kinds in the tests. See "Where the kinds are counted" below.
7. Add each new kind to a file of kinds of each test that must reach it: to `<profile>.kinds` if one profile alone reaches it, and to `shared.kinds` if several do. If the profile has no such file, create it. Write the kind as the tally has it, after its least number and a tab: a third of what the runs of the file reach of it together.
8. Run `make recount PROFILES=<the profiles whose digest changed>`. If another profile reaches a new kind too, name it as well, since its files have no row of the kind yet, and the check fails without one. Then read the diff. Only the `.tsv` files of the profiles that you named may change, beside the `.kinds` files that you edited.

Never draw from the stream of another area. Such a draw moves the numbers of that area in the same statement. In a profile that has that area off, it panics.

| Hook or function | Stream |
| --- | --- |
| `create` | `rTables`, and `rDefaults` for the defaults |
| `insert` | `rInserts`, also for the key of `Profile.Keys`, the values of `Profile.Ties`, and the draw of `Profile.KeyLeftOut`, and `rDefaults` for the defaults |
| `selectList`, `where` | `rSelects`, `rOrder` for the draw of `Profile.Aimed`, and `rSubquery` for the draw of `giving` |
| `order` | `rOrder`, also for the LIMIT of `Profile.SubqueryLimit`, and for the LIMIT of 1 or 2 that a select gets three times in four where `failingRow` is set |
| `keyed` | `entity(area, "keyed <statement> <slot>")`: a stream of its own for the statement and the select, of the area `order` for the select of the statement and of `subquery` for a subquery, so that the key that it adds to an ORDER BY moves no draw of either area |
| `rows` | `entity(areaSubquery, "rows <statement> <slot>")`: a stream of its own for the statement and the subquery, so that the WHERE that it gives a subquery that finds one row or every row moves no draw of the area |
| `matching` | `entity(areaSubquery, "matching <statement> <slot>")` where `innerSelect` calls it, for a subquery of a select or a delete, and `entity(areaSubquery, "giving <statement> <slot>")` where `giving` does: a stream of its own for the statement and the subquery, so that the subquery that it makes find the one row whose value the statement's rows meet moves no draw of the area |
| `orderColumns`, `aimedWhere` | The stream that the caller gives: `rOrder`, and `rSubquery` for a subquery |
| `returning` | `rReturning` |
| `update`, `delete`, `changeConditions` | `rChanges`, also for the draws of `Profile.ByKey`, `Profile.NewKey`, and `Profile.EveryRow` in `update` |
| `subqueries`, `innerSelect`, `receive`, `giving` | `rSubquery`. `where`, `update`, and `delete` call `subqueries`, and `where` calls `giving`. |
| `createIndex`, `indexWhere` | `rIndexes`, also for the columns of `Profile.Shared` |
| `indexConditions` | The stream that the caller gives: `rIndexes` for a select, an update, or a delete, and `rSubquery` for a subquery |
| `arithmeticHooks`, `arithmeticWhere`, `arithmeticCondition`, `arithmeticSet`, `arithmeticInner`, `failingWhere`, `keyWhere`, `constantOf`, `failing`, `otherColumn`, `nested`, `testedOf`, `plainOf`, `nullExpression`, `integerExpression` | `rArithmetic`. `arithmeticHooks` wraps the hooks `where`, `update`, and `delete`, and `newSequence` calls it if the profile has the area on. `failingWhere` and `arithmeticCondition` set `failingRow`, which `order` reads without a draw. |
| `textHooks`, `textWhere`, `textCondition`, `textSet`, `textInner`, `textKeyWhere`, `textEdgeWhere`, `textEdge`, `textEdgeConstant`, `textConstantOf`, `textFault`, `textTestedOf`, `textPlainOf`, `otherText`, `goqiteID`, `textLike` | `rTextFunctions`. `textHooks` wraps the hooks `where`, `update`, and `delete` after `arithmeticHooks` has wrapped them, and `textWhere` and `textSet` leave a condition or an assignment that has arithmetic as it is. `newSequence` calls it if the profile has the area on. |
| `upsertKey`, `conflict`, `upsertValue`, `upsertCondition`, `excludedNode`, `excludedOf` | `rUpserts` |
| `randomHooks`, `randomWhere`, `randomSet`, `randomOf`, `randomLength` | `rRandom`. `randomHooks` wraps the hooks `where`, `update`, and `delete` after `textHooks` has wrapped them, and `randomWhere` and `randomSet` leave a condition or an assignment that has an expression as it is. `newSequence` calls it if the profile has the area on. |
| `sumSequence` | The `totals` stream of the `aggregates` area chooses whether to start with [order-sensitive sums](#order-sensitive-sums), the first row to insert, and the order of the shuffled queries. |
| `tieSequence` | The `ties` stream of the `selectlist` area chooses whether to start with [`ties`](#ties-and-subqueries-of-selectlist), the texts of its rows, and the clauses and the order of its statements. |
| `draftSequence` | The `drafts` stream of the `upserts` area chooses whether to start with `drafts`, a table whose column `n` has a default that fails or gives NULL for a NOT NULL, and which one. Its two inserts after the setup leave `n` out. |
| `Sequence.meetDefaults` | The stream of the `upserts` area, in an insert with a list of columns, with `MetDefaults`. |
| `groupSequence`, `batchRows`, `spoolSequence` | The `groups` stream of the `aggregates` area chooses whether to start with [grouped queries](#grouped-queries), the rows, the query clauses, and the order of the inserts and queries. |
| `newJoinSequence` | `entity(areaJoins, "tables")`, so the tables of a sequence do not depend on its calls |
| `joinSequence.next`, `joinSequence.write`, `joinDraw` | `stream(areaJoins)`, which `Sequence.next` gives `joinSequence.next` |
| `newDistinctSequence` | `entity(areaDistinct, "tables")`, as for joins |
| `distinctSequence.next`, `distinctSequence.write`, `distinctSequence.refused`, `distinctDraw` | `stream(areaDistinct)`, which `Sequence.next` gives `distinctSequence.next` |
| `newCountDistinctSequence` | `entity(areaCountDistinct, "tables")`, as for joins |
| `countDistinctSequence.next`, `countDistinctSequence.write`, `countDistinctSequence.refused`, `countDistinctDraw` | `stream(areaCountDistinct)`, which `Sequence.next` gives `countDistinctSequence.next` |
| `newWindowSequence` | `entity(areaWindows, "tables")`, as for joins |
| `windowSequence.next`, `windowSequence.write`, `windowSequence.refused`, `windowDraw` | `stream(areaWindows)`, which `Sequence.next` gives `windowSequence.next` |
| `newTimeSequence` | `entity(areaTime, "tables")` |
| `timeSequence.next`, `timeDraw` | `stream(areaTime)`, which `Sequence.next` gives `timeSequence.next` |
| `newOrSequence` | `entity(areaOrs, "tables")` |
| `orSequence.next`, `orDraw` | `stream(areaOrs)`, also for the writes of the `joinSequence` that it holds |
| `newChainSequence` | `entity(areaChains, "tables")` |
| `chainDraw`, and in a sequence of `joins3` the three functions of `joins` above | `stream(areaChains)` |
| `newSetSequence` | `entity(areaSets, "tables")` |
| `setSequence.next`, `setDraw` | `stream(areaSets)`, also for the writes of the `joinSequence` that it holds |
| `newLikeSequence` | `entity(areaLikes, "tables")` |
| `likeSequence.next`, `likeSequence.write`, `likeDraw` | `stream(areaLikes)`, which `Sequence.next` gives `likeSequence.next` |
| `newParamSequence` | `entity(areaParams, "tables")` |
| `paramSequence.next`, `paramDraw` | `stream(areaParams)`, which `Sequence.next` gives `paramSequence.next` |
| `aggregateHooks`, `aggregateResults`, `aggregateAlias`, `aggregateWhere`, `aggregateExists`, `misusedAggregateWhere` | `rAggregates`. `aggregateHooks` wraps `Results`, `Where`, `Update`, `Delete`, and `Order` after `existsHooks` has wrapped them. `newSequence` calls it if the profile has the area on. |
| `defaultFor`, `defaultExpression` | The stream that the caller gives: `rDefaults`, or `entity(areaDefaults, name)` for a shape |
| `shapeOf` | `entity(areaTables, name)`, also for the draws of `Profile.TextShapes`, and `entity(areaDefaults, name)` for the defaults, also for the draw of `Profile.DefaultFirst` |
| `conditions`, `conditionValue` | The stream that the caller gives |
| `Next`, `around`, `Like` | `rArguments`. `Next` gives [`orders.call`](#an-order-for-every-select) `rRowOrder`, a stream by statement of its own that every profile has. |
| `next` | `rPlan`, `rOthers` for a text of `Others`, `rOrder` for an argument of LIMIT that s4ql refuses, `rSubquery` for `Profile.Again` and for an argument of the LIMIT of a subquery that s4ql refuses, `rArithmetic` for a text of `ArithmeticRefused`, `rTextFunctions` for `Profile.TextAgain` and for a text of `TextRefused`, `rRandom` for a text of `RandomRefused`, and `rAggregates` for a text of `AggregateRefused` |

`conditions` serves the areas `selects`, `changes`, `indexes`, and `subquery`, and `conditionValue` also serves `upserts`. A draw more in them reaches every profile but `tables`, whose statements have no WHERE or upserts.

`next` also draws, from `rPlan`, how a call runs. A select runs through Query seven times in eight, and through Exec the eighth time. So does an insert, an update, or a delete with RETURNING, by the same draw. Every other statement runs through Exec seven times in eight.

### Where the kinds are counted

- **The differential tests of the engine** count in the `reach*` functions of `internal/engine/differential_test.go`: `reach`, `reachInsert`, `reachWhere`, `reachOrder`, `reachValueFirst`, `reachChange`, `reachIndex`, `reachExists`, and `reachReturning`. `pair.reach` calls them for `TestDifferential` and for `TestConn_differential`. It writes each kind into the tally with `reached: ` before its name. The tally also counts each statement by its kind and its outcome, such as `insert with a parameter ok`. For a statement with subqueries, `pair.reach` calls them on the statement with the values that the instance computed in place of the subqueries, and calls `pair.reachSubquery` of `internal/engine/subquery_test.go` for the kinds of the subqueries. For a statement with arithmetic, it calls `pair.reachOfArithmetic` of `internal/engine/expression_test.go`, and `pair.checkAccess` calls `pair.reachServed` there. For a statement with text, `pair.reachOfArithmetic` calls `pair.reachOfText`, which counts each refusal of the types of text, each operator at the edge of a lowered length limit, and what a text holds. `pair.reachServed` counts the constants of text that serve the access apart from those of arithmetic. For an upsert, `pair.reach` calls `pair.reachUpsert` of `internal/engine/upsert_test.go`. For `count(*)` selects, aggregate misuse, and refused aggregate texts, `pair.checkListed` and `pair.reach` call `pair.reachAggregate` of `internal/engine/aggregate_test.go`.
- **The simulation of the engine** counts in `tallyOf`, with `subqueryKinds` for a statement with subqueries and `arithmeticKinds` for one with arithmetic, and in `run.event` of `internal/engine/simulation_test.go`.
- **The driver check** counts in its own test, the subqueries in its own `pair.reachSubquery`, and the upserts in its own `pair.reachUpsert`.
- **Joins** are counted by [the model](#the-model-of-joins) in every check, in `JoinModel.kinds`, `JoinModel.chainKinds`, and `Call.JudgeRefusal`, under `joins: ` in the tally.
- **DISTINCT** is counted by [its model](#the-model-of-distinct) in the same way, in `DistinctModel.kinds` and `Call.JudgeRefusal`, under `distinct: ` in the tally.
- **count(distinct x)** is counted by [its model](#the-model-of-countdistinct-x) in the same way, in `CountDistinctModel.kinds` and `Call.JudgeRefusal`, under `countdistinct: ` in the tally.
- **A key of several columns** is counted by [the model of the joins](#the-model-of-joins) and by the tests that run the writes, under `keys: ` in the tally: how each access reads the key, and what each write did to it.
- **An added column** is counted by `AddRule.Kinds`, under `addcolumn: ` in the tally: its default and NOT NULL, whether the table had rows, and its outcome. The checks count the refusals and the statements that follow them beside it.
- **A dropped column** is counted by `DropRule.Kinds`, under `alterdrop: ` in the tally: its place, whether a foreign key went with it, and whether the table had rows, or else the error or what holds the column. The checks count beside it a dropped name that is added again, with the same type or another, and the statements that follow a refusal.
- **A read of the schema** is counted by `CountSchema`, by its form, and by the models that judge it, all under `schema: ` in the tally, as are the refusals and the statements that follow them. The checks also count how often they compared the whole of `sqlite_master`, and after how many kinds of change.
- **A rename** is counted by `RenameRule.Kind` in the tests of the engine and by `pair.reachRename` in the driver check, under `renames: ` in the tally: the roles of the column or of the table, and the outcome. The checks count beside it each kind of statement that names what a rename named, with its outcome, by `NamesRenamed`.
- **Window functions** are counted by [their model](#the-model-of-window-functions) in the same way, in `WindowModel.kinds` and `Call.JudgeRefusal`, under `windows: ` in the tally.
- **The current time** is counted in every check from `TimeKinds`, `InstantKind`, and `Call.JudgeRefusal`, under `time: ` in the tally: in `timeReached` of the engine's tests and in `pair.reachTime` of the driver check, which counts no instants.
- **Inserts of several rows** are counted by `pair.judgeWalk` in the tests of the engine, and by `pair.reachRows` in the driver check, under `rows: ` in the tally.
- **OR** is counted by the same model, in `JoinModel.orKinds` and, for a write, in `OrWrite.Kinds`, under `or: ` in the tally.
- **Expressions in RETURNING** are counted by [their model](#the-model-of-returning), in `ReturningWrite.Kinds`, and by the check that calls it, for the refusals and the statements that follow a refusal, under `returning: ` in the tally.
- **CASE and its functions** are counted by `CountChoices`: each form in each place of a statement that gives no error, and an error in an operand that is taken. `TestDifferential` also counts an operand that would fail and is not taken, by `UntakenFailures`, and every check counts the refusals and the statements that follow a refusal. All are under `case: ` in the tally.
- **IN of a subquery** is counted by the same model, in `JoinModel.setKinds`, `OrWrite.Kinds`, and `Call.JudgeRefusal`, under `in: ` in the tally. A statement that also has an OR counts there, and not under `or: `. The tests of the engine count a `select distinct` with IN of a subquery under `distinct: `, and the driver check counts it under `in: `.
- **LIKE** is counted by the same model, in `JoinModel.likeKinds` and `JoinModel.likeShapes` and, for a write, in `OrWrite.Kinds`, under `like: ` in the tally.
- **JSON** is counted by `CountJSON`: each form of an operator, each place that it stands in, and the form that gave an error. The checks count each kind of error, each refusal, and each statement that follows one beside it. All are under `json: ` in the tally.
- **A body whose columns fail** is counted by `CountAnswer`: where the select names a computed column, with or without a window function, under a HAVING or a LIMIT, and the error that came. `BodyModel` counts its kinds as for a CTE. All are under `answers: ` in the tally.

- **Parameters** are counted by `ParamKinds`, under `params: ` in the tally: how the parameters are written, what stands twice, each fault of the arguments, and each refusal and what follows it. The driver check also counts the texts of every profile that `Retype` writes, under `typed: `, by their kind.

To see what a profile reaches, run the test with `-v`, and with `S4QL_PROFILES=<profile>` to run it alone. The differential tests and the driver check log the tally of each profile, and the simulation that of each environment.

## Add a feature area

The worked example is slice 13, `order by` and `limit`. It was built by these steps, in the generated checks of slice 13 of 2026-11-21: the area `order`, its stream `rOrder`, the hooks `Sequence.order` and `Sequence.orderColumns`, and the profile `order` at slot 10. Each step says what slice 13 did, and the next area does the same under its own names. Slice 14 followed the same steps on 2026-11-23, for RETURNING: the area `returning`, its stream `rReturning`, the hook `Sequence.returning`, and the profile `returning` at slot 11. Slice 15 followed them on 2026-11-24, for the scalar subquery in a WHERE: the area `subquery`, its stream `rSubquery`, the functions `Sequence.subqueries`, `Sequence.innerSelect`, and `Sequence.receive`, and the profile `subquery` at slot 12. Arithmetic followed them on 2026-11-25: the area `arithmetic`, its stream `rArithmetic`, the hooks that `Sequence.arithmeticHooks` wraps, and the profile `arithmetic` at slot 13. The text functions followed them on 2026-11-26: the area `textfunctions`, its stream `rTextFunctions`, the hooks that `Sequence.textHooks` wraps, and the profile `textfunctions` at slot 15.

A `Generator` writes the clause where `Generator.OrderBy` is set, or where the hook `Generator.Order` gives one. `Generator.OrderBy` is for the tests of the statement pass, and a `Sequence` leaves it at 0. A `Sequence` sets `Generator.Order`, to `Sequence.order`, if its profile has the area on. For RETURNING, the option is `Generator.Returning`, the hook is `Generator.Return`, and a `Sequence` sets it to `Sequence.returning`. For the scalar subquery, the option is `Generator.Subquery`, and the hook is `Generator.Inner`. A subquery is the value of a comparison, so the hooks of a WHERE, `Sequence.where`, `Sequence.update`, and `Sequence.delete`, give a condition whose value names a subquery by a number, and `Generator.Inner` gives the select of that number, which the sequence keeps in `Sequence.inner`. Arithmetic has no hook of its own. The hooks `Generator.Where`, `Generator.Update`, and `Generator.Delete` give conditions and assignments that hold a tree of arithmetic, in `Condition.Expression` or `Term.Expression`, and the generator writes the tree (`Generator.given`, `Generator.givenTerm`). Text has no hook of its own either: the same hooks give a tree of `||`, `lower`, and `hex`, and `Generator.given` hands a tree with text at its root to `Generator.givenText`.

1. **Add the area and its profile in `profile.go`.**
   1. Add a constant for the area, as `areaOrder` is one, with a comment that says what the area draws.
   2. Add a field to `Profile` for the odds of the area. Slice 13 added two, `Order` and `Limit`.
   3. Add a case to `Profile.on`: the area is on if a field of it is not 0. Without a case, the area is on in every profile, and its stream never panics.
   4. If the statements of the area have faults, add the area to `allFaults`.
   5. Add the new profile to `Profiles` in the order of the slots. It takes the slot after that of the profile before it, or the later one that `Profile.slot` names, so that no seed moves whichever branch is merged first. `order` took slot 10, `returning` slot 11, `subquery` slot 12, `arithmetic` slot 13, `several` slot 14, `textfunctions` slot 15, and `upserts` slot 16. `selectlist`, `computed`, `aggregates`, `joins`, `distinct`, `time`, `inserts`, `or`, `joins3`, `conditional`, and `countdistinct` took slots 17 to 27, `cte` slot 28, `valuesexprs` slot 29, `returningexprs` slot 30, and `like` slot 31. `insubquery` has slot 32, the first of the later seeds, `union` has slot 40, and `bodyjoins` has slot 42. `keys` has slot 33, `textfns` slot 34, `windows` slot 35, `addcolumn` slot 36, `unique` slot 37, `correlated` slot 39, `foreignkeys` slot 41, `bodyjoins` slot 42, `uniqueorder` slot 43, `params` slot 46, `insertselect` slot 47, `schema` slot 48, `json` slot 49, `crossed` slot 50, `forward` slot 51, `inlookup` slot 53, `fkupdate` slot 55, `alterrename` slot 56, `alterdrop` slot 57, `ordered` slot 58, `inserterrors` slot 59, `nested` slot 60, `snapshots` slot 62, `bodyanswers` slot 63, `unionorder` slot 65, `insertorder` slot 66, `limittext` slot 67, `bodychains` slot 68, `orderedsums` slot 69, `roworder` slot 70, and `access` slot 71. Slots 38, 44, 45, 52, 54, and 61 are reserved. No seed of another profile changes.
   6. Turn the area on in `Mixed`, and add the area to the list of `TestProfileOf`. The test requires that `Mixed` has every area of that list on. An area whose profile writes every call itself, as `joins`, `chains`, `distinct`, `time`, `or`, `conditional`, `countdistinct`, `cte`, `valuesexprs`, `returningexprs`, `insubquery`, `like`, `keys`, `textfns`, `addcolumn`, `unique`, `windows`, `union`, `correlated`, `bodyjoins`, `foreignkeys`, `schema`, `json`, `alterdrop`, `inserterrors`, `snapshots`, `uniqueorder`, `limittext`, `inlookup`, `access`, `params`, `insertselect`, `bodyanswers`, `crossed`, `unionorder`, `insertorder`, `bodychains`, `orderedsums`, and `ordered` do, stays off in `Mixed`. The area `rows` is off there too, so that no digest of `mixed` moved.
2. **Add the stream and the hook in `sequence.go`.**
   1. Give `Sequence` a stream for the area, as `rOrder` is one. Set it in `newSequence`, as `q.stream(areaOrder)` sets that one.
   2. Write the hook. It draws from that stream only, and gives what the hook of the `Generator` asks for. `Sequence.order` gives `Generator.Order` the columns of the ORDER BY, and the LIMIT.
   3. If the hook needs what another hook drew, keep that in the `Sequence`, without a draw. `Sequence.where` keeps the conditions of a select in `Sequence.selected`, and `Sequence.orderColumns` reads them.
   4. Set the hook of the `Generator` only if the profile has the area on, as `newSequence` sets `q.g.Order`.
3. **Make sure that the focused profiles that exist do not change.** With the area off, nothing may draw for it. If `Order` is nil and `OrderBy` is 0, `Generator.order` returns before any draw. So every sequence of these profiles is the same, byte for byte. Their digests do not change, and neither do their `.tsv` files. For slice 13, the digests of the nine focused profiles stayed as they were, for slice 15 those of the eleven, for arithmetic those of the twelve, and for the text functions those of the fourteen.
4. **Know what changes in `mixed`.**
   - A select that gets the clause changes its text, and can change its arguments.
   - Every other statement of `mixed` keeps its text. The clause is written within its own statement. The generator writes it with the stream of `text`, and draws from the stream of `arguments` whether the LIMIT is a `?`. Both streams start anew at the next statement. A select stores nothing that later statements read: no value, no live table, and no index.
   - A select for which the hook gives no clause keeps its text too. The generator draws nothing for it.
   - The counts of `mixed` change. A `LIMIT ?` adds an argument, which moves the exact counts of the excused calls.
5. **Add the rule.** Write the rule for a select with the clause, and the names of its cases, in `rule.go`. Add a table test to `rule_test.go`. Slice 13 widened `ChosenAccess` to the choice with an ORDER BY and a LIMIT, and `MissingColumn` to the columns of the ORDER BY. Slice 15 made the rules read a subquery: `SelectText` writes it in parentheses, `FoundQuery` takes the subqueries of the statement, `SelectOf` gives the select with them, `WhereCases` names a comparison with one, and `WhereRule` passes over it. `KeyAccess` and `ChosenAccess` decline a select with one, whose access depends on the value of the subquery. Arithmetic moved its rules from the engine's tests to `arithmetic.go`: `ArithmeticRefusals` gives every refusal that may come, since the engine gives them in an order of its own; `Justify` judges an evaluation error by SQLite's result of the operator that failed, with `ArithmeticSites`, `Operators`, `SiteGuard`, and `QuirkQuery`; `EvaluationOf` reads such an error from its message; and `CorrelatedRefusals` and `LimitRefusal` give the refusals of a subquery for a name of the statement and of an argument of LIMIT. `WhereRule`, `ConditionRule`, `UpdateRule`, and `DeleteRule` still panic for a statement that `HasExpression` reports, and point at `ArithmeticRefusals`. The text functions added no rule to the package, since `ArithmeticRefusals` typed text already. Their new rules are in the engine's tests: `pair.textDifference` of `expression_test.go` judges each difference from SQLite under a lowered length limit by the recorded case that it names.
6. **Count the kinds.** Count them in the `reach*` functions, and in `tallyOf` for the simulation. Add those that only the new profile reaches to `<profile>.kinds` of each test, and those that `mixed` reaches too to `shared.kinds`. Slice 13 added `reachOrder`. Slice 15 added `pair.reachSubquery`, in `subquery_test.go` of the engine. Arithmetic added `pair.reachOfArithmetic` and `pair.reachServed`, in `expression_test.go`, and `arithmeticKinds` for the simulation. The text functions added `pair.reachOfText` there. The upserts added `pair.reachUpsert`, in `upsert_test.go`, which counts an upsert by whether its row meets a row of the table, as `UpsertConflictQuery` asks SQLite before the statement runs.
7. **Add the profile to the simulation.** Add a cell with the profile to an environment of `simEnvironments`. A cell that is added adds to what the environment reaches, and takes nothing from it. The default and the hammer environment each have a cell of 6 seeds of `order`. Of `returning`, the default environment has a cell of 6 seeds, and the hammer environment one of 16. Of `subquery`, they have one of 8 and one of 20, and of `arithmetic` and of `textfunctions` each one of 8 and one of 12.
8. **Add a planted bug that names the new profile.** `TestSimulation_plantedBugs` gives each bug the profile that weighs what the bug breaks. `TestDifferential_plantedBugs` does the same for a bug of the choice of an access, for a bug of an ordered select, for a bug of RETURNING, for a bug of a scalar subquery, and for a bug of arithmetic. The bugs themselves are in the engine, and `Options.Plant` in `internal/engine/export_test.go` plants one by its name. Slice 13 planted three with the profile `order`: `turnMixed`, `limitFirst`, and `ascendLast`. No bug of text is planted yet.
9. **Recount the new profile, and `mixed` if its digest changed.** Run `make recount PROFILES=mixed,<profile>`: see [The recount](#the-recount). Without it, `TestReachedFiles` fails, because the new runs have no files.
10. **Read the diff.** In the directory of each differential test and of the driver check, `<profile>.tsv` is new, and `mixed.tsv` can change. In that of `TestSimulation`, each cell has a file, such as `default/<profile>.tsv` and `hammer/mixed.tsv`. The `.kinds` files change only as you edited them. The recount runs no other profile, so what tells that another one changed is its digest. If one did, find the cause before you commit.
11. **Update the digests.** Put the new digest of `mixed` and the digest of the new profile in `TestNewSequence`. The test requires a digest for each profile.

If the rare kinds of the new profile need more sequences, give it twice as many in `sequencesOf` of `TestDifferential`, as `order`, `returning`, `subquery`, `arithmetic`, `textfunctions`, and `upserts` have.

A profile can need more than its own area to reach its kinds. In the first sequences of `order`, most selects gave no row or one row, because the keys repeat, and two indexes of a table seldom began with the same column. `Profile.Keys` and `Profile.Shared` changed both. Each is a field of another area, the inserts and the indexes, and draws from the stream of that area. Each is 0 in every other profile, so no other profile changed. A review then found that a pin in the middle of a key, an ORDER BY with a gap in a key, and an ORDER BY of mixed directions over rows that tie were each too rare for a fault of them to show. `Profile.Aimed`, `Profile.Ties`, three columns in each table of `order`, more selects, and the forms of an ORDER BY of a key in `Sequence.orderColumns`, a gap one time in five and mixed directions three times in five, changed that. `Aimed` and `Ties` are 0 in every other profile too. The review of the generated checks of slice 14 found the same: an update that moves a row to another key, `*` on a table whose column with a default is not the last, and an update of several rows were each too rare for a fault of them to show. `Profile.NewKey`, `Profile.DefaultFirst`, `Profile.EveryRow`, and more updates in `returning` changed that, and each of the three fields is 0 in every other profile. The profile `subquery` takes `Keys`, `Shared`, `Ties`, and `ByKey` from the other areas, and adds `Profile.TableNames`, a field of the names, so that a subquery often reads another table than its statement. `TableNames` is 0 in every other profile, which then draws the number of its tables as before.

The steps cover the generator and its counts. The checks that slice 13 added to the tests of the engine beside them are in [`docs/todo/slice-13.md`](../../../../docs/todo/slice-13.md), under "Generated checks".

## What runs where

`slow` in `internal/engine/differential_test.go` reports whether a run has `-short`, the race detector, or the address sanitizer. A slow run of a generated test of the engine runs fewer sequences and checks no count: a tenth of the sequences in `TestDifferential`, one in twenty in `TestConn_differential`, and a tenth of the seeds of each cell, one at least, in `TestSimulation`. The driver check has no slow run. The digests of `TestNewSequence` are checked in every run.

| Where | What it runs | The generated tests |
| --- | --- | --- |
| `make test` | `go test -short ./...`, and `go test ./...` in `internal/sqlite/crosscheck` | A slow run of the tests of the engine, without counts. `TestReachedFiles` checks the files. The driver check, in full, with its counts. |
| CI, jobs `sql` and `sql-engine` | What `make test-sql` runs: `sql` runs `./internal/sql/...`, and `sql-engine` `./internal/engine` in shards by profile, without `-short`, `-race`, and `-asan`, and without `TestSimulation_plantedBugs`, which `test-engine` runs | The full run of every profile. Each shard checks the rows and the `<profile>.kinds` files of its own profiles, and the job `reached` every row and every floor, from what the shards reached together (`MergedRuns`). |
| CI, jobs `test` and `test-engine` | `go test -race`. `test-engine` runs the engine, and `test` runs every package but the core and the engine. | A slow run, without counts. |
| CI, jobs `asan` and `asan-engine` | `go test -asan -short`. `asan-engine` runs the engine in shards (`make test-shard`). | A slow run, without counts. |
| CI, job `asan-drivercheck` | `internal/sqlite/crosscheck/drivercheck` with `-asan`, in shards by profile (`S4QL_TEST_SHARD`) | The driver check, in full. Each shard checks the rows and the `<profile>.kinds` files of its own profiles. |
| CI, job `simulation` | `go test -race` in the rest of `internal/sqlite/crosscheck` | None. |
| CI, job `crosscheck-drivercheck` | `TestGenerated` with `-race`, in shards by profile (`S4QL_TEST_SHARD`) | As in `asan-drivercheck`, and the job `reached` checks every row and every floor, from what the shards reached together. |
| Nightly, job `generated-engine` | `TestDifferential` with `-sequences 400`, and `TestSimulation` with `S4QL_ENGINE_SIM_SEEDS=100` | Ten times the sequences of each profile, and 100 seeds of each cell, in shards by profile (`S4QL_TEST_SHARD`). Each step checks the least numbers of the profiles of its shard, and no exact count (`Reached.Least`), because the sequences and the seeds of the full run of CI are among its own. Each step runs also when the one before it fails. |
| Premerge, the runs `counts-*` | `.github/scripts/long-runs.sh counts-<run>` | A recount of every profile, which fails if a file changes. CI checks most counts against a third alone, so this run finds a recount that was left out. |
| Nightly, job `simulation-engine` | `TestSimulation_plantedBugs` with `S4QL_ENGINE_SIM_SEEDS` | Each planted bug on many seeds of its profile, on nights when something other than documents and the site has changed since their last run that passed, and at least every 14 days. |

A sequence that fails prints its seed, and a seed of the simulation that fails prints the command that replays it.
