# Aggregates

The piece of work aggregates. The research behind it, with SQLite's exact behaviour and the design questions, is in [aggregates-2026-12-08.md](../research/aggregates-2026-12-08.md).

## Decided with Markus

- **Scope (2026-12-16):** the five aggregates of standard SQL, in steps: first `count(*)`, then `count(x)`, `min`, and `max`, then `sum` and `avg`, all without `group by`, and then `group by` on columns with `having`. `total`, `group_concat`, `distinct`, and `filter` come later, by need.
- **No bare columns (2026-12-16):** a column of an aggregate query that is neither inside an aggregate nor in its `group by` is refused, in the select list, in `having`, and in `order by`. This holds also beside a single `min` or `max`, where SQLite takes the column from the row of the minimum or maximum. Markus: "sounds reasonable to be explicit".
- **Groups are streamed, and what needs every group is sorted through a spool (2026-12-16).** The cache gives the rows in the order of the `group by` columns, from an index or from its sort, and the Go operator holds one group. `order by` an aggregate and `group by` an expression are refused at first, and come in a step of their own right after `group by`: what must be sorted goes through a temporary SQLite table that spills to disk, with every aggregate and expression still computed in Go. Markus asked for research on what other engines do ([grouping-in-other-engines-2026-12-16.md](../research/grouping-in-other-engines-2026-12-16.md)) and then said: "I'm out of my depth here, so let's follow your recommendation". So this is the lead's recommendation, which he accepted.

## Decided by the lead

- **`count(*)` is counted in Go (2026-12-16),** over the rows that the scan gives, so that SQLite stays an independent check. Counting in the cache where the access serves the whole `where` changes no answer, and waits for a measurement that asks for it.
- **The details** are those of the section "Details that the lead decides" in the research on aggregates, except where a step here says otherwise.

## Steps

1. `count(*)` as a whole result column of a `select` from one table, with today's `where` (built 2026-12-16).
2. The generated checks and planted bugs of step 1 (built 2026-12-16).
3. `count(x)`, `min`, and `max`, several aggregates in one select list, an aggregate inside an expression, and an aggregate as a scalar subquery.
4. `sum` and `avg`.
5. `group by` columns, with `having`, and `order by` and `limit` on those columns.
6. `order by` an aggregate and `group by` an expression, through the spool.

### Step 1: `count(*)`

Built on 2026-12-16 across `internal/sql/stmt`, `internal/engine`, and `conn_test.go`.

- **Typed form (`internal/sql/stmt`).** `stmt.ExprAggregate` with `stmt.Aggregate` (`stmt.AggCountStar`) and `Expression.Name` (preserving case/quoting for SQLite's misuse messages). `Select.HasAggregate()` reports whether the select list holds an aggregate. `Select.Results` holds each `count(*)` column, with `ResultColumn.Alias` or `ResultColumn.Text` as SQLite names it and no declared type.
- **Refusals.** Every unsupported form has a refusal in `internal/sql/stmt/README.md`: `* beside an aggregate`, `column beside an aggregate` (including expressions with a column), `value beside an aggregate` (for now), `count without *`, `count with an argument`, `DISTINCT or ALL`, `FILTER clause`, `OVER clause`, `aggregate other than count(*)` (`sum`, `avg`, `total`, `group_concat`, `string_agg`, and 1-argument `min`/`max`; 0- and 2+-argument `min`/`max` stay `function other than lower, hex, strftime, or randomblob`), `count(*) as an operand` in the select list, `aggregate in a subquery` (for EXISTS select list and any subquery WHERE; scalar subquery select list stays `result column other than a column or *`), `aggregate without FROM`, `ORDER BY with an aggregate`, and `LIMIT with an aggregate`. `values`, `returning`, and `default` keep their existing function refusals.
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

## Open

- **Question 4 of the research,** before step 4: what s4ql does with an aggregate whose result depends on the order of its rows.
- **Before step 6:** whether a read may spool to a temporary file of its own, and whether a full disk during that spool fails the statement or stops the instance.
