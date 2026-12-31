Date: 2026-12-28. s4ql at 24b2b72b (`main`), SQLite 3.55.0 (Homebrew shell) for what was run. Asked by the lead after Markus decided on 2026-12-28 that s4ql does not follow SQLite's row order where the statement does not determine it, and gives an answer that holds for every order, or refuses. **What do other engines do where a value depends on the order in which rows reach it, and the statement does not determine that order?**

This builds on, and does not repeat, [order-dependent-sums-2026-12-17.md](order-dependent-sums-2026-12-17.md), [real-sums-2026-12-25.md](real-sums-2026-12-25.md), and [wdoed-negative-zero-2026-12-25.md](wdoed-negative-zero-2026-12-25.md).

**Marks:** **[D]** read in the project's documentation. **[C]** read in its source code, default branch on this date (commits at the end). **[M]** run here. **[E]** taken from one of the three earlier notes, not checked again. **[I]** inferred. A claim about source code is about the function named, not about every path that leads to it. Outside projects were only read.

# Values that depend on an undetermined order

## Summary

- **No general engine found does what was decided, for every kind of value.** They document the result as nondeterministic, in nearly the same words, and answer. The strictness that exists is in single forms: `on conflict do update` in PostgreSQL, `merge` in Snowflake, BigQuery, SQL Server, and Oracle, `offset … fetch` in SQL Server.
- **The systems that must agree on an answer do remove the dependence, and mostly by definition, not by refusal.** Materialize, which must give the same result however changes arrive, breaks every tie by the rest of the row and sums floats in a wrapping fixed-point integer. Kwil, a SQL engine on a blockchain, adds an order by every column. Feldera has one zero.
- **There are two rules for an integer sum that do not depend on the order, and only one of them is in use elsewhere.** SQL-92 and GoogleSQL's reference implementation fail when the *exact total* is out of range. s4ql's rule, fail when *any order* overflows, was found nowhere else. It is the stricter one, and the only one of the two that is safe under "an answer SQLite gives under some plan": six rows exist whose exact total is 2 and for which SQLite overflows in every order of a key or an index that was tried [M].
- **A second form of refusal exists: refuse the data, not the text.** GoogleSQL's reference implementation marks a result as nondeterministic only when the rows at hand make it so: a `limit` that cuts, an `any_value` over two different values, a `row_number` over a tie of rows that are not identical. Snowflake, BigQuery, and PostgreSQL raise such errors in production, for writes.
- **Sums of reals are the kind for which nobody refuses, and the decision fits them worst.** Every engine read leaves the last bits open or changes the arithmetic. An answer that holds for every order cannot be had without a value that SQLite does not give, and a refusal would hit nearly every `sum` of a real column to prevent what 0 of 5.0 million realistic groups showed [E].

**Recommendation.** Keep the decision, and give it three means instead of two, in this order:

1. **One answer for every order**, where one exists that SQLite gives: rows that are identical, `count`, `rank`, an integer sum by the any-order rule.
2. **An order of s4ql's own, defined by the data and not by the plan**, such as the primary key as the last term. The answer is then a function of the rows, and an oracle can check it by adding the same terms to the text it gives SQLite. This is what Materialize and Kwil do.
3. **Refusal**, by the text where it is rare, and by the data where a refusal by the text would hit useful statements.

And name one exception in the spec: the last bits of a sum or average of reals.

**The strongest argument against** means 2 is that it hides from the caller that the statement is ambiguous, which is why s4ql varies the order of rows and demands a total `order by` under a `limit`. A tie-break is for values that a caller cannot fix in the text. Where the caller can fix it, refusing teaches more. Against refusing by the data: the error comes in production, on the first day the data has a tie, and not in the first test.

## What s4ql says today

- The [spec](../spec.md): "Where a statement's outcome depends on the order in which rows are visited or expressions are computed, s4ql's rule for that order is written down in the roadmap, and the outcome is judged as SQLite's for that order." This sentence speaks for the rules that the decision removes, so it must change with them.
- The [roadmap](../roadmap.md#order-of-rows-and-expressions): what an aggregate reads is read forward, so a statement gives one answer on unchanged data. "Of equal rows, the first one read shows, and in a `union` that of the last arm."
- The [oracle](../todo/oracle.md#open), 2026-12-27: "an answer that SQLite gives under one of its plans is SQLite's answer", and "a value that no plan of SQLite's gives is a fault". The table at the end is measured against this.
- `limit` needs an `order by` that is total. **No other engine read here demands that.** On this point s4ql is already stricter than all of them.

## The engines

### The SQL standard

Read in the public draft of SQL-92 ([text](https://datacadamia.com/_media/data/type/relation/sql/sql1992.txt)); later editions are not free and were not read.

- **Integer sum: the exact total decides.** "If SUM is specified, then the result is the sum of the values in TXA. If the sum is not within the range of the data type of the result, then an exception condition is raised: data exception-numeric value out of range." No partial sum is mentioned [D]. An engine that fails on a partial sum although the total fits is stricter than this text [I].
- **Equal but different values:** "When the operations MAX, MIN, DISTINCT, references to a grouping column, and the UNION, EXCEPT, and INTERSECT operators refer to character strings, the specific value selected by these operations from a set of such equal values is implementation-dependent" (8.2) [D]. It names character strings only. Tom Lane reads the term: "'implementation-dependent' means specifically that we *don't* have to make any promise about which particular value will be selected" ([message](https://www.postgresql.org/message-id/3085260.1615844781%40sss.pgh.pa.us)) [D].
- **Ties:** "if the two rows have equal values for the purpose of evaluating the <order by clause>, then their relative positions are implementation-dependent" [D].
- **A concept for the whole kind:** a query is "possibly non-deterministic if an implementation might, at two different times where the state of the SQL-data is the same, produce results that differ by more than the order of the rows due to General Rules that specify implementation-dependent behavior." It is decided from the text: `distinct`, `min`, `max`, grouping, or `union` of character strings. The consequence is a refusal in one place: "No integrity constraint shall be defined using" such a query [D].

### SQLite

- **Aggregates:** "If no ORDER BY clause is specified, the inputs to the aggregate occur in an arbitrary order that might change from one invocation to the next." But the sentence before it says: "For aggregate functions like sum() and count(), the input order does not matter" ([lang_aggfunc](https://sqlite.org/lang_aggfunc.html)) [D]. The same page contradicts that for `sum`: it fails if "an integer overflow occurs at any point during the computation" [D]. So the documentation claims an order-independent `sum`, and the code does not give one.
- **`min` and `max`:** "The minimum value is the first non-NULL value that would appear in an ORDER BY of the column" [D]. Of equal values, that is open.
- **An `order by` inside `min` or `max` had no effect:** `min(x * 0.0 order by k <> 2)` gave `-0.0` although it puts the `0.0` first. A subquery that gives the rows in that order gave `0.0` [M]. So a check can fix the order for them only through a subquery.
- **Rows:** without `order by`, "the order in which the rows are returned is undefined", and so is that of rows that tie ([lang_select](https://sqlite.org/lang_select.html)) [D].
- **Bare columns** come from "an arbitrarily selected row", "the choice is arbitrary" [D].
- **Writes:** `update t1 set x = x + 1` on a unique column: "the success or failure of the statement depends on an arbtrary ordering choice of the query planner" ([quirks](https://sqlite.org/quirks.html), 15) [D].
- **`on conflict`:** "the upsert decision is made separately for each row of the insert" ([lang_upsert](https://sqlite.org/lang_upsert.html)) [D]. The page was searched for the order of those rows, and nothing was found.

SQLite thus promises almost none of the orders that s4ql's rules followed.

### PostgreSQL

- **Integer sum:** `sum(bigint)` gives `numeric` [E].
- **Order in aggregates:** "Ordinarily, the input rows are fed to the aggregate function in an unspecified order. In many cases this does not matter; for example, min produces the same result no matter what order it receives the inputs in. However, some aggregate functions (such as array_agg and string_agg) produce results that depend on the ordering" ([syntax](https://www.postgresql.org/docs/current/sql-expressions.html)) [D]. `any_value` "Returns an arbitrary value" [D]. No warning.
- **`limit`:** "Otherwise you will get an unpredictable subset of the query's rows". `distinct on`: "the 'first row' of each set is unpredictable unless ORDER BY is used". `with ties` exists, and "ORDER BY is mandatory in this case" ([select](https://www.postgresql.org/docs/current/sql-select.html)) [D].
- **Windows:** "the ROWS mode can produce unpredictable results if the ORDER BY ordering does not order the rows uniquely. The RANGE and GROUPS modes are designed to ensure that rows that are peers in the ORDER BY ordering are treated alike" [D].
- **A refusal by the data:** "INSERT with an ON CONFLICT DO UPDATE clause is a 'deterministic' statement. This means that the command will not be allowed to affect any single existing row more than once; a cardinality violation error will be raised" ([insert](https://www.postgresql.org/docs/current/sql-insert.html)) [D]. The page says this of `do update` only, so with `do nothing` the first row to arrive presumably stays [I].

### MySQL and MariaDB

- **Integer sum:** added as `DECIMAL`; a sum of reals is a plain `sum +=` (`Item_sum_sum::add`, `sql/item_sum.cc`) [C]. MariaDB's code was not read.
- **`limit`:** "If multiple rows have identical values in the ORDER BY columns, the server is free to return those rows in any order, and may do so differently depending on the overall execution plan" ([limit](https://dev.mysql.com/doc/refman/8.4/en/limit-optimization.html)) [D]. Without an `order by`, "row numbering is nondeterministic" [D].
- **A strict mode for one form:** `ONLY_FULL_GROUP_BY` refuses a column that the groups do not determine. Without it, "the values chosen are nondeterministic, which is probably not what you want". `any_value()` is the way to say that any will do ([group by](https://dev.mysql.com/doc/refman/8.4/en/group-by-handling.html)) [D].
- **Where replicas must agree, it warns or changes the method:** a write with a `limit` "is unsafe since the order of the rows affected is not defined". In `STATEMENT` mode it warns, in `MIXED` mode it replicates the rows instead of the statement ([limit](https://dev.mysql.com/doc/refman/8.4/en/replication-features-limit.html)) [D]. It judges by the text, and warns even with an `order by`: "This is a known issue". MariaDB does the same ([unsafe statements](https://mariadb.com/docs/server/ha-and-performance/standard-replication/unsafe-statements-for-statement-based-replication)) [D].

### CockroachDB

- **Integer sum:** `sum(int)` gives a decimal; `sum_int` fails on the running total (`smallIntSumAggregate.Add`, `arith.AddWithOverflow`) [C], so whether it fails depends on the order [I].
- **Reals across nodes:** `a.sum += float64(*t)` [C]. Nothing was found that makes the result agree. Its tests compare 15 digits [E].
- **Rows:** "'Non-deterministic' means that the actual order can depend on the logical plan, the order of data on disk, the topology of the CockroachDB cluster, and is generally variable over time" ([order by](https://www.cockroachlabs.com/docs/stable/order-by)) [D].
- **`insert … on conflict` with duplicates in the input:** the manual advises `select distinct on`, which "does not guarantee which of the duplicates is considered. To force the selection of a particular duplicate, use an ORDER BY clause" ([insert](https://www.cockroachlabs.com/docs/stable/insert)) [D].

### DuckDB

- **Integer sum:** 128 bits, marked `NOT_ORDER_DEPENDENT` [E]. There is also a `sum_no_overflow`, which fails with "the sum does not fit in a 64-bit accumulator" [C].
- **`min` and `max` are marked `NOT_ORDER_DEPENDENT` too** (`minmax.cpp`), so an `order by` inside them is dropped (`ordered_aggregate_optimizer.cpp`) [C]. For two zeros that mark is not exact [I].
- **Order-sensitive aggregates** "can have non-deterministic results without ordering, e.g., first, last, list, and string_agg" ([aggregates](https://duckdb.org/docs/2.0/sql/functions/aggregates.html)) [D].
- **A page on non-determinism** lists sets, floats with several threads, and platforms as "cases where non-determinism is an expected behavior". Its remedies are `set threads = 1` and `order by all` ([page](https://duckdb.org/docs/2.0/operations_manual/non-deterministic_behavior.html)) [D].

### ClickHouse

- **Integer sum:** wraps, which is wrong but the same in every order [E].
- **`any`:** "As a query can be executed in arbitrary order, the result of this function is non-deterministic. If you need an arbitrary but deterministic result, use functions min or max" ([any](https://clickhouse.com/docs/sql-reference/aggregate-functions/reference/any)) [D]. That advice is a form of means 2: let the values decide.
- **`limit … with ties`** exists [D]. A setting that refuses a `limit` without an order was searched for in `Settings.cpp` and not found. Its settings against nondeterminism are about functions in mutations and engine arguments [C].

### BigQuery, Spanner, and GoogleSQL

- **Documentation, the same for both:** `sum`: "If there is numeric overflow, produces an error", and with floats "the result is non-deterministic, which means you might receive a different result each time". `any_value`: "Which row is chosen is nondeterministic, not random". `array_agg`: "The order of elements in the returned array is arbitrary". `limit`: "undefined order unless these clauses are used after ORDER BY" ([BigQuery](https://docs.cloud.google.com/bigquery/docs/reference/standard-sql/aggregate_functions), [Spanner](https://docs.cloud.google.com/spanner/docs/reference/standard-sql/aggregate_functions)) [D]. Whether an overflow in production is judged by partial sums is not documented.
- **Zeros:** "All zero values are considered equal when grouping"; BigQuery cannot store `-0.0` ([types](https://docs.cloud.google.com/bigquery/docs/reference/standard-sql/data-types)) [D].
- **Writes:** if a row "joins with more than one row from the FROM clause, then the query generates the following runtime error: UPDATE/MERGE must match at most one source row for each target row" ([DML](https://docs.cloud.google.com/bigquery/docs/reference/standard-sql/dml-syntax)) [D].
- **[GoogleSQL's reference implementation](https://github.com/google/googlesql/tree/master/googlesql/reference_impl) is the closest thing to s4ql's problem.** It is the oracle of a family of engines, and it defines the values so [C]:
  - `sum` of `INT64` adds into 128 bits and fails with "int64 overflow" only if the total does not fit. `sum` of `DOUBLE` adds in an exact type (`ExactFloat`) and rounds once (`function.cc`, `kSum`).
  - `EvaluationContext::SetNonDeterministicOutput` marks a result whose value the rows leave open. It is set for `any_value` when two values differ, for `string_agg` over more than one value without an order, for a `limit` that cuts rows without an order, for `row_number` and `first_value` when rows that tie are not identical ("If the tuples were identical, the partial ordering is not a problem as the result is unique anyway"), for grouping by a floating-point key, and where an error may or may not be reached ("which another row ordering could encounter earlier").
  - `min` and `max` of floats use `std::max` and `std::min` and set no mark, so the sign of a zero slips through [I].
  - An option scrambles every order that the language does not define ("only appropriate for tests").

### Snowflake

- "Errors can vary each time the query is executed" for floats; `any_value`: "The result is non-deterministic"; `limit`: "without an ORDER BY clause, the results are non-deterministic"; `listagg`: without `within group (order by)` "the order of elements within each list is unpredictable" ([numeric](https://docs.snowflake.com/en/sql-reference/data-types-numeric), [any_value](https://docs.snowflake.com/en/sql-reference/functions/any_value), [limit](https://docs.snowflake.com/en/sql-reference/constructs/limit), [listagg](https://docs.snowflake.com/en/sql-reference/functions/listagg)) [D]. `sum` goes "into an equivalent or larger data type"; the overflow is not described [D].
- **The one strict mode by name:** `ERROR_ON_NONDETERMINISTIC_MERGE` (default true) and `ERROR_ON_NONDETERMINISTIC_UPDATE` (default false) fail where several source rows meet one target row and "the system cannot determine the action to perform" ([parameters](https://docs.snowflake.com/en/sql-reference/parameters)) [D]. They judge by the data.

### SQL Server

- **`sum(bigint)` is `bigint`** and "might appear to behave as a nondeterministic function when you use it with float" ([sum](https://learn.microsoft.com/en-us/sql/t-sql/functions/sum-transact-sql)) [D]. Whether an overflow depends on partial sums is not documented.
- **`top` without an order** "returns the first n number of rows in an undefined order"; `with ties` needs an `order by` ([top](https://learn.microsoft.com/en-us/sql/t-sql/queries/top-transact-sql)) [D]. `offset … fetch` is part of the `order by` clause, so it cannot stand without one [D, I].
- **Windows:** `row_number` and `first_value` require an `order by` in the window, and both pages call the function nondeterministic. "There is no guarantee that the rows … will be ordered exactly the same with each execution unless" the values are unique ([row_number](https://learn.microsoft.com/en-us/sql/t-sql/functions/row-number-transact-sql)) [D].
- **A refusal where a stored result must stay right:** an indexed view must be deterministic, and "only precise deterministic expressions", that is, without floats, "can participate in key columns and in WHERE or GROUP BY clauses of indexed views" ([indexed views](https://learn.microsoft.com/en-us/sql/relational-databases/views/create-indexed-views)) [D].

### Oracle

- **Zeros:** "-0 is coerced to +0" ([types](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/Data-Types.html)) [D].
- **`listagg`:** "The function is deterministic only if the ORDER BY column list achieved unique ordering" ([listagg](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/LISTAGG.html)). `row_number`: "For consistent results, the query must ensure a deterministic sort order" ([row_number](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/ROW_NUMBER.html)) [D].
- **`with ties` without an `order by`** is accepted and does nothing: "no additional rows will be returned" ([select](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/SELECT.html)) [D].
- **`merge` "is a deterministic statement.** You cannot update the same row of the target table multiple times" ([merge](https://docs.oracle.com/en/database/oracle/oracle-database/23/sqlrf/MERGE.html)) [D].
- Integer sums were not looked up: Oracle's numbers are decimals.

### TiDB

- A page of its own, ["Unstable Result Set"](https://docs.pingcap.com/developer/dev-guide-unstable-result-set/): results are unstable for a column outside `group by`, for ties ("To reduce randomness, ORDER BY values should be unique"), and for `group_concat` without an order [D]. It refuses only through `ONLY_FULL_GROUP_BY`.
- Integers are summed with `DecimalAdd`, reals with a plain `+=` that is merged across workers (`func_sum.go`) [C].

## Systems for which determinism is a property of the product

| System | Why it must agree | What it does about order |
| --- | --- | --- |
| **Materialize** | The result is maintained as rows come and go | Defines it, see below |
| **Feldera** | the same | "Feldera has only one zero and only one NaN value" ([float](https://docs.feldera.com/sql/float)). `array_agg` without an order: "unspecified (but it is deterministic)" ([aggregates](https://docs.feldera.com/sql/aggregates)) [D] |
| **Kwil** (SQL on a blockchain, over PostgreSQL) | Every node must get the same result | Where its planner has `applyDefaultOrdering` set, adds `order by 1, 2, 3, …` to a `select` and every column of the input to the order of a window function. `array_agg` without an order is ordered by its values (`planner.go`, `functions.go`) [C]. "To guarantee determinism, Kwil has a default ordering" ([0.6.7](https://pkg.go.dev/github.com/kwilteam/kwil-db@v0.6.7/internal/engine/sqlanalyzer/order)) [D]. Its numeric types are integers and decimals; no float was found in `data_types.go` [C]. For `string_agg` no such default was seen in `functions.go` [C] |
| **VoltDB** | Each replica runs the procedure itself | Up to version 9, a warning by the text when the schema is loaded, for "any non-deterministic queries in read-write stored procedures", with `select top 10` without an order as the example. At run time, replicas are compared, and a mismatch "shuts down all but one copy of each partition" ([v9](https://docs.voltactivedata.com/v9docs/UsingVoltDB/DesignProc.php)). The section on sorted queries is gone from the [current page](https://docs.voltactivedata.com/UsingVoltDB/DesignProc.php) [D]. Why was not found |
| **FoundationDB's Record Layer** | Aggregates are kept in indexes | An integer sum uses `Math.addExact` on the running total, and a double a plain `+`. `min` and `max` of doubles use Java's `Math.min` and `Math.max`, which order `-0.0` below `0.0`, so they do not depend on the order (`NumericAggregationValue.java`) [C; the order of zeros is Java's documented rule, I] |
| **Calvin** | Replicas run one agreed sequence of transactions | The paper is about the order of transactions, "otherwise replicas might diverge" ([paper](https://www.cs.yale.edu/homes/thomson/publications/calvin-sigmod12.pdf)). A search of its text for determinism found nothing on the order of rows within a query [D] |
| **Spanner, CockroachDB** | They replicate results, not statements [I] | So nothing in their design needs a query to be deterministic, and s4ql is the same: its commit objects are row-based |

**Materialize in detail,** since it cannot let the order of arrival matter:

- **Sums of floats:** "Materialize accumulates sum over real and double precision values in a fixed-point representation … each input value is truncated toward zero to a multiple of 2^-24 … for example 0.1 contributes 0.09999996423721313" ([float](https://materialize.com/docs/sql/types/float/)) [D]. The code wraps on overflow so that the conversion is "a group homomorphism", since saturating gave `1.1e31` and `-1.1e31` the sum `-1` (`reduce.rs`) [C]. Order independence is bought with precision. The same page says that a query over constants uses floating-point addition instead, so it has two answers for one sum.
- **`limit` with ties:** the rows are sorted by the `order by` and then by the whole row: `compare_columns(&order_key, left, right, || left.cmp(right))` (`top_k.rs`) [C].
- **`string_agg`, `array_agg`, `row_number`, `first_value`:** the same tie-break, by the value aggregated. The comment says why it is enough: "if two elements are equal in our compare function, then the elements are actually binary-equal (because of the tiebreaker …), so it doesn't matter what order they end up in" (`func.rs`) [C]. The documentation promises less: without an `order by` in the call, the order "is unspecified" [D]. So it defines the order and does not tell the user.
- **Integer sums:** `sum(bigint)` gives `numeric` [D].
- **Zeros:** `0.0` and `-0.0` are equal values with different bytes, and a comment in `row.rs` records that this had made equality and order disagree for lists [C]. That bears on the comment above: for two zeros, "binary-equal" is not true [I]. Which one a `min` or a `distinct` shows was not found.

## Lints

- **SQLFluff AM09,** "Use of LIMIT or OFFSET without ORDER BY may lead to non-deterministic results" ([AM09.py](https://github.com/sqlfluff/sqlfluff/blob/main/src/sqlfluff/rules/ambiguous/AM09.py)) [C]. It sees a missing `order by`, not an incomplete one.
- Rules for the same exist for Ecto and for pgvet; they came up in a search and were not read. No lint was found for ties.

## How testers keep such values out

| Tester | Means |
| --- | --- |
| **CockroachDB's sqlsmith** | `CompareMode` leaves out nondeterministic functions, puts every column of the select list into the `order by` of a `limit` ("must be fully specified … in order to make a LIMIT clause deterministic"), and sorts the output by all columns (`sqlsmith.go`, `relational.go`) [C]. Rows are sorted and floats compared approximately (`query_comparison_util.go`) [C] |
| **SQLancer** | Takes two doubles as equal within `0.001 * max(abs a, abs b) + 0.001`, and turns `-0.0` into `0.0` before comparing (`ComparatorHelper.java`) [C]. Sums under TLP: the earlier note [E] |
| **Presto's verifier** | Asks of the data whether a `limit` is determined: it runs the query again with a higher limit and looks at the last rows for a tie (`LimitQueryDeterminismAnalyzer.java`, `TieInspector`). For other queries it runs them again and compares checksums (`DeterminismAnalyzer.java`) [C] |
| **GoogleSQL** | The mark described above. Its comments name the compliance tests and "RQG" as the use [C]. What they do with a marked result was not read |
| **DuckDB, sqllogictest** | `rowsort` and `valuesort`, or an `order by` ([DuckDB](https://duckdb.org/docs/2.0/dev/sqllogictest/result_verification.html)) [D] |
| **SQLsmith** | Looks for crashes and errors and compares no results [I], so the question does not arise |
| **SQLite's own tests, Jepsen** | Nothing found on this question. Jepsen's [VoltDB report](https://jepsen.io/analyses/voltdb-6-3) mentions that nondeterminism shuts a cluster down [D] |

All of them restrict the generator or loosen the comparison. None follows the order of the engine under test, which is what s4ql's checks have done [I].

## Three measurements that bound the options

All on SQLite 3.55.0 [M].

1. **The exact total can be one that no plan gives.** For the values 1, M, -M, -M, M, 1 (M is 9223372036854775807) with the keys 1 to 6, `sum` fails with `integer overflow` by the key, by the key in reverse, by an index on the value, and by the value in reverse. The total is 2, and one mixed order gives it.
2. **A group of `-0.0` alone gives `-0.0` for `min` and `max`** in every order, so turning every zero into `0.0` gives an answer that SQLite never gives. For the values -0.0, 0.0, -0.0, the key gives `-0.0` in both directions, and an order with the middle row first gives `0.0`, for `min` and `max` alike. An index that starts with another column did that too.
3. **`on conflict do nothing`** kept `a` or `b` of two rows with one key, by the `order by` of the `select`.

So for the first two, "SQLite gives it in some order of the rows" and "SQLite gives it under a plan for this table" are different tests. The oracle's rule of 2026-12-27 is the second. A plan depends on indexes that the table may not have, so **the spec should say "some order of the rows"** if s4ql is to define any value by an order of its own.

## What follows for s4ql

"Stays within" means within "SQLite's answer or an error". **Order** means that SQLite gives the value for some order of the rows, which may not be one that a plan for the table gives.

| Kind | What others show | Stays within? | Suggested |
| --- | --- | --- | --- |
| **1. Integer `sum`** | Widen: PostgreSQL, MySQL, TiDB, CockroachDB, DuckDB, Materialize | No: another type, and a value where SQLite fails in every order | |
| | Fail by the exact total: SQL-92, GoogleSQL's reference | **Order** only, by measurement 1 | second choice |
| | Fail by the running total: SQLite, CockroachDB's `sum_int`, Record Layer | Yes, and depends on the order | |
| | Wrap: ClickHouse | No | |
| | Fail if any order overflows: s4ql, `sum.addInAnyOrder` | **Yes, always:** it gives an error or the one value of all orders | **this, everywhere** |
| **2. `min`, `max`, `group by`, `distinct` over two zeros** | One zero in the engine: Oracle, Feldera. When storing: BigQuery. In keys: Spark [E] | No, by measurement 2 | |
| | Order `-0.0` below `0.0`: Record Layer, Go | No for `min` and `max` in one statement: SQLite gives both the same zero | |
| | `0.0` if the group has both, else what it has: nobody | **Order** | second choice |
| | Leave open: PostgreSQL, DuckDB, CockroachDB [E] | Yes | |
| | Refuse, by the text or by the data: nobody | Yes | **an error where a group has both** |
| **3. `sum`, `avg` of reals** | Leave open: PostgreSQL, BigQuery, Spanner, Snowflake, SQL Server, DuckDB, MySQL, TiDB, CockroachDB | Yes | **this, named in the spec** |
| | Exact: GoogleSQL's reference. Fixed point: Materialize | No: values that SQLite gives in no order [E] | |
| | Add in an order given by the values: nobody for sums (ClickHouse and Kwil have the idea for others) | **Order**: `sum(r order by r)`, at the cost of a sort [E] | if "open" is not acceptable |
| | Refuse: nobody but SQL Server, for floats in the keys of an indexed view | Yes | no |
| **4. `limit` without a total order** | Leave open: all general engines read. `with ties`: PostgreSQL, SQL Server, Oracle, ClickHouse | Open yes; `with ties` is not SQLite's syntax | |
| | Break ties by the row: Materialize, Kwil | Yes: the text allows any of the ties | |
| | Refuse without a total order: s4ql alone | Yes | **keep** |
| **5. `string_agg`, `array_agg`, `group_concat`** | Allow an `order by` inside, and call the result open without it: most. Order by the value: Materialize and, for `array_agg`, Kwil | Yes: SQLite calls the order arbitrary | |
| | Refuse without an `order by` inside: nobody found | Yes | **this**, if s4ql gets them: they are refused today |
| **6. `row_number`, `first_value` over ties** | Leave open: PostgreSQL, MySQL, Oracle, SQL Server, which at least demands an `order by`. Functions that treat ties alike (`rank`, a `range` frame) need nothing | Yes | |
| | Break ties by the row: Materialize, Kwil | Yes: the text allows it | possible: the primary key as the last term |
| | Mark the result if rows that tie are not identical: GoogleSQL's reference | Yes, as an error | **refuse by the text unless the order is total or the rows that tie cannot be told apart** |
| **7. `on conflict do nothing` with duplicate keys in the `select`** | Fail if one row is met twice, for updates: PostgreSQL's `do update`; `merge` in Snowflake, BigQuery, SQL Server, Oracle | Yes, as an error | **this, by the data: an error where two rows of the `select` that differ have one key, unless a total `order by` says which is first** |
| | Leave open, and advise `distinct on` with an order: CockroachDB | Yes | |
| **8. A representative of equal values (`union`, `distinct`)** | Leave open: SQL-92 for text, PostgreSQL | Yes | |
| | Make them impossible: one zero, as in kind 2 | No | as kind 2 |

Notes on the table:

- **Kind 2, by the data.** The error comes exactly where two orders differ, and `x * 0.0` over values of one sign keeps working. s4ql's columns hold no `-0.0` since 2026-12-29, so only computed reals are concerned; when this note was written, a `real` column held one, as in SQLite 3.55.0. Refusing by the text would hit `select distinct price * 1.1` [E]. A `distinct` that streams under a `limit` may give a zero before it meets the other one. Then the error comes after rows, or the statement must read all rows first.
- **Kind 8, `union`.** SQLite keeps the row of the last arm in every plan tried [E], but documents no such rule. So "`0.0` if both" could be an answer that SQLite never gives there. An error stays within the rule. Of the other pairs in the question, `1` and `1.0` cannot meet, because s4ql refuses to compare an integer with a real, and the zeros are the only equal values that differ ([roadmap](../roadmap.md#order-of-rows-and-expressions)).
- **Kind 3** is the one place where this note argues against the decision as it is recorded in `oracle.md`, which lists "the last bits of a real sum". The outcome that matters more is overflow: over `1e308, 1e308, -1e308`, `sum` is finite in one order and not in another [E]. An any-order rule, as for integers, fits that: an error where the positive or the negative values alone are not finite. It was not tested, and rounding near the limit needs care [I].
- **Values that belong together.** If s4ql defines several values of one row by itself, they must come from one order, as `min(x)` and `max(x)` over two zeros show. An error has no such trap. That speaks for refusing by the data over defining [I].
- **What the caller can do** should be said by each refusal where the rules allow it: SQL Server, PostgreSQL, and TiDB all give the same advice, to add columns until the order is unique.

### A wording to start from

For the spec, as a proposal: "**An order that the statement leaves open decides no value.** Where the rows can come in more than one order and the result would differ by more than the order of its rows, s4ql gives the answer that holds for every order, or an error. The last bits of a sum or an average of reals are the exception." The phrase "differ by more than the order of the rows" is SQL-92's own.

## Not found

- Whether production BigQuery, Spanner, Snowflake, or SQL Server judge an integer overflow by partial sums.
- Why VoltDB dropped its section on sorted queries, and what Materialize shows for `min` and `distinct` over two zeros.
- Later editions of the SQL standard, Oracle's page on `any_value`, MariaDB's code, and RisingWave's handling of ties and floats (its pages were searched without a result).
- Any engine that refuses or warns, for a plain query, at a `limit` whose order is incomplete.

## Sources in code

Default branches as fetched on 2026-12-28; the head of each repository shortly after was CockroachDB 11147ab574, DuckDB 0a7e8df597, GoogleSQL 0a80a3b976, Materialize 8a5905bce1, Kwil 91310bdd48, Record Layer 2325a7344a, MySQL 4573da3722, TiDB a34a69cd44, SQLancer a513c87781, Presto 4787e1e2d4, SQLFluff cf856f6ba4. ClickHouse was read at `master` too, without a commit noted.
