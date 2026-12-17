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
