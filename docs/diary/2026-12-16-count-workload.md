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
