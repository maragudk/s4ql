# Diary: `count(*)`, step 1 of aggregates

`count(*)` as a whole result column of a `select` from one table, counted in Go above the filter, with SQLite's exact column names, empty-input behavior, refusals, and prepare-time aggregate misuse errors. Step 1 of [docs/todo/aggregates.md](../todo/aggregates.md).

## Step 1: statement pass, engine operator, driver tests, planted faults, and self-review

**Author:** count-star builder

### Prompt Context

**Verbatim prompt:** (the lead's brief, abridged where it repeats the docs) "`count(*)`, step 1 of aggregates ... 1. `count(*)` is a whole result column of a `select` from one table, with or without `as`, any number of times in the list. It takes every `where` that a `select` takes today, with parameters, directly and prepared, in and out of a transaction, read-only ones too. 2. The statement gives exactly one row, with an integer, also when the table is empty or no row passes the `where`. 3. The engine counts in Go, with an operator above the filter, over the rows that the scan gives. The cache's SQLite does not count. The operator holds only its count. It is the base for later aggregates and `group by`, but build nothing for those now. 4. The scan of an aggregate query runs forward, with no direction drawn, as a scalar subquery reads. Errors of the `where` come as they do for today's `select` read in that order, and before the one row. Cancelling the context stops the count. 5. The column's name is the text of the expression as SQLite names it, or the alias. It has no declared type, as for expressions today. 6. Refused, each as not supported with a message that names the thing ... 7. Where SQLite itself gives an error for an aggregate, in the `where` of a `select`, `update`, or `delete`, or in `set`, s4ql gives SQLite's result code, extended code, and message. ... 8. Telemetry: the statement's existing log event and span stay correct (rows read, rows returned). Add no new telemetry. ... Prove that they bite: plant each of these faults in turn, show which test fails, and take it out again: counting before the filter, missing the last row, no row over an empty input, and counting only rows without NULL."

**Interpretation:** Build `count(*)` end to end across `internal/sql/stmt`, `internal/engine`, and `conn_test.go`, keep all existing harnesses (`TestCheck`, `FuzzCheck`, corpus, `drivercheck`, `selectlist_test.go`) accurate without adding new excuses, verify the four planted faults fail our tests, and self-review before committing.

**Inferred intent:** Establish a minimal, strictly verified foundation for aggregates whose counting runs independently of SQLite in Go so SQLite remains an independent oracle.

### What I did

- **Probed vendored SQLite 3.54.1** and read `internal/sqlite/c/sqlite3.c` before writing code to pin exact column-name trimming (`COUNT( * )`, `"count"(*)`, comments), expression height (`1`), `misuse of aggregate function <Name>()` (in `resolveExprStep` with `WRC_Prune` pending-error semantics and `Offset: pExpr->w.iOfst`), and `misuse of aggregate: <Name>()` (in `sqlite3ExprCodeTarget` after all `WHERE` names resolve).
- **Statement pass (`internal/sql/stmt`):**
  - Added `stmt.ExprAggregate`, `stmt.Aggregate` (`stmt.AggCountStar`), `Expression.Aggregate`, `Expression.Name`, `Expression.HasAggregate()`, and `Select.HasAggregate()` in `stmt.go`.
  - Recognized `count(*)` in `recognize.go` as a whole result column (and in `WHERE`/`SET` for SQLite's misuse errors), with refusals for mixed select lists (`* beside an aggregate`, `column beside an aggregate`, `value beside an aggregate`), other forms of `count` (`count without *`, `count with an argument`, `DISTINCT or ALL`, `FILTER clause`, `OVER clause`), other aggregates (`aggregate other than count(*)`; 2+ arg `min`/`max` stay scalar functions), `count(*) as an operand`, `aggregate in a subquery`, `aggregate without FROM`, `ORDER BY with an aggregate`, and `LIMIT with an aggregate`. Preserved existing refusals in `VALUES`, `RETURNING`, and `DEFAULT`.
  - Added `"FuncCall.Star": true` in `vocabulary_test.go`, documented the new forms and refusal vocabulary in `internal/sql/stmt/README.md`, and extended `stmt_test.go` (including `checkMisusedAggregate`) and `check_test.go`.
- **Engine (`internal/engine`):**
  - Added `*engine.Aggregate` plan node (`Format` prints `aggregate count(*)`) and `Query.aggregates()` in `plan.go`.
  - Added `aggregate` operator in `operator.go` holding only `count int64`, looping over `src.rows(ctx)` above `filter` or `scan`, stopping on any error or `ctx.Err()`, and yielding `[Integer(count)]` even over zero rows. `resultRows` reads column 0 for every `count(*)` result column.
  - Updated `Conn.query` (`engine.go`) and `Conn.queryIn` (`tx.go`) so aggregate queries do not draw a direction (`c.e.reading(!q.aggregates())`) and always run forward (`how.backward = false`), leaving `statement.direction` absent while keeping `statement.rows_read`, `statement.rows` (`1`), `statement.access`, and `statement.index` intact.
  - Updated `resolver` (`expression.go`), `subquery.go`, `results.go`, `operator.go`, and `errors.go` so `pending` carries `error`: non-aggregate `WHERE`/`SET` sets `misuseAggregateFunction(e.Name)` as a pending error matching SQLite's `resolveExprStep`; aggregate `SELECT` resolves `WHERE` with `allowAgg: true` and checks `lastAggregateInFilter` after `refusedNames()` and `list.lengths(b)` to emit `misuseAggregate(name)`.
  - Added comprehensive table tests in `internal/engine/aggregate_test.go` and plan tests in `internal/engine/plan_test.go`.
- **Driver and harnesses (`conn_test.go`, `internal/sql/stmt/stmttest`, `internal/engine/selectlist_test.go`, `internal/sqlite/crosscheck/drivercheck/selectlist_test.go`):**
  - Added `TestCountStar` in `conn_test.go` and updated existing refusal tests (`conn_test.go:5082,5195`, `internal/engine/results_test.go:529`, `internal/sql/stmt/stmttest/selectlist.go:205`).
  - Extended `stmttest.ExpressionText`, `stmttest.SelectListRefusals`, and both `selectlist_test.go` harnesses for `Select.HasAggregate()` with exact SQLite comparison and no new excuse.
- **Planted fault verification:** Planted each of the four faults in `internal/engine/operator.go` one at a time and verified failures in both `TestEngine_countStar` and `TestCountStar` before reverting each:
  1. Counting before filter (`rows = &aggregate{src: rows.scanned()}`) — failed `TestEngine_countStar` (3 subtests) and `TestCountStar` (2 subtests).
  2. Missing the last row (`if count > 0 { count-- }`) — failed `TestEngine_countStar` (4 subtests) and `TestCountStar` (2 subtests).
  3. No row over an empty input (`if count == 0 { return }`) — failed `TestEngine_countStar` (4 subtests) and `TestCountStar` (2 subtests).
  4. Counting only rows without NULL — failed `TestEngine_countStar` (4 subtests) and `TestCountStar` (2 subtests).

### Why

- Routing `count(*)` through a single `int64` slot in `aggregate` and projecting slot 0 in `resultRows` keeps memory constant (`O(1)`) even for repeated `count(*)` columns and cleanly sets up later steps (`count(x)`, `min`, `max`, expressions over aggregates, `group by`).
- Carrying `error` as `resolver.pending` instead of `*stmt.Name` let non-aggregate `misuse of aggregate function` reuse the exact pending-error propagation already built for calls and `IS NULL`, matching SQLite's `resolveExprStep` without parallel special cases.

### What worked

- `internal/sql/stmt` (`TestCheck`, `TestCheck_corpus`, `TestVocabulary`, `TestAllowList`) passed on the first run after implementing `recognize.go`.
- `pin()` in `TestEngine_countStar` immediately caught that SQLite sets `Offset: name.Offset` (not `-1`) on both `misuse of aggregate function` and `misuse of aggregate:`.
- Replacing `"select count(*) from %[1]v"` with `"select upper(%[2]v) from %[1]v"` in `stmttest.SelectListRefused` preserved slice length and RNG streams across `TestSimulation` and `drivercheck`'s `TestGenerated` (34,965 calls, exact match against `TestGenerated.tsv`).

### What didn't work

- Running `go build ./...` inside the default macOS sandbox failed with `fatal error: cannot open file '/var/folders/.../T/../c/sqlite3.h': Operation not permitted` on cgo packages; running build/test/lint with `BypassSandbox: true` resolved it.
- `make lint` initially flagged `SA1019: (go.opentelemetry.io/otel/attribute.Value).Emit is deprecated: Use [Value.String] instead` in `internal/engine/aggregate_test.go:138`; switched to `a.Value.String()`.
- `TestCountStar` initially asserted `RowsAffected() == 0` after `ExecContext("select count(*) from users")`, but `select` leaves `sqlite3_changes()` unchanged from the prior `insert` (`1`); updated the test assertion.
- Three `FuzzCheck` runs (4.7M + 6.6M + 8.2M = 19.5M execs) surfaced three pre-existing issues unrelated to `count(*)`:
  1. Test bug in `internal/sql/stmt/stmt_test.go:3123` (`checkSubqueries` lacked a `seen` map for duplicate table folds with different cases: `"delete from A where A=(seleCt A from U)And A=(seleCt A from u)"`) — fixed in test helper.
  2. Test bug in `internal/sql/stmt/stmt_test.go:2524` (`checkWithoutFrom` expected the first column in text order instead of SQLite's pending-in-call resolver order: `"seleCt lower(\"00000000\")=A"`) — fixed in test helper with `firstMissingColumn`.
  3. **Pre-existing production bug** in `CREATE INDEX`: `"CREATE INDEX A/**/oN\"0\"(A)/*;"` is accepted by `stmt.Check` and triggers `sqlite: malformed database schema (A) - near "/": syntax error (code 11)` in SQLite due to the unclosed block comment at end of input. Left unfixed per brief and recorded in the report.

### What was tricky

- In `recognize.go:condition`, `count(*) = 1` has no column on either side; allowing `hasColumnOrAggregate()` while still preferring a column side in the `switch` (`case left.hasColumn() || !right.hasColumn() && left.hasAggregate():`) kept `a + 1 = count(*)` and `count(*) = 1` both properly normalized.
- `stmttest.SelectListRefused[8]` contained `"select count(*) from %[1]v"` as a refusal fixture; once `count(*)` became supported, `TestSequence_selectList`, `TestSimulation`, and `drivercheck`'s `TestGenerated` all shifted because that fixture opened rows instead of failing.

### Self-review

Ran two independent read-only competing reviewers (`Code Reviewer A` and `Code Reviewer B`, `Model: "pro"`) over `git diff main` and `internal/engine/aggregate_test.go`:

- **Consensus (both reviewers):**
  1. `internal/sql/stmt/recognize.go` (`isCondition`): `!r.inner.Present() && isCountStar(e.X)` caused `count(*) is null` inside a subquery `WHERE` to fail with `"function call"` instead of `"aggregate in a subquery"`. **Fixed** by removing `!r.inner.Present() &&` and adding two tests in `check_test.go`.
  2. `internal/engine/operator.go` (`lastAggregateInFilter`) + docs: when an aggregate query has two differently-cased `count(*)` calls in `WHERE`, SQLite's planner order (column-free bypass or PK/index terms before residual terms) decides which name `sqlite3ErrorMsg` keeps, so docs should not claim SQLite always chooses the last in text order. **Fixed** docs in `docs/todo/aggregates.md` and `internal/engine/README.md` to state s4ql's deterministic text-order rule accurately.
  3. `[constants]` Package-level `aggregateSetUp` in `internal/engine/aggregate_test.go` was only used inside `TestEngine_countStar`. **Fixed** by inlining `setUp` inside `TestEngine_countStar`.
- **Targeted check (Reviewer B):**
  4. `[comments]` `internal/sql/stmt/check_test.go:1366` mentioned `"the engine"` (downstream caller). **Fixed** to avoid mentioning `engine`.
- **Single-reviewer findings verified and fixed:**
  5. Reviewer B: result-column name length limit (`SQLITE_TOOBIG`, code 18) runs before `sqlite3WhereBegin` in SQLite, so `select count(*) as <long> from t where count(*) > 1` must give `18/18: string or blob too big`, not `1/1: misuse of aggregate: count()`. **Fixed** by checking `lastAggregateInFilter` after `b.list.lengths(b)` (still before `b.values` argument-length checks) and adding a pinned test in `aggregate_test.go`.
  6. Reviewer B: `inHeight` overcounted `k IN (count(*))` by 1 because SQLite treats aggregates as non-constant in `exprNodeIsConstantFunction`. **Fixed** with `&& !list[i].Expression.HasAggregate()`.
  7. Reviewer A: `listedExec` in `internal/engine/selectlist_test.go` overwrote `queried.access.Backward` before `listedRows` checked it. **Fixed** by checking `f.HasAggregate() && queried.access.Backward` before the loop.

### Future work

- Step 2 of `docs/todo/aggregates.md`: add `count(*)` to the generated workload of `stmttest`, planted bugs in simulations, and mutation testing.
- Pre-existing production bug discovered by `FuzzCheck`: unclosed block comment in `CREATE INDEX` (`"CREATE INDEX A/**/oN\"0\"(A)/*;"`).
