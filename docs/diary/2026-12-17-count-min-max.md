# Diary: `count(x)`, `min`, and `max`, the first part of step 3 of aggregates

`count(x)`, `min(x)`, and `max(x)` with one argument beside `count(*)`, several aggregates in one select list, aggregates inside select-list expressions evaluated by `internal/expr`, values without bare columns beside aggregates, nested aggregate and `WHERE`/`SET` misuse errors, duplicate aggregate deduplication and `randomblob` refusal, and SQLite's 2,001-term aggregate limit. First part of step 3 of [/docs/todo/aggregates.md](/docs/todo/aggregates.md).

## Step 1: statement pass, evaluator, engine operator, driver tests, planted faults, self-review, and 5-minute fuzz check

**Author:** count-min-max builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-min-max/brief.md and carry it out. (Brief summary: implement `count(x)`, `min(x)`, and `max(x)` — first part of step 3 of aggregates — on a `select` from one table with every `where` of today: one-argument `count(x)`, `min(x)`, `max(x)` beside `count(*)` over any select-list expression of any class; several aggregates in one select list; an aggregate inside a select-list expression computed by `internal/expr`; values without bare columns beside an aggregate; SQLite's misuse errors in `where`/`set` and for nested aggregates; bare columns outside aggregates refused; forward scan with no direction drawn; arguments computed in text order per passing row before the one row and outer expressions computed after all rows, compared against SQLite's order; duplicate `randomblob` aggregates either matching SQLite or refused; `-0.0` vs `+0.0` tie-breaking matching SQLite's forward scan and checked for caller visibility and plan dependence; one value per aggregate in the operator with winning text/blobs copied out of reused row buffers; table tests against SQLite in `internal/engine/aggregate_test.go`, `database/sql` tests in `conn_test.go`, `FuzzCheck` reference checking by value for 5 minutes with nothing skipped, five planted faults proven to fail tests, updated `stmttest.AggregateRefused` and pinned digest, `docs/todo/aggregates.md`, `docs/roadmap.md`, package READMEs, self-review via `code-review`, and this diary.)

**Interpretation:** Extend step 1's `count(*)` pipeline cleanly across `/internal/sql/stmt`, `/internal/expr`, `/internal/engine`, `/internal/sql/stmt/stmttest`, and `/conn_test.go` without widening scope into scalar subquery aggregates or step 3's generated workload, verify all five planted faults against the new tests, self-review with competing reviewers, and validate with the full test suite, `crosscheck`, `make lint`, `-race -count=50`, and a full 5-minute `FuzzCheck` run.

**Inferred intent:** Deliver rock-solid, SQLite-identical single-table aggregates (`count(*)`, `count(x)`, `min(x)`, `max(x)`) and aggregate expressions whose computation runs entirely in Go so SQLite stays an independent oracle, while keeping memory O(number of distinct aggregates) and pinning every subtle edge case (`NULL`, `-0.0` vs `+0.0`, byte order, extreme integers, evaluation order, misuse error order, and reused row buffers).

### What I did

- **Probed vendored SQLite 3.54.1** and read `/internal/sqlite/c/sqlite3.c` (`analyzeAggregate`, `updateAccumulator`, `minmaxStep`, `resolveExprStep`, `sqlite3ExprCompare`) before writing code to pin:
  - **Evaluation order:** SQLite evaluates distinct aggregate arguments per passing row in left-to-right text order, finalizes all aggregates, then evaluates outer result expressions and values beside aggregates (including `randomblob`) once when emitting the single row, even on zero passing rows.
  - **Duplicate aggregates with `randomblob`:** `sqlite3ExprCompare` deduplicates identical aggregates by raw token text for blobs, floats, and >32-bit integers (`x'0a'` vs `x'0A'` do not match in SQLite). Rather than copying raw-token quirks, we refuse duplicate outermost aggregates whose argument calls `randomblob` in `stmt.Check` as `duplicate aggregate with randomblob`, and deduplicate deterministic aggregates in `engine` by parsed structural equality.
  - **`-0.0` vs `+0.0` in `min`/`max`:** SQLite's `minmaxStep` keeps the first of two equal values (strict `<` / `>`), callers can observe the IEEE 754 sign bit via `ColumnDouble` / Go `float64`, and SQLite's answer changes with its plan (PK scan on `z (k, r, v)` gives `+0.0, +0.0`, index `z_v` scan or `pragma reverse_unordered_selects = on` gives `-0.0, -0.0`). Recorded this concrete example under `## Open` at question 4 in `/docs/todo/aggregates.md`.
  - **Aggregate term limit:** SQLite's `analyzeAggregate` allows 2,001 distinct aggregate terms (`mxTerm = 2000`, `i > mxTerm`) and fails on the 2,002nd with `1/1: more than 2000 aggregate terms` (offset -1).
- **Statement pass (`/internal/sql/stmt`):**
  - Extended `stmt.Aggregate` with `AggCount`, `AggMin`, and `AggMax`, updated `TypeOf` (`AggCountStar`/`AggCount` -> `TypeInteger`, `AggMin`/`AggMax` -> argument's type), and added `Expression.Equal` (comparing structure, operators, functions, aggregates, folded column names, parameter numbers, subqueries, and parsed literal values including `-0.0` bits) in `/internal/sql/stmt/stmt.go`.
  - Replaced `countStar` with `aggregate(c, deep, p)` in `/internal/sql/stmt/recognize.go`, renamed `aggregate other than count(*)` to `aggregate other than count, min, or max`, removed `count with an argument`, `count(*) as an operand`, and `value beside an aggregate`, added `duplicate aggregate with randomblob`, added `aggregatePlaceRefusal` / `staticClass` for static type checks on `min`/`max`, allowed values without bare columns beside aggregates in `selectList` while keeping `*` and bare columns (even inside aggregate expressions) refused, and updated `isCondition` for `count(x)`/`min(x)`/`max(x)` before `IS NULL`/`IS NOT NULL`.
  - Updated `/internal/sql/stmt/stmt_test.go`, `/internal/sql/stmt/check_test.go`, `/internal/sql/stmt/generate_test.go`, and `/internal/sql/stmt/README.md` (including `canonicalExpression`, `parenthesized`, `checkExpression`, `checkPlace`, `checkMisusedAggregate` with nested aggregate support, `TestAggregate_String`, `TestExpression_Equal`, depth-edge tests, and README refusal vocabulary).
- **Evaluator (`/internal/expr`):**
  - Added `expr.Slot`, `Bound.Slot(position int)`, and `expr.CheckAggregate(e, slot)` in `/internal/expr/expr.go` so outer expressions over aggregate results reuse the existing Go evaluator, preserving `TypeNull` sort state and producing `aggregate of type <type> <place>` refusals where types do not match.
  - Added `TestCheckAggregate` in `/internal/expr/expr_test.go` and documented the new API in `/internal/expr/README.md`.
- **Engine (`/internal/engine`):**
  - Added `AggregateTerm` and changed `Aggregate.Aggregates` to `[]AggregateTerm` in `/internal/engine/plan.go`, deduplicating outermost aggregates in text order via `stmt.Expression.Equal` and formatting them cleanly.
  - Added `tooManyAggregates()` (`1/1: more than 2000 aggregate terms`, offset -1) in `/internal/engine/errors.go`.
  - Updated `resolver.resolve` in `/internal/engine/expression.go` to save/clear/restore `allowAgg` when walking an aggregate's operands (emitting SQLite's `misuse of aggregate function <Name>()` for nested aggregates) and added `bindAggregateExpression`.
  - Updated `/internal/engine/results.go` to allow plain values, non-column expressions, aggregate expressions, and `EXISTS` in aggregate select lists, split `resultList.lengths` into `columnLengths` (before `tooManyAggregates` and `aggregateInFilter`) and `valueLengths` (after `aggregateInFilter`), and bind distinct aggregate terms and outer aggregate expressions.
  - Extended the `aggregate` operator in `/internal/engine/operator.go` with per-run local accumulator slices (`counts`, `bests`), `NULL` skipping for `count(x)`/`min`/`max`, strict `<`/`>` tie-breaking keeping the first equal value, `cloneValue` (`strings.Clone` for text and `bytes.Clone` with non-nil empty slice for blobs), and the `> maxResultColumns+1` (`2001`) term-limit check.
  - Added `TestAggregate` (with a `reusingSource` mutating shared text/blob backing arrays and `*s4qlpb.Value` in place across rows and running `rows(ctx)` twice) in `/internal/engine/operator_internal_test.go` and comprehensive SQLite table tests in `/internal/engine/aggregate_test.go`.
- **Driver and test harnesses (`/internal/sql/stmt/stmttest`, `/conn_test.go`):**
  - Removed the 9 newly supported forms from `stmttest.AggregateRefused` in `/internal/sql/stmt/stmttest/aggregates.go`, updated `walkNames` and `ExpressionText` in `/internal/sql/stmt/stmttest/rule.go`, and pinned the new `aggregates` profile digest (`"880e3f1bac0cb100"`) in `/internal/sql/stmt/stmttest/profile_internal_test.go` (leaving all 19 other profiles unchanged; no recount of required kinds was needed).
  - Updated outdated refusal assertions in `/conn_test.go` and added `TestCountMinMax` exercising all classes, `NULL`s, empty tables, column names and types, prepared statement reuse across arguments and table changes, transactions and rollback, evaluation errors, and misuse errors through `database/sql`.
- **Planted fault verification (all five verified failing, then reverted cleanly):**
  1. `NULL` counted by `count(x)` (removed `if !v.HasNull()` in `/internal/engine/operator.go`): failed `TestEngine_countMinMax` (3 subtests).
  2. `NULL` taken as minimum (stored `NULL` as winner for `AggMin` in `/internal/engine/operator.go`): failed `TestEngine_countMinMax` (3 subtests).
  3. `min` and `max` swapped for one class (`BLOB`, negated `c` for `v.HasBlob()` in `/internal/engine/operator.go`): failed `TestAggregate/should_copy_text_and_blob_winners_so_they_outlive_reused_row_buffers` and `TestEngine_countMinMax` (2 subtests).
  4. Result left over from an earlier run of a prepared statement:
     - Stored `counts`/`bests` on `aggregate` struct in `/internal/engine/operator.go`: failed `TestAggregate/should_allocate_fresh_accumulator_state_on_each_run_of_rows` (`Expected "0", but got "2"`).
     - Cached first bound args on `prepared` in `/conn.go`: failed `TestCountMinMax/should_reuse_a_prepared_aggregate_statement_with_no_leftover_state_across_arguments_and_table_changes` (`Expected "0", but got "5"`).
  5. Text kept without a copy where that would matter (removed `strings.Clone` in `cloneValue` in `/internal/engine/operator.go`): failed `TestAggregate/should_copy_text_and_blob_winners_so_they_outlive_reused_row_buffers` and `TestAggregate/should_allocate_fresh_accumulator_state_on_each_run_of_rows` (`Expected "apple", but got "     "`).
- **Documentation:** Recorded Step 3 (part 1) decisions and question 4's `-0.0` vs `+0.0` example in `/docs/todo/aggregates.md`, updated `/docs/roadmap.md` (`At a glance`, `Order of rows and expressions`, and `Reading`), and updated `/internal/engine/README.md`, `/internal/expr/README.md`, and `/internal/sql/stmt/README.md`.

### Why

- Evaluating aggregate expressions through `expr.CheckAggregate` and `expr.Slot` reuses every existing overflow, division-by-zero, non-finite real, length-limit, UTF-8, `strftime`, `randomblob`, and `NULL`-propagation rule in Go without duplicating expression logic in `engine`.
- Allocating accumulator slices inside `aggregate.rows(ctx)` guarantees prepared statements never leak state between runs, and cloning winning text and blob bytes decouples the operator's `O(aggregates)` state from any row buffer reuse by lower operators.
- Refusing duplicate `randomblob` aggregates avoids inheriting SQLite's raw-token `sqlite3ExprCompare` quirks (`x'0a'` vs `x'0A'`) while keeping `min(randomblob(4)), max(randomblob(4))` supported and deterministic under a shared random stream.

### What worked

- Probing vendored SQLite 3.54.1 upfront settled evaluation order, nested aggregate error text/precedence, `more than 2000 aggregate terms` (`2001` allowed, `2002` fails), and `-0.0` vs `+0.0` plan dependence before any code was written.
- Keeping `AggregateRefused` clean and pinning only the `aggregates` profile digest kept all 19 other profiles untouched and all generated checks (`TestDifferential`, `TestConn_differential`, `TestSimulation`, `drivercheck`) green with zero recount or new excuse.
- The 5-minute `FuzzCheck` run proved its worth immediately by finding a real bug in `aggregatePlaceRefusal` within 16 seconds.

### What didn't work

- Running `go test -fuzz='^FuzzCheck$' -fuzztime=5m ./internal/sql/stmt/` failed at 16.54s (1,329,338 execs) on `"SELECT mAX(A||A)||0"` with:
  ```
  check_test.go:373: "SELECT mAX(A||A)||0": "text in a concatenation" is not in the vocabulary of the README
  ```
  Cause: `aggregatePlaceRefusal` in `/internal/sql/stmt/recognize.go` passed `class == "text"` straight to `p.refusal(class)` for `inConcat`, `inLower`, and `inHex`, even though `place.refusal` expects only disallowed classes (text is valid in concatenation, `lower`, and `hex`, and refused only in `inArithmetic` and `inLength`). Fixed by returning `""` when `class == "text" && p != inLength`, added regression tests in `/internal/sql/stmt/check_test.go` and `/internal/engine/aggregate_test.go`, and re-ran `FuzzCheck` for a full 5 minutes (34,147,935 execs, 0 failures, nothing skipped).
- `make lint` flagged four `staticcheck` issues in the new tests (`QF1010` on three `fmt.Sprint([]byte{...})` assertions in `/internal/engine/aggregate_test.go:982` and `/internal/engine/operator_internal_test.go:1943-1944`, and `SA4006` on an unused `rows` assignment in `/internal/engine/aggregate_test.go:1097`). Fixed by formatting blobs with `fmt.Sprintf("%x", ...)` and removing the redundant `OR` probe line; `make lint` then passed with 0 issues.
- Initial `stmt` test run failed `TestGenerate_nearMisses` because `"select count(A) from A"` moved from refused to supported (updated slice-1 near miss in `/internal/sql/stmt/generate_test.go` to `sum(A)`) and flagged the two new refusal strings before `/internal/sql/stmt/README.md` was updated.
- Initial `TestCountMinMax` in `/conn_test.go` expected `null` where `rowsText` formats `nil` as `<nil>`, and `TestEngine_countMinMax` had minor setup typos (`no_nulls` missing column `r`, multi-row `INSERT`, length limit < 1000). Fixed all before committing.

### What I learned

- SQLite's `analyzeAggregate` uses `mxTerm = 2000` with `i > mxTerm` (`sqlite3.c:120467-120479`), so 2,001 distinct aggregates succeed and the 2,002nd fails with `1/1: more than 2000 aggregate terms` (offset -1).
- In SQLite, `min(x)` and `max(x)` preserve IEEE 754 signed zero from the first equal row encountered (`minmaxStep` uses strict `<`/`>`), which makes even `min`/`max` plan-dependent when `+0.0` and `-0.0` appear in different rows.
- `place.refusal(what)` in `/internal/sql/stmt/recognize.go` is not a total `(place, class) -> refusal` table; callers only pass classes that are disallowed at `inConcat`/`inLower`/`inHex`, so `"text"` must be short-circuited before calling `p.refusal` unless `p == inLength`.

### What was tricky

- Preserving exact error precedence across `newResultList` -> `walkConditions` -> `columnLengths` -> `tooManyAggregates` -> `aggregateInFilter` -> `valueLengths` -> `bindAggregate` so result-column name length limits precede `more than 2000 aggregate terms` and `misuse of aggregate:`, which in turn precede bound-argument length limits and type refusals.
- Handling `ExprAggregate` nested inside another `ExprAggregate` in both `stmt_test.go`'s `checkMisusedAggregate` oracle predictor and `engine`'s `resolver`: clearing `allowAgg` while walking an aggregate's argument emits `misuse of aggregate function <Name>()` (not `misuse of aggregate: <Name>()`) while still allowing column-not-found checks inside the nested argument in SQLite's order.

### Self-review

Dispatched two independent read-only competing reviewers (`Code Reviewer A` and `Code Reviewer B`, `Model: "pro"`, using `builder` in read-only mode since `research` is unavailable in this harness) over `git diff main..HEAD`:

- **Consensus (both reviewers):**
  1. `/internal/engine/results.go:748-750`: dead `aggTerms []aggInput` field left on `sortRows` (never read or written, since aggregate queries forbid `ORDER BY`). **Fixed** by removing it.
  2. `/internal/sql/stmt/recognize.go:2436-2476` and `/internal/engine/plan.go:536-576`: duplicated ~40-line structural expression equality helpers (`sameExpression`/`sameValue` vs `sameExpression`/`sameStmtValue`). **Fixed** by exporting `Expression.Equal` in `/internal/sql/stmt/stmt.go` (with `TestExpression_Equal` in `/internal/sql/stmt/stmt_test.go`) and calling it from both `recognize.go` and `plan.go`.
- **Single-reviewer findings verified and fixed:**
  3. Reviewer B: `/docs/todo/aggregates.md:52`, `/internal/engine/README.md:1039`, and `/internal/engine/README.md:1079` misdocumented nested aggregate errors as `misuse of aggregate: <Name>()` instead of `misuse of aggregate function <Name>()` (verified against `expression.go:73-87`, `sqlite3.c:111799`, and pinned tests). **Fixed** all three locations.
  4. Reviewer A (nitpick): redundant `errors.Is(err, expr.ErrInternal)` checks in `bindAggregateExpression` (`/internal/engine/expression.go:170-183`) already handled by `fromExpr(err)`. **Fixed** to match `bindExpression` directly.
- **Targeted checks (`[comments]`, `[constants]`):** Both reviewers confirmed zero comment context-leakage defects and zero new single-use package-level constants or variables.

### What warrants review

- `git diff main..HEAD`: especially `aggregate` and `aggregatePlaceRefusal` (`/internal/sql/stmt/recognize.go`), `Expression.Equal` (`/internal/sql/stmt/stmt.go`), `CheckAggregate`/`Slot` (`/internal/expr/expr.go`), `AggregateTerm`/`collectAggregates` (`/internal/engine/plan.go`), `aggregate` operator and `cloneValue` (`/internal/engine/operator.go`), `bindAggregate` and split `columnLengths`/`valueLengths` (`/internal/engine/results.go`), and `TestEngine_countMinMax` / `TestAggregate` / `TestCountMinMax`.
- All validation commands passed on the final commit (`go build ./...`, `go vet ./...`, `make lint`, full `go test -count=1 -timeout 30m` across all packages with `-short` on `.`, `./internal/store/s3store`, and `./internal/store/s3test` due to no bucket credentials, `internal/sqlite/crosscheck`, `-race -count=50` on all new tests, and a full 5-minute `FuzzCheck` run of 34,147,935 execs with 0 failures).

### Future work

- Second part of step 3 in [/docs/todo/aggregates.md](/docs/todo/aggregates.md): aggregate as a scalar subquery.
- Generated workload (`stmttest.Aggregates`) and simulation planted bugs for `count(x)`, `min(x)`, `max(x)`, aggregate expressions, and values beside aggregates.
- Open question 4 in [/docs/todo/aggregates.md](/docs/todo/aggregates.md) (before step 4): policy for order-dependent aggregates, now illustrated with the `-0.0` vs `+0.0` `min`/`max` example.

## Step 2: review fixes for PR #342 (findings R1–R6 and C1–C10), multi-indexed exact-bit search, and three-family self-review

**Author:** count-min-max-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-min-max-fixes/brief.md and carry it out.

**Interpretation:** Reproduce all ten review findings on PR #342 (Codex C1–C10 and the second reviewer's R1–R6) against vendored SQLite 3.54.1, fix or refuse each confirmed finding without introducing silent differences from SQLite, run a broad multi-indexed aggregate search against SQLite (with and without `pragma reverse_unordered_selects`) comparing exact types and IEEE 754 float64 bits, self-review the diff against `f233f18b` with a three-family competing panel (Gemini, Claude, OpenAI), apply the panel's valid findings, update documentation and this diary, and validate with build, vet, lint, full tests, `crosscheck`, `-race -count=50`, and a 5-minute `FuzzCheck`.

**Inferred intent:** Close every correctness gap, spec violation, test blind spot, and prediction mismatch surfaced in PR #342 review so `count(x)`, `min`, and `max` uphold "SQLite's answer or an error" across every plan, length boundary, alias/misuse interaction, and randomness stream.

### What I did

- **Reproduced all ten findings against vendored SQLite 3.54.1** before editing any production file (confirming R1's `+0.0` vs `-0.0` discrepancy on `select min(r*v) from z`, C1/R2/R3/C4's raw-token aggregate deduplication at 2,001/2,002 terms, C2's `1/1: misuse of aliased aggregate m` offset -1, R4/R6's plan-dependent offset/name for a second aggregate in `WHERE`, C3's 1-column ephemeral index record overflow at 998 bytes under limit 1,000 across `SELECT` lists, no-`FROM`, `WHERE`, `UPDATE`, `DO UPDATE`, and subqueries — and confirming C3 also existed on `main` — C5's `row value misused` offset after an aggregate, C6/C7's `stmttest` prediction gaps, C8/R5's uncounted `randomblob` tests, C9's loose zero assertions, and C10's roadmap evaluation-order inaccuracy).
- **Finding 1 (R1 — signed zero in `min`/`max`):** Confirmed stored `REAL` columns never return `-0.0` (`sqlite3.c` `OP_MakeRecord` uses serial type 8 for `0.0`, `/internal/core/cache.go` normalizes `-0.0` to `0.0`), and confirmed no other order-dependent tie exists for `count`, `min`, or `max` over s4ql's exact types. Updated `bindAggregateTerm` in `/internal/engine/results.go` and `aggregateRefusals` in `/internal/sql/stmt/stmttest/selectlist.go` to refuse per-row real expressions in `min`/`max` as `real expression in min or max`, keeping bare `REAL` columns and constant real expressions supported. Updated question 4 in `/docs/todo/aggregates.md` to note that this refusal may be narrowed when question 4 is decided.
- **Finding 2 (C1, R2, R3, C4 — > 1,000 aggregates):** Added a per-statement aggregate counter in `recognizer.aggregate` in `/internal/sql/stmt/recognize.go` refusing more than 1,000 aggregates as written with `more than 1000 aggregates` before any deduplication search, documented it in `/internal/sql/stmt/README.md`, and removed `tooManyAggregates()` (`more than 2000 aggregate terms`) from `/internal/engine/errors.go` and `/internal/engine/operator.go`. Verified deterministic value-merging (`count(x'0a')` + `count(x'0A')`) cannot change an answer or evaluation error order.
- **Finding 3 (C2 — aliased aggregate inside aggregate in `WHERE`):** Added `misuseAliasedAggregate` (`1/1: misuse of aliased aggregate %s`, offset -1) in `/internal/engine/errors.go`, recorded whether each first select-list alias holds an aggregate in `resultList.aliases` (`/internal/engine/results.go`), unified `resolver` in `/internal/engine/expression.go` to a single `lookup(stmt.Name, bool) error` callback, and checked aggregate aliases in `resultList.lookup` when `!allowAgg`. Also updated `MissingColumn` / `walkNames` in `/internal/sql/stmt/stmttest/rule.go` so aggregate aliases in `WHERE` inside an aggregate predict `NameMisuse` and non-aggregate aliases resolve as `NameOK`.
- **Finding 4 (R4 & R6 — second aggregate in `WHERE`):** Refused any second outermost aggregate in `WHERE` of an aggregate query in `/internal/sql/stmt/recognize.go` as `second aggregate in WHERE` (replacing the engine's `second aggregate with a different name in WHERE` check in `/internal/engine/operator.go`), removed `SecondAggregateRefusal` from `/internal/sql/stmt/stmttest/aggregates.go` and its callers (`/internal/engine/selectlist_test.go`, `/internal/engine/simulation_test.go`, `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`, `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`), pinned the updated `aggregates` digest (`"7efd3e104913e261"`) in `/internal/sql/stmt/stmttest/profile_internal_test.go`, recounted `/internal/engine/testdata/reached/*` and `/internal/sqlite/crosscheck/drivercheck/testdata/reached/*`, and simplified `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` to demand the exact misused aggregate name.
- **Finding 5 (C3 — `IN` record length near `SQLITE_LIMIT_LENGTH`):** Exported `expr.InRecordLength(n int, text bool) int` in `/internal/expr/expr.go` matching SQLite's 1-column record length `1 + varintLen(2*n + 12 + isText) + n`, checked it in `Bound.in` for `>= 3` elements, added `checkInRecordLength` (`&computedTooBig{err: tooBig()}`) in `/internal/engine/errors.go`, and added `build.inRecordLengths` + `condition.inRecordLimit` in `/internal/engine/operator.go` called from `build.compute`, `build.exists`, `build.value` (`/internal/engine/subquery.go`), and `build.doUpdate` (`/internal/engine/upsert.go` with `t = nil`). Updated `walk.quirkCode` / `walk.tooLong` in `/internal/sql/stmt/stmttest/arithmetic.go` to predict `ErrTooLong` for 3+-element `ExprIn`.
- **Finding 6 (C5 — `row value misused` offset after aggregate):** Stopped `leftmostOffset` in `/internal/engine/expression.go` at `stmt.ExprAggregate` so the offset points to the aggregate function's name.
- **Finding 7 (C6 & C7 — `stmttest` predictions):** Updated `SelectListRefusals`, `expressionClass`, `textRefusals`, `lengthRefusals`, and `operandSort` in `/internal/sql/stmt/stmttest/selectlist.go` and `/internal/sql/stmt/stmttest/arithmetic.go` to compute an aggregate's actual class/sort and walk its argument, fixed `quirkCode` to skip 1-argument `ExprAggregate`, and updated `MissingColumn` in `/internal/sql/stmt/stmttest/rule.go` to walk `s.Results`.
- **Finding 8 (C8 & R5 — counted `randomblob`):** Added `s4ql_counting_randomblob`, `Conn.AddCountingRandomblob`, and `Conn.TestRandomDrawn` in `/internal/sqlite/sqlite.go` (tested in `/internal/sqlite/sqlite_test.go`), and rewrote the `randomblob` aggregate tests in `/internal/engine/aggregate_test.go` to pin exact draw counts, draw order, and winning blobs against SQLite using the same counting source.
- **Finding 9 (C9 — signed-zero assertions):** Tightened the surviving zero test in `/internal/engine/aggregate_test.go` (bare `REAL` column and constant real expressions) to assert 1 row, `Value_Real_case`, and exact `math.Float64bits` against SQLite.
- **Finding 10 (C10 — evaluation order docs):** Updated `/docs/roadmap.md` and `/internal/engine/README.md` to clarify that per-row `WHERE` errors come in forward row order (while constant `WHERE` expressions, subqueries including select-list `EXISTS`, and plain select-list literals/parameters are evaluated before the scan).
- **Multi-indexed exact-bit search:** Added a 420-query matrix (`20` aggregate select lists × `21` `WHERE` clauses) over a 10-row, 5-index table in `/internal/engine/aggregate_test.go`, checking every column's exact type and `math.Float64bits` against both default SQLite and `pragma reverse_unordered_selects = on` (407 exact bit-for-bit matches × 2 = 814 comparisons, plus 13 pinned overflow/non-finite evaluation refusals verified to return a row in SQLite).

### Why

- Refusing per-row real expressions in `min`/`max` eliminates plan-dependent `-0.0` vs `+0.0` divergence while keeping stored `REAL` columns and constant real expressions working.
- Capping aggregates at 1,000 in the statement pass keeps SQLite's 2,001-term limit unreachable so s4ql never needs to imitate SQLite's raw-token deduplication.
- Checking SQLite's exact 1-column ephemeral index record length across `internal/expr` and every `WHERE` / `UPDATE` / `DO UPDATE` / subquery `IN` path closes the silent answer-vs-`too big` gap on both PR #342 and `main`.

### What worked

- Reproducing every finding directly against vendored SQLite 3.54.1 caught subtle boundary conditions upfront (e.g., 2-element `IN` only building an ephemeral index when driving an index scan on a bare column, and `misuse of aliased aggregate` returning offset -1 and overriding a subsequent `no such column`).
- Tightening `compareExact` in the 420-query multi-indexed search immediately surfaced both exact evaluation-refusal families (`i + j` `ErrOverflow` on row 6 and `r * v` `ErrNotFinite` on row 7), turning a loose check into an exact 407/13 partition.
- Running a three-family competing code-review panel caught real gaps in the first draft of the `IN` length fix (missing subquery calls, 2-element unindexed/`DO UPDATE` over-rejection, `allConst` bypassing BLOB PK and constant-propagated `IN` lists, and `stmttest` `quirkCode` panicking on 1-argument `ExprAggregate`).

### What didn't work

- Running `go test -count=1 ./internal/engine/` after adding `s.aliases` lookup in `/internal/engine/subquery.go:301` hit a nil-pointer panic when `outer != nil` and `s == nil`; fixed by guarding `if outer != nil && s != nil`.
- Splitting `resolver` into `found` and `check` caused a nil-pointer panic on `stmt.ExprExcluded` in `DO UPDATE` (`internal/engine/expression.go:73`) when `walkConditions` set only `check`; later eliminated completely by unifying `resolver` to a single `lookup` callback.
- Setting `q.refused = true` in `misusedAggregateWhere` without clearing `q.textEdges` failed `/internal/sql/stmt/stmttest/text_internal_test.go:285`; fixed by clearing `q.textEdges = nil`.
- Running `go test -count=1 ./internal/sql/stmt/stmttest/` after adding the `MissingColumn` alias test failed with `aggregates_internal_test.go:182: Expected "nope", but got "m" (type string)` on `select 1 as m, min(k) as m from t where min(m + nope) = 1` because non-aggregate aliases were not treated as resolved in `walkNames`; fixed by tracking all select-list aliases (`map[string]bool`, true for aggregate alias) in `MissingColumn`.
- Running `go test -asan -count=1 ./internal/sqlite/` on macOS exited with `-asan is not supported on darwin/arm64`; C memory safety was instead audited by all three competing review families (zero defects found) and remains covered by CI's Linux `asan` job.

### What I learned

- SQLite builds a 1-column ephemeral index for `IN` / `NOT IN` with `>= 3` elements unconditionally (and for 2-element `IN` on a bare column only when it drives an index search, including composite indexes whose leading columns are pinned by equality), and even for non-constant lists when driving a key lookup (`IN_INDEX_LOOP`) or when constant propagation fixes a column (`EP_FixedCol`).
- In SQLite's `resolveExprStep`, a select-list alias matches the *first* alias with the same folded name; if it holds an aggregate and appears where aggregates are disallowed, SQLite emits `misuse of aliased aggregate <originalName>` (offset -1) and stops resolving that subexpression.
- `stmttest.ExpressionText` turns every literal (`ExprValue`) into a `?` placeholder with a bound argument, so repeating an operand expression 4 times in SQL repeats its bound arguments 4 times for literals too.

### What was tricky

- Getting the exact interaction right between `inRecordLengths` and SQLite's `IN_INDEX_NOOP` vs `IN_INDEX_LOOP` / `EP_FixedCol` rules so unindexed 2-element `IN` and `DO UPDATE` 2-element `IN` still succeed while BLOB PK non-constant `IN`, constant-propagated 3-element `IN`, `EXISTS` subqueries, and scalar subqueries all fail with `18/18: string or blob too big` at the exact 1-column record threshold.
- Keeping `testdata/reached` recount clean after moving `second aggregate in WHERE` from engine to statement pass (confirming `TestSimulation.tsv` only changed in `default/aggregates`, `hammer/aggregates`, and parent sums).

### Self-review

Ran a three-family competing read-only review panel over `git diff f233f18b`:
- **Gemini Pro** (`builder` sub-agent, `Model: "pro"`)
- **Claude** (`claude-fable-5-2` via `claude` CLI)
- **OpenAI** (`gpt-6.3-astra`, xhigh via `codex` CLI)

All three confirmed zero C allocation/lifetime/casting defects in `s4ql_counting_randomblob` (`/internal/sqlite/sqlite.go`). Issues found and fixed:

1. **Serious (consensus: Claude #1, Codex #1):** `build.exists` and `build.value` (`/internal/engine/subquery.go:733,800`) called `b.constants` without `b.inRecordLengths`, letting subqueries with near-limit `IN` lists succeed where SQLite fails. **Fixed** by calling `b.inRecordLengths(ctx, in.filter, in.s.table, in.conditions)` in both and adding subquery tests.
2. **Serious / Minor (consensus: Gemini #1, Claude #2, Codex #2/#3/#4):** `inRecordLengths` over-rejected 2-element `IN` on unindexed columns and in `DO UPDATE`, while its `allConst` guard missed BLOB PK `IN` with `randomblob` and constant-propagated `IN` (`where s = 'b' and k || '' in (?, s, 'c')`). **Fixed** by checking index usability for 2-element `IN` (passing `nil` from `doUpdate`), dropping `allConst` (and `inConst` in `/internal/expr/expr.go`), adding per-row `inRecordLimit` checking in `condition.in`, and adding tests for all four cases.
3. **Minor (Codex #5):** `stmttest`'s `walk.quirkCode` omitted `stmt.ExprAggregate`, which could panic on `n.Operands[1]` for 1-argument aggregates. **Fixed** and tested.
4. **Minor (Codex #6):** `stmttest`'s `walk.quirkCode` / `walk.tooLong` assumed `ExprIn` never failed. **Fixed** to predict `ErrTooLong` for `>= 3`-element `ExprIn` using `expr.InRecordLength` and tested.
5. **Minor (Codex #7, Claude #9):** `MissingColumn` in `/internal/sql/stmt/stmttest/rule.go` did not track select-list aliases (predicting `NameMissing` instead of `NameMisuse` for `min(m)`), and `resultMissing` had a stale comment. **Fixed** both and tested.
6. **Minor (consensus: Gemini #4, Claude #3, Codex #8):** `compareExact` in the 420-query multi-indexed test accepted any `expr.ErrEvaluation` before stepping SQLite and counted skipped queries in `checked`. **Fixed** to step SQLite unconditionally, allow only the exact `i + j` (`ErrOverflow`) and `r * v` (`ErrNotFinite`) cases, and assert `compared == 407` and `evalRefused == 13`.
7. **Minor (Claude #4):** `resolver` in `/internal/engine/expression.go` had two competing callbacks (`found` and `check`). **Fixed** by unifying to a single `lookup` callback + `columnLookup` adapter.
8. **Minor (Codex #9):** `/docs/roadmap.md:59` and `/internal/engine/README.md:1037-1038` needed to specify *per-row* `WHERE` errors vs pre-scan constants/literals/parameters. **Fixed**.
9. **Consensus `[comments]` / `[constants]` / nitpicks (all 3 reviewers):** Removed `"matching the test randomness source in Go"` from `/internal/sqlite/sqlite.go:199-200`, inlined `1000` (removing single-use `maxAggregates`) and corrected SQLite deduplication rationale in `/internal/sql/stmt/recognize.go` & `/internal/sql/stmt/README.md`, removed `sqlite3InRhsIsConstant` comment from `/internal/expr/expr.go`, documented `AggregateTerm.Offset` in `/internal/engine/plan.go`, and added the missing `terms2002` case in `/internal/engine/aggregate_test.go`.

### What warrants review

- `git diff f233f18b`: especially `inRecordLengths` and `condition.in` (`/internal/engine/operator.go`, `/internal/engine/subquery.go`, `/internal/engine/upsert.go`), `expr.InRecordLength` (`/internal/expr/expr.go`), `s4ql_counting_randomblob` (`/internal/sqlite/sqlite.go`), unified `resolver` and `misuseAliasedAggregate` (`/internal/engine/expression.go`, `/internal/engine/results.go`), statement-pass `more than 1000 aggregates` and `second aggregate in WHERE` (`/internal/sql/stmt/recognize.go`), `stmttest` prediction updates, and the 420-query exact-bit test in `/internal/engine/aggregate_test.go`.
- All validation commands passed on the final tree (`go build ./...`, `go vet ./...`, `make lint`, `make check-browser`, full `go test -count=1 -timeout 30m` across all packages with `-short` only for `.`, `./internal/store/s3store`, and `./internal/store/s3test`, `internal/sqlite/crosscheck`, `-race -count=50` on all new and changed tests, and `FuzzCheck` for 5m0s / 20,984,383 execs with 0 failures).

### Future work

- Same as Step 1: second part of step 3 (aggregate as a scalar subquery), generated workload for `count(x)`/`min`/`max`, and deciding open question 4 in [/docs/todo/aggregates.md](/docs/todo/aggregates.md) (which may allow narrowing `real expression in min or max`).

## Step 3: one plan-independent rule for `IN` / `NOT IN` element record lengths

**Author:** count-min-max-in builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-min-max-in/brief.md and carry it out. (Follow-up decision from lead after probing SQLite: "Lead here. Good catch. 1: Option A, every in and not in list of one or more elements, with no threshold. 2: Failing under an outer limit 0 is fine; put the check in build.constants and update that test. Carry on with the rest of the brief, and overwrite the report when you are done.")

**Interpretation:** Replace `a556bee5`'s SQLite-planner-imitating `build.inRecordLengths` and `condition.inRecordLimit` with one plan-independent rule — every text or blob element of any `IN` or `NOT IN` list (one or more elements, no threshold) whose 1-column record (`expr.InRecordLength`) exceeds the length limit fails with SQLite's step-time `string or blob too big` — in as few places as possible (`expr.Bound.in`, `engine.build.constants`, and `engine.condition.in`), align `stmttest` predictors and tests, document the rule, prove the check with planted bare-length regressions, run a three-family competing code review, and validate everything.

**Inferred intent:** Eliminate planner imitation and extra index reads on the `IN` path while guaranteeing s4ql never answers where SQLite fails on an `IN` ephemeral-index record limit across 1-, 2-, and 3+-element lists.

### What I did

- **Probed vendored SQLite 3.54.1** across 1-, 2-, and 3-element `IN`/`NOT IN` lists, empty tables, false earlier conjuncts, `LIMIT 0`, `EXISTS`, scalar subqueries, `UPDATE`, `DELETE`, `DO UPDATE`, `NULL` tested sides, read-only transactions, and varint boundaries (limits 60, 100, and 1,000), and read `/internal/sqlite/c/sqlite3.c:115435-115567, 116340-116375, 165385, 185558`.
  - Discovered that SQLite's parser rewrites a 1-element `x IN (e)` to `x == +e` only when `sqlite3ExprIsConstant(pParse, e)` is true (literals, `?`, `||`, `lower`, `hex`, `strftime`). Non-constant 1-element lists (`randomblob` or an `EP_FixedCol` column) stay `TK_IN` with `nExpr == 1`, so SQLite uses `IN_INDEX_LOOP` and fails with `18/18: string or blob too big` on populated tables for `select k from bk where k in (randomblob(998))`, `select k from t where k in (hex(randomblob(499)))`, and `select k from t where s = 'b' and k in (s || ?)` (`?` = 997 bytes). Stopped with `STATUS: question`; the lead approved Option A (every `in`/`not in` list of one or more elements, no threshold) and checking constant `WHERE` elements in `build.constants` (including under outer `LIMIT 0`).
- **Removed planner imitation and dead fields:**
  - Deleted `build.inRecordLengths` (including its `b.r.indexes` lookup and `columnIndexed`) from `/internal/engine/operator.go` and its four call sites in `/internal/engine/subquery.go` (`build.compute`, `build.exists`, `build.value`) and `/internal/engine/upsert.go` (`build.doUpdate`).
  - Removed `inRecordLimit` from `condition` in `/internal/engine/operator.go`, replacing it with `limit int` on `filter` (set from `b.limit` at all five `&filter{...}` construction sites and passed to `condition.holds` / `condition.in`).
- **Unified the rule across evaluator and engine:**
  - `/internal/expr/expr.go`: removed `checkRecord := len(n.list) >= 3` from `Bound.in` so every text or blob element of any `IN` / `NOT IN` list is checked with `InRecordLength(len(v.text), v.kind == kindText) > b.limit`; updated `Bound.Eval` doc comment.
  - `/internal/engine/operator.go`: moved constant `WHERE` `IN` element record-length checking directly into `build.constants` (covering `SELECT`, `UPDATE`, `DELETE`, `DO UPDATE`, `EXISTS`, and scalar subqueries while skipping `readOnly` transactions), and checked per-row elements unconditionally in `condition.in(row, limit)`.
  - `/internal/engine/errors.go`: guarded `limit <= 0` in `checkInRecordLength` (for unit tests constructing zero-limit filters/builds) and broadened `computedTooBig` / `built` doc comments.
- **Aligned `stmttest` predictors (`/internal/sql/stmt/stmttest/arithmetic.go`):**
  - Replaced `computed(e)` with recursive `walk.operators` that handles `stmt.ExprIn` element-by-element (checking `inElementTooLong` immediately after each element's operators, matching `expr.Bound.Eval`), removed `stmt.ExprIn` from `walk.tooLong` and `walk.quirkCode`, added constant `IN` record-length steps to `walk.computedOnce` (inline for `parts == false`, after parts for `DO UPDATE` `parts == true`), added per-row `IN` record-length steps to `walk.where`, reduced `inElementTooLong` from 4 bindings per element to 2 (`length(cast((e) as blob)) > case typeof((e)) when 'text' then maxText when 'blob' then maxBlob end`), and updated all doc comments.
- **Tests and documentation:**
  - Expanded `/internal/expr/expr_test.go` (`TestCheckAggregate`, including limit 60 varint boundary and 1/2/3-element `IN`/`NOT IN`), `/internal/engine/aggregate_test.go` (`TestEngine_countMinMax`, pinning all matching SQLite cases, all stricter plan-independent error cases, `len(got.before) == 0` for every failure, 1-element `randomblob`/`s || ?` cases, `UPDATE`/`DELETE` on empty tables, `DO UPDATE`, `NULL` tested side, type refusal precedence, and read-only precedence), `/internal/engine/operator_internal_test.go`, `/internal/sql/stmt/stmttest/aggregates_internal_test.go`, and `/internal/sql/stmt/stmttest/arithmetic_test.go`.
  - Documented the rule in `/docs/todo/in-list.md`, `/internal/engine/README.md`, `/internal/expr/README.md`, and `/docs/todo/aggregates.md`.
- **Planted fault proof (bare value length `len(...) > limit` instead of `expr.InRecordLength`):**
  - Site 1 (`/internal/expr/expr.go` `Bound.in`): failed `TestCheckAggregate/should_fail_with_ErrTooLong...` (`limit=30 text exceeds 1-element IN: got <nil>`) and `TestEngine_countMinMax` (`select min(s) in (?, 'b', 'c') as ok from t`: expected `18/18: string or blob too big`, got `columns "ok ", rows ["1"]`).
  - Site 2 (`/internal/engine/errors.go` `checkInRecordLength`): failed `TestEngine_countMinMax` (`select exists (select k from e where k in (?, 'b', 'c'))`: expected `18/18: string or blob too big`, got `columns "...", rows ["0"]`).
  - Site 3 (`/internal/engine/operator.go` `condition.in`): failed `TestEngine_countMinMax` (`select k from bk where k in (randomblob(998))`: expected `18/18: string or blob too big`, got `columns "k BLOB", rows []`).
  - All three planted regressions were cleanly reverted.

### Why

- Imitating SQLite's planner to distinguish 2-element indexed vs unindexed `IN` lists added ~70 lines and index catalog reads to `build` for a 2–6 byte window near 1 GB, and still missed 1-element non-constant `IN` lists (`randomblob(998)` and `EP_FixedCol`). Checking every `IN`/`NOT IN` element unconditionally in `expr.Bound.in`, `build.constants`, and `condition.in` is simpler, removes all planner imitation, and preserves "SQLite's answer or an error".

### What worked

- Probing vendored SQLite 3.54.1 upfront caught the 1-element non-constant `IN` case (`k in (randomblob(998))`, `k in (hex(randomblob(499)))`, `s = 'b' and k in (s || ?)`) before any code was written.
- Moving constant `WHERE` `IN` record checks into `build.constants` automatically covered `SELECT`, `UPDATE`, `DELETE`, `DO UPDATE`, `EXISTS`, scalar subqueries, empty tables, false earlier conjuncts, `NULL` tested sides, and `readOnly` skipping with zero extra call sites.
- Running a three-family competing code review caught a genuine select-list interleaving bug in `stmttest` (`walk.operators`) with 3-of-3 consensus.

### What didn't work

- First red-phase run of `TestEngine_countMinMax` failed on `select exists (select k from t where k in (?, 'b', 'c') limit 0)` with `not supported` because s4ql requires `ORDER BY` before `LIMIT`; updated the two subquery `LIMIT 0` test queries to include `order by k`.
- After applying code-review fixes to `stmttest`, running `go test -race -count=50 -run '^(TestAggregates|TestFirstFailure|TestConstantFailure|TestExpressionFailure|TestUpsertPartsFailure)$' ./internal/sql/stmt/stmttest/` failed on two newly written test expectations: `aggregates_internal_test.go:303` expected `2` bound args for `select 'b' in (?, 'b')` instead of `4` (`ExpressionText` parameterizes `'b'` too), and `arithmetic_test.go:971` wrote `randomblob(0)`, which `stmt.Check` refuses as `length of randomblob below 1` instead of `randomblob(2 - 2)`. Fixed both expectations and re-ran; all passed.

### What I learned

- SQLite's parser rewrites 1-element `x IN (e)` to `x == +e` only when `sqlite3ExprIsConstant(pParse, e)` holds (`sqlite3.c:185558`). `strftime` is treated as constant (`SQLITE_FUNC_SLOCHNG`), while `randomblob` and columns are not, so 1-element `k in (randomblob(998))` or `s = 'b' and k in (s || ?)` still builds an ephemeral index via `IN_INDEX_LOOP`.
- `ExpressionText` in `stmttest` turns literals into bound parameters too, and `length(cast((e) as blob)) > case typeof((e)) when 'text' then maxText when 'blob' then maxBlob end` halves the bindings per element from 4 to 2.

### What was tricky

- Keeping `stmttest`'s `walk.operators` aligned with `expr.Bound.in`'s per-element interleaving: `computed(e)` evaluates all operands before the parent node, which predicted a later element's `ErrRandomLength` ahead of an earlier element's `ErrTooLong` in `x'01' in (?, randomblob(2 - 2))`. Replacing `computed(e)` with direct recursion in `walk.operators` fixed the ordering cleanly and removed dead code.

### Self-review

Ran a three-family competing read-only review panel over `git diff a556bee5`:
- **Gemini Pro** (`builder` sub-agent, `Model: "pro"`)
- **Claude** (`claude-fable-5-2` via `claude` CLI)
- **OpenAI** (`gpt-6.3-astra`, xhigh via `codex` CLI)

All three confirmed zero remaining `inRecordLengths` / `inRecordLimit` references and zero `[constants]` violations. Issues found and fixed:

1. **Consensus (3 of 3 — Gemini #1, Claude #1, Codex #2):** `walk.operators` / `walk.tooLong` in `/internal/sql/stmt/stmttest/arithmetic.go` checked `ExprIn` record lengths only after all operands' operators, disagreeing with `expr.Bound.in` on `x'01' in (?, randomblob(2 - 2))`. **Fixed** by handling `stmt.ExprIn` element-by-element in recursive `walk.operators`, removing `computed` and `case stmt.ExprIn` from `walk.tooLong`, and adding regression tests in `/internal/sql/stmt/stmttest/arithmetic_test.go`.
2. **Consensus (3 of 3 — Gemini #2, Claude #4, Codex #8):** Stale doc comments in `/internal/sql/stmt/stmttest/arithmetic.go` (`ConstantFailure`, `UpsertPartsFailure`, `walk.tooLong`, `walk.where`, `walk.quirkCode`), `/internal/expr/expr.go` (`Bound.Eval`), `/internal/engine/errors.go` (`computedTooBig`/`built`), `/internal/expr/README.md:80`, and `/docs/todo/in-list.md:20`. **Fixed** all of them.
3. **Consensus + `[comments]` targeted check (2 of 3 — Gemini #3, Codex #7):** `/internal/engine/README.md:980` named unexported `expr.Bound.in`. **Fixed** to `expr.Bound.Eval`.
4. **Consensus (2 of 3 — Claude #2, Codex #1):** Per-row `IN` elements (`randomblob`, `EP_FixedCol` columns) on no-row paths (empty table or false earlier conjunct) follow s4ql's per-row evaluation order rather than SQLite's hoisted `IN_INDEX_LOOP`, so docs should not over-claim "regardless of SQLite's plan" there. **Fixed** doc wording in `/docs/todo/in-list.md` and `/internal/engine/README.md`.
5. **Single-reviewer verified improvements:** Reduced `inElementTooLong` from 4 bindings per element to 2 (Codex #5) and added `len(got.before) == 0` assertions on every failing `IN` query in `/internal/engine/aggregate_test.go` (Codex #6).
6. **Deferred to future generated-workload work (consensus Claude #3 / Codex #4, plus Codex #3):** Differential judge excuses (`textDifference` in `/internal/engine/expression_test.go`, `selectlist_test.go:987-1004` aggregate result prediction) are latent until generated workloads emit `IN` or aggregate expressions; recorded below.

### What warrants review

- `git diff a556bee5`: `/internal/expr/expr.go`, `/internal/engine/operator.go`, `/internal/engine/errors.go`, `/internal/engine/subquery.go`, `/internal/engine/upsert.go`, `/internal/sql/stmt/stmttest/arithmetic.go`, their tests, and the doc updates in `/docs/todo/in-list.md`, `/internal/engine/README.md`, `/internal/expr/README.md`, and `/docs/todo/aggregates.md`.
- All required build, vet, lint, browser, full `expr`/`sql`/`engine` tests, root `-short`, `internal/sqlite/crosscheck`, and `-race -count=50` runs passed.

### Future work

- Same as Steps 1–2, plus when generated workloads add `IN` lists or aggregate expressions: update `textDifference` / `differential_test.go` to account for the stricter `IN` record-length error on plain parameter `IN` lists, and wire `RowWalk.Values` into the `HasAggregate` branch of `/internal/engine/selectlist_test.go:987-1004`.
