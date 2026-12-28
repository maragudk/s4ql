Date: 2026-12-28. s4ql at a61d5c43 (`main`), SQLite 3.55.0. Asked by the lead after Markus decided that the rows a statement returns come in an order that the statement states, and asked of three statements with `returning`: "Are you sure none of those examples support ordering?" **Can a statement of SQLite state the order of the rows that `returning` gives back?**

**Marks:** **[D]** read in the documentation. **[C]** read in the source code. **[M]** run here. **[I]** inferred. Outside projects were only read.

**What ran it.** `pin` is the shell built from the vendored amalgamation in `internal/sqlite/c` with `internal/sqlite/options.h`, so it is the C code and the compile options of s4ql's binding, but not the binding itself. `udl` is the same with `-DSQLITE_ENABLE_UPDATE_DELETE_LIMIT`. `apple` is `/usr/bin/sqlite3`, version 3.54.0, which has that option in `pragma compile_options`. s4ql itself was read, not run.

# The order of the rows of `returning`

## Summary

- **No.** SQLite's documentation says it in one sentence: "There is no way to cause the output rows to appear in a particular order." [D] No syntax tried on the pinned build gives one [M].
- **`order by ... limit` on `update` and `delete` does not help.** The pinned build does not have it, the amalgamation cannot get it by a define, and where it exists it chooses the rows and does not order those of `returning` [D, C, M].
- **`returning` cannot be wrapped.** It is a syntax error in a common table expression and in a subquery [D, M]. PostgreSQL and DuckDB 2.0 allow it in a common table expression, and an outer `order by` then orders it.
- **What SQLite does is regular, though not promised.** `update` and `delete` gave the rows in the order of the primary key that the rows had before the statement, under every plan tried. `insert` gave them in the order in which it inserts them: that of the text for `values`, that of the `order by` for a `select` [M].
- **s4ql varies the direction** of exactly those orders, for each statement, also for `insert ... select ... order by`.

| Statement | Can it state the order? | What 3.55.0 does | s4ql today |
| --- | --- | --- | --- |
| `update jobs set state = 'done' where queue = ? returning id` | No | Order of the primary key | That or its reverse |
| `delete from sessions where expires < ? returning id, user_id` | No | Order of the primary key | That or its reverse |
| `insert into t values (3,'c'),(1,'a'),(2,'b') returning k` | No. The text states the order of the rows to insert, and SQLite does not promise that `returning` follows it | 3, 1, 2 | 3, 1, 2 or 2, 1, 3 |

The three were run on `pin` with literals for the parameters, with an index on `(queue, p)` and one on `expires` whose order is not that of the key, and with `reverse_unordered_selects` off and on [M]. The column on s4ql is read, not run.

## 1. What the documentation promises

https://sqlite.org/lang_returning.html, section 3, "Limitations And Caveats" [D]:

> The rows emitted by the RETURNING clause appear in an arbitrary order. That order might change depending on the database schema, upon the specific release of SQLite used, or even from one execution of the same statement to the next. There is no way to cause the output rows to appear in a particular order. Even if SQLite is compiled with the SQLITE_ENABLE_UPDATE_DELETE_LIMIT option such that ORDER BY clauses are allowed on DELETE and UPDATE statements, those ORDER BY clauses do not constrain the output order of RETURNING.

Section 2.1, "Processing Order", also separates the output from the order of the changes:

> While SQLite does guarantee that all database changes will occur before any RETURNING output is emitted, it does not guarantee that the order of individual RETURNING rows will match the order in which those rows were changed in the database. The output order for the RETURNING rows is arbitrary and is not necessarily related to the order in which the rows were processed internally.

**`insert ... select ... order by ... returning`** has no exception. https://sqlite.org/lang_insert.html allows the `order by` ("SELECT statements with ORDER BY and/or LIMIT clauses, may be used in an INSERT statement of this form") and its prose says nothing on the order of `returning`. So the general sentence holds [D, I].

## 2. `order by ... limit` on `update` and `delete`

- **What it orders.** https://sqlite.org/lang_delete.html, section 3: "The ORDER BY clause on a DELETE statement is used only to determine which rows fall within the LIMIT. The order in which rows are deleted is arbitrary and is not influenced by the ORDER BY clause. This means that if there is a RETURNING clause, the rows returned by the statement probably will not be in the order specified by the ORDER BY clause." https://sqlite.org/lang_update.html, section 2.3, says the same of the changes, without the sentence on `returning` [D].
- **Why.** `sqlite3LimitWhere` rewrites the statement to `where <key> in (select <key> ... order by ... limit ...)`, so the `order by` ends inside a subquery (`internal/sqlite/c/sqlite3.c:136162`) [C].
- **Without a `limit` it is an error,** which the prose of the two pages does not mention: `ORDER BY without LIMIT on DELETE` (`sqlite3.c:136181`) and `ORDER BY without LIMIT on UPDATE` (`:164291`) [C]. `apple` gives both [M].
- **Shown on `apple`,** with the table of section 4, where the order by `n` is 4, 2, 3, 1 [M]. The clause stands after `returning`; before it, `returning` is a syntax error.
  - `delete from t returning k, n order by n limit 3` gives `2|10 3|20 4|5`: the three rows that the `order by` chooses, in the order of the key.
  - `update t set v='x' returning k, n order by n limit -1` gives `1|30 2|10 3|20 4|5`.
- **The pinned build does not have it.** `options.h` does not define it, and `pin` gives `near "order": syntax error` with and without a `limit`, before and after `returning` [M].
- **A define alone cannot switch it on.** https://sqlite.org/compile.html: "If this option is defined, then it must also be defined when using the Lemon parser generator tool to generate a parse.c file. Because of this, this option may only be used when the library is built from source, not from the amalgamation" [D]. In `src/parse.y` of 3.55.0 the rules stand under `%if SQLITE_ENABLE_UPDATE_DELETE_LIMIT || SQLITE_UDL_CAPABLE_PARSER` (lines 981 and 1017) [C]. `udl` lists `ENABLE_UPDATE_DELETE_LIMIT` in its compile options and still gives `near "order": syntax error` [M]. It would take an amalgamation generated from source, and would not order `returning` even then.

## 3. An outer query around `returning`

https://sqlite.org/lang_returning.html, section 3 [D]:

> Even though a DML statement with a RETURNING clause returns table content, it cannot be used as a subquery. The RETURNING clause can only return data to the application. It is not currently possible to divert the RETURNING output into another table or query. PostgreSQL has the ability to use a DML statement with a RETURNING clause like a view in a common table expressions. SQLite does not currently have that ability, though that is something that might be added in a future release.

The body of a common table expression is a `select` in the grammar: `wqitem(A) ::= withnm(X) eidlist_opt(Y) wqas(M) LP select(Z) RP` (`src/parse.y:1977`) [C]. On `pin` [M]:

| Statement | Error |
| --- | --- |
| `with x as (delete from t returning *) select * from x order by k` | `near "delete": syntax error` |
| `with x as (update t set n=1 returning k) select k from x` | `near "update": syntax error` |
| `with x as (insert into t values (9,'z',1) returning k) select k from x` | `near "insert": syntax error` |
| `select * from (delete from t returning k) order by k` | `near "delete": syntax error` |
| `create table z as delete from t returning k` | `near "delete": syntax error` |
| `insert into t values (9,'z',1) returning k order by k`, and the same after a `delete` or an `update` | `near "order": syntax error` |
| `delete from t returning k, row_number() over (order by n)` | `misuse of window function row_number()` |
| `delete from t returning group_concat(k order by n)` | `misuse of aggregate function group_concat()` |

## 4. The order that comes, as observed

This is what `pin` did with a handful of single statements, and no promise. The table was `t (k int primary key, v text, n int) strict, without rowid` with an index on `n` and the rows `(1,'a',30), (2,'b',10), (3,'c',20), (4,'d',5)`. Each statement ran with `pragma reverse_unordered_selects` off and on, and again on a table with a rowid (`k integer primary key`), with the same results [M].

| Statement | Order of `k` | With `reverse_unordered_selects` |
| --- | --- | --- |
| `insert into t values (13,..),(11,..),(12,..) returning k` | 13 11 12, as written | same |
| `insert into t select k+10, v, n from t order by n returning k` | 14 12 13 11, by the `order by` | same |
| the same with `order by k desc` | 14 13 12 11, by the `order by` | same |
| the same with `where true` and no `order by` | 11 12 13 14 | **14 13 12 11** |
| the same with `indexed by tn where n>0` | **14 12 13 11** | **11 13 12 14** |
| `update t set v='x' where n>0 returning k`: planner's choice (the index), `indexed by tn`, `not indexed` | 1 2 3 4 | same |
| `update t set n=n+1 where n>0 returning k` | 1 2 3 4 | same |
| `update t set k=100-k returning k` | 99 98 97 96, by the **old** key | same |
| `update t set v='x' from (select k as j from t order by n) as s where s.j=t.k returning k` | 1 2 3 4 | same |
| `delete from t where n>0 returning k`: planner's choice (the index), `indexed by tn`, `not indexed` | 1 2 3 4 | same |
| `delete from t where k in (3,1,2) returning k` | 1 2 3 | same |
| `insert into t values (3,'p',7),(9,'q',8),(3,'r',9) on conflict (k) do update set v=excluded.v returning k, v` | 3 p, 9 q, 3 r: a row for each change, as written | same |

- **Stable across the plans tried:** `update`, `delete`, `insert ... values`, `insert ... select ... order by` (here with an `order by` without ties), and the upsert.
- **Not stable:** `insert ... select` without `order by`, which follows the plan of the `select`.
- With `primary key (k desc)` an `update` gave 3 2 1, so "order of the key" is that of the key's index [M].

**Why the source gives these orders** [C]:

- `returning` is coded as a trigger. `codeReturningTrigger` appends a record to an ephemeral table with a new rowid for each row changed, and the statement reads that table at its end. The output is therefore in the order of the changes.
- A trigger rules out changing several rows in one pass: `bComplex = pTrigger || ...` for a `delete` (`sqlite3.c:136338`), and the condition `!pTrigger` for an `update`. The keys are collected first, in an ephemeral index on the primary key or, for a rowid, in a sorted `RowSet` or a table by rowid. Reading those gives the order of the old key.
- So the order is a consequence of how 3.55.0 is built. The documentation reserves the right to change it by release.

## 5. What s4ql does today

- `docs/spec.md:26`, "Unspecified row order varies", names a `select` without `order by` and tied rows. It does not name `returning` [D].
- `docs/roadmap.md:109` does: "The rows of `returning` of an `update` or a `delete` come in the order of the primary key of the rows that the statement changed, or in its reverse. Those of an `insert` come in the order in which it inserts its rows, which for `values` is that of the text, or in its reverse. The direction is drawn for each statement." [D]
- `docs/roadmap.md:180` says that the direction of `returning` is drawn apart from that of the `select`. So `insert ... select ... order by ... returning` can give the reverse of the written `order by` [D, I].
- `docs/dialect.md`, in its section on writes, says that `returning` exists and nothing on its order [D].
- The engine draws one direction for each statement with `returning` (`Engine.order`, `internal/engine/engine.go`) and reverses the rows held (`newReturned`, `internal/engine/returning.go`) or reads the spool backward [C]. The rows are collected in SQLite's observed order, and forward is that order. The differential check already computes it for `update` and `delete` (`pair.returnedInOrder`), by the old key [C].

## 6. Other engines

- **PostgreSQL: yes, by a common table expression.** Tom Lane on pgsql-docs, 2024-05-04: "If you must have ordering you can do something like `with upd as (update foo set ... returning *) select * from upd order by ...;` Otherwise it's going to be the order in which the rows were processed by the ModifyTable node, which is intentionally unspecified." (https://www.postgresql.org/message-id/2938693.1714845141%40sss.pgh.pa.us) The manual has data-modifying statements in `with`: "It is the output of the RETURNING clause, not the target table of the data-modifying statement, that forms the temporary table that can be referred to by the rest of the query." (https://www.postgresql.org/docs/current/queries-with.html) [D]
- **DuckDB: yes, by the same form, since 2.0.** "Support for data-modifying statements in CTEs was introduced in DuckDB 2.0. A CTE body can be a data-modifying statement: INSERT, UPDATE, DELETE, or COPY." (https://duckdb.org/docs/2.0/sql/query_syntax/with.html) That an outer `order by` orders it is inferred. Its page on order preservation lists neither `returning` nor these statements among what keeps an order (https://duckdb.org/docs/2.0/sql/dialect/order_preservation.html) [D, I].
- **MariaDB: perhaps for `delete`, not promised.** `delete ... [ORDER BY ...] [LIMIT row_count] [RETURNING ...]` is in the syntax, and "If the ORDER BY clause is specified, the rows are deleted in the order that is specified." (https://mariadb.com/kb/en/delete/) The page does not say that the result set follows it. `insert ... returning` has no place for an order of its own, and its page does not mention one (https://mariadb.com/kb/en/insertreturning/) [D].
- **MySQL has no `returning`** in the 8.4 pages of `insert`, `update`, and `delete`. `update` and `delete` take an `order by` without a `limit`, which orders the changes (https://dev.mysql.com/doc/refman/8.4/en/delete.html, https://dev.mysql.com/doc/refman/8.4/en/update.html) [D].

## What follows for the options

All of this section is inferred.

- **Require an order in the query** is not available for `returning`: SQLite has no place for one, and a syntax of s4ql's own would not be SQLite's.
- **Refuse `returning` of several rows.** Neither the first two examples nor an `insert` of several rows can then be rewritten as one statement that keeps `returning`. The caller reads the rows with an ordered `select` and changes them in the same transaction. A statement that changes at most one row, such as one with `where id = ?` on the whole key or an `insert` of one row, is not affected.
- **Return in a fixed order.** The orders of section 4 are candidates: SQLite may give any order, so a fixed one is always within "SQLite's answer", and this one is also what the pin gives. The promise would be s4ql's own, and a new SQLite release could give another order without being wrong. The engine has these orders already, as its forward direction. "Primary-key order" as a single rule for every statement has two traps:
  - For an `update` that sets the key, it must say whether it means the old key (what SQLite and the engine do) or the new one.
  - For an `insert`, it differs from what SQLite does (13 11 12 above), and an upsert that meets one row twice returns two rows with one key, so the key does not order them.
  - "The order in which the statement changes the rows" covers both: the order of the old key for `update` and `delete`, that of the text for `values`, and that of the `select` for `insert ... select`. The last is determined only where that `select` has a total `order by`.
- **Leave it varying** agrees with SQLite's documentation, but not with the goal that s4ql is deterministic unless randomness is asked for.
