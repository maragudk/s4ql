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
