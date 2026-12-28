# Aggregates

The piece of work aggregates. The research behind it, with SQLite's exact behaviour and the design questions, is in [aggregates-2026-12-08.md](../research/aggregates-2026-12-08.md).

## Decided with Markus

- **Scope (2026-12-16):** the five aggregates of standard SQL, in steps: first `count(*)`, then `count(x)`, `min`, and `max`, then `sum` and `avg`, all without `group by`, and then `group by` on columns with `having`. `total`, `group_concat`, `distinct`, and `filter` come later, by need.
- **No bare columns (2026-12-16):** a column of an aggregate query that is neither inside an aggregate nor in its `group by` is refused, in the select list, in `having`, and in `order by`. This holds also beside a single `min` or `max`, where SQLite takes the column from the row of the minimum or maximum. Markus: "sounds reasonable to be explicit".
- **Groups are streamed, and what needs every group is sorted through a spool (2026-12-16).** The cache gives the rows in the order of the `group by` columns, from an index or from its sort, and the Go operator holds one group. A temporary SQLite table orders the results of a grouped query that sorts by an aggregate. Go computes every aggregate and expression. Grouping by an expression followed in [step 6](#step-6). Markus asked for research on what other engines do ([grouping-in-other-engines-2026-12-16.md](../research/grouping-in-other-engines-2026-12-16.md)) and then said: "I'm out of my depth here, so let's follow your recommendation". So this is the lead's recommendation, which he accepted.
- **An aggregate reads forward, and its outcome is SQLite's for that order (2026-12-18).** Where the result of an aggregate depends on the order of its rows, s4ql reads the rows within each group forward and gives what SQLite gives when it reads them in that order: the last bits of a `sum` or `avg` of reals, an integer `sum` whose running total overflows, and which of 0.0 and -0.0 a `min` or `max` keeps. "Forward" follows the access that s4ql picks, so a new index can change such a result, which the documentation says. The tests still run both directions. Markus chose this over a drawn direction and over a refusal without an `order by` inside the aggregate, after the research on other engines ([order-dependent-sums-2026-12-17.md](../research/order-dependent-sums-2026-12-17.md)): no engine refuses, none varies the order of a sum on purpose in production, and a drawn direction would turn a rare difference into an error that comes on one run and not on the next. For `sum` and `avg`, [the order in the call](#the-order-of-a-sum-2026-12-28) has taken the place of this since 2026-12-28. It holds for the zeros of `min` and `max`.

## Decided by the lead

- **`count(*)` is counted in Go (2026-12-16),** over the rows that the scan gives, so that SQLite stays an independent check. Counting in the cache where the access serves the whole `where` changes no answer, and waits for a measurement that asks for it.
- **The details** are those of the section "Details that the lead decides" in the research on aggregates, except where a step here says otherwise.

## Steps

1. `count(*)` as a whole result column of a `select` from one table, with today's `where` (built 2026-12-16).
2. The generated checks and planted bugs of step 1 (built 2026-12-16).
3. `count(x)`, `min`, and `max`, several aggregates in one select list, expressions over aggregates, values beside an aggregate, an aggregate as a scalar subquery, and their generated checks and planted bugs (built 2026-12-17).
4. `sum` and `avg`, their generated checks, and planted bugs (built 2026-12-18).
5. `group by` columns, with `having`, and `order by` and `limit` on those columns (built 2026-12-18).
6. `order by` an aggregate and `group by` an expression through read spools (built 2026-12-20).

### Step 1: `count(*)`

Built on 2026-12-16 across `internal/sql/stmt`, `internal/engine`, and `conn_test.go`.

- **Typed form (`internal/sql/stmt`).** `stmt.ExprAggregate` with `stmt.Aggregate` (`stmt.AggCountStar`) and `Expression.Name` (preserving case/quoting for SQLite's misuse messages). `Select.HasAggregate()` reports whether the select list holds an aggregate. `Select.Results` holds each `count(*)` column, with `ResultColumn.Alias` or `ResultColumn.Text` as SQLite names it and no declared type.
- **Refusals.** Every unsupported form has a refusal in `internal/sql/stmt/README.md`: `* beside an aggregate`, `column beside an aggregate` (including expressions with a column), `value beside an aggregate` (for now), `count without *`, `count with an argument`, `DISTINCT or ALL`, `FILTER clause`, `OVER clause`, `aggregate other than count(*)` (`sum`, `avg`, `total`, `group_concat`, `string_agg`, and 1-argument `min`/`max`; without an argument they are `wrong number of arguments`, and with two or more they are [functions of a row](text-functions.md#more-functions-and-cast) since 2026-12-24), `count(*) as an operand` in the select list, `aggregate in a subquery` (for EXISTS select list and any subquery WHERE; scalar subquery select list stays `result column other than a column or *`), `aggregate without FROM`, `ORDER BY with an aggregate`, and `LIMIT with an aggregate`. `values` and `returning` keep their existing function refusals, and in a `default` one is `aggregate in a DEFAULT`.
- **SQLite misuse errors.** In `where` of `select`, `update`, `delete`, or `do update`, and in `set` of `update` or `do update`, `stmt.Check` accepts `count(*)` as `ExprAggregate` (treated as a number for type refusals like `count(*) || 'a'`) so `internal/engine` gives SQLite's prepare-time errors with code 1, extended code 1, offset, and exact ordering against `no such table` and `no such column`:
  - `misuse of aggregate function <Name>()` in non-aggregate `select`, `update`, `delete`, and `do update`, raised through `resolver`'s pending-error mechanism matching SQLite's `resolveExprStep` (`WRC_Prune`).
  - `misuse of aggregate: <Name>()` in an aggregate `select`'s `where`, raised after all `where` names resolve (and after `alias in WHERE` / correlated subquery refusals and result-column name length checks), when every aggregate in `where` has the same `Name.Value` byte for byte; where a later aggregate in `where` has a different `Name.Value`, which name SQLite prints depends on its plan, so s4ql refuses the statement as `not supported: second aggregate with a different name in WHERE` at the first differing aggregate (matching the precedent of `second subquery of * of more than one column`).
- **Plan and operator (`internal/engine`).** `*engine.Aggregate` sits directly above `*Filter` or `*Scan` (formatted as `aggregate count(*)`). The `aggregate` operator counts rows in Go in one `int64`, stops on `ctx.Err()` or any `where` evaluation error before yielding the single row, and yields `[Integer(count)]` even over 0 input rows. `resultRows` projects slot 0 for each `count(*)` result column.
- **Direction and telemetry.** `Conn.query` and `Conn.queryIn` do not draw a direction for an aggregate query and run its scan forward (`how.backward = false`, even when backward is forced). `statement.rows_read`, `statement.rows` (1), `statement.access`, and `statement.index` stay accurate, with no `statement.direction`.
- **Checks.** Table tests against SQLite in `internal/engine/aggregate_test.go`, `database/sql` tests in `conn_test.go`, and exact handling in `internal/engine/selectlist_test.go` and `internal/sqlite/crosscheck/drivercheck/selectlist_test.go`. Four planted faults (counting before filter, missing last row, no row over empty input, skipping rows with NULL) were planted and verified to fail both engine and driver tests.

### Step 2: Generated checks and planted bugs of `count(*)`

Built on 2026-12-16; see also [generated-workload.md](generated-workload.md).

- **Workload (`internal/sql/stmt/stmttest`).** Added `areaAggregates`, `Profile.Aggregates`, and the focused `Aggregates` profile at slot 19 of `Profiles` (kept off in `Mixed` and every other profile so zero existing digests or planted-bug profiles moved). Generates 1 to 3 `count(*)` result columns with and without aliases (repeated, column-named, quoted, and over-length), over empty and populated tables, without `WHERE` and with every generated `WHERE` form (primary key, indexes, value-first, parameters, scalar subqueries, arithmetic with evaluation errors, text functions, `randomblob`, and `EXISTS`; `IN` and `NOT IN` are not generated yet, as [in-list.md](in-list.md) records), plus alias-in-`WHERE` refusals, single and differently-cased double `count(*)` misuse in `WHERE`, misused `count(*)` in non-aggregate `SELECT`/`UPDATE`/`DELETE`, and 36 refused forms in `AggregateRefused`.
- **Required kinds.** Counted and required `count(*)` outcomes across all four generated checks (`TestDifferential`: 26 kinds, `TestConn_differential`: 21, `TestSimulation`: 20, `drivercheck`'s `TestGenerated`: 26), covering empty-table 0, filtered 0, some rows, all rows with and without `WHERE`, all six access kinds, `Query`/`QueryRow`/`Exec`, multiple columns and aliases, transactions (read-only, write before writes, write after own row-changing writes, requiring a read and compared count), evaluation errors, misuse errors, and refused texts matched against `stmttest.AggregateRefused`. No new excuse added.
- **Planted bugs (`internal/engine/bugs.go`, `TestSimulation_plantedBugs`).** Five bugs on `stmttest.Aggregates` in the `hammer` environment, each verified across 1,000 seeds with 0 findings without the bug: `countBeforeFilter` (899/1,000; 864 own), `countDropLast` (936/1,000; 936 own), `countNoEmptyRow` (997/1,000; 997 own), `countOutsideTx` (713/1,000; 340 own, every accepted violation scoped to an aggregate query in a write transaction), and `countBackward` (993/1,000; 993 own).

### Step 3 (part 1): `count(x)`, `min`, and `max`

Built on 2026-12-17 across `internal/sql/stmt`, `internal/expr`, `internal/engine`, `internal/sql/stmt/stmttest`, and `conn_test.go`.

- **Typed form (`internal/sql/stmt`).** Extended `stmt.Aggregate` with `AggCount`, `AggMin`, and `AggMax` (`Expression.Operands` holds the single argument for each; `AggCountStar` has none). `TypeOf` gives `TypeInteger` for `AggCountStar` and `AggCount`, and the argument's type for `AggMin` and `AggMax`. `Select.HasAggregate()` reports whether any result column holds an aggregate directly or inside an expression (arithmetic, text, comparison, `IS NULL` / `IS NOT NULL`, or `IN` / `NOT IN`).
- **Refusals.** Renamed `aggregate other than count(*)` to `aggregate other than count, min, or max`, removed `count with an argument`, `count(*) as an operand`, and `value beside an aggregate`, and added `duplicate aggregate with randomblob`, `more than 1000 aggregates`, `second aggregate in WHERE` (replacing the engine's `second aggregate with a different name in WHERE` so neither name nor offset follows SQLite's plan), and `real expression in min or max` (refusing per-row real expressions in `min`/`max` whose sign of zero depends on scan order, while keeping bare `REAL` columns, which could not store `-0.0` before SQLite 3.55.0, and constant real expressions supported). Bare columns remain refused everywhere in an aggregate select list, including inside expressions beside an aggregate (such as `min(a) + b` or `a = min(b)`), and `*` remains refused beside an aggregate. Values without a bare column (literals, `?`, non-column expressions, `EXISTS`) are allowed beside aggregates. Static type checks run on `min(x)` and `max(x)` where the argument's class is known (for example `min('a') + 1`). `count()`, 0- or 2+-argument `min`/`max`, `DISTINCT`/`ALL`, `FILTER`, `OVER`, aggregate in a subquery, aggregate without `FROM`, and `ORDER BY`/`LIMIT` with an aggregate stay refused.
- **Misuse and nested aggregates.** `count(x)`, `min(x)`, and `max(x)` follow the same misuse rules as `count(*)` in `WHERE` and `SET`, with any second outermost aggregate in the `WHERE` of an aggregate query refused in the statement pass as `second aggregate in WHERE`. An aggregate nested inside another aggregate (such as `min(count(*))` or `count(max(a))`) is recognized in `stmt.Check` so `internal/engine` gives SQLite's prepare-time error `misuse of aggregate function <Name>()` (code 1, extended code 1, offset of the inner aggregate) after resolving all column names, matching SQLite's `resolveExprStep` (`NC_AllowAgg` cleared while walking an aggregate's arguments). Referencing an alias of an aggregate result column inside an aggregate in `WHERE` gives SQLite's `misuse of aliased aggregate <alias>` (code 1, extended code 1, offset -1).
- **Expression evaluator (`internal/expr`).** Added `expr.Slot` (`Position`, `Type`, plus unexported NULL-sort state preserved from `Bound.Slot`), `expr.CheckAggregate(e, slot)`, and `expr.InRecordLength` so outer select-list expressions over aggregate results are checked and evaluated through the existing Go evaluator, and every text or blob element of any `IN` / `NOT IN` list whose 1-column record exceeds the length limit fails with `ErrTooLong`. Aggregate results are passed in a slot slice in text order of distinct outermost aggregates; `NULL` from an empty table or all-`NULL` `min`/`max` flows through arithmetic, text, comparisons, `IS NULL`, and `IN` exactly as in SQLite.
- **Plan and operator (`internal/engine`).** `Aggregate.Aggregates` holds deduplicated `[]AggregateTerm` in text order of first appearance (using parsed equality; statements with more than 1,000 aggregates are refused in the statement pass so SQLite's 2,000-term limit is never reached). On each run, the `aggregate` operator allocates fresh local accumulator state (no state persists across prepared-statement runs), reads passing rows forward, evaluates each distinct aggregate's argument in text order per row, ignores `NULL` for `count(x)`, `min(x)`, and `max(x)`, keeps the first equal value for `min`/`max` (strict `<` / `>`), and copies winning `TEXT` (`strings.Clone`) and `BLOB` (`bytes.Clone`) values so they outlive reused row buffers. Outer expressions and non-subquery values beside aggregates (including `randomblob`) are evaluated once when emitting the single row, after all rows are read, even on an empty table; select-list `EXISTS` is computed before the scan.
- **Checks.** Table tests against SQLite in `internal/engine/aggregate_test.go`, unit tests in `internal/expr/expr_test.go` and `internal/engine/operator_internal_test.go` (including a row source that mutates shared text/blob buffers in place across rows and repeated `rows(ctx)` runs), `database/sql` tests in `conn_test.go`, `stmt` parser/oracle tests and 5-minute `FuzzCheck`, and removal of the 9 newly supported forms from `stmttest.AggregateRefused` (pinning the `aggregates` profile digest while leaving all other profiles unchanged). Five planted faults (`NULL` counted by `count(x)`, `NULL` taken as minimum, `min`/`max` swapped for `BLOB`, leftover accumulator/prepared state, and uncopied winning text) were planted and verified to fail before removal.

### Step 3 (part 2): an aggregate as a scalar subquery

Built on 2026-12-17. In the `where` of a `select`, an `update`, or a `delete`, either side of a comparison can be a scalar subquery with one aggregate result column. The other side must name a column of the outer statement, as in `where (select count(*) from u) > k`.

- **Scope.** The result can combine aggregates, as in `max(a) - min(a) as spread`. Each query resolves its own aliases and checks its own `where` for aggregate misuse. The limit of 1,000 aggregates counts the whole statement. An argument that names an outer column makes the subquery correlated, which s4ql refuses. An aggregate in `exists`, a subquery inside a subquery, and `order by` or `limit` on an aggregate stay refused.
- **Misuse.** The engine checks an aggregate subquery's `where` for `misuse of aggregate` after resolving the names in the outer `where` and before checking `returning` or binding arguments. SQLite's plan can decide which error wins if two subqueries have this misuse, or if an `update` or `delete` also has a scalar `select *` of several columns. In either case s4ql refuses the second offending subquery as `competing subquery errors in WHERE`.
- **Evaluation.** The [rules of slice 15](../roadmap.md#slice-15-a-scalar-subquery-in-where) apply to each occurrence. The engine computes each occurrence once per run in the statement's transaction, before the outer statement reads or changes a row. Two identical subqueries have separate accumulators and make separate calls to `randomblob`. The refusal of duplicate aggregates with `randomblob` applies within each select list. The aggregate reads all passing rows forward, draws no direction, and gives exactly one row. With no passing rows, both forms of `count` give 0, and `min` and `max` give `null`.
- **Comparison.** The engine checks the class of the bound expression before reading rows. An empty table does not make `min` of a text column comparable with an integer. The value can serve a lookup or a range bound of the outer query.
- **Checks.** `FuzzCheck` compares the aggregate expression and statement with SQLite by value. `TestEngine_aggregateSubquery` covers reads and writes against SQLite. Removing the newly supported scalar `count(*)` from `stmttest.AggregateRefused` changes only the `aggregates` profile digest.

### Step 3 (part 3): generated checks and planted bugs

Built on 2026-12-17; see also [generated-workload.md](generated-workload.md).

- **Workload (`internal/sql/stmt/stmttest`).** Extended only `stmttest.Aggregates` (slot 19, digest `"64e17489228d8987"`, all 19 other profiles unchanged) to generate `count(x)`, `min(x)`, and `max(x)` across integer, real, text, and blob columns, nullable columns with NULLs and ties, expressions over aggregate results, repeated aggregates, values beside aggregates (literals, parameters, constant expressions, `EXISTS`), aggregate scalar subqueries in `WHERE` of `SELECT`, `UPDATE`, and `DELETE` (including indexed outer accesses and `UPDATE`/`DELETE` reading the table they modify), evaluation errors in both argument and outer-expression phases, nested-aggregate and aliased-aggregate misuse, competing subquery errors, and the remaining refused forms in `AggregateRefused`.
- **Production fix found by the checks.** Clean simulation seed `5235` in `hammer` surfaced a SQLite discrepancy in `main`: for a correlated aggregate subquery like `SELECT a FROM t WHERE a < (SELECT max(temp) AS m FROM u WHERE min(m) IS NOT NULL)`, SQLite binds `max(temp)` to the outer query and returns `misuse of aggregate function min()`, while s4ql returned `misuse of aliased aggregate m`. Probing around it also caught `UPDATE`/`DELETE ... WHERE i < (SELECT max(i) FROM u) RETURNING nope` and `... (SELECT max(a) AS m FROM u WHERE m IS NOT NULL) RETURNING nope` returning `no such column: nope` instead of refusing before `RETURNING`. Fixed in `internal/engine` (`subquery.go`, `expression.go`, `operator.go`) by refusing as `correlated subquery` (or an earlier `alias in WHERE`) whenever correlation can change aggregate misuse, while keeping independent `no such column`, `no such table`, and `sub-select returns` errors before the refusal. Pinned by table tests and a 4,000+ statement combinatorial search against SQLite in `TestEngine_aggregateSubquery`, and modelled in the oracles via `stmttest.CorrelatedAggregateFilter`.
- **Oracles and required kinds.** Hardened all four generated checks (`TestDifferential`, `TestConn_differential`, `TestSimulation`, and `drivercheck/TestGenerated`) with two-phase aggregate evaluation (`stmttest.AggregateTerms`, `RowWalk.AggregateValues`), aggregate scalar subquery routing, `CompetingSubqueryRefusal`, and strict post-comparison counting (`stmttest.AggregateKinds`, `AggregateSubqueryUsesIndex`), adding 39–41 new required kinds to each `.kinds` file with `floor(total / 3)` floors and zero new excuses.
- **Planted bugs and nightly sharding.** Added 9 new planted bugs to `TestSimulation_plantedBugs` on `stmttest.Aggregates` in `hammer` (`countArgCountsNull`, `minTakesNull`, `maxByLength`, `maxDropLast`, `aggNoCopyWinner`, `aggExprFromFirst`, `aggSubqueryOutsideTx`, `aggSubqueryOwnChanges`, `aggSubqueryNullZero`), verified all 14 aggregate bugs across 1,000 seeds with 0 findings without the bug, capped `changedOneByOne` at 256 steps so primary-key-shifting updates cannot loop forever, and split `simulation-engine` in `.github/workflows/nightly.yml` from 3 shards to 6.

### Step 4 (part 1): `sum` and `avg`

Built on 2026-12-18. Both work as result columns, in expressions over aggregate results, and in scalar subqueries, as in `where price > (select avg(price) from items)` for a real `price`.

- **Types.** Each run binds the argument before reading any rows. Integers, reals, and NULL are allowed. The refusals are `text in sum`, `blob in sum`, `text in avg`, and `blob in avg`, even for an empty table. A parameter may change type between runs. Within a run, the argument has one type apart from NULL, so SQLite's rule that a later real clears an integer overflow never applies.
- **Results.** Both skip NULL and give NULL when no values remain. `sum` gives the type of its argument. `avg` gives a real and divides by the number of values left. Both follow SQLite's compensated summation for reals. For integer inputs, `avg` starts with an integer total and switches to compensated summation if that total overflows.
- **Order (replaced on [2026-12-28](#the-order-of-a-sum-2026-12-28)).** All aggregates read their access forward, including in scalar subqueries. A new index can change the result, as [the roadmap](../roadmap.md#order-of-rows-and-expressions) explains. This settles the signed-zero case in step 3. `min` and `max` accept per-row real expressions and keep the first of two equal values.
- **Errors.** An integer `sum` records overflow at any addition and gives SQLite's `integer overflow` (code 1, extended code 1) even if the final mathematical sum fits. Where SQLite gives infinity, s4ql gives the same evaluation error as for non-finite arithmetic. The engine finishes the aggregates in order of first appearance after reading all rows and before computing outer expressions. An error in a later row's argument therefore takes precedence over an earlier overflow.
- **Generated checks.** Removing `sum` and `avg` from `stmttest.AggregateRefused` changes the `aggregates` profile. The checks now compare real expressions in `min` and `max` as supported queries.

### Step 4 (part 2): Generated checks and planted bugs of `sum` and `avg`

The four [generated checks](generated-workload.md#sum-avg-and-signed-zero-2026-12-18) give SQLite the rows in the engine's scan order. They compare errors and the exact bits of real results, including the sign of zero when two values tie for `min` or `max`. The simulation caught all eight new planted bugs and all 14 earlier ones in the [1,000-seed run](../../internal/engine/README.md#results).

### Step 4 (part 3): Order-sensitive sums after a rollback

Repeating the setup of `totals` and reading both orders again [raised the counts and floors](generated-workload.md#order-sensitive-sums-2026-12-18) at the same sample sizes. The first 18 `hammer` seeds of `aggregates` now catch `sumFinalOverflow` twice by its own violation.

Seed 10131 exposed a mistake in the checks. Two scalar subqueries misused aggregates in their filters, and one filter named an outer column. The checks now require the engine's [exact refusal and offset](../../internal/engine/README.md#scalar-subqueries) for each of `select`, `update`, and `delete`. The engine did not change.

### Step 5: `group by` columns and `having`

Built on 2026-12-18. For example, `select g, sum(i) from t group by g having count(*) > 1 order by g limit 3` gives the sums of the first three groups with at least two rows.

- **Grouping.** Step 5 accepted distinct table columns. [Step 6](#step-6) added expressions. [Positions and result aliases](joins.md#step-7-names-in-sqlites-order-aliases-and-positions) came later. A table column wins over an alias of the same name. Two rows belong together when all their grouping values compare equal, counting two NULLs as equal. No passing rows give no groups.
- **Columns.** A grouping column can stand inside or outside an aggregate, as in `select g, g + sum(g) from t group by g`. A group needs no aggregate call. The pass refuses `*` in a grouped select list and bare columns in the list, `having`, and `order by`, even beside a single `min` or `max`. A grouping column alone keeps its declared type and the table's spelling of its name. An expression takes its text as its name and has no declared type. An alias replaces either name.
- **Filtering.** `having` takes comparisons, tests for NULL, and `in` or `not in` lists, joined by `and`. It can name aggregates absent from the select list. The engine refuses aliases, a value used as a condition, and comparisons between classes, such as `count(*) = '2'`. Without `group by`, `having` can discard the single group of an aggregate select, even on empty input. Without grouping or an aggregate in the select list, SQLite gives `HAVING clause on a non-aggregate query` (code 1, extended code 1).
- **Names.** The engine resolves `having` before `where` and all `group by` terms before SQLite's error for an aggregate alias there. For example, `select count(*) as n from t group by n, bad` gives `no such column: bad`. If a grouping term names an aggregate alias of the outer query, SQLite gives `aggregate functions are not allowed in the GROUP BY clause` after checking all grouping terms and before checking later outer conditions. An outer table column takes precedence over an outer result alias of the same name. In `having`, as in `where`, an `in` or `not in` list of one constant ends the name lookup at a pending error before the engine visits that constant.
- **Aggregate scope in a grouped scalar subquery.** SQLite allows aggregates while resolving names in the inner `where`, even when every aggregate in the select list belongs to the outer query. A missing column there wins over a later refusal in either order of the conditions. Before checking `returning`, the engine refuses an aggregate alias in `where` or an aggregate whose argument refers only to outer columns, since SQLite can report aggregate misuse first. With `k` from the outer table and `j` from the inner one, `count(k) + sum(j)` has one such call. In `count(k + j)` the call belongs to the inner query, so an unknown `returning` column still gives a name error. The same rule applies in `having`, after resolving aliases. Without `group by`, a correlated aggregate argument still causes a refusal at the first aggregate in `where` or before `returning`, even if the argument also names a local column.
- **The order of groups (2026-12-19).** One draw turns all grouping columns omitted from `order by` together, as in the [roadmap](../roadmap.md#order-of-rows-and-expressions). Users of [other engines](../research/group-order-2026-12-19.md) came to depend on a fixed order and saw their queries break when the plans changed. Varying the groups keeps that dependence visible. Each group still reads forward, so the draw can change which group fails first without changing a sum or making it overflow.
- **Scanning backward.** The cache can reverse the grouping terms of a sort and leave the primary key forward. An index can run backward directly when the group holds the primary key. For larger groups SQLite scans the index backward and sorts each group's rows by the rest of the key forward. With a partial `order by`, the cache visits the distinct ordered prefixes forward and pins each one for that scan. This keeps the sort to one group even when many groups tie on the explicit terms.
- **Order and errors.** The scan gives one group at a time. With `group by`, the engine tests constant `having` conditions once before reading rows, even on empty input, unless `limit 0` skips the aggregate. The first false or NULL stops these tests and discards all groups. On each row that passes `where`, the engine tests `having` conditions that use grouping columns but no aggregate or `randomblob` before it evaluates aggregate arguments. For example, `select s, sum(i) from t group by s having s is null` never sums another group's rows, so an overflow there cannot fail the query. The engine finishes the aggregates before testing the remaining conditions and computing the result expressions. When the query streams groups, earlier groups reach the caller before a later group's error. A `limit` counts only groups that pass `having` and can stop before that error.
- **Ordering and limiting groups.** `order by` accepts grouping columns and their aliases. A [total order](limit-order.md) needs all the grouping columns, even for `limit 0`. Step 5 left ordering by an aggregate to [step 6](#step-6).
- **Scalar subqueries.** A grouped subquery gives NULL for no result row, the value for one, and [`ErrSubqueryRows` at the second](subquery-rows.md), where SQLite takes the first. Without a limit, the subquery ignores the requested order when choosing the scan. A total `order by` with `limit 1` chooses one group.
- **Generated checks.** Removing `select count(*) from t group by g` and `select count(*) from t having count(*) > 0` from `stmttest.AggregateRefused` changed only the `aggregates` digest, from `fd771a4144a756fe` to `cb7c4d272570bd48`. The planted bug `aggExprFromFirst` runs only without `group by`, since it stores the first row's aggregate values where a grouped query stores its key.

### Step 5: Generated checks of grouping (2026-12-19)

The [generated checks](generated-workload.md#group-by-and-having-2026-12-19) ask SQLite to rank groups in the drawn order and compute each group separately in forward input order. They compare every row before an error. With `where j >= 1 group by g, j order by j desc`, the bound applies to `j`. After the scan pins each `j`, it must still visit the group with NULL in `g`. A separate check requires a `having` comparison that gives NULL for a group and thus discards it.

A grouped scalar stops at its second passing group, even for `select g from batches group by g`. The checks take its type from the selected key. For example, `select s from batches group by s` gives text, so comparing its result with the integer primary key `k` must fail.

In a SELECT, a wide scalar stops name resolution before deferred refusals or competing errors. An earlier correlated result in an ungrouped aggregate subquery can fail as soon as its WHERE reaches an aggregate. With GROUP BY, name resolution continues. The checks also distinguish calls in the select list or HAVING that belong to the outer query from calls with a local argument. For a write, competing subquery errors precede deferred name refusals.

### Step 5: Planted bugs of grouping (2026-12-19)

The [engine simulation](../../internal/engine/README.md#results) plants 21 bugs in key comparisons, group boundaries, scan direction, `having`, `limit`, error order, and grouped scalar subqueries. For example, a scan that reverses each group's inputs can visit the groups in the right order and still give a different sum. The [core simulation](../../internal/core/README.md#planted-bugs) checks two mistakes when scanning distinct prefixes. One skips the first prefix. The other applies the bounds on the prefix again to the next column.

### Step 6

Built on 2026-12-20. `select g, count(*) as n from t group by g order by n desc, g limit 3` returns the three largest groups, breaking ties by `g`. Writing `count(*)` in place of `n` gives the same order. A sort key can also combine aggregates and grouping columns, as in `order by sum(i) + g desc`.

- **Order.** The scan keeps each group's inputs forward. The engine finishes the aggregates and tests `having` before it [spools](operators.md#spooling-reads) a group. Grouping terms omitted from `order by` break ties in the direction of one draw. A `limit`, even zero, requires every grouping term in `order by`, directly or by alias. A term inside a larger expression does not count.
- **Errors.** An error while computing any group precedes the first result row. Without a limit, the engine computes result expressions outside the sort key first. With a positive limit it computes the keys first, then the remaining expressions only for a group that enters the leading results so far. A later group can still displace it and free its share of the spool limit. `limit 0` skips the scan. See [the evaluation order](../roadmap.md#order-of-rows-and-expressions).
- **Scalar subqueries.** In `where k = (select g from t group by g order by count(*) desc, g limit 1)`, the subquery chooses the largest group, breaking ties by `g`. It reads forward and draws no direction. A scalar subquery can order by an aggregate only with both `group by` and `limit`.
- **Telemetry.** The statement event sums the rows and bytes that all its spools keep in `statement.spool_rows` and `statement.spool_bytes`. The totals include the final counts of closed subquery spools and exclude rejected and evicted groups. The outcome `spool_limit` means the next insertion would exceed `s4ql.Options.SpoolLimit`.
- **One group.** Without `group by`, the engine computes aggregates used only in `order by`. For example, `select count(*) from t order by sum(i) + 1` can fail with `integer overflow` in `sum(i)`. SQLite skips the addition because there is at most one result to order. The engine does too and opens no spool. It still refuses `limit` on an ungrouped aggregate.

#### Grouping by an expression

Built on 2026-12-20. In `select g, lower(name) as n, count(*) from t group by g, lower(name) order by g, n`, rows with the same `g` and names that differ only in ASCII case fall into one group.

- **Terms.** Each term names at least one table column. It may use any [supported deterministic expression](../../internal/sql/stmt/README.md#aggregates) over those columns. Calls of `randomblob` can give a new value on every evaluation, so the engine refuses them in grouping terms. A result alias or a position [stands for its expression](joins.md#step-7-names-in-sqlites-order-aliases-and-positions). A table column still takes precedence over a result alias of the same name.
- **Matching.** A reference outside an aggregate in the select list, `having`, or `order by` must lie within a matching grouping term. For example, `group by g/2` allows `g/2 + sum(i)` and refuses the bare column `g`. The pass compares expression trees and literal tokens just as it does for sort keys. A column with its table and without is [one column](names.md#one-column-in-two-spellings). A real literal keeps its spelling, so `g/2.0` differs from `g/2.00`.
- **Input order.** A computed term requires a [read spool](operators.md#spooling-reads) for the inputs. The engine reads the access forward, tests `where` and the deterministic `having` conditions on grouping terms, and evaluates the keys in text order. Even where an index orders a leading column, the engine fills the whole spool before starting a group. Streaming one prefix at a time could give an earlier group before an error in a later key. The spool accepts up to 999 terms, including any plain columns.
- **Groups.** The spool orders the rows by the requested grouping terms, then by omitted terms in the direction of the draw. Ties keep their arrival order. Go holds one group at a time. A sort by an aggregate leaves omitted terms ascending in the input spool and applies the draw in a second spool for finished groups. Both count against the same limit, including in scalar subqueries of `select`, `update`, and `delete`.
- **Equality.** Two NULLs, equal integers and reals such as `1` and `1.0`, and both signs of zero group together. Text uses BINARY collation and blobs compare byte for byte. A bound grouping expression currently has just one non-NULL type. Both signs of zero can occur in one real expression, such as `v * 0.0`.
- **Which key the group shows.** A term that is a plain column shows the value of the row that the last `min` or `max` takes, in every place, and without one that of the first row. Only the zeros of a `real` column can differ. Of a computed term, SQLite copies the first row's key into the last matching result column. It can compute the expression again elsewhere, including inside another expression or when a separate sort supplies that result. Those occurrences use the first row unless the last distinct `min` or `max` selects another row. To find that call, SQLite walks the select list, `order by`, then `having`. The engine still evaluates aggregate arguments in the select list first, then `having`, then `order by`. For example, with rows `(k, v)` of `(1, -1.0)` and `(2, 1.0)` in that order, `select v*0.0, v*0.0, max(k) from t group by v*0.0` gives `0.0, -0.0, 2`. The first result uses the row of the maximum. The second keeps the sign of the first row's key. That is the rule for an expression. Since 2026-12-25 a term that is a column of a body that SQLite streams shows the row of the last `min` or `max` everywhere, as in SQLite. A computed column of a body that SQLite merges follows the rule for an expression.

  Where the row cannot be told, s4ql refuses the query: "GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX". A known rewrite adds `0.0` to the expression that computes the term, since `r * 0.0 + 0.0` is never `-0.0`. The query then shows `0.0`, also where SQLite would show `-0.0` without it. The rule is `level.oneExtremum`, one since 2026-12-26 for two that were built side by side. It takes only a term for which `level.signed` says that it can be `-0.0`, whatever the rows hold: a `real` column of a table since SQLite 3.55.0, and a computed real but for a sum, `abs`, `round`, a negation, `+` with a term that is never `-0.0`, `-` with a literal other than zero, a function that chooses one of such values, and an integer as a real. It holds for a body in a join too. There SQLite takes a value of the right table of a left join for a column, and shows it as one, unless a condition refuses its NULL and SQLite runs an inner join, where s4ql refuses the query. Beside a window function, s4ql refuses every computed term of a join of bodies that can show both zeros. Elsewhere it refuses the query, beside a `min` or `max`, for:

  - three or more calls over a body that SQLite can merge, where two of them can be one: `min(a), max(k), min(b)` over `k+1 as a, k+1 as b`, which SQLite takes for two calls, or over `k+1.0 as a, k+1.00 as b`, which it takes for three;
  - a call of a column that is a subquery, written again after another call: `min(a), max(w) … order by min(a)`. SQLite takes no two copies of a subquery for one. An arm whose rows SQLite sorts has each result twice;
  - a computed term in an arm whose rows SQLite sorts: one of a `union`, or of a compound with an `order by`;
  - beside a window function, a term that is a computed column of a body that s4ql streams, and one that reads both a computed column that is a term and a column that is none, as `z * b` in `group by z * b, z`;
  - a computed term beside two terms that can be one value, or where a term has a subquery in it;
  - a value that is longer than 1,000 parts or 64 KiB once the values of the body are written into it, where the others would have to be compared with it, or terms of more than 10,000 parts together, which are not all searched for a subquery.

  A body that SQLite merges and s4ql streams, as `(select a, r * 0.0 as z, 1 as one from t)`, is no longer refused for itself: the engine follows which row SQLite shows there.
- **Record length.** SQLite can include more source columns in its grouping record than the input spool needs. A partial or reordered `order by` can also give SQLite a separate result record where the engine streams the groups. The [length checks](../../internal/engine/README.md#aggregates) account for both. Only bytes the spools retain count against `SpoolLimit`.
- **Scalar record length.** SQLite adds `limit 1` to a scalar subquery and keeps its `order by`. Even without an explicit limit, the engine counts the source columns of those terms in the grouping record and the sequence number in a separate result record. With several plain columns in the same order in both clauses, SQLite can read the groups from an index in a different order and sort them again. If that optional record would exceed the length limit, the engine refuses the query. A required record that is too large gives `string or blob too big` and resets the change count of an update or delete to zero.

#### Generated checks

The [grouped workload](../../internal/sql/stmt/stmttest/README.md#grouped-queries) varies computed keys, orders groups by aggregates, and uses both in scalar subqueries of reads and writes. The oracle checks for errors in the keys in forward access order, then asks SQLite for the groups in the order of the draw.

All four checks require SQLite to discard at least one group and keep another under aggregate `having`, including a NULL predicate, ranked column groups, computed groups, and a sort whose limit also removes groups. A sort term counts when it distinguishes two groups that tie on all preceding terms. The pair must include a visible group, so even `limit 1` can exercise a direction.

All four generated checks require both signs of zero in one group through SQL. A bound grouping term has one non-NULL type, so SQL cannot put integer `1` and real `1.0` in the same key position across rows. `TestGroupNumericKeys` checks that pair against SQLite at the operator boundary. If `CASE`, `coalesce`, or a typeless column makes the pair possible, add a required generated kind for it.

#### Planted bugs (2026-12-20)

The [engine simulation](../../internal/engine/README.md#results) checks 18 faults in ranking, computed groups, and scalar selection, and three in the core’s read spool. After a difference, the oracle checks which changes to the order, grouping, or filter explain the rows or scalar. A backward draw can affect the inputs or break ties between ranked groups. The checks distinguish those two decisions from reversing the explicit sort terms.

In 1,000 seeds each, 162 found reversed ties in the read spool, 140 found lost directions after the first term, and 26 found eviction of the best candidate. Every detecting seed passed with its fault off. A ranked group’s key includes every grouping term. That leaves a full tie between candidates to `TestReadSpoolCandidates`, which checks that the earlier row survives.

#### Eviction and the statement budget (2026-12-22)

Two [grouped queries](../../internal/sql/stmt/stmttest/README.md#grouped-queries) rank groups in reverse arrival order, one ascending and one descending. All four checks require a group that arrived after the first N to appear in the first N results, and a group that displaced another by a later sort term, after a tie on the first. `spoolEvictBest` now runs within the usual 100 seeds, and `spoolFirstTerm` compares candidates by the first term alone.

The [simulation](../../internal/engine/README.md#how-it-is-tested) draws small spool limits from the seed. An input spool and a result spool each fit alone but exceed the limit together. The same holds for a cache sort and a result spool. A last, wide winner of `limit 1` must be refused after every narrow one was evicted. A sort by an expression's alias and an update with `returning` are probed on both sides of the size at which their rows leave Go, each with a statement that must fit and one that must be refused. Six planted bugs give each spool its own budget, give the cache sort a separate budget, keep charging for an evicted row, free an evicted row twice, or charge nothing for the rows of a sort or of a `returning` while they are in Go.

## Window functions (2026-12-24)

`count(*) over ()` and `row_number() over ([partition by ...] order by ...)` run as whole result columns of a `select` from one table, a join, or [a body](#window-functions-in-a-body-2026-12-24), and `count(*) over ()` also with `group by`. The rule is in the [roadmap](../roadmap.md#reading), the operator in the [engine's README](../../internal/engine/README.md#window-functions), the forms in the [README of the statement pass](../../internal/sql/stmt/README.md#window-functions), and the checks in the [generator's README](../../internal/sql/stmt/stmttest/README.md#window-functions).

### Decisions of window functions

- **Two functions only.** `count(*) over ()` gives the total beside a page, and `row_number()` a number in a partition. The application computes every other window function from the rows in the order of its window.
- **A `row_number()` whose order can tie is refused.** SQLite numbers rows that tie by its plan, so a new index can change the numbers. `partition by` and `order by` must therefore include the primary key of every table, or a [unique set without `null`](schema.md#orders-by-a-unique-set), as plain columns, as a `limit` requires of `order by`.
- **Every row is held before the first is given.** The count needs the last row, and a number needs the sort. One spool for each different window and a last one in the order of the statement do both. All count against `Options.SpoolLimit`, so a `select` with one `row_number()` and no `limit` holds each row twice. A column that the statement does not use is held as `null`, in four bytes, but for the primary keys.
- **The access is that of the `where` alone,** read forward. An index that holds the order of the window saves no sort.
- **The draw decides the order of the rows and never a number.** Rows without a total `order by` come in either direction.
- **The alias of a number orders the rows,** also under a `limit` if every term of its `partition by` is in the `order by` too, as in `order by g, rn limit 10`. An expression counts too if the `order by` has the same one.
- **An error comes where s4ql's rules put it.** One in the `where` or in a term of a window comes before any row. One in the select list comes after the rows before it, and only for a row that the `limit` leaves. Groups in the order of an aggregate keep [their own rule](../roadmap.md#order-of-rows-and-expressions): there an error comes before every row, also for a group that a later one displaces.
- **The event has two attributes of its own,** `statement.windows` and `statement.windows.rows`. The second beside `statement.rows` shows a page that costs a whole table.

### Refusals of window functions

Each form is refused by the name that [`stmt.Refusals`](../../internal/sql/stmt/refusals.go) has for it. `TestEngine_windowRefusals` has each. The rewrites that are known are in the [notes for the agent skill](agent-skill.md#window-functions), but for the two that stand here.

- `lag`, `rank`, and every other window function, and an aggregate over a window with `order by` or a frame, such as a running sum.
- `count(*) over (partition by g)`, `sum(n) over ()`, and other aggregates over a window without `order by`, also beside `group by`, such as `sum(count(*)) over ()`.
- `filter (where ...)` beside `over`, and `over w` with `window w as (...)`.
- `row_number()` without `over` or without `order by` in its window, or with an `order by` that can tie.
- A frame, a constant term, `row_number(*)`, and `nulls last` and `nulls first` in a window.
- Without `group by`, a window function beside or over an aggregate, as in `select max(k), count(*) over ()`, `sum(max(k)) over ()`, and `max(k), sum(n) over ()`, and a term with an aggregate.
- A term with `randomblob`.
- A window function outside the select list: in `where`, `having`, `set`, `values`, `returning`, and a condition of a subquery, and as a part of an expression, as in `row_number() over (...) - 1`.
- `order by row_number() over (...)`, `order by count(*) over ()`, also by its alias or position, and a larger term with a window function, such as `order by 0 - rn`.
- The position of a `count(*) over ()` in `group by`, which SQLite refuses too.
- `row_number()` with `group by`, also in `order by`.
- `select distinct` with `count(*) over ()` or with `row_number()`, also where only its `order by` has one.
- A window function in a scalar subquery, in the subquery of `in`, in the list of `exists`, and in a `select` without `from`.
- A `row_number()` around a body whose rows can tie in its window. A known rewrite puts what tells the rows of the body apart in the `order by` of the window, and first in the list of the body if it is not there.
- A row over the length limit. A known rewrite leaves out a long column.

### Known differences of window functions from SQLite

- **The order without `order by`.** For `select k, row_number() over (order by n, k) from p`, SQLite happens to give the rows in the order of the window. s4ql gives them in the order that it drew. The numbers are the same.
- **A length that random bytes decide.** A row is refused as over the length limit where the bytes of a `randomblob` choose a value, and everything that it is computed from, its conditions too, could be too long. For `nullif(hex(randomblob(k)), '')` with a window function, whose `randomblob` has no literal length, that is every row. Under a `limit`, so is a row where the length of such a `randomblob` is null or less than 1.
- **A window function outside the select list.** For `select k from p where row_number() over (order by k) = 1`, SQLite gives `misuse of window function row_number()`, and for `count(*) over ()` in a `returning`, `misuse of window function count()`. s4ql refuses both.
- **The alias of a window function in a subquery.** For `select k, row_number() over (order by k) as rn from p where exists (select rn, bogus from c)`, SQLite gives `misuse of aliased window function rn`. s4ql takes `rn` as a name of the statement around the subquery, which it refuses, and gives `no such column: bogus` before that.
- **A column beside an aggregate.** For `select count(*) over (), k, max(n) from p`, SQLite takes `k` from the row of the maximum that its scan meets, and from any row where every `n` is `null`. s4ql refuses it.
- **`distinct` ordered by a `count(*) over ()` alone.** For `select distinct g from p order by count(*) over () - k limit 1`, SQLite keeps of the rows with one `g` the first that its plan reads, here by an index on `g`. s4ql refuses it.
- **An order that can tie.** For `select row_number() over (order by n) from p`, SQLite numbers the rows with one `n` by its plan. s4ql refuses it.
- **A row near the length limit.** SQLite's sorters make a record of a row, which holds a long value once or more, by its plan. For `select k, s, row_number() over (order by s, k) from p`, s4ql refuses a row whose longest possible record is over the limit, also where SQLite's plan makes none that long, and also a row beyond the `limit` of the statement. It can do so from an `s` of a third of the limit on. The limit is a billion bytes unless `sqlite3_limit` lowers it.

### Open for window functions

- **Open: the last spool where the statement has the order of its window.** For `select k, row_number() over (order by k) from p order by k`, the rows come out of the first spool in the order of the statement, so the last one could be left out unless a `count(*) over ()` needs it.
- **Open: aggregates over partitions,** as `sum(n) over (partition by g)`.
- **Open: a window function in a subquery of `in`, of `exists`, or as a value.** It waits for bodies in subqueries, which [CTEs](cte.md#open) have open too.

## Window functions in a body, 2026-12-24

`select ... from (select ..., row_number() over (partition by g order by ts desc, k) as rn from t) where rn = 1` runs, also with a CTE, over joins, and around another body. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), under "A `select` over a common table expression or a subquery".

### Decisions of window functions in a body

- **A body with a window function is never merged,** since a condition around it would come before the window. It is streamed, and its spools count against the `Options.SpoolLimit` of the statement with every other.
- **No condition goes into the body.** `where g = 5` around a body with `partition by g` could, and would then read one partition by an index. The text of the body decides what it reads. So the condition belongs in the body.
- **A `limit` around the body names the primary key of its table or a unique set without NULL,** as around any other body. A number alone is not enough, also not under `rn = 1`, where the terms of the `partition by` would do.
- **A window around a body can tie too.** The body has no primary key, so a `row_number()` must name what tells its rows apart: the grouping terms, the primary keys or unique sets without NULL that it shows, or the list of its `distinct`. Otherwise the refusal is `row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window`.
- **A window around a body draws nothing** for the rows that tie in the `order by` of the statement. They keep the order of the body, as every sort around a body does. Since 2026-12-25 a `row_number()` over a `union all` is the exception: its arms read forward, and the rows that tie turn by the draw of the first arm that has one.
- **The number of an expression ends the order of a `limit` too.** A plain body can turn a column into an expression, as in `select k, row_number() over (partition by x order by k) as rn from (select k, a + 1 as x from t) order by x, rn limit 5`. So an expression in `partition by` counts as named in the `order by` if a term of that is the same expression.
- **`statement.windows` and `statement.windows.rows` are sums** over the statement and its bodies.

- **Each arm of a `union` or `union all` has windows of its own,** which see the rows of that arm. A window around a compound sees every row that the compound gives. The two attributes of the event are sums over the arms too.
- **A `unique` column that takes `null` does not make a window total.** `row_number() over (order by code)` with `code int unique` is refused and asks for the primary key, as a `limit` does. With `code int not null unique` it runs since 2026-12-25 ([the rule](schema.md#orders-by-a-unique-set)).

### Known differences from SQLite

Here s4ql gives an error where SQLite gives rows, and never other rows.

- **A condition on the terms of `partition by`.** `select k from (select k, a, row_number() over (partition by a order by s || s || s, k) as rn from t) as x where a = 1 and rn = 1`, where an `s` of another `a` is too long: SQLite moves `a = 1` into the body and gives its row. s4ql numbers every row, and gives `string or blob too big`. With `a = 1` in the body it gives the row too.

### Open for window functions in a body

- **Open: `limit` around `where rn = 1` ordered by the terms of the `partition by`,** as `select g, ts from ranked where rn = 1 order by g limit 10`, or around any filter ordered by a number without `partition by`. No two rows tie, but s4ql asks for the primary key too.
- **Open: a condition around the body on the terms of every `partition by`,** which could choose the access of the body.

## Read forward at every level, 2026-12-25

An aggregate over a body, a `union`, or a `distinct` took its rows in a drawn direction, so one statement on unchanged data could give two sums, or a sum on one run and an overflow on the next. The [study of sums](../research/real-sums-2026-12-25.md) measured three such statements, and the [study of negative zeros](../research/wdoed-negative-zero-2026-12-25.md) a fourth, where the draw decided the sign. The rule of 2026-12-18 above now holds at every level. [The roadmap](../roadmap.md#order-of-rows-and-expressions) has it in full.

### Where a direction is drawn

Each line has what draws, what takes the rows, and whether their order can change more than the order of the result.

| What | Where in `internal/engine` | What takes the rows | Can their order change a result? |
| --- | --- | --- | --- |
| The draw itself | `engine.go:170` | Every level of a query, and `returning`. | See the rest. |
| One for a `select`, and for the groups of an aggregate | `engine.go:325` | The rows of one table, of a `distinct`, of a `union`, of a window function, and the grouping terms that the `order by` leaves out. | No, where the level is the statement. In a body, see the next lines. |
| One for each later table of a join | `engine.go:328` | The lookups of the join. | As above. |
| What takes the draws back | `engine.go:300`, `engine.go:288` | What an aggregate, a `distinct`, a `union`, a `limit`, or a `row_number()` over a `union all` reads, at any depth. | **Yes:** the last bits of a real sum, its infinity, the overflow of an integer sum, the sign of a zero, the number of a row, and whether a row left out by a `limit` fails. Forward since this step. |
| The scan of one table | `operator.go:3931` | The level that reads it. | No. An aggregate and a sort of a `distinct` never turn it. |
| The key that delivers a `distinct` | `operator.go:3924` | The `distinct`. | No: rows that are equal have the same bits there, since the last row of each group that a turned scan visits is shown, which is the first of the key. |
| The scan of each table of a join | `join.go:1007`, `join.go:1010` | The rows of the join. An aggregate, a `distinct`, and a window function return before these lines. | No. |
| The order of groups | `operator.go:3920`, `spool.go:723`, `spool.go:345` | The groups as they are given. Within a group the rows stay forward, so its representative row does too. | No, but for which of two errors comes first. |
| The rows of a sort that tie | `spool.go:47` | The rows as they are given. | No: rows that tie under a `limit` [show the same](key-lookups.md#a-limit-runs-where-tied-rows-cannot-be-told-apart). |
| The columns that the `order by` of a `distinct` or a `union` leaves out | `distinct.go:616` | The rows as they are given. | No: the spool has the rows by then. |
| The rows of `returning` | `engine.go:909`, `returning.go:438` | The caller. | No: each row is computed as it is changed, forward. |
| A scalar subquery, `exists`, and `in` of a subquery | `access.go:592` | The condition or the value around it. | Yes, so nothing is drawn, and rows that tie under a `limit` in one show the same. |
| An `update` and a `delete` | `engine.go:765`, `tx.go:473` | The change. | Yes, the error of an update, so nothing is drawn. |

### Decisions

- **Forward, and not in the order of SQLite's plan.** The order is that of the access that s4ql's fixed rules choose, and of a spool in ascending order. SQLite's planner can choose another path, and then its sum differs in the same way as over a table.
- **A `limit` reads forward too.** A row that it leaves out is not computed if it comes after the rows of the limit, or ranks behind them when it comes, so a draw decided whether it failed.
- **The draws are still made** where they decide nothing, so a query takes as many from a seed as before.
- **Which error comes first is still open** in a plain `select` without a `limit`, and so are the rows before it. That is the order of the rows, which the spec leaves open. No answer changes to an error by it.
- **No new telemetry.** `statement.direction` and `statement.bodies.direction` tell where a draw decided something, and are empty where the engine reads forward. `TestEngine_bodyAccess` checks both.

### Known differences from SQLite

- **An `order by` without a `limit` in a body.** s4ql refuses it. Without it, a sum in the `select` around the body is that of the forward order. `order by k desc limit 1000` in the body keeps the order, and gives SQLite's sum for it.

### Open

- Where no model judges a statement, as in `FuzzSQL`, the checks take a zero of the other sign if SQLite gives it on any path to the tables, not only on the one that s4ql reads by.
- Which groups come first is drawn, and a window holds the groups until all are read. So whether such a statement is over `Options.SpoolLimit` can depend on the draw, where the sets of a `count(distinct)` need most of the limit.
- Two rows of a `union all` that are equal but for their `row_number()` always come in the order of their numbers under an `order by` that lists all columns of the body: `select k, row_number() over (order by k) as n from (select k from t union all select k from t) order by k`. They came so before. The spec asks for a drawn order.
- A text within a few bytes of the length limit can meet it by the draw: the record of a `distinct` or of a window holds the number of the row, whose size grows with it.

## The order of a body, 2026-12-27

`select min(z) from (select z, row_number() over (order by k desc) as n from t)` could show the zero of the other sign, on no path of SQLite's, and `select sum(i) from (select distinct i from t)` could give a sum where SQLite's overflows. A body that a `select` reads forward now gives its rows in SQLite's order, or the statement is refused. The code is in `bodyorder.go` and `window.go` (`windowRows`).

### What SQLite does

- **A body with a `row_number()`** gives its rows in the order of the first window in its list that has one. Rows of a `union all` that are the same in every column keep their order.
- **A body with a `distinct`** gives each row where the first of the equal ones came, also over one table.
- **A body with a `group by`** gives its groups ascending by the terms, with three exceptions. An `order by` in the body below that has the terms gives them its directions. An `order by` of the compound around an arm gives its directions to the terms of the arm, by their places, where the two have the same number of terms. And where the rows of each group come side by side from the table, no sort runs, and the groups come as the table is read: where the terms are the first columns of the table as it is stored, in any order, or where every row is a group of its own, since the terms hold the whole key.
- **More tables and bodies in one `select`.** The same holds for a join, loop after loop: a body after a table of which one row is read, or whose rows the terms tell apart, ends the search with its own `order by`.
- **A column of one value** counts for sorted. SQLite learns that from many places: a `where`, an `on`, or a `having`, of the `select` or of one around it, over equal columns too, and by the types of both sides.
- **A body that only gives on the rows of another** (`select * from (select … order by … limit 9)`) is written into the `select` around it, with its conditions.
- **An `order by` in a body** is on one result column, also where two show the same one: in `select k, k as b … order by k` the groups by `b` need no sort, and those by `k` do.
- **An `exists`** in a `where` becomes a join, so what its own `where` says counts too.
- **A `row_number()`** that sorts the rows as the `order by` of its body does makes SQLite drop that `order by`, and then it sorts the groups.
- **From 64 terms on** SQLite always sorts. A term under two names counts twice.

### What s4ql does

Over tables, s4ql gives the groups in an order that some index would give, as [before](../roadmap.md#order-of-rows-and-expressions).

Over a body with an `order by` no index gives another order, so s4ql gives SQLite's order or refuses the statement (`build.groupsOf`, `level.fixed`). Of what gives a column one value it is sure of one thing only: `column = constant` in the `where` of the `select` itself, with no other equality on that column in the statement, and not on the right of a left join or on a computed column. Where any other condition could decide whether SQLite sorts, and the order shows, the statement fails with `GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain`:

- `select sum(n) from (select max(v) as n, b from (select * from t order by a desc limit 9) group by b, a) where b = 1` is refused. With `where b = 1` inside, beside the `group by`, it runs.
- A `count`, a `max` of integers, or a plain `select` around the groups shows no order, so such a statement runs. So does one that joins the groups to a table on their key.
- Groups with an `order by` of their own by every term, and a `limit`, come in one order either way, so such a statement runs.
- An `exists` in the `where` beside the `group by` is refused where the order shows, since SQLite can read its table before the body.
- An ordered body that shows one column twice, or that has a window function, is refused where that decides.
- A body that joins an ordered body to something and stands in a join itself is refused too, since SQLite writes its tables into the `select` around it.

An earlier version followed SQLite's rules for what it knows of a column. The reviews found more than thirty forms in which it was wrong, so s4ql refuses instead.

One form is left to the difference of another path: a body that s4ql streams for a constant in its list, as in `select sum(n) from (select max(v) as n from (select k, g, v, 1 as c from t) group by v, k, g)`. SQLite writes that body into the `select` and reads the groups in the order of the key, and s4ql sorts them by the terms, as SQLite does on another path.

SQLite may also read an ordered body backward, and then each group takes up its rows in the other order. It does so where the groups are to come in the other direction than the `order by` of the body has, and it holds the rows of the body: in a join, and for a common table expression that is read twice. A `sum` of integers then overflows in one of the two and not in the other. s4ql refuses such a `group by` with the same words (`level.readsBackward`), unless it has only counts and the largest or smallest of values that are no reals:

- `select y.a, sum(y.v) from f as x left join (select k, a, b, v from m order by a desc, k limit 9) as y on y.b = x.k group by y.a` is refused. With `order by a` in the body, or `order by y.a desc` around the groups, it runs.

Over a table with an `exists` beside it, s4ql gives the groups in the order of the table, as SQLite does where it reads that first.

**A primary key of the joined table among the terms (decided 2026-12-28).** For `select sum(v) from (select max(y.v) as v from f as x join (select … order by b desc, a desc, k limit 20) as y on y.a = x.g group by y.a, x.k) as q`, SQLite reads `f` by its key and gives the groups in that order, without a sort. s4ql sorted them by `y.a, x.k`, so one could give `integer overflow` where the other gave a sum. It is refused with the same words. SQLite sorts too where it reads the body first, or with an index on `f (g)`. Where a `left join` keeps the rows without a match, it cannot read the body first. `group by x.k, y.a` runs, since `y.a` has one value for each `x.k` and cannot change the order.

### Checks

- **By hand:** `TestEngine_bodyArrival`, `TestEngine_groupsTogether`, `TestEngine_groupsUnsure`, and `TestEngine_windowBody`, against SQLite.
- **The profile `insertorder`** draws such bodies too, with zeros of both signs, and integers that overflow. The planted bugs are `windowBodyScanned`, `bodyDistinctSorted`, and `bodyGroupsAscend`. Those of the order of the groups are in [`bodychains`](#bodies-in-bodies-2026-12-28). `stmttest.GroupsUnsureRefusals` says where the refusal may come.
- **Three excuses of the checks are gone.** They took any real beside equal integers for a sum over a body with a `row_number()`, and turned the windows of a body into the order of its table. They hid other answers: another group that a `limit` kept, and a `sum` of 0 for 1. The models of windows and of `distinct` now give SQLite's order in a body, and the checks hold s4ql to it.

## Bodies in bodies, 2026-12-28

Each rule [above](#the-order-of-a-body-2026-12-27) was right for one body, and three were wrong for a composition of them. A `sum` then gave a value where SQLite's overflows, or a `min` showed the other zero.

- **A `group by` over a `union all` took the order of an `order by` in its first arm.** SQLite knows no order of the rows of several arms, and sorts the groups. s4ql sorts them now too (`level.readsArms`). Nothing more is refused.
- **Groups beside a window function took the directions of the `order by` of the compound around them.** SQLite computes such groups in a `select` of their own, which the `order by` does not reach, and gives them ascending. So does s4ql (`level.turnsGroups`).
- **A `distinct` over a join of a `union all` counted as settled.** SQLite gives the rows of such a join [arm by arm](union.md#the-order-of-a-union-b-union-all-c-2026-12-27), and the `distinct` keeps the first of each in that order. What reads its rows is now treated as if it read the join (`level.passes`): an integer `sum` overflows where any order does, and a `limit`, a `min`, or a `max` in which a zero could show is refused. A `count` or a `max` of integers runs. Since 2026-12-28 no `sum` reads that order. The zeros that are left are ones that SQLite gives under another plan, which the generated checks take, so `TestEngine_joinedBodyDistinct` alone holds the refusal.

The first two take away a wrong rule and add none.

### Checks

- **By hand:** `TestEngine_groupsOfArms`, `TestEngine_groupsBesideWindow`, and `TestEngine_joinedBodyDistinct`, against SQLite.
- **The profile [`bodychains`](../../internal/sql/stmt/stmttest/README.md#chains-of-bodies),** in slot 68, draws chains of mostly two to five bodies over zeros of both signs, integers near the limits, and ties, in the four generated checks. It holds the planted bugs `groupsKnowWhere`, `groupsLoseBody`, `groupsReadForward`, `groupsExistsLast`, `groupsRowConstant`, `groupsKnowNothing`, `groupsTakeArm`, `groupsTurnWindow`, `meetsArmsSame`, and `selectedCascaded`. Each shows in 79 to 359 of 1,000 seeds, where `insertorder` had shown the first six in 56 to 164.
- **A search of its own, not committed:** 900,000 `select`s over chains of one to four bodies, with JSON, joins, windows, and compounds, some in a transaction and some after an `alter table`, and 240,000 statements that write or read tables with a cascade, with the stored rows compared. Where the answer or the rows were not SQLite's, the statement ran again under every plan that `cross join`, `not indexed`, `indexed by`, `materialized`, and the pragmas `automatic_index` and `reverse_unordered_selects` give. The one fault that was left is mended: [rows that a zero alone tells apart](insert-select.md#a-select-that-reads-what-a-cascade-changes-2026-12-28). A last run of 540,000 of them on the final rules left none.
- **The judge had the same blind spot** for a `distinct` over a join (`unionJoins.read`), and judged the `select` of an `insert` by none of these rules. Both are mended.

## The order of a sum, 2026-12-28

A `sum` of reals depends on the order in which it adds them, and so does whether a `sum` of integers overflows on the way. s4ql followed the order of its access, which a new index changes. Markus on 2026-12-28, about the last bits of a sum of reals: "What if we just require an explicit order for those as well?", "in the query". So it is written in the call, and nothing else decides it.

### What SQLite does

SQLite adds the rows in the order that the call names, under every plan: [about 17 million sums compared bit for bit](../research/aggregate-order-by-2026-12-28.md), over tables with and without indexes, bodies, compounds, and joins, without a difference. Two forms are left out. With `distinct` and an order by something else than the argument, the order follows the plan. SQLite itself refuses an `order by` in the call of a window function.

### Decisions

- **`total(x)` runs.** It is `sum` with 0.0 in place of NULL, and always a real.
- **A `sum`, `avg`, or `total` whose argument can be a real needs an `order by` in the call that leaves no two rows of a group tied.** Without one it is refused: `sum of a REAL without ORDER BY in the call`, and `sum of a REAL under an ORDER BY in the call that can tie`, with the name of the function. This holds wherever a call can stand: in the select list, `having`, `order by`, a subquery, a body, and an `insert` of a `select`. An order of the subquery or the body that it reads does not count.
- **Which arguments can be a real** follows from their types: a column of type REAL, a literal or an argument that is one, arithmetic with one, and a `case` or a `coalesce` with a branch that is one. A `sum(1)` or `sum(n * 2)` needs nothing, and nor does a `case` whose branches are integers.
- **What leaves no tie** is the test of a `limit`, with the terms of the `group by` beside those of the call: a primary key, or a unique index whose columns take no NULL, for every table of a join, and every column that the argument reads. A column that `where` holds to one value counts, and so does a part of the argument that is itself a term, as in `sum((n + 1) * 0.5 order by n + 1)`.
- **An order by the argument itself is enough,** as in `sum(price order by price)`. Rows that tie under it have equal values, and equal reals are the same bits but for `0.0` and `-0.0`. The running sum and its correction begin at `0.0`, and no addition of theirs gives `-0.0`, so adding either zero changes neither.
- **A sum of integers needs no order.** Its value is the same in every order, so the one thing left open is whether the total overflows on the way. It gives `integer overflow` where any order of the rows overflows, which is where the values above 0 or those below 0 do so alone. This holds for `avg` and `total` too, which SQLite would add on as reals. With an order in the call that leaves no tie, all three are SQLite's for that order. The rule is the same where the rows can come in one order only, or all have one value: `avg(9223372036854775807)` over two rows fails.
- **`sum`, `avg`, and `total` as window functions** stay refused, as before. A sum beside `count(*) over ()` with a `group by` follows the rule above.
- **The other aggregates take no `order by` in the call.** It could decide the zero of a `min` or a `max`, and nothing of a `count`.
- **The values are held in a spool** for each group, sorted by the terms, and count against `SpoolLimit`. An order that the engine can tell to be the one in which the rows come anyway is sorted too: that is left to a measurement.

### What runs now and did not

`total`, an `order by` in the call, a `sum` over a body whose groups come in an order that cannot be told, and a `sum` of integers, or of reals with an order, over a join with a `union all`.

### Known differences from SQLite

- **A sum of integers fails where any order of the rows overflows,** also where SQLite's own order does not: `select sum(n) from t` over 9223372036854775807, 1, and -1. It is `sum-any-order` in the registry. The way out is an order in the call, `sum(n order by n)`, which adds the values below 0 first.
- **An integer sum whose order in the call can tie** fails by the same rule, and not by SQLite's order of the rows that tie.

### Open

- **The test of a `limit` is stricter than it must be here,** and a sum has the same refusals: over a join, `sum(t.r order by w.id)` is refused with `w.t = t.k` between the tables, where `w.id` alone tells the rows apart. A `group by` on a unique column that takes NULL settles nothing. Beside a subquery in a join, `sum(t.r order by t.k)` is refused, and over the tables alone it runs.
- **An expression over a column that `where` holds to one value** needs an order: `sum(r * 2.0)` with `where r = 1.0`.

### Checks

- **By hand:** `TestEngine_callOrder`, against SQLite on every path, with the refusals beside it, and `TestEngine_joinedBodyDistinct`.
- **The profile [`orderedsums`](../../internal/sql/stmt/stmttest/README.md#the-order-of-a-sum-of-reals),** in slot 69, draws sums over reals that cancel and integers near the limits, with orders that settle the rows, that tie, and none, over a table, a join, a body, and beside a window function, in the four generated checks. Every other profile that draws a sum of reals writes an order in the call.
- **The rules are written anew from the text** in [`callorders.go`](../../internal/sql/stmt/stmttest/callorders.go), and SQLite says whether an order ties: each call with a tied order must be refused, and each with an order of the whole primary key must run.
- **Nine planted bugs,** which show in 287 to 826 of 1,000 seeds: `callOrderIgnored`, `callOrderTied`, `callOrderMixed`, and `callOrderFreeInSubquery`, `InJoin`, `InBody`, `BesideWindow`, `InHaving`, and `InOrder`. `sumReverse` and `sumPlain`, which adds without the compensation, show in 243 and 573 of the same profile.
- **A search of its own, not committed:** 900,000 `select`s of sums over tables, joins, bodies up to three deep, compounds, and windows, with random indexes, each compared bit for bit with SQLite on three plans. s4ql ran 533,532 of them and gave no other answer. In 10,175 of those it gave `integer overflow`, since another order of the rows than SQLite's overflows. For their order it refused 160,609, by the messages above.
- **What the review found in the checks and is left** is in [oracle.md](oracle.md).
