# `count(*)` in the generated checks

## Step 1: The workload

Added `count(*)` selects to the generated workload in `internal/sql/stmt/stmttest` and wired the new `aggregates` profile into all four generated checks (`TestDifferential`, `TestConn_differential`, `TestSimulation`, and `TestGenerated` in `drivercheck`).

### What changed and why

- **Expression printing (`internal/sql/stmt/stmttest/expression.go`)**: taught `Generator.resultValue`, `Generator.given`, and `Generator.givenTerm` to emit `stmt.ExprAggregate` (`count(*)`), with random casing and 1-in-8 double-quoting of `"count"`, optional gaps around `(`, `*`, `)`, and preserving explicit `e.Name.Raw` for differently-cased double-misuse tests. Kept `ExprAggregate` out of random parentheses in `givenTerm` since parenthesised aggregates are refused by `stmt`.
- **Focused profile and stream (`internal/sql/stmt/stmttest/profile.go`, `sequence.go`, `aggregates.go`)**:
  - Added `areaAggregates = "aggregates"`, `Profile.Aggregates`, and the `Aggregates` profile at slot 19 of `Profiles` (off in `Mixed` and all 18 other existing profiles so zero existing digests or planted-bug sequences moved).
  - `Aggregates` turns on `Indexes: 2`, `ValueFirst: 3`, `Parameters: 3`, `Around: [2]int{8, 32}`, `Transactions: 2`, `Keys: 2`, `Subquery: 6`, `Arithmetic: 4`, `TextFunctions: 6`, `Random: 8`, `TableNames: 2`, and `Aggregates: 3`.
  - Added `AggregateRefused` (36 refused aggregate forms covering every refusal recorded in `docs/todo/aggregates.md`) emitted 1 in `8*p.Aggregates` calls.
  - Added `aggregateHooks` wrapping `Results`, `Where`, `Update`, `Delete`, and `Order`: generates 1 to 3 `count(*)` columns with and without aliases (including repeated, column-named, quoted, and over-length aliases), over empty and populated tables, without `WHERE` and with every `WHERE` form (including `EXISTS` 1 in 5 times), plus alias-in-`WHERE` faults, single and differently-cased double `count(*)` misuse in aggregate `WHERE`, and misused `count(*)` in non-aggregate `SELECT`/`UPDATE`/`DELETE`.
- **Name resolution helper (`internal/sql/stmt/stmttest/rule.go`)**: updated `MissingName`, `walkNames`, and `MissingColumn` to handle `stmt.ExprAggregate` (including `count(*) IS NULL`, where `c.Column` is empty and `c.Expression` is set) and `stmt.OpExists`, tracking pending missing column vs pending aggregate misuse to match SQLite's `resolveExprStep`.
- **Generated checks**:
  - Added `stmttest.Aggregates` to `sequencesOf` in `internal/engine/differential_test.go` (80 sequences), `TestConn_differential` in `internal/engine/tx_test.go` (40 sequences), `simEnvironments` in `internal/engine/simulation_test.go` (`default` 10 seeds, `hammer` 20 seeds), and `generatedOf` in `internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` (40 sequences).
  - In `drivercheck_test.go`, guarded `checkQuoted` on `UPDATE SET` when `a.Value.Expression.HasAggregate()`, and added `"misuse of aggregate function"` and `"misuse of aggregate:"` to `messageKind` (and `"misuse of aggregate function"` to `prepareKinds`) so SQLite's prepare-time misuse errors match under the existing `excusedPrepare` rule without adding any new excuse.
- **Unit tests & docs**: added `TestAggregates` in `internal/sql/stmt/stmttest/aggregates_internal_test.go`, pinned `"aggregates": "0985146815c89d49"` in `profile_internal_test.go`, and updated `internal/sql/stmt/stmttest/README.md`.

### What failed and how it was fixed

1. **Panic in `drivercheck` `TestGenerated`**:
   - Command: `cd internal/sqlite/crosscheck && go test -count=1 -run '^TestGenerated$' ./drivercheck/`
   - Error: `panic: runtime error: index out of range [0] with length 0` at `drivercheck_test.go:3013` (`(*pair).quoted`).
   - Cause: `stmttest.MissingColumn` checked `ColumnOf(columns, c.Column) < 0` unconditionally for `OpIsNull`/`OpIsNotNull`, even when `c.Expression.Present()` (`count(*) is null` has an empty `c.Column`), returning zero `stmt.Name{}` as a missing column. Also did not handle `ExprAggregate` pending misuse or `OpExists`.
   - Fix: updated `MissingName`, `walkNames`, and `MissingColumn` in `rule.go` with `pendingName` tracking matching `internal/engine/expression.go`, plus early return on `a.Value.Expression.HasAggregate()` in `drivercheck_test.go`'s `checkQuoted`.
2. **Prepare-vs-exec mismatch in `drivercheck` `TestGenerated`**:
   - Command: `cd internal/sqlite/crosscheck && go test -count=1 -run '^TestGenerated$' ./drivercheck/`
   - Error: `prepare, exec: exec failed with 1/1: misuse of aggregate function COUNT()`, where SQLite returned `prepare failed with 1/1: misuse of aggregate function COUNT()`.
   - Cause: `"misuse of aggregate function"` was missing from `messageKind` and `prepareKinds` in `drivercheck_test.go`, so the existing prepare-vs-run check did not classify it.
   - Fix: added `"misuse of aggregate function"` and `"misuse of aggregate:"` to `messageKind`, and `"misuse of aggregate function"` to `prepareKinds`.
3. **Subtle SQLite `resolveExprStep` flushing order in `TestAggregates`**:
   - Command: `go test -count=1 ./internal/sql/stmt/stmttest/`
   - Initial unit test expected `"nope"` for `select * from t where count(*) is null and "nope" = 1`, which failed because SQLite flushes pending `misuse of aggregate function` on the `=` comparison before looking up `"nope"`. Corrected the test to verify `""` for `and "nope" = 1` and `"nope"` for `and "nope" is null`.

### Validation

- `go test -count=1 ./internal/sql/stmt/stmttest/`: passed (2.593s); all 19 existing profile digests unchanged.
- All four recounts passed with 0 mismatches, 0 violations, 0 new excuses, and no deterministic row changed on any existing profile:
  - `S4QL_RECOUNT=1 go test -count=1 -run '^TestDifferential$' ./internal/engine/` (51.944s)
  - `S4QL_RECOUNT=1 go test -count=1 -run '^TestConn_differential$' ./internal/engine/` (19.311s)
  - `S4QL_RECOUNT=1 go test -count=1 -run '^TestSimulation$' ./internal/engine/` (39.406s)
  - `cd internal/sqlite/crosscheck && S4QL_RECOUNT=1 go test -count=1 -run '^TestGenerated$' ./drivercheck/` (44.528s)

## Step 2: Required kinds

Counted and required `count(*)` outcomes across all four generated checks (`TestDifferential`, `TestConn_differential`, `TestSimulation`, and `TestGenerated` in `drivercheck`), chosen from the branches of `aggregate`, `buildQuery`, `Conn.queryIn`, `stmt`, and the driver.

### Kinds chosen and why

Every kind maps directly to a code branch:
- **Row-count outcomes (`aggregate.rows`)**: `0 rows on an empty table`, `0 rows with WHERE filtering all rows`, `some rows` (`0 < n < total`), `all rows without WHERE`, and `all rows with WHERE`.
- **Access branches (`buildQuery` / `ordered` / `scan`)**: `full table scan`, `primary key get`, `primary key range`, `index equality`, `index range`, and `no-row access`.
- **Execution paths & select-list shapes (`resultRows`, driver)**: through `Exec`, `Query`, and `QueryRow` (driver); multiple `count(*)` columns; with and without aliases; with `EXISTS` and scalar subqueries in `WHERE`.
- **Transactions (`Conn.queryIn`)**: in a write transaction after its own writes (`p.wrote` in `TestConn_differential`, prior succeeded write in `a.tx.stmts` in `TestSimulation`, `p.tx.written` in `drivercheck`), in a write transaction before writes, and in a read-only transaction.
- **Errors and refusals (`aggregate.rows`, `resolver`, `stmt`)**: evaluation errors in `WHERE` (overall, and division by zero, integer overflow, and real result not finite in `TestDifferential`), `SQLite misuse of aggregate in WHERE`, `refused for alias in WHERE`, `refused for second aggregate with a different name in WHERE`, `aggregate misuse in non-aggregate statement: misuse of aggregate function`, and `text with aggregate that s4ql does not support`.

### What changed

- `internal/engine/aggregate_test.go`: added `aggregateAccessKind`, `aggregateCountBucket`, `hasAggregateIn`, `isAggregateRefusedText`, and `pair.reachAggregate`.
- `internal/engine/selectlist_test.go` and `internal/engine/differential_test.go`: wired `pair.reachAggregate` in `checkListed` and in `pair.reach` (guarded by `s == nil || !listedStatement(s)`) so every aggregate, misuse, and refused text is counted once.
- `internal/engine/simulation_test.go`: counted the five row-count buckets in `run.listed` against the snapshot oracle and access/transaction/error/refusal kinds in `tallyOf`.
- `internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` and `selectlist_test.go`: added `transaction.written` (without altering existing `transaction.wrote`), counted aggregate outcomes in `listedRun`, `listedOutcome`, `listedSelect`, and `pair.reach`.
- Added 26 required kinds to `TestDifferential.kinds`, 21 to `TestConn_differential.kinds`, 20 to `TestSimulation.kinds`, and 26 to `TestGenerated.kinds` (each floor set to `floor(total / 3)`), and recounted all four `.tsv` files.

### What failed and how it was fixed

- **Initial refused-text matcher missed formatted `AggregateRefused` texts**:
  - Command: `cd internal/sqlite/crosscheck && S4QL_RECOUNT=1 go test -count=1 -run '^TestGenerated$' ./drivercheck/`
  - Error: `no run reaches "reached: text with aggregate that s4ql does not support", which is required, three times: the runs reach it aggregates 1 times`.
  - Cause: `reachAggregate` initially checked `slices.Contains(stmttest.AggregateRefused, c.Src)`, which only matched the 1 form without `%[1]v`/`%[2]v` (`select count(*)`), missing all 35 formatted texts.
  - Fix: replaced with `isAggregateRefusedText(src)` checking lowercased aggregate function call prefixes (`count(`, `sum(`, `avg(`, `min(`, `max(`, `total(`, `group_concat(`). Counts rose from 1-4 to 147 (`TestDifferential`), 89 (`TestConn_differential`), 218 (`TestSimulation`), and 72 (`TestGenerated`), with zero matches in any other profile.

### Validation

- All four recounts passed with zero existing-profile leakage: `TestDifferential` (69.468s), `TestConn_differential` (31.049s), `TestSimulation` (47.937s), `TestGenerated` (51.257s).
- Verified all four checks pass without `S4QL_RECOUNT=1` against the final `floor(total / 3)` `.kinds` floors.
