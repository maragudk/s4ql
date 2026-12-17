# Diary: step 3 of aggregates in the generated checks

Extend the `aggregates` workload profile in `/internal/sql/stmt/stmttest`, harden all four generated-check oracles (without adding excuses), count and require coverage of the new aggregate and aggregate-subquery branches, plant simulation bugs in `/internal/engine`, and shard the nightly `simulation-engine` workflow so its slowest shard stays well under its timeout.

## Step 1: The workload

**Author:** min-max-workload builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-min-max-workload/brief.md and carry it out.

**Interpretation:** Carry out Part 1 of the brief: expand the `aggregates` profile in `/internal/sql/stmt/stmttest` to generate `count(x)`, `min(x)`, and `max(x)` over columns of every class and generated expressions (constants and parameters included), repeated aggregates, expressions over aggregates, values beside aggregates (including `EXISTS`), aggregate scalar subqueries in the `WHERE` of `SELECT`, `UPDATE`, and `DELETE`, nested and misused forms, bind-time and statement-pass refused forms, and rich values that make `min` and `max` meaningful — without moving any of the 19 other profiles.

**Inferred intent:** Give all four generated checks (`TestDifferential`, `TestConn_differential`, `TestSimulation`, and `drivercheck`'s `TestGenerated`) broad, realistic, deterministic coverage of everything #342 and #343 shipped on `main`.

### What I did

- Extended `/internal/sql/stmt/stmttest/expression.go` so `Generator.givenAggregate`, `Generator.givenAggregateArg`, `Generator.given`, `Generator.givenOperand`, `Generator.givenText`, and `Generator.resultValue` print `count(x)`, `min(x)`, and `max(x)` with any expression, literal (including `NULL`, text, and blob), or `?` argument without illegal outer parentheses, and allow aggregates inside arithmetic, unary negation (`-min(x)`), `||`, `lower`, `hex`, `randomblob`, comparisons, and `IS NULL`/`IS NOT NULL`.
- Extended `stmttest.RandomLengths` in `/internal/sql/stmt/stmttest/computed.go` to walk `sel.Results` and `sub.Results` so prepared-statement re-runs keep `randomblob(?)` lengths bounded in aggregate select lists and subqueries too.
- Added `Sequence.aggregateInsertValue` in `/internal/sql/stmt/stmttest/aggregates.go` and hooked it in `/internal/sql/stmt/stmttest/sequence.go` (gated strictly on `q.profile.Aggregates > 0` and drawing only from `q.rAggregates`) to supply `NULL`, ties, negative numbers, `MinInt64`/`MaxInt64` and neighbors, integers beyond `2^53` beside reals, `0.0` and `-0.0`, empty text and blobs, text differing only in case or after a common prefix, and shorter-but-lexicographically-greater text and blobs.
- Rebuilt `/internal/sql/stmt/stmttest/aggregates.go` to expand `AggregateRefused` to 49 statement-pass refused forms (including `duplicate aggregate with randomblob`, `second aggregate in WHERE`, `column beside an aggregate` inside expressions, static `aggregatePlaceRefusal` cases, `string_agg`, `value compared with a value` on an aggregate scalar subquery, and `ORDER BY`/`LIMIT` on an aggregate scalar subquery); generate 1–4 result columns combining `count(*)`, `count(x)`, `min(x)`, `max(x)`, repeated non-`randomblob` aggregates, expressions over aggregates (arithmetic, text, `randomblob`, comparisons, `IS NULL`/`IS NOT NULL`, evaluation errors over arguments and over results, and bind-time type refusals), values and `EXISTS` beside aggregates (both before and after aggregates), nested aggregates, aliased-aggregate misuse in `WHERE`, and aggregate scalar subqueries in `WHERE` of `SELECT` (plain and aggregate), `UPDATE`, and `DELETE` (targeting live indexes and primary keys, own and other tables, empty inner filters, column-first and value-first, correlated/alias/misuse/competing-subquery faults).
- Updated `/internal/sql/stmt/stmttest/profile.go`, expanded `TestAggregates` in `/internal/sql/stmt/stmttest/aggregates_internal_test.go` over 80 seeds x 80 statements (6,400 generated calls), and pinned the updated `aggregates` digest (`"fc46a316bac9625c"`) in `/internal/sql/stmt/stmttest/profile_internal_test.go`.

### Why

- Drawing exclusively from `q.rAggregates` when `q.profile.Aggregates > 0` guarantees all 19 other profiles keep their exact digests and zero existing `testdata/reached` rows shift outside `aggregates`.
- Replacing `cs` half the time when injecting an aggregate scalar subquery on a live index's leading column ensures the outer query actually uses the index rather than being shadowed by an existing primary-key pin, while rebuilding `q.textEdges` from `q.setEdges`/`q.whereEdges` keeps `TestSequence_text` exact.

### What worked

- All 19 other profile digests in `TestNewSequence` remained untouched on the first run.
- `TestSequence_text` (including regression seed `79027` on `Aggregates`) passed cleanly with zero stale `TextEdges`.
- All 32 form counters in `TestAggregates` hit across 6,400 generated calls with zero unexpected `stmt.Check` refusals.

### What didn't work

- Running `go test -count=1 ./internal/sql/stmt/stmttest/` inside the sandbox failed with `go: could not create module cache: stat /Users/maragubot/Developer/go/pkg/mod: operation not permitted`; reran with `BypassSandbox: true`.
- First compile of `/internal/sql/stmt/stmttest/aggregates.go` failed with `undefined: stmt.OpLessEqual` / `undefined: stmt.OpGreaterEqual`; corrected to `stmt.OpLessOrEqual` and `stmt.OpGreaterOrEqual`.
- Initial `TestAggregates` hit two static `stmt.Check` refusals on bind-time type-refusal faults (`hex(COUNT("/* X */"))` and `HEX(max(INSTEAD * 4611686018427387904))` -> `s4ql: not supported: number as an argument`), because `stmt.Check` statically knows the class of `count(...)` and arithmetic arguments. Fixed by restricting bind-time outer type-refusal faults to bare-column `min`/`max` aggregates (`staticClass == ""`).

### What I learned

- In `/internal/sql/stmt/stmttest/expression.go`, `givenOperand` checks `len(e.Operands) == 0` before adding random parentheses; 1-argument `ExprAggregate` nodes have `len(e.Operands) == 1` and must be excluded alongside `ExprCall` so `givenOperand` never emits `(min(x))`, which `stmt.Check` refuses as `parentheses`.
- `RandomLengths` in `/internal/sql/stmt/stmttest/computed.go` did not walk `Select.Results` or subquery `Results`; extending it prevents prepared-statement re-runs from binding huge integers into `randomblob(?)` inside aggregate select lists or subqueries.

### What was tricky

- Avoiding accidental `duplicate aggregate with randomblob` and accidental `second aggregate in WHERE` when `c.Supported` is true required tracking `hasRandom` across result columns of `aggregateResults` and `addedWhereAgg` between the aliased-aggregate-in-`WHERE` fault and `misusedAggregateWhere`.

### What warrants review

- Inspect `/internal/sql/stmt/stmttest/expression.go` (`givenAggregate`, `givenAggregateArg`, `givenOperand`, `givenText`), `/internal/sql/stmt/stmttest/aggregates.go` (`aggregateInsertValue`, `aggregateResults`, `exprOverAggregates`, `withAggregateSubquery`), and `/internal/sql/stmt/stmttest/computed.go` (`RandomLengths`).

### Future work

- Part 2: audit and fix every oracle branch in `/internal/sql/stmt/stmttest`, `/internal/engine`, and `/internal/sqlite/crosscheck/drivercheck` so all four generated checks run the expanded `aggregates` workload cleanly with zero new excuses.

## Step 2: The oracles

### What I did

- Hardened the statement/expression oracle helpers in `/internal/sql/stmt/stmttest`:
  - `HasExpression` in `/internal/sql/stmt/stmttest/rule.go` now returns `true` for any statement with an aggregate scalar subquery.
  - `CorrelatedRefusal`, `whereRefusals`, and `walk.operators` in `/internal/sql/stmt/stmttest/arithmetic.go` now walk aggregate subquery `Results`, skip inner result aliases in inner `WHERE`, track the earliest correlated-name offset, and stop walking inside `ExprAggregate` when evaluating outer aggregate expressions.
  - `SelectListRefusals`, `aggregateSubqueryClass`, and `RowWalk.AggregateValues` in `/internal/sql/stmt/stmttest/selectlist.go` now model bind-time refusals for aggregate scalar subqueries (including `real expression in min or max`, inner `alias in WHERE`, and `subquery N, of an expression of type ...`) and walk outer expressions over aggregates without descending into aggregate arguments.
  - Added `AggregateTerms` (deduplicated outermost 1-argument aggregate arguments in text order via `stmt.Expression.Equal`) and `CompetingSubqueryRefusal` (yielding to outer aggregate misuse) in `/internal/sql/stmt/stmttest/aggregates.go`.
- Closed the `HasAggregate` gap and hardened every aggregate and aggregate-subquery oracle branch in `/internal/engine/` (`selectlist_test.go`, `subquery_test.go`, `expression_test.go`, `differential_test.go`, `simulation_test.go`, `aggregate_test.go`) and `/internal/sqlite/crosscheck/drivercheck/` (`selectlist_test.go`, `drivercheck_test.go`):
  - Replaced the fixed `"null"` code for `HasAggregate` with an exact two-phase `RowWalk` check: Phase 1 evaluates `WHERE` and `stmttest.AggregateTerms` per passing row in forward access order (catching per-row and constant argument evaluation errors only when at least one row passes `WHERE`); Phase 2 evaluates `RowWalk.AggregateValues` alongside `, count(*)` once over the finalized aggregates (catching outer expression evaluation errors even on 0 passing rows).
  - Routed statements with aggregate scalar subqueries through `listedStatement` (excluding them from `subqueried` and `typeRule`/`readOnlyRule`, matching `EXISTS`), evaluated aggregate scalar subqueries with the same two-phase model, added `leafTooLong` coverage for aggregate subquery `Results`, added `CompetingSubqueryRefusal` and earliest-offset `alias in WHERE`/`correlated subquery` checks, and added `"misuse of aliased aggregate"` to `drivercheck`'s `messageKind`.
  - Fixed `wideRule` (`internal/engine/subquery_test.go`) and `subqueryRefusal` (`drivercheck/drivercheck_test.go`) so `EXISTS (select * ...)` and aggregate scalar subqueries (which have `Columns == nil` because `Results != nil`) are not miscounted as wide `*` subqueries.
- Added unit tests for every new oracle branch (verifying both acceptance of real failures/refusals and rejection of bogus answers) in `TestAggregates`, `engine_test.TestPair_selectList`, and `drivercheck_test.TestPair_selectList`.

### Why

- Previously, both `internal/engine/selectlist_test.go` and `drivercheck/selectlist_test.go` short-circuited `HasAggregate` to a fixed `"null"` failure code, which worked only when `count(*)` was the sole aggregate. With `count(x)`, `min(x)`, `max(x)`, expressions over aggregates, and aggregate scalar subqueries, both argument evaluation errors (per passing row) and outer expression evaluation errors (once over finalized results, including empty tables) must be checked against SQLite without adding any new excuse.
- Appending `, count(*)` to Phase 2's SQLite query guarantees SQLite treats Phase 2 as an aggregate query and returns one row even when 0 rows pass and the outer expression contains only constant non-aggregate arithmetic (such as `count(*) / (2 - 2)` or `1 / (2 - 2)` beside `count(*)`).

### What worked

- All four generated checks (`TestDifferential` with 61,957 calls, `TestConn_differential` with 35,808 calls, `TestSimulation`, and `drivercheck`'s `TestGenerated`) ran to completion with zero SQLite mismatches, zero invariant violations, zero new excuses, and zero shifts in any of the 19 non-`aggregates` profiles. The only failures were the expected pinned `aggregates` `.tsv`/`.kinds` counts, which Part 3 will update alongside the new required kinds.
- All oracle unit tests passed: `go test -count=1 -run '^TestAggregates$' ./internal/sql/stmt/stmttest/` (0.21s), `go test -count=1 -run '^TestPair_selectList$' ./internal/engine/` (0.35s), and `cd internal/sqlite/crosscheck && go test -count=1 -run '^TestPair_selectList$' ./drivercheck/` (0.38s).

### What didn't work

- First run of the four generated checks hit four oracle-only bugs (zero engine bugs):
  1. `wideRule` in `internal/engine/subquery_test.go` and `subqueryRefusal` in `drivercheck/drivercheck_test.go` checked `subs[q-1].Columns == nil && len(columns) > 1` without excluding `EXISTS` and `subs[q-1].HasAggregate()`, producing a false `second subquery of * of more than one column` on `UPDATE ... WHERE exists (select * ...) AND k = (select * ...)` and `UPDATE ... WHERE a = (select count(*) ...) AND k = (select * ...)`.
  2. `subqueried(s)` in `internal/engine/subquery_test.go` did not exclude `hasAggregateSubquery(s)`, causing `typeRule` in `TestSimulation` (`seed 3200115`) to dispatch an `UPDATE` with an aggregate scalar subquery into `subqueryRule`.
  3. After excluding `hasAggregateSubquery(s)` from `subqueried`, `typeRule` fell through to `stmttest.UpdateRule`, which panicked with `stmttest: UpdateRule of an update with an arithmetic expression or a column alone` because `stmttest.HasExpression` returns `true` for aggregate scalar subqueries while `typeRule` only skipped `expressed(s)`. Fixed by skipping `listedStatement(s)` in `typeRule` and `readOnlyRule` (those notes are already judged by `run.listed`).
  4. `TestConn_differential` (`seed 64000339`) hit a query with two misused aggregate subqueries AND `AND CouNT(*) > -0` in the outer `WHERE`, where the engine checks the outer `WHERE` (`aggregateInFilter`) before `subqueries.aggregateMisuse`. Fixed `CompetingSubqueryRefusal` to return `""` when `HasAggregateIn(s)` is true.

### What was tricky

- Keeping `count(*)` row-count buckets accurate when `select count(*) from t` is no longer the only aggregate select: guarding `count(*)` bucket parsing on `len(sel.Results) == 1 && e.Aggregate == stmt.AggCountStar` caused `count(*): ok, all rows without WHERE` to drop to 0 in `TestConn_differential`. Part 3 will measure passing and total rows directly for every aggregate query containing `count(*)`, matching `drivercheck`.

### Future work

- Part 3: count and require coverage of every new aggregate and aggregate-subquery branch across all four generated checks, strictly after an answer was read and compared, and recount the `aggregates` `.tsv`/`.kinds` pins.

## Step 3: Required kinds

### What I did

- Added shared coverage-classification helpers in `/internal/sql/stmt/stmttest/aggregates.go`:
  - `AggregateCall` and `AggregateCalls` (collecting distinct outermost 1-argument aggregate calls in text order alongside `hasCountStar`, `hasExprOver`, `hasValueBeside`, and `hasRepeated`, with `AggregateTerms` delegating to `AggregateCalls`).
  - `AggregateKinds` classifying compared aggregate queries from SQLite's actual per-row argument values in scan order (using exact SQLite ordering `cmpSQLiteValue` / `cmpIntFloat`): `count(*)` row-count buckets, each of `count(x)`/`min(x)`/`max(x)` by storage class (`integer`, `real`, `text`, `blob`), `with NULL left out`, `all NULL`, `no rows`, `min/max winner first`, `min/max winner in the middle`, `min/max winner last`, `min/max tie at winner`, `expression over results`, `value beside aggregate`, and `repeated aggregate`.
  - `AggregateSubqueryUsesIndex` verifying that an outer secondary index's actually used prefix columns cover at least one column constrained by an aggregate scalar subquery condition in `WHERE`.
- Wired strict post-comparison counting across all four generated checks (`/internal/engine/aggregate_test.go`, `selectlist_test.go`, `differential_test.go`, `simulation_test.go`, and `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`), plus fixed `drivercheck_test.go:1207` where `sub.Columns == nil && len(inner) != 1` did not skip `sub.HasAggregate()` on 1-column tables:
  - Succeeding aggregate `SELECT` kinds are counted only after `listedGiven` succeeds (`why == ""`) and strictly for `Query`/`QueryRow` (never `Exec`, never partial reads, never on the secondary `other` instance).
  - Evaluation error kinds (`evaluation error in argument`, `evaluation error over results`) are split cleanly by Phase 1 vs Phase 2 and counted only after the exact error matches SQLite.
  - Aggregate scalar subquery kinds (`subquery in SELECT/UPDATE/DELETE`, `subquery with empty inner result`, `subquery with index used by outer access`, `subquery in a write transaction after its own writes`) are counted strictly after rows (`SELECT`) or `changes` and `RETURNING` (`UPDATE`/`DELETE`) have been compared with SQLite.
- Tuned only the `aggregates` profile (`profile.go`, `aggregates.go`, `sequence.go`, new pinned digest `"64e17489228d8987"`, all 19 other profiles unchanged) and `aggregates` run counts in `tx_test.go` (`times = 8`), `simulation_test.go` (`hammer`: 25 seeds), and `drivercheck_test.go` (`120` sequences) so populated tables reliably carry multi-row non-NULL and NULL mixes, ties, winners at every position, and indexed aggregate subqueries.
- Added 39–41 new required kinds (with `floor(total / 3)` floors) to all four `.kinds` files and recounted all four `.tsv` files (zero non-`aggregates` rows changed).
- Added unit tests for `AggregateKinds`, `AggregateSubqueryUsesIndex`, and `Exec`/pre-write non-counting in `TestAggregates` and `drivercheck`'s `TestPair_selectList`.

### Why

- Counting `min`/`max`/`count(x)` class, NULL, winner position, and tie branches from SQLite's actual per-row argument values in scan order guarantees we measure what actually ran on passing rows rather than guessing from syntax alone.
- Counting `UPDATE`/`DELETE` aggregate-subquery kinds in `TestSimulation` only after `o.run`, `RETURNING`, and `changes` checks (rather than inside `run.listed` before `changes` is checked) enforces the invariant that no kind is ever counted without a comparison.
- Extending `count(*)` bucket counting from single-column `select count(*)` to any compared aggregate select containing `count(*)` keeps the existing `count(*)` bucket kinds accurate under multi-column and expression select lists.

### What worked

- All four generated checks pass cleanly without `S4QL_RECOUNT=1` with zero mismatches, zero new excuses, and zero shifts in any of the 19 other profiles:
  - `go test -count=1 ./internal/sql/stmt/stmttest/` (3.54s)
  - `go test -count=1 -run '^TestDifferential$' ./internal/engine/` (63.72s)
  - `go test -count=1 -run '^TestConn_differential$' ./internal/engine/` (27.80s)
  - `go test -count=1 -run '^TestSimulation$' ./internal/engine/` (43.96s)
  - `cd internal/sqlite/crosscheck && go test -count=1 -run '^TestGenerated$' ./drivercheck/` (43.34s)

### What didn't work

- On the first recount after tuning `aggregates`, `drivercheck` failed on a 1-column table with an aggregate scalar subquery (`"SQLite does not give the rows of the subquery"` at `drivercheck_test.go:1223`) because the non-aggregate scalar-subquery counter checked `sub.Columns == nil && len(inner) != 1` without excluding `sub.HasAggregate()`. Fixed at line 1207.
- Initial `aggregates` weights produced too many 0-row aggregate queries (filtering out rows via `WHERE`) and too few NULLs on bare nullable columns, leaving `with NULL left out`, `all NULL`, and `winner in the middle` at 0–2 hits in `TestConn_differential`, `TestSimulation`, and `TestGenerated`. Raising insert weight, dropping `WHERE` 1 in 4 times on aggregate selects, preferring nullable columns half the time, and raising `aggregates` sequence counts fixed every kind across all four checks.

### Future work

- Part 4: plant simulation bugs in `/internal/engine` covering `count(x)`, `min`, `max`, expressions over results, and aggregate scalar subqueries, and verify every bug (plus the 5 existing `count(*)` bugs) at CI and 1,000-seed nightly counts.

## Step 3b: Fix correlated aggregate subquery misuse precedence (found on clean seed 5235)

### What changed

- **Production fix (`/internal/engine/subquery.go`, `/internal/engine/expression.go`, `/internal/engine/operator.go`):**
  - Tracked per-subquery correlated names (`inner.correlated`, `inner.projectCorrelated`) via `subqueries.current` during `subqueries.names`.
  - When an aggregate scalar subquery's `SELECT` list resolves a correlated name (`in.projectCorrelated`), SQLite may bind its aggregate to the outer query instead of the inner subquery, making the inner query's aggregate scope indeterminate without imitating SQLite's correlation rules. Walking `in.filter` now sets `resolver.aggRefusal = outerBuild.refusedNames()` and immediately aborts with that refusal (`correlated subquery`, or an earlier `alias in WHERE`) at the first inner `WHERE` aggregate expression instead of returning `misuse of aliased aggregate`, `misuse of aggregate:`, a wrong `misuse of aggregate function`, or a later scope-dependent `no such column`.
  - In `build.change` (`UPDATE` / `DELETE`), refused with `b.refusedNames()` before `subqueries.widths` and `buildReturning` when an aggregate subquery uses its own result alias in `WHERE` (`hasAggregateWhereAlias`), refused before returning `subqueries.aggregateMisuse` when `b.subs.correlated != nil`, and refused before `buildReturning` when `hasProjectCorrelated()`.
- **Oracles (`/internal/sql/stmt/stmttest/aggregates.go`, `selectlist.go`, `/internal/engine/selectlist_test.go`, `subquery_test.go`, `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`):**
  - Added `stmttest.CorrelatedAggregateFilter` and tightened `SelectListRefusals` so correlated names and outer aliases are distinguished from missing columns, and wired `CorrelatedAggregateFilter` into both engine and drivercheck `prepareRefusals` / `listedPrepare` so the oracles require the exact refusal (never SQLite's aggregate misuse) while keeping independent `no such column` / `no such table` errors before the refusal.
  - Skipped `subs[q-1].HasAggregate()` in `correlatedRule` (`subquery_test.go`) so inner aliases of aggregate subqueries are not misclassified as correlated columns.
- **Tests (`/internal/engine/aggregate_test.go`, `selectlist_test.go`, `drivercheck/selectlist_test.go`):**
  - Added explicit table tests against SQLite (`should refuse correlated aggregate subqueries before aggregate misuse and keep independent errors`) that failed before the fix, plus a 4,000+ statement combinatorial search against SQLite (`should match SQLite or refuse across correlated aggregate subquery combinations`) covering correlated names inside aggregate arguments, beside aggregates, in expressions, behind aliases, and in inner `WHERE`, combined with every misuse and missing column before/after across plain `SELECT`, aggregate `SELECT`, `UPDATE`, and `DELETE`.
  - Added oracle unit tests in both `engine` and `drivercheck` verifying the exact refusal is demanded and regressions returning `misuse of aggregate function` or `misuse of aliased aggregate` are rejected.

### Why

- During the 1,000-seed `TestSimulation_plantedBugs` run, clean seed `5235` in `hammer` surfaced a real production difference from SQLite in `main`:
  ```sql
  SELECT a FROM t WHERE a < (SELECT max(temp) AS m FROM u WHERE min(m) IS NOT NULL);
  ```
  SQLite binds `max(temp)` to the outer query scope, so `m` is not an inner aliased aggregate and SQLite returns `1/1: misuse of aggregate function min()`. s4ql instead returned `1/1: misuse of aliased aggregate m`.
- Probing SQLite around the bug uncovered two more scope-dependent mismatches on `UPDATE`/`DELETE`: `UPDATE t SET i = 1 WHERE i < (SELECT max(i) FROM u) RETURNING nope` (SQLite: `misuse of aggregate: max()`, s4ql: `no such column: nope`) and `UPDATE t SET i = 1 WHERE i < (SELECT max(a) AS m FROM u WHERE m IS NOT NULL) RETURNING nope` (SQLite: `misuse of aggregate: max()`, s4ql: `no such column: nope`).
- Per lead direction, s4ql refuses as `correlated subquery` (or earlier `alias in WHERE`) whenever correlation can change aggregate misuse rather than imitating SQLite's aggregate scoping rules, while preserving independent errors (`no such column`, `no such table`, `sub-select returns`) before the refusal.

### What worked

- Clean seed `5235` (`go test -v -count=1 -run '^TestSimulation$' ./internal/engine/ -replay 5235 -workload hammer`) now passes.
- All 4,000+ combinatorial statements in `TestEngine_aggregateSubquery` pass in 0.38s against SQLite with zero discrepancies.
- All four generated checks pass without `S4QL_RECOUNT=1` and with zero `.tsv` shifts (`TestDifferential` 50.09s, `TestConn_differential` 21.02s, `TestSimulation` 30.97s, `drivercheck/TestGenerated` 34.00s).

### What didn't work

- The first run of the 1,000+ statement combinatorial search caught `update t set i = 1 where i < (select max(a) as m from u where m is not null) returning nope` returning `no such column: nope` instead of refusing `alias in WHERE` before `buildReturning` (SQLite returns `misuse of aggregate: max()`). Adding `hasAggregateWhereAlias()` before `widths` and `buildReturning` fixed it.

## Step 4: Planted bugs for `count(x)`, `min`, `max`, expressions over aggregates, and aggregate scalar subqueries

### What changed

- Added nine new planted bugs to `/internal/engine/bugs.go` (exported through `export_test.go`) and wired them into `access.go`, `operator.go`, `results.go`, `subquery.go`, and `tx.go` (zero behaviour change when `bugs == bugs{}`):
  1. `countArgCountsNull`: `count(x)` counts `NULL` argument values as non-NULL.
  2. `minTakesNull`: `min(x)` treats `NULL` as smaller than every non-NULL value.
  3. `maxByLength`: `max(x)` compares text and blobs by byte length before lexicographic/byte order.
  4. `maxDropLast`: `max(x)` leaves out the last passing row (tracks previous winner and emits it when ≥2 non-NULL rows match, or `NULL` when 1 row matches).
  5. `aggNoCopyWinner`: `min(x)`/`max(x)` keeps a winning value without copying it out of a reused row scratch buffer (mutating the shared buffer on each subsequent row).
  6. `aggExprFromFirst`: expressions over aggregate results evaluate against row 1's aggregate values whenever ≥2 rows pass.
  7. `aggSubqueryOutsideTx`: aggregate scalar subqueries in a write transaction read committed state on a fresh reader instead of the transaction's uncommitted state.
  8. `aggSubqueryOwnChanges`: `UPDATE`/`DELETE` with an aggregate scalar subquery recomputes its subqueries after each changed row through `changedOneByOne`.
  9. `aggSubqueryNullZero`: an integer aggregate scalar subquery returns `0` in place of `NULL`.
- Capped `changedOneByOne` (`bugs.go`) at 256 iterations so an `UPDATE` shifting the primary key (e.g. `k = k + 1`) under `aggSubqueryOwnChanges` cannot loop forever when re-scanning.
- Registered all nine bugs in `TestSimulation_plantedBugs` (`/internal/engine/simulation_test.go`) on `stmttest.Aggregates` in `hammer`, added `must["aggSubqueryOutsideTx"] = "aggregate subquery in a write transaction: "`, and added `namesAggregate` requiring at least two detections per `stmttest.Aggregates` bug whose violation names an aggregate.

### Why

- Each planted bug targets a distinct failure mode of step 3: NULL handling in `count(x)` and `min(x)`, text/blob ordering in `max(x)`, off-by-one row dropping, winner buffer aliasing, two-phase outer expression evaluation, write-transaction visibility for aggregate scalar subqueries, snapshot isolation during `UPDATE`/`DELETE`, and empty-result `NULL` vs `0` handling.
- Scoped `aggSubqueryOutsideTx` with `must` (and prefixed internal core errors on write-tx aggregate-subquery statements) so every accepted violation comes from an aggregate subquery in a write transaction, matching `countOutsideTx`.

### What worked

- All 14 aggregate planted bugs (5 existing `count(*)` + 9 new) pass at CI seed count in 12.51s and across all 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000`) with 0 findings without the bug:
  - `countBeforeFilter`: 760/1,000 (615 own, 136.41s)
  - `countDropLast`: 763/1,000 (726 own, 144.18s)
  - `countNoEmptyRow`: 975/1,000 (964 own, 161.31s)
  - `countOutsideTx`: 614/1,000 (286 own, 135.21s)
  - `countBackward`: 960/1,000 (960 own, 161.29s)
  - `countArgCountsNull`: 345/1,000 (298 own, 113.13s)
  - `minTakesNull`: 279/1,000 (198 own, 107.95s)
  - `maxByLength`: 183/1,000 (102 own)
  - `maxDropLast`: 622/1,000 (442 own)
  - `aggNoCopyWinner`: 666/1,000 (466 own, 129.83s)
  - `aggExprFromFirst`: 648/1,000 (562 own, 125.10s)
  - `aggSubqueryOutsideTx`: 214/1,000 (131 own, 91.91s)
  - `aggSubqueryOwnChanges`: 120/1,000 (43 own, 87.53s)
  - `aggSubqueryNullZero`: 311/1,000 (311 own, 104.71s)

### What didn't work

- On the first 1,000-seed run of `aggSubqueryOwnChanges`, an `UPDATE` shifting the primary key (`k = k + 1`) caused `changedOneByOne` to loop indefinitely because each newly written key was absent from `done`. Capping `changedOneByOne` at 256 steps fixed the hang immediately (87.53s for 1,000 seeds).
- Widened symptom lists only for exact planted-bug symptoms verified in the 1,000-seed run: `"and by the rules it fails"` on `countArgCountsNull`, `aggNoCopyWinner`, and `aggExprFromFirst` (wrong aggregate subquery result suppressing a division-by-zero or overflow), and `"and the error is at no operator of the statement"` on `aggExprFromFirst` (seed 9299) and `aggSubqueryOutsideTx` (seed 7251) where a wrong subquery count of 0 triggered division by zero inside an `UPDATE` aggregate scalar subquery that should have succeeded.

### Future work

- Part 5: shard `simulation-engine` in `.github/workflows/nightly.yml`, check `.github/workflows/ci.yml`, update docs (`docs/todo/aggregates.md`, `docs/todo/generated-workload.md`, `docs/roadmap.md`, `internal/sql/stmt/stmttest/README.md`, `internal/engine/README.md`), run 3-family competing code review, and run full validation including nightly-size `TestDifferential` and `TestSimulation`.

## Step 5: Nightly sharding, documentation, competing 3-family code review, and full validation

### What changed

- **Nightly sharding (`.github/workflows/nightly.yml`):** Split `simulation-engine` from 3 shards to 6 (`shard: [1, 2, 3, 4, 5, 6]`), updating the workflow comment to note 91 total planted bugs (~17 additional minutes locally at 1,000 seeds against 3 shards that had reached 133 minutes of the 150-minute timeout). Left `.github/workflows/ci.yml` unchanged: at CI seed count, all 9 new bugs together add ~10s locally, leaving plenty of headroom in `test-engine` (20m timeout) and `asan-engine` (2 shards, 15m timeout each).
- **Documentation:** Updated `docs/todo/aggregates.md`, `docs/todo/generated-workload.md`, `docs/roadmap.md`, `internal/sql/stmt/stmttest/README.md`, and `internal/engine/README.md` with the step-3 workload, correlated-aggregate-subquery fix, required-kind counts, and all 14 1,000-seed planted-bug counts. Left `docs/spec.md`, `README.md`, `AGENTS.md`, and `site/` untouched.
- **Self-review (3-family competing panel: Claude `claude-opus-5-5`, OpenAI `gpt-6.3-astra xhigh`, Gemini `gemini-4-carbon-high` + post-fix Gemini `gemini-4-hydrogen-medium`) and fixes:**
  1. **Correlated-aggregate prepare/oracle alignment (3-of-3 consensus, serious):** Extended `prepareRefusals` (`internal/engine/selectlist_test.go`) and `listedPrepare` (`drivercheck/selectlist_test.go`) to recognize `"misuse of aliased aggregate "` alongside `"misuse of aggregate function "` and `"no such column: "`, and added `stmttest.CorrelatedAggregateReturning` so `UPDATE`/`DELETE ... RETURNING <missing>` with a `projectCorrelated` aggregate subquery matches between engine and oracles without imitating SQLite's aggregate scoping rules.
  2. **Competing wide-`*` and aliased-aggregate subqueries on `UPDATE`/`DELETE` (2-of-3 consensus, serious):** Moved `hasAggregateWhereAlias` checks into `subqueries.aggregateMisuse` (competing with wide `*` subqueries and other misused aggregate subqueries) and mirrored it in `stmttest.CompetingSubqueryRefusal`; stopped `build.change` from overwriting `ErrNotSupported` (`competing subquery errors in WHERE`) with `b.refusedNames()`, and kept `hasAggregateWhereAlias() || hasProjectCorrelated()` before `buildReturning` after `widths`.
  3. **`CorrelatedAggregateFilter` accuracy (3-of-3 consensus, serious):** Checked `s.Columns` and `ExprExists` on `*stmt.Select`, checked `OpExists`, non-aggregate scalar subqueries, and earlier uncorrelated aggregate subqueries in `s.Where` for missing tables/columns/aggregates, and aligned `whereReachesAggregate` with `ExprCall`/`ExprIsNull` pending-error semantics.
  4. **Tightened aggregate evaluation oracles (promoted for seriousness):** Guarded the loose `justifyListed` scalar-subquery fallback (`selectlist_test.go:488`) with `!q.HasAggregate()`, routed forced-path `listedExec` for aggregate `SELECT` through `forcedAccess` + `listedRows`, and supplied valid `access`/`subqueries` + exact expected error substrings in `TestPair_selectList` negative tests.
  5. **Tightened coverage counters (3-of-3 consensus + minor):** Required `AggregateSubqueryUsesIndex` to match eligible index pin (`=`, no other pin on column) or range (`<`/`<=`/`>`/`>=`, no other range on column) operators, respected `p.i.e.Forced()` for write `aggSubIndex` in `selectlist_test.go`, and required `c == callExec || returns(s)` before crediting `drivercheck` write aggregate-subquery kinds.
  6. **Scoped `changedOneByOne` cap (2-of-3 consensus, minor):** Applied the 256-step cap in `changedOneByOne` only when `updatesKey` is true (`slices.Contains(u.positions, u.key)`), leaving deletes and non-key updates uncapped.
  7. **Comment hygiene (3-of-3 consensus, `[comments]`):** Removed cross-package and caller references from comments in `stmttest/aggregates.go`, `internal/engine/differential_test.go`, `internal/engine/selectlist_test.go`, and `drivercheck/selectlist_test.go`.
  8. **Lint fix:** Removed an ineffectual assignment to `operands` in `stmttest/arithmetic.go:291` flagged by `golangci-lint` (`ineffassign`).
  9. **Nightly-size `TestDifferential` test-helper fix:** Seed `23187` of `TestDifferential -sequences 400` panicked in `reachChange` (`internal/engine/differential_test.go:3359`) because `&stmt.Select{Where: where}` omitted `Subqueries: subqueriesIn(s)` when `stmttest.SelectOf` returned `nil` on a wrong-argument statement with a subquery. Added `Subqueries: subqueriesIn(s)`.

### What worked

- `go build ./... && go vet ./... && make lint && make check-browser`: 0 issues across all modules and browser/WASM tags.
- Full test suite (`go test -count=1 -timeout 30m` across all non-S3 packages, `-short` for `.`, `./internal/store/s3store`, `./internal/store/s3test`, plus `cd internal/sqlite/crosscheck && go test -count=1 ./...`): every package passed (`internal/engine` 403.77s, `drivercheck` 47.44s).
- Nightly-size `go test -count=1 -run '^TestDifferential$' -timeout 60m ./internal/engine/ -sequences 400`: passed in 500.81s.
- Nightly-size `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/`: passed in 369.32s.
- All 14 aggregate planted bugs (5 existing `count(*)` + 9 new) passed at `S4QL_ENGINE_SIM_SEEDS=1000` with 0 findings without the bug, including re-verification of `aggSubqueryOwnChanges` (120/1,000; 43 own; 100.34s) after the `updatesKey` cap change.

### What didn't work

- The first Gemini CLI review (`gemini-4-carbon-high` on the full 9,334-line diff including `.tsv` files) hit its 20-minute print-timeout with 44 lines of partial output (5 detailed SQLite-verified findings), and `gemini-4-neon-high` on a 6,406-line code diff hit a 10-minute timeout. Running `gemini-4-hydrogen-medium` on the 2,240-line post-part-3 diff completed in 1m45s with exit 0 (`SUCCESS`), catching one remaining `[comments]` leak in `stmttest/aggregates.go` that was immediately fixed.
- Nightly-size `TestDifferential -sequences 400` surfaced the `reachChange` missing-`Subqueries` panic on seed `23187` before passing cleanly across all 400 sequences/profile.

### Follow-up

- None blocking this branch. Note for the lead: this branch edits `.github/workflows/nightly.yml`, so per `AGENTS.md` the pull request will need to be merged locally and pushed (the GitHub API refuses workflow-file PR merges). Also, `count(*)`-labeled legacy counters in `aggregate_test.go` and `drivercheck/selectlist_test.go` (such as `count(*): ok with multiple count(*) columns`) still check `sel.HasAggregate()` rather than `hasCountStar` — worth tightening in a small follow-up when `sum`/`avg` arrive (kept as-is here so existing `count(*)` `.tsv` rows stay consistent).
