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

## Step 3: Planted bugs

Planted five `count(*)` bugs in `internal/engine` (`bugs.go`, `export_test.go`, `operator.go`, `engine.go`, `tx.go`) and wired them into `TestSimulation_plantedBugs` on the `aggregates` profile in the `hammer` environment.

### Bugs planted and 1,000-seed results (`S4QL_ENGINE_SIM_SEEDS=1000`)

Every bug maps directly to a production branch of `count(*)`, is caught by its own symptom at both CI's seed count and 1,000 seeds, and produces 0 findings on the clean re-runs of every catching seed:

- **`countBeforeFilter`** (`operator.go`, unwraps `*filter` before `&aggregate`): 899 of 1,000 seeds (864 by `"and the rules, in their order"`, 35 by `"by the rules of order the first failure is"` when a skipped filter masked an evaluation error; 222.15s).
- **`countDropLast`** (`operator.go`, `count--` when `count > 0`): 936 of 1,000 seeds, all 936 by `"and the rules, in their order"` (225.04s).
- **`countNoEmptyRow`** (`operator.go`, returns without yielding when `count == 0`): 997 of 1,000 seeds, all 997 by `"and the rules, in their order"` (231.12s).
- **`countOutsideTx`** (`tx.go`, `Conn.queryIn` opens a fresh `readConn`/`readTx` on committed state for an aggregate query in a write transaction, ended via `outsideRead` and chained in `ending` if `leaveEnd` runs while reading): 713 of 1,000 seeds, 340 by `"and the rules, in their order"`, and the rest by uncommitted tables, indexes, subquery rows, or row-level evaluation errors differing from committed state (180.21s).
- **`countBackward`** (`engine.go` and `tx.go`, skips the `!q.aggregates()` / `how.backward = false` guard so an aggregate query draws a scan direction): 993 of 1,000 seeds, all 993 by `"the engine ran an aggregate query backward"` (230.67s).

### What failed and how it was fixed

1. **Compile error on `outsideRead`**: `o.rt.end undefined` because `rt` was typed as `reader` instead of `readTx`. Fixed to `rt readTx`.
2. **Iterative tightening of `countOutsideTx`'s `find` list**: started from a broad candidate list, then narrowed strictly to symptoms observed across 1,000 seeds (catching uncommitted `CREATE TABLE` on seed 83, uncommitted `CREATE INDEX` on seed 467, uncommitted `DROP TABLE` on seed 2547, uncommitted subquery rows on seed 3155, and deleted failing row on seed 4371).

### Docs updated

- Updated `internal/engine/README.md` (Aggregates section and planted bugs table), `docs/todo/aggregates.md` (Step 2), `docs/todo/generated-workload.md`, and `docs/roadmap.md`.

## Step 4: Self-review and final validation

Dispatched two independent competing `pro` reviewers over `git diff main` (covering Parts 1–3). Neither found any serious production bug, digest drift, or reader leak; both converged on four minor/nitpick fixes and flagged two comment leaks, all fixed:

1. **Detached doc comment on `stmttest.MissingName` (`rule.go`, consensus)**: moved `pendingName` and `(pendingName).set` above `MissingName`'s doc comment.
2. **Comment context leakage (`aggregates.go`, `rule.go`, `[comments]` check)**: removed external-caller phrasing in `misusedAggregateWhere` and the SQLite internal `resolveExprStep` reference in `walkNames`.
3. **Parameterized/query writes in `drivercheck` (`drivercheck_test.go`, consensus)**: changed `pair.note`'s `t.written` check from `kind == "update" || kind == "delete"` with `o.affected != ""` to `strings.HasPrefix` and `o.affected != "0"` so parameterized and query-path updates/deletes are recognized.
4. **Length-limit vs evaluation-error classification in `drivercheck` (`selectlist_test.go`, consensus)**: excluded `expr.ErrTooLong` from `"count(*): evaluation error"` and checked `stmttest.EvaluationOf(r.err)` in `listedSelect`, matching `internal/engine/aggregate_test.go`.
5. **Latent `SelectList`/`Upserts` combination coverage (consensus + single-reviewer minor)**: counted non-aggregate misuse in `drivercheck`'s `listedRun`, checked `Insert.Conflict` in both `hasAggregateIn` helpers, and added `a.Value.Expression.HasAggregate()` early return in `drivercheck`'s `upsertMissingName`.
6. **Unit tests, README wording, and panic-safe cleanup**: added `MissingName` and `OpExists` cases to `TestAggregates` (verifying `count(*) + "nope"` reports `"nope"` while `count(*) + ("nope" + 1)` stops on misuse), fixed `Profile.Aggregates` wording in `stmttest/README.md` (`Aggregates` selects in four), and wrapped `endTx.end(ctx)` in a `defer` in `Conn.queryIn` (`tx.go`).

## Step 5: Review fixes for PR #340

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-workload-fixes/brief.md and carry it out.
**Interpretation:** Verify and fix all eight review items from Codex (`review-codex.md`, C1–C9) and the second reviewer on branch `count-workload` (against `96935fe2`), prove each check fix by planting the fault it was previously blind to, recount the required-kind files, self-review the diff, and run the full build, lint, unit, and nightly-size checks.
**Inferred intent:** Close every oracle, coverage-accounting, symptom-scoping, and metadata gap in the `count(*)` generated checks before PR #340 merges, without disturbing existing profile digests or introducing production changes.

### What I did

- **Missing-name vs aggregate-misuse oracle (C1, C2):** Added `stmttest.NameStatus` (`NameOK`, `NameMissing`, `NameMisuse`) in `/internal/sql/stmt/stmttest/rule.go` and updated `MissingName`, `MissingColumn`, and `walkNames` (also handling `stmt.ExprIsNull` alongside `stmt.ExprCall`) so aggregate misuse is an explicit result instead of sharing `false` with `NameOK`. Updated `ConditionRule`, `UpdateRule`, `KeyAccess`, `ChosenAccess`, `reducedSelectOf` in `/internal/engine/expression_test.go` (keeping `NameMissing` only, since `count(*)` is valid in a `SELECT` list), and `checkQuoted`, `upsertMissingName`, `insertQuotedMissing`, `checkQuotedSubquery`, and `limitRefusal` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`. Added SQLite-pinned tests in `/internal/engine/aggregate_test.go`, `/internal/sql/stmt/stmttest/aggregates_internal_test.go`, and `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`.
- **Row-changing writes and compared counts (C3, C4, C5):**
  - In `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`, added `pair.changedRows` so `pair.note` sets `t.written` only when a row-changing DML statement (`INSERT`, `UPDATE`, `DELETE`) actually modified at least one row (excluding 0-row `Exec`, 0-row `RETURNING`, 0-row `ON CONFLICT DO NOTHING` / `DO UPDATE`, and checking `select changes()` on SQLite for non-`RETURNING` `Query`/`QueryRow` writes and `select total_changes()` across `pair.several`).
  - In `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`, gated row-count buckets, access kinds, column/alias counts, and transaction visibility kinds on `!isExec` so `Exec` only increments `"count(*): ok through Exec"`.
  - In `/internal/engine/aggregate_test.go`, gated transaction visibility counts inside `if c.Query && len(got.rows) == 1`.
  - In `/internal/engine/simulation_test.go`, added `txChangedRowsBefore` (excluding DDL, `nothing`, and `unchanged` 0-row changes/upserts) and moved counting of access kinds, read-only transactions, and write-transaction-after-writes into `run.listed` after `p.listedOutcome` succeeds (excluding `Exec` and `partial` reads).
- **Exact refused-text matching and shared helpers (Finding 4, C8, Finding 7):** Moved `IsAggregateRefused` (matching exact template instances of `AggregateRefused` via `matchRefusedForm` and `scanIdentifier`), `HasAggregateIn` (documented with upsert `DO UPDATE SET` and `WHERE`), `AggregateCountBucket`, and `AggregateAccessKind` into `/internal/sql/stmt/stmttest/aggregates.go`, deleting the duplicated helpers in `/internal/engine/aggregate_test.go` and `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`. Updated `TestAggregates` in `/internal/sql/stmt/stmttest/aggregates_internal_test.go` to count `refused` only when `IsAggregateRefused(c.Src)` is true.
- **Narrowed `countOutsideTx` symptoms (C6):** Prefixed violations of aggregate queries in write transactions in `/internal/engine/simulation_test.go` (`verifyTxs`) with `"aggregate query in a write transaction: "` (keeping `"(write), which began at commit"` intact for other planted bugs), added a per-bug `must` filter in `TestSimulation_plantedBugs` requiring that prefix for `countOutsideTx`, and replaced the overly broad `", and in SQLite"` and `"and SQLite gives"` entries in `countOutsideTx`'s `finds` list.
- **`TextEdges` rollback on `SET` replacement (C7):** Tracked `setEdges` and `whereEdges` on `stmttest.Sequence` in `/internal/sql/stmt/stmttest/sequence.go`, `/internal/sql/stmt/stmttest/text.go`, and `/internal/sql/stmt/stmttest/aggregates.go` so replacing `set[idx]` with `count(*)` rolls back only that assignment's `TextEdge` while preserving edges from other assignments and `WHERE`/subqueries. Added `Aggregates` (including regression seed `79027`, `k=2469`) to `TestSequence_text` in `/internal/sql/stmt/stmttest/text_internal_test.go`.
- **Comments and docs (Finding 8, C9):** Noted that `IN` and `NOT IN` are not generated yet in `/internal/sql/stmt/stmttest/aggregates.go`, `/internal/sql/stmt/stmttest/profile.go`, `/internal/sql/stmt/stmttest/README.md`, `/docs/todo/aggregates.md`, and `/docs/todo/generated-workload.md`. Documented `ending.prev` in `/internal/engine/tx.go`.
- **Recounts:** Recounted `TestDifferential`, `TestConn_differential`, `TestSimulation`, and `drivercheck`'s `TestGenerated` and updated `/internal/engine/testdata/reached/TestConn_differential.{tsv,kinds}`, `/internal/engine/testdata/reached/TestSimulation.{tsv,kinds}`, and `/internal/sqlite/crosscheck/drivercheck/testdata/reached/TestGenerated.{tsv,kinds}`.

### Why

Every item closed a real blind spot in the generated checks: callers of `MissingColumn`/`MissingName` could mask aggregate misuse behind later missing names; `drivercheck` and `simulation_test` credited unread counts and zero-row writes; `isAggregateRefusedText` and `TestAggregates` credited unrelated refused texts; `countOutsideTx` could accept unrelated violations; `aggregateHooks` could leave stale `TextEdges` metadata; and duplicated helpers had already drifted apart.

### What worked

- Every finding held and reproduced cleanly before fixing:
  - C7 failed on `aggregates` seed `79027` (`1 TextEdges [{ 1001}] exceed 0 edge expressions`) before rollback and passed after.
  - C8 failed `TestAggregates` (`refused = 0`) when the `AggregateRefused` draw was disabled.
  - C6 failed `TestSimulation_plantedBugs/countOutsideTx` on seed `51` (`finds the bug by another violation` on a non-aggregate `SELECT`) when `countOutsideTx` was widened to non-aggregate queries, while all 713/1,000 genuine detections (340 own) passed cleanly.
  - C1/C2 caught both synthetic missing-column regressions in `p.compare` and a planted `buildReturning`-before-`b.conditions` fault in `/internal/engine/operator.go`.
  - Tightening `checkQuotedSubquery` on `UPDATE SET` also eliminated spurious `excusedQuotedSubquery` excuses on `mixed` (6→5), `subquery` (26→18), `arithmetic` (3→2), and `aggregates` (1→0), leaving direct SQLite checks in their place.
- All 20 `stmttest` profile digests remained identical, and no production code changed (other than the `ending.prev` comment in `/internal/engine/tx.go`).

### What didn't work

- Running `drivercheck` inside the sandbox timed out after 10 minutes (`cd internal/sqlite/crosscheck && go test -count=1 -v -run TestPair_selectList ./drivercheck/` -> `panic: test timed out after 10m0s` waiting on `httptest.Server` loopback connections blocked by the sandbox). Re-running with `BypassSandbox: true` completed in 0.05s.
- Initial `make lint` inside the sandbox failed only on `lint-proto` (`go run github.com/bufbuild/buf/cmd/buf@v1.75.0 lint` -> `dial tcp: lookup proxy.golang.org: no such host`). Re-running `make lint` with `BypassSandbox: true` passed with 0 issues.
- Initial edit of `txChangedRowsBefore` in `/internal/engine/simulation_test.go` referenced `transaction` instead of `txRecord` (`internal/engine/simulation_test.go:3191:30: undefined: transaction`), and initial `TestPair_selectList` passed `"default"` instead of `""` to `p.begin` (`no isolation level is named "default"`). Both were fixed immediately.

### What I learned

- `reducedSelectOf` in `/internal/engine/expression_test.go` calls `stmttest.MissingName` on `SELECT` result-list expressions, where `count(*)` is valid and not misused, so it must test `status == stmttest.NameMissing` rather than `status != stmttest.NameOK`.
- In `drivercheck`, `callQueryRow` running a non-`RETURNING` DML statement modifies rows and then returns `sql.ErrNoRows` (`failed: "scan", err: "no rows"`), and `pair.several` passes `outcome{}` for earlier succeeded parts — both caught by self-review.

### What was tricky

- Scoping `checkQuotedSubquery`'s `WHERE` prefix to match SQLite's `pendingNames` semantics: `UPDATE`/`DELETE` never resolves columns inside a subquery on a pending error, and `SELECT` resolves only the subquery's select list (and only when it has no `LIMIT`). Two independent self-reviewers caught that slicing at the *first* subquery condition missed multi-subquery and same-condition cases; fixing it to stop at the first subquery containing a quoted missing name (and including that condition when `pendingNames` does not reach the quoted missing name) closed both cases cleanly.

### What warrants review

- Inspect `stmttest.NameStatus` and every caller of `MissingName` / `MissingColumn`, especially `checkQuoted`, `upsertMissingName`, `insertQuotedMissing`, and `checkQuotedSubquery` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`.
- Inspect `pair.note` / `pair.changedRows` / `pair.several` in `drivercheck_test.go`, `txChangedRowsBefore` and `run.listed` in `/internal/engine/simulation_test.go`, and the updated `.tsv`/`.kinds` floors (all healthy; lowest aggregate floors are 2–3, and `TestSimulation` `"after its own writes"` dropped from 154 to 69 real counts with floor 23).
- Self-review panel: two independent `pro` reviewers (`Code Reviewer A` and `Code Reviewer B`) over `git diff 96935fe2` converged on two `minor` consensus issues (`checkQuotedSubquery` prefix slicing and `callQueryRow`/multi-statement write tracking in `drivercheck`) plus one `nitpick` (`MissingColumn` doc comment), and reported 0 `[comments]` and 0 `[constants]` issues. All three items were fixed and re-validated.

### Future work

- Adding `IN` and `NOT IN` generation to `stmttest` remains tracked in `/docs/todo/in-list.md`.
