# A hunt for faults where features meet

Search of 2026-12-24, from `main` at `a1ecb239`, asked for by Markus: "have an Opus subagent try all kinds of weird queries across all the query features we've built and see if anything breaks unexpectedly. So see if we have overlooked something or have bad cross-feature test coverage."

Every statement ran in s4ql's engine and in SQLite 3.54.1, the version that s4ql pins, through the helpers of the engine's tests. Each `select` ran in four directions of the scan or more. After each write the tables, the indexes, and the count of changes were compared, and after each series of statements the tables after a replay of the log. The statements came from two places: series written by hand for one corner each, and a generator outside the repository that puts three or more features into one statement over tables of all four classes of type. The most telling statements are in `TestHunt` in `internal/engine/hunt_test.go`. A fault that is not fixed is a case there with its number, which fails once the fault is fixed.

## Findings

| # | What | Class | Status |
| --- | --- | --- | --- |
| 1 | A whole real of a column through `coalesce` and its kind in `returning` is an integer in SQLite and a real in s4ql | another value, SQLite's quirk | open |
| 2 | A grouping column written with its table in one place and without it in another is refused as a column outside `group by` | a refusal that says something false | open |

### 1. A whole real through a function in `returning`

```sql
create table t (k int primary key, r real) strict, without rowid;
insert into t values (1, 3.0) returning r, coalesce(r, 0.5);
```

SQLite gives `3.0` and the integer `3`. s4ql gives `3.0` twice. SQLite stores a whole real as an integer, and turns it back where it reads a column of the row. In `returning` it does so for a column alone and for an operand of arithmetic, and not for the value that `coalesce`, `ifnull`, `nullif`, `iif`, or `case` hands on. `select coalesce(r, 0.5) from t` gives `3.0` in both. The same holds in an `update`, an upsert, and with `case when k = 1 then r end`. The stored row is the same.

s4ql's value is the one that the types promise. The rule "SQLite's answer or an error" still needs a recorded exception, or a refusal.

No generated check draws it: the profile `returningexprs` writes `case` and its functions over its integer and text columns alone, never over its real column.

### 2. `group by n` and `t.n`

```sql
create table t (k int primary key, n int) strict, without rowid;
select t.n, count(*) from t group by n;
```

SQLite gives the groups. s4ql refuses the statement with `column outside GROUP BY`, although `t.n` is the column of the `group by`. The same holds the other way round, in `having`, in `order by`, inside an expression such as `t.n + 1`, and in a join. `select distinct t.n from t order by n` runs. The message names no other form to write, and an agent that reads it looks for the fault in the wrong place.

No generated check draws it: each profile writes a grouping term with one spelling throughout a statement.

## What was searched

About 455,000 statements at `a1ecb239`, by theme, and about 124,000 more over [keys of several columns](#keys-of-several-columns). s4ql refused 1 to 6 in a hundred of the generated ones, and about half of those through the public package, whose arguments often have another type than the column.

| Theme | Statements |
| --- | --- |
| Generated: joins of up to four tables, `or`, subqueries, `exists`, `case`, groups, `distinct`, order, limit, several rows, upserts, `returning`, transactions, over keys and columns of every type | about 158,000 |
| Generated: the same, mostly writes | about 74,500 |
| Generated: `create`, `drop`, and indexes of the same names in transactions, with writes, roll backs, and replays | 94,355 |
| Generated, through the public package beside mattn's driver: statements prepared once and run over schemas and types of arguments that change, and texts of several statements | about 72,000 |
| Generated: a length limit of 1,000 bytes, with small spools | 19,349 |
| Generated: division and overflow | about 18,400 |
| Generated: joins of four to eight tables | about 7,600 |
| Generated: tables of hundreds of rows | about 5,900 |
| Every pair of 19 conditions on an indexed column, and some triples, over six layouts of indexes, in selects, joins, updates, and deletes | 3,881 |
| By hand, second round: aliases that are names of other tables and columns, the advice for joins and `not`, sums and extremes of integers beside reals, writes that move keys through each other, subqueries in every place, 30,000 rows, and the queries of a monitoring service with a job queue | 609 |
| By hand: names and aliases, grouping, types at their ends, time, rewrites of refusals, 5,000 elements in a list, 1,000 conditions, 2,000 columns, the parser, NUL and invalid UTF-8, `randomblob`, truth values, `limit` | about 1,100 |

Of the 109 evaluation errors under division, 96 divide by zero. SQLite was run again on them with a divisor of zero made to fail, and it failed on 93. The other three are in a part that SQLite skips and s4ql computes by its rules, in a subquery or after a condition that is not true. The 13 overflows were not proved.

What else differed is recorded already: the sign of a zero under `distinct` and `group by`, the order in which a sum overflows, and errors for texts near the length limit.

One difference is SQLite's allocator and not worth a rule. Under a limit of 1,000 bytes, SQLite stores a row of up to 1,200 bytes if the row before it in the same `insert` was longer than about 100 bytes, because it checks the limit only when it needs a larger buffer. s4ql refuses the row.

### Keys of several columns

At `47fa0feb`, which brought primary keys of several columns, about 124,000 statements met them with everything older. None gave another answer than SQLite, apart from finding 1 and the recorded differences.

| Theme | Statements |
| --- | --- |
| By hand: joins on parts of a key, groups and `distinct` over its columns, upserts with computed keys and the target in another order, declarations and their refusals, keys of a real, a blob, or a long text, rewrites of refusals, a job queue, permissions, a tree, and a time series | 396 |
| By hand, second round: a key of 250 columns, which error comes first, defaults of key columns under a clock that moves, 3,000 rows under small spools, and joins, upserts, and transactions over one another | 145 |
| Every one of 15 updates of key columns with 27 conditions, about half of the pairs for each of two orders of the key and nine layouts of indexes, in transactions that roll back | 3,756 |
| Orders with limits, `distinct`, groups, and joins on every part of a key of three columns, over three orders of the key and six layouts of indexes | 3,438 |
| Generated: the themes of the table above, with keys of two and three columns of every class of type in most tables | 73,689 |
| Generated: `create`, `drop`, and indexes in transactions, where a table comes back with another key | 29,385 |
| Through the public package beside mattn's driver, where a prepared statement meets a table with another key | about 13,000 |

Of the 29 statements that divide by zero among the generated ones, SQLite confirms 28 when a divisor of zero is made to fail. The other is in a subquery that SQLite skips and s4ql computes, by its rule. The 55 overflows were not proved.

## Blind spots of the generated checks

- No profile puts a real column through `case` or `coalesce` and its kind in `returning`. It hides finding 1.
- No profile names one column with and without its table in a grouped statement. It hides finding 2.
- The profiles draw joins, groups, and `distinct` over integers and text. Reals and blobs as keys of a join or a group, and integers and reals together under `count(distinct ...)`, are in `TestHunt` alone. They hide no fault.
