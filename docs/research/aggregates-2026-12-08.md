2026-12-08. s4ql at 2ec1fa67 (`main`), SQLite 3.54.1, the pinned amalgamation in `internal/sqlite/c`. Read: the spec, the roadmap, `docs/todo/`, `internal/engine`, `internal/core/index.go`, SQLite's documentation, and `sumStep`, `minmaxStep`, and their neighbours in the pinned `sqlite3.c`. No outside project was contacted.

# Aggregates: what is decided, what SQLite does, and what to ask

Prepared for the design round on aggregates, the next piece of work, which starts with `count(*)` and brings the first operator of s4ql's own that groups rows.

Every claim about SQLite is marked:

- **[D]** read in SQLite's documentation, with the link.
- **[R]** run on the pinned SQLite through the binding `internal/sqlite`, on a database in memory, with the statement and its result.
- **[C]** read in the pinned `sqlite3.c`.

The tables of the runs, all `strict, without rowid`:

```sql
create table t (k int primary key, g text, i int, r real, s text, b blob);
insert into t values (1,'a',1,1.5,'x',x'01'), (2,'a',2,2.5,'B',x'02'), (3,'b',3,null,'a',x'0102'),
  (4,'b',null,0.5,null,null), (5,null,5,4.0,'x',x'ff'), (6,null,null,null,null,null);
create table e (k int primary key, g text, i int, r real, s text, b blob);  -- empty
create table o (k int primary key, g text, i int);  -- M is 9223372036854775807
insert into o values (1,'a',M), (2,'a',1), (3,'a',-1), (4,'b',M), (5,'b',-1), (6,'b',1),
  (7,'c',1), (8,'d',M), (9,'d',M), (10,'e',2);
create table a (k int primary key, i int);
insert into a values (1, 9007199254740993), (2, 9007199254740993);
create table f (k int primary key, r real);
insert into f values (1,0.1), (2,0.2), (3,0.3), (4,1e16), (5,-1e16), (6,0.7), (7,1e-5), (8,3.3),
  (9,1e22), (10,-1e22), (11,0.1);
create table h (k int primary key, r real);
insert into h values (1,1.7e308), (2,1.7e308), (3,-1.7e308), (4,-1.7e308);
```

## Summary

- Who groups is decided: an operator of s4ql's own, in Go, on rows that the cache gives in order. The cache keeps sorting. A limit on an operator's memory comes first, with an error. None of this is re-opened here.
- `count(*)`, `count(x)`, `min`, and `max` give one answer whatever the order of the rows. `sum`, `avg`, `total`, and `group_concat` do not: SQLite's integer `sum` fails or succeeds by the order of its rows, its sum of reals can differ by that order, and `group_concat` joins in it. The spec asks for a written rule of order in such a case, and there is none yet.
- SQLite gives the rows of earlier groups before the error of a later group, and never reaches the error under a `limit` that ends before it.
- Bare columns are in SQLite's own list of quirks, so s4ql's rules refuse them.
- A grouping operator that streams over an ordered scan holds one group. The forms that must hold every group are `order by` an aggregate, `group by` an expression, and `distinct` in an aggregate.
- glue and migrate use `count(*)` in their tests, 15 times, and no other aggregate. goqite uses none.
- Five questions for Markus are in section 6, and a first step in section 7: `count(*)` as a result column of a `select` from one table, with its `where`.

## 1. What is already decided

| Decided | Where |
| --- | --- |
| s4ql parses, plans, and executes itself. SQLite does not run the application's SQL. | [spec](../spec.md), SQL |
| SQLite is the result oracle. Its plan is not part of it: where an outcome depends on the order of rows or of expressions, s4ql's rule of order is written in the roadmap, and the outcome is judged as SQLite's for that order. | [spec](../spec.md), SQL |
| Where SQLite gives an error, s4ql gives the same code and message. What is not supported is rejected with an error of s4ql's own. | [spec](../spec.md), SQL |
| SQLite's answer or an error, never a different answer, and no behaviour kept for backwards compatibility. Refused: arithmetic on text, integer overflow, division by zero, a comparison of different types, a real result that is not finite. | [spec](../spec.md); [expressions.md](../todo/expressions.md); [roadmap](../roadmap.md#expressions-and-functions) |
| Strict tables and exact types, by four classes: integer, real, text, blob. An integer with a real in arithmetic, such as `1 + 0.5`, works as in SQLite. | [spec](../spec.md); [expressions.md](../todo/expressions.md) |
| Unspecified row order varies from one query to the next. | [spec](../spec.md), SQL |
| Grouping and joining get operators of s4ql's own, in Go, on top of the ordered scans and the lookups by key that the cache gives. Sorting stays an ordered scan of the cache. Grouping in the cache's SQLite was the option not taken. Markus, 2026-11-24. | [operators.md](../todo/operators.md); [roadmap](../roadmap.md#reading) |
| An operator that holds rows gets a limit on its memory, with a clear error, first: the statement fails and changes nothing. Spooling to the cache later, starting with `returning`. Markus, 2026-11-24. The size and the form of the limit are open. | [operators.md](../todo/operators.md); [roadmap](../roadmap.md#limits-of-the-core) |
| The aggregates are planned next. Which shapes come, and in which order, is undecided, `group by` and `distinct` among them. | [roadmap](../roadmap.md#reading) |
| A `limit` needs an `order by` that leaves no two rows tied, and is refused without one. A trial, Markus, 2026-11-30. | [limit-order.md](../todo/limit-order.md) |
| A subquery used as one value fails when it finds a second row. | [subquery-rows.md](../todo/subquery-rows.md); [roadmap](../roadmap.md#slice-15-a-scalar-subquery-in-where) |
| A refusal comes before any value is computed. A result column is computed when its row is given, and `limit 0` computes none. | [roadmap](../roadmap.md#order-of-rows-and-expressions) |
| `order by` takes columns and aliases. A position, such as `order by 1`, and an expression are refused. | [roadmap](../roadmap.md#slice-13-order-by-and-limit-on-select) |
| Which functions come first is decided by what is needed next. The lead, 2026-11-24. | [expressions.md](../todo/expressions.md) |
| glue and goqite are a milestone and decide nothing. | `AGENTS.md` |

Two earlier notes bear on the round and are not decisions. The lead's first take of 2026-11-30 in [operators.md](../todo/operators.md): an `order by` on every `select` is a burden where order means nothing, such as `count(*)`, and a refusal belongs only where an unspecified order decides the result. And [sqlite-best-practices.md](sqlite-best-practices.md), rows 14, 19, and 48, proposed to reject bare columns and to match the overflow error of `sum`.

## 2. SQLite's behaviour

### Results and their types

- **[D]** `count(*)` counts the rows of the group, and `count(X)` those where X is not NULL. `sum` and `total` add the values that are not NULL. `sum` is an integer if every such input is an integer, and a real otherwise; `total` is always a real. `avg` is always a real when there is an input that is not NULL, "computed as total()/count()". `min` and `max` give the value that an `order by` on the column would give first or last. `group_concat(X)` joins the values of X that are not NULL with a comma, `group_concat(X,Y)` with Y, and `string_agg(X,Y)` is its alias. ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html))
- **[R]** `select count(*), count(i), sum(i), sum(r), total(i), avg(i), min(s), max(b), group_concat(s) from t` gives `6, 4, 11, 8.5, 11.0, 2.75, 'B', x'ff', 'x,B,a,x'`: integer, integer, integer, real, real, real, text, blob, text.
- **[R]** A result column is named by the text of its expression, and has no declared type: `select count(*), COUNT( * ), count(*) as n from t` gives columns named `count(*)`, `COUNT( * )`, and `n`.
- **[R]** `count()` without a star is `count(*)`: `select count() from t` gives 6. `string_agg(s)` with one argument is `wrong number of arguments to function string_agg()`.
- **[D]** `min` and `max` with two or more arguments are scalar functions, and aggregates with one. ([lang_corefunc](https://sqlite.org/lang_corefunc.html#max_scalar)) **[R]** `select max(i, 2) from t where k = 1` gives 2, and `select min() from t` gives `wrong number of arguments to function min()`.
- **[R]** Text and blobs are summed as numbers: `select sum(s) from t` gives the real 0.0. **[R]** `group_concat` turns its argument into text, and takes a separator from the row: `select group_concat(i), group_concat(s, k) from t` gives `'1,2,3,5'` and `'x2B3a5x'`.

### An empty input, and NULL

- **[D]** An aggregate query without `group by` "always returns exactly one row of data, even if there are zero rows of input data". ([lang_select](https://sqlite.org/lang_select.html#resultset)) `sum` of no rows is NULL and `total` is 0.0. ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html#sumunc))
- **[R]** `select count(*), count(i), sum(i), total(i), avg(i), min(i), max(s), group_concat(s) from e` gives one row: `0, 0, NULL, 0.0, NULL, NULL, NULL, NULL`. `select count(*), sum(i) from t where k > 100` gives `0, NULL`.
- **[R]** With `group by`, no input gives no row: `select g, count(*) from e group by g` and `select count(*) from t where k > 100 group by g` give none.
- **[R]** A group whose inputs are all NULL is like an empty one, but for `count(*)`: `select count(*), count(r), sum(r), total(r), avg(r), min(r) from t where k in (3, 6)` gives `2, 0, NULL, 0.0, NULL, NULL`.
- **[D]** "For the purposes of grouping rows, NULL values are considered equal." ([lang_select](https://sqlite.org/lang_select.html#resultset)) **[R]** `select g, count(*), count(i), sum(i) from t group by g` gives `(NULL, 2, 1, 5)`, `('a', 2, 2, 3)`, `('b', 2, 1, 3)`.

### `sum`, `total`, and `avg` of integers

- **[D]** "Sum() will throw an "integer overflow" exception if all inputs are integers or NULL and an integer overflow occurs at any point during the computation." "Total() never throws an integer overflow." ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html#sumunc))
- **[R]** "At any point" makes the error depend on the order of the rows. The rows of `g = 'a'` are M, 1, -1 in the order of the key. `select sum(i) from o where g = 'a'` fails with code 1, `integer overflow`. `select sum(i order by k desc) from o where g = 'a'` gives M. The rows of `g = 'b'` are M, -1, 1, and `select sum(i) from o where g = 'b'` gives M.
- **[R]** The sum of the positive values alone can be asked for: `select sum(i) filter (where i > 0) from o where g = 'b'` fails with `integer overflow`.
- **[R]** `select total(i), avg(i) from o where g = 'a'` gives `9.223372036854776e+18` and `3.0744573456182584e+18`, and no error.
- **[R]** `avg` and `total` of integers are reals, so they are inexact above 2^53: `select avg(i), total(i), sum(i) from a` gives `9007199254740992.0`, `18014398509481984.0`, and the integer `18014398509481986`.
- **[R]** Arithmetic on a result follows SQLite's arithmetic: `select max(i) + 1 from o` gives the real `9.223372036854776e+18`, and `select count(*) / 0 from t` gives NULL.

### Sums of reals

- **[C]** `sumStep` adds reals by Kahan-Babuska-Neumaier summation, which keeps a running error term. **[D]** The sum of reals is "an approximation of the mathematical sum", and a sum that is too large is "+Infinity or -Infinity". ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html#sumunc))
- **[R]** The result can depend on the order of the rows: `select sum(r order by k), sum(r order by k desc) from f` gives `4.700009999999999` and `4.70001`, and `avg` differs in the same way. `select sum(r order by r), sum(r order by r desc) from h` gives `-Inf` and `+Inf`.
- **[R]** It takes values that cancel across many orders of magnitude. In 1,800 tables of random reals (amounts with two decimals, uniform values, and signed values over twelve orders of magnitude; 10, 100, and 1,000 rows), the sums forward and backward by the key were the same bits in every table, and a summation of the same steps in Go gave SQLite's bits in every table.

### `min` and `max` on text and blobs

- **[D]** `max` is "the value that would be returned last in an ORDER BY on the same column", and `min` the first that is not NULL. ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html#max_agg)) So they compare by the collation of the column. s4ql has only BINARY: it refuses `collate`.
- **[R]** `select min(s), max(s), min(b), max(b) from t` gives `'B', 'x', x'01', x'ff'`: bytes, as memcmp orders them.
- **[C]** `minmaxStep` keeps the first of two values that compare as equal. Only the reals 0.0 and -0.0, from an expression, are equal and differ.

### `distinct`, `filter`, and `order by` inside an aggregate

- **[D]** `distinct` may stand before the argument of "any aggregate function that takes a single argument". With `filter`, "only rows for which the expr is true are included". An `order by` after the last argument sets the order of the inputs; without it "the inputs to the aggregate occur in an arbitrary order that might change from one invocation to the next". ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html#aggfilter))
- **[R]** `select count(distinct s), sum(distinct i), group_concat(distinct s) from t` gives `3, 11, 'x,B,a'`. `select group_concat(distinct s, '-') from t` gives `DISTINCT aggregates must have exactly one argument`.
- **[R]** `select count(*) filter (where i > 1), sum(i) filter (where g = 'a') from t` gives `3, 3`. `select lower(s) filter (where k > 1) from t` gives `FILTER may not be used with non-aggregate lower()`.
- **[R]** `select group_concat(s), group_concat(s order by s) from t` gives `'x,B,a,x'` and `'B,a,x,x'`. With `pragma reverse_unordered_selects = on`, `select group_concat(s) from t` gives `'x,a,B,x'`.

### Bare columns

- **[D]** A column that is outside every aggregate and not in the `group by` is a "bare" column, and takes its value from "one of the input rows that form the aggregate"; which one "might change from one invocation to the the next". With exactly one `min` or `max`, the bare columns come from a row that holds the minimum or maximum; with ties, or with two or more of them, the choice "is arbitrary". Over an empty input a bare column "can take on any arbitrary value". "Most other SQL database engines disallow bare columns." ([lang_select](https://sqlite.org/lang_select.html#bareagg)) SQLite's page of quirks lists the feature as number 6. ([quirks](https://sqlite.org/quirks.html#aggregate_queries_can_contain_non_aggregate_result_columns_that_are_not_in_the_group_by_clause))
- **[R]** `select k, g, count(*) from t` gives `1, 'a', 6`, and `6, NULL, 6` with `pragma reverse_unordered_selects = on`. `select k, s, max(i) from t` gives `5, 'x', 5`. `select k, min(i), max(i) from t` takes `k` from the row of the maximum, 5, and `select k, max(i), min(i) from t` from the row of the minimum, 1. `select k, count(*) from e` gives `NULL, 0`.
- **[R]** A bare column also passes in `having` and in `order by`: `select g, count(*) from t group by g having k > 2` gives the groups NULL and `'b'`, and `select g, count(*) from t group by g order by k` runs.

### `having`, `order by`, `where`, and nesting

- **[D]** `having` is evaluated once for each group, and a group for which it is false is discarded. It may name aggregates that are not in the result. ([lang_select](https://sqlite.org/lang_select.html#resultset))
- **[R]** `select g, count(*) from t group by g having count(*) > 1 order by g` gives three groups. Without `group by`: `select count(*) from t having count(*) > 100` gives no row, and `select k from t having k > 1` gives `HAVING clause on a non-aggregate query`. `having` takes any value as a truth: `select g from t group by g having 'x'` gives no row, and `having count(*) = '2'` gives no row either, an integer compared with text.
- **[R]** An aggregate in `order by` sorts the groups: `select g from t group by g order by max(i)` gives `'a', 'b', NULL`. In a query that is not an aggregate query it is an error: `select k from t order by count(*)` gives `misuse of aggregate: count()`.
- **[R]** An aggregate in a `where` is an error when the statement is prepared, with two wordings: `select k from t where count(*) > 1` gives `misuse of aggregate function count()`, and `select count(*) from t where count(*) > 1` gives `misuse of aggregate: count()`. `update t set i = count(*)` and `delete from t where k = 99 returning count(*)` give the first wording. `select g from t group by count(*)` gives `aggregate functions are not allowed in the GROUP BY clause`. All have code 1.
- **[R]** A nested aggregate is the same error: `select sum(count(*)) from t` gives `misuse of aggregate function count()`.

### The order of the groups, and when an error comes

- **[D]** Without `order by`, "the order in which the rows are returned is undefined". ([lang_select](https://sqlite.org/lang_select.html#orderby))
- **[R]** `select g, count(*) from t group by g` gives NULL, `'a'`, `'b'`, and its plan says `USE TEMP B-TREE FOR GROUP BY`. After `create index t_g on t (g desc)` the same statement gives `'b'`, `'a'`, NULL.
- **[R]** The rows of earlier groups come before the error of a later one: `select g, sum(i) from o where g > 'a' group by g` gives `('b', M)`, `('c', 1)`, and then fails with `integer overflow`. A `limit` that ends before the failing group gives no error: with `order by g limit 2` the statement gives the two rows. Where the groups are sorted by an aggregate, the error comes before any row: `select g, count(*) from o where g > 'a' group by g order by sum(i)`.
- **[R]** `limit 0` computes nothing: `select sum(i) from o limit 0` gives no row and no error.

### Other forms

- **[R]** Without `from`, `select count(*)` gives 1.
- **[R]** A subquery that is an aggregate without `group by` always has a row: `select exists (select count(*) from e)` gives 1. SQLite computes the aggregate for it: `select exists (select sum(i) from o)` fails with `integer overflow`. With `group by`, a scalar subquery takes the first group: `select k from t where k = (select count(*) from t group by g)` gives 2.
- **[R]** `group by` reads an integer literal as the position of a result column, as `order by` does: `select g, count(*) from t group by 1` groups by `g`, and `group by 2` gives `aggregate functions are not allowed in the GROUP BY clause`. Where an alias and a column have one name, the column wins: `select s as g, count(*) from t group by g` gives three groups of two.

## 3. How s4ql's rules meet that behaviour

### What follows from the rules

- **Exact types.** `count` is an integer. `sum` of an integer expression is an integer or NULL, and of a real expression a real or NULL. `min` and `max` have the type of their argument. NULL has no type, as today.
- **The argument is an expression** of s4ql's evaluator, computed for each row with its errors. So `sum(i * i)` fails with s4ql's overflow error where SQLite silently sums reals, as `i * i` does today.
- **An expression over results** follows the evaluator too: `max(i) + 1` at the largest integer is an overflow error, and a division of a result by zero an error, where SQLite gives a real and NULL.
- **A real sum that is not finite** is an evaluation error, as a real result that is not finite is today.
- **The order of the groups** is unspecified, so s4ql varies it. A scan in the drawn direction gives the groups ascending or descending by their columns.
- **A `limit` over groups** has a total order when its `order by` holds every column of the `group by`: no two groups tie on them. An aggregate query without `group by` has one row.
- **A scalar subquery** that is an aggregate without `group by` gives exactly one row, so it never meets the error of a second row. With `group by` it meets it, where SQLite takes the first group.

### SQLite's quirks, which the rules refuse

- **Bare columns**, in the select list, in `having`, and in `order by`, the special case of `min` and `max` among them. Question 2.
- **`sum`, `total`, and `avg` of text or a blob**: arithmetic on text.
- **`group_concat` of an integer, a real, or a blob**, which converts to text, and a blob need not be valid UTF-8. Its separator from a row.
- **`having` with a value that is not a condition**, such as `having 'x'`, and a comparison of an aggregate with a value of another class, such as `count(*) = '2'`.
- **`group by` a position**, as `order by` a position is refused, and `count()` for `count(*)`.
- **A scalar subquery with `group by` that gives several groups**, by the rule of the second row.

### Where the rules do not yet say

1. **The order in which an aggregate reads its rows.** The spec wants a written rule wherever the outcome depends on it. It does for the error of an integer `sum`, for the last bits and the infinities of a sum of reals, for the text of `group_concat`, and for the sign of a zero under `min` and `max`. Question 4.
2. **Whether `avg` and `total` of integers give a real.** It is SQLite's documented answer, and arithmetic already mixes an integer with a real. A comparison of the two is refused. Detail 6.
3. **Which error an integer `sum` gives.** SQLite has an error of its own here, `integer overflow` with code 1, where arithmetic has none and s4ql gives its own. Detail 7.
4. **When the error of a group comes.** SQLite gives the groups before it first. Detail 9.
5. **What the total order of a `limit` is for groups.** The rule in [limit-order.md](../todo/limit-order.md) names the primary key. Detail 10.
6. **`exists` of an aggregate.** s4ql never computes the select list of an `exists`, and SQLite gives the aggregate's error. Detail 11.
7. **An aggregate where SQLite refuses it**, in a `where` or nested: SQLite's error, in its two wordings, or s4ql's refusal. Detail 4.
8. **The size and the form of the limit on memory**, open since 2026-11-24. Question 3.

## 4. Where the work is

### Today

A statement becomes a tree of operators inside a transaction of the core ([the engine's README](../../internal/engine/README.md#the-operators)).

- **`scan`** reads rows from the cache through `core.IndexScan`: by the primary key or one index, forward or backward, or sorted by columns, which the cache's SQLite does outside Go's memory, with ties in the order of the primary key. It gives whole rows: the core's statement selects every column.
- **`filter`** evaluates the conditions of the `where` on each row, in Go, with s4ql's evaluator.
- **`limit`** ends the scan at its last row. **`resultRows`** computes each result column when its row is given.
- Two things hold rows in Go without a bound: `sortRows`, for an `order by` of the alias of an expression, and the rows of a `returning`. Nothing groups.

The core already counts in the cache, for its own books: `table.countSQL` in `internal/core/index.go` counts the rows of a scan that the cache sorted. It counts a column of the key and not `count(*)`, because SQLite runs a `count(*)` without conditions in one instruction that the context cannot stop.

### The two ways to compute an aggregate

| | An operator in Go over the rows of a scan (decided) | The cache's SQLite computes it (not taken) |
| --- | --- | --- |
| Types and errors | s4ql's: the argument goes through the evaluator, and a stricter rule, such as that of question 4, can be built. | SQLite's, quirks included. The whole `where` and the arguments would run in SQLite, which the spec rules out, or only statements without either could be pushed. |
| The oracle | Independent. SQLite computes the aggregate on its copy of the table, and the Go operator on the cache's rows. A fault in the operator shows. | The oracle is the implementation. The check shows only that both were given the same statement. |
| Rows read | Known exactly, as today: `statement.rows_read`. | SQLite's plan decides. |
| Memory | Constant where it streams; see below. | SQLite's sorter, which spills to a file: 4.9 MB for a `group by` over a million rows ([memory-bounds.md](memory-bounds.md)). |
| Work | Every row crosses from the cache to Go, whole. | The rows stay in the cache. |

One case sits between the two: a `count(*)` whose `where` the access serves in full, or that has no `where`, is the number of rows in a range of a key. The cache can count that without evaluating any expression of the application. Question 5.

### What a Go operator holds

| Form | Rows that it needs | What it holds |
| --- | --- | --- |
| An aggregate without `group by` | Any scan, after the filter. | One state for each aggregate: a count, a sum, or one value. |
| `group by` columns | A scan in the order of those columns, from an index or from the cache's sort. The cache reads every row of the access before the first, and sorts also the rows that the filter then drops. | One group at a time. |
| `having` | The same. | The same. |
| `order by` and `limit` on the columns of the `group by` | The same scan delivers the order, and a `limit` ends it. | The same. |
| `order by` an aggregate | Every group before the first row. | Every group. |
| `group by` an expression | The cache sorts by columns only. | Every group, or every row to sort them. |
| `distinct` in an aggregate | A scan sorted by the group and then the argument serves one such aggregate. | Otherwise every distinct value of a group. |
| `min` and `max` of text or a blob, `group_concat` | Any. | One value up to the length limit, 1,000,000,000 bytes. |

So the first forms need no limit on memory, and the limit decided on 2026-11-24 falls due with the first form that holds every group.

## 5. What glue and goqite use

Read in the module cache: goqite v0.4.0, migrate v0.6.0, and glue fc1c4e5, all files of Go and SQL. This orders the work and decides nothing.

| Project | Statement | Where | Times |
| --- | --- | --- | --- |
| goqite | none | | 0 |
| glue | `select count(*) from users`, `select count(*) from products` | tests, `sqlitetest/options_test.go` | 5 |
| glue | `select count(*) from sqlite_master where type='table' and name='glue'` | a test; the name is reserved in s4ql | 1 |
| glue | `select count(*) from (select 1 as day union select 2 union select 3) as festival where day in (?)` | tests, `sql/helper_test.go`; needs `union` and a subquery in `from` | 2 |
| migrate | `select count(*) from test` | tests, `migrate_test.go` | 7 |

Every one is `count(*)` alone in the select list, without `group by`. No production statement of the three has an aggregate. The trial of 2026-12-04 found `count(*)` to be the first refusal in glue's tests ([goqite-on-s4ql-2026-12-04.md](goqite-on-s4ql-2026-12-04.md)).

## 6. The design questions for Markus

Ordered by how much depends on each.

### Question 1: which aggregates and clauses does this piece of work hold?

- **a. `count(*)` alone, and every further aggregate when a milestone needs it.** The least to get wrong, and fully checked. The risk: the grouping operator and its rules of order and memory are then designed around one function that needs none of them, and may not fit `group by` when it comes.
- **b. The five aggregates of standard SQL, in steps: `count(*)`, then `count(x)`, `min`, and `max`, then `sum` and `avg`, all without `group by`; then `group by` columns with `having`.** `total`, `group_concat` and `string_agg`, and `distinct`, `filter`, and `order by` inside an aggregate follow by need. Each step is small and checked against SQLite on its own. The steps up to `min` and `max` have one answer in any order, so they wait for no other question here.
- **c. Everything in SQLite's list at once.** It brings the forms whose result depends on the order of rows, and those that hold every group, before their rules are tried on the simple ones. More places where a check needs an excuse.

Recommendation: **b**. It is what an ordinary application expects of a SQL database, it keeps every step checkable exactly, and it puts the grouping operator to use in the piece of work that designs it.

### Question 2: may an aggregate query name a column that is neither inside an aggregate nor in its `group by`?

- **a. No. Such a column is refused, in the select list, in `having`, and in `order by`.** Every statement that s4ql takes has one answer, which the checks compare exactly. The cost: SQLite's idiom `select max(x), y from t` for the row with the largest `x` is refused; `select x, y from t order by x desc, k limit 1` gives that row today.
- **b. No, except beside exactly one `min` or `max`, where SQLite documents the row.** The answer is defined only while one row holds the extreme. On a tie SQLite's choice is arbitrary, so s4ql would have to vary it, and the checks would need an excuse, or to fail the statement on a tie.
- **c. Yes, as SQLite: the value of some row of the group.** s4ql would have to vary which row, and over an empty input SQLite's documentation allows any value at all. The check can say only that some row has the value. SQLite's own page of quirks lists the feature.

Recommendation: **a**. It is the rule of standard SQL, and "no compatibility quirks" already decides it; the special case of `min` and `max` is the part worth confirming with Markus, because SQLite documents it as a feature.

### Question 3: how does the grouping operator hold its groups?

- **a. It streams. The cache gives the rows in the order of the `group by` columns, from an index or from its sort, which spills to a file, and the operator holds one group.** The forms that need every group at once (`order by` an aggregate, `group by` an expression, a `distinct` that a sort cannot serve) are refused until the limit on memory is built. Nothing is held, so no statement of these steps can exhaust memory, the groups come in the order of the scan, forward or backward, and the error of a group comes after the groups before it, as in SQLite. The cost is work: without an index, the cache reads and sorts every row of the access before the first group.
- **b. A hash table in Go, with the limit on memory built now.** It takes every form at once. The size and the form of the limit must then be decided in this round, the limit's error is an outcome that SQLite does not have, so the checks need an excuse for it, and the count of the memory held is new code that can be wrong.
- **c. A hash table in Go without a bound for now**, as `returning` and the sort by an alias are today. A third place where one statement over a large table can exhaust the application's memory.

Recommendation: **a**. It is what "on top of the ordered scans" of 2026-11-24 describes, it needs no new limit, and it leaves the size and the form of the limit to the round that builds it, with `returning` and the sort by an alias as its first users.

### Question 4: what does s4ql do with an aggregate whose result depends on the order of its rows?

The cases: an integer `sum` whose running sum overflows in one order and not in another; a sum, average, or total of reals, in its last bits and its infinities; and `group_concat`. `count`, `min`, and `max` are not among them.

- **a. One fixed order: an aggregate reads the rows of a group in the order of the primary key.** The same statement on the same rows gives the same result. The checks compare exactly, with `order by` inside the aggregate on SQLite's side. The cost: a result then rests on an order that the statement never named, which is what the spec's rule on unspecified order exists to prevent, and every access must keep delivering that order.
- **b. The drawn direction: the aggregate reads as the scan runs, forward or backward.** It follows the spec's rule, and the checks still compare exactly, by giving SQLite the direction. The cost: an integer `sum` near the limit fails on one run and succeeds on the next, and `group_concat` gives two texts.
- **c. No dependence, or an explicit order.** An integer `sum` fails with `integer overflow` when its positive values alone, or its negative values alone, overflow: then no order of the rows changes the outcome, the error is one that SQLite gives when it reads those values first, and the check asks SQLite for exactly that with `filter`. Sums of reals and `group_concat` need an `order by` inside the aggregate that leaves no two rows tied, as a `limit` does, and are refused without one. Nothing unspecified is left. The cost: `sum(price)` on a real column is refused as written, and the rule of `limit` has already cost goqite a change that its author declined.
- **d. By kind: the integer `sum` as in c, `group_concat` with a required order as in c, and reals as in b**, with `order by` inside the aggregate to fix them when that is built. The integer rule costs nothing to the caller. A sum of reals is an approximation in SQLite's own words, and in 1,800 random tables no sum differed between the two directions, so the drawn direction changes a result only where values cancel across many orders of magnitude.

Recommendation: **d**. It removes the dependence where a stricter error can, asks for an order where the result is plainly a list, and lets the rare case of reals show itself instead of forbidding the most common aggregate on a real column. The steps before `sum` do not wait for this answer.

### Question 5: may the cache count the rows for a `count(*)`?

- **a. No. The Go operator counts the rows that the scan gives.** One way to the answer, independent of the oracle. The cost: every row is read whole, also its large values, to be counted.
- **b. Later, as an access of its own: where the `where` is served in full by the pins and bounds of the access, or is absent, the core counts the rows of that range.** No expression of the application runs in SQLite, and the answer is checked against the Go operator by a forced path, as the access paths are today. For these statements the cache's SQLite gives the application's answer, and the oracle is SQLite too, so the forced path carries the check. Built when a measurement asks for it.
- **c. The same, built in the first step.** It adds a second path before the first has been checked on its own.

Recommendation: **a** now, and **b** as an item of [performance.md](../todo/performance.md), because it changes no answer and can be added without a change to any rule.

## Details that the lead decides

Each with a proposed decision.

1. **The form of `count(*)` in the first step.** A whole result column, with or without `as`, any number of them. `count()` is refused. `count(*)` inside an expression, such as `count(*) + 1`, comes in the second step.
2. **The name and the declared type.** The text of the expression, as SQLite names it, and no declared type, as for every expression today.
3. **Without `from`.** Refused. SQLite gives 1 for `select count(*)`.
4. **An aggregate where SQLite refuses it.** In the `where` of a `select`, an `update`, or a `delete`, in `set`, and nested: SQLite's error with its wording, pinned by a table test from the runs of section 2. In `values`, `returning`, and a default, today's refusal of a function stays.
5. **The types of the argument.** `count(x)`, `min`, and `max` take every class. `sum` and `avg` take an integer or a real expression, and text and blobs are refused.
6. **`avg` of integers** gives a real, as in SQLite and as `1 + 0.5` does. `total` waits for a need: SQLite calls it non-standard.
7. **The errors of `sum`.** Where SQLite fails in the order that s4ql reads, the spec asks for SQLite's `integer overflow` with code 1. Under answer c or d of question 4, s4ql also fails where SQLite, in that order, does not. Proposed: SQLite's error for both, since SQLite gives it for the same rows in another order; to be held against the spec's sentence on errors when the step is built. A sum of reals that is not finite is s4ql's evaluation error.
8. **Expressions over results** follow the evaluator without a new rule.
9. **When an error comes.** For each row that passes the `where`, the arguments of the aggregates are computed in the order of the text. Without `group by`, every error comes before the one row. With it, the error of a group comes after the rows of the groups before it, and a `limit` reads no group after its last. `limit 0` computes nothing.
10. **`order by` and `limit`.** Refused on an aggregate query without `group by`, which has one row. With `group by`, `order by` takes its columns, and a `limit` needs an `order by` that holds them all.
11. **Subqueries.** A scalar subquery that is an aggregate without `group by` comes in the second step, as the value of a comparison in a `where`. An aggregate in the subquery of an `exists` is refused: it is always 1 without `group by`, and SQLite computes it and gives its error.
12. **The terms of `group by`.** Columns of the table. A position, an alias, an expression, and a constant are refused at first.
13. **`having`.** The conditions that a `where` takes, joined by `and`, over aggregates and the columns of the `group by`. Refused without `group by` at first.
14. **The order in which an aggregate without `group by` reads** in the steps before `sum`: forward, with nothing drawn, as a scalar subquery reads. It decides only which of two failing rows gives its error.
15. **`min` and `max` of 0.0 and -0.0 from an expression.** Left to the builder of that step to compare with SQLite; if the sign follows the order of the rows, it is a case of question 4.
16. **Whole rows for a count.** A scan that gives fewer columns is an item of [performance.md](../todo/performance.md), with question 5.

## 7. A proposed first step

**`count(*)` as a result column of a `select` from one table, with the `where` that a `select` takes today.**

```sql
select count(*) from users;
select count(*) as n from t where a = ? and b >= ?;
```

- **Useful:** it is every aggregate that glue and migrate use on a table, 12 of their 15 statements; the other three wait for `union`, a subquery in `from`, and a reserved name.
- **Small:** one new operator above the filter, which gives one row, also over no rows. It holds one integer. Nothing depends on the order of the rows. Of the questions in section 6 it needs only the second, for the refusal of a column beside `count(*)`.
- **Fully checkable:** the answer is one integer, compared exactly, with no excuse for order.
  - Table tests against SQLite: an empty table, a `where` that no row passes, rows with NULL, each access (by the key, by an index, every row), in a transaction after its own writes, in a read-only transaction, and after a replay of the log.
  - The generated workload gets `count(*)` selects, which the engine's differential test and the driver's comparison with mattn compare with SQLite.
  - Planted bugs for the simulation, such as a count before the filter, a count that leaves out the last row, and no row over an empty input.
  - The refusals from the details above, and the runs at the nightly's sizes.

What follows, each a step of its own:

1. `count(x)`, `min`, and `max` of a column or an expression, several aggregates in one select list, an aggregate inside an expression, and an aggregate as a scalar subquery in a `where`.
2. `sum` and `avg`, once question 4 is answered.
3. `group by` columns over an ordered scan, with `order by` and `limit` on those columns, and `having`.
4. The limit on an operator's memory, and with it `order by` an aggregate, `group by` an expression, and `distinct` in an aggregate.
5. By need: `group_concat` and `string_agg` with their order, `filter`, `order by` inside an aggregate, and `total`.
