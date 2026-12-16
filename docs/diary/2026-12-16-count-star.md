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

## Step 2: review fixes for PR #339

**Author:** count-star-fixes builder

### Prompt Context

**Verbatim prompt:** "Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-count-star-fixes/brief.md and carry it out." (Brief summary: verify and fix all ten numbered review findings for `count(*)` on branch `count-star` at `6d51a3de`: (1) refuse multiple differently-named aggregates in the `WHERE` of an aggregate `SELECT` as not supported rather than matching text order while keeping SQLite's exact message when all aggregate names match byte for byte, with exact precedence verified against SQLite; (2) fix the `ExprAggregate` panic in `stmttest.expressionClass`; (3) update the differential, simulation, and drivercheck comparison helpers to judge deliberate prepare-time refusals before SQLite's `misuse of aggregate:` without hiding regressions; (4)-(5) fix `checkMisusedAggregate` to include `ExprExcluded`, pad implicit-column inserts, and strictly assert the predicted error; (6) give other aggregate forms before `IS NULL`/`IS NOT NULL` the same refusal as beside any other operator; (7) test on an unforced instance that aggregate queries draw no direction; (8)-(10) fix `Condition` invariant comments, zero-argument `min()`/`max()` handling, and `aggregate_test.go` comments/fixtures.)

**Interpretation:** Address every verified finding from the review of PR #339 with red/green TDD or planted-fault proofs, self-review with competing reviewers, and validate with full test suites, `-race -count=50`, and a full 3-minute `FuzzCheck` run.

**Inferred intent:** Make step 1 (`count(*)`) airtight against SQLite's exact error guarantees and prepare the comparison helpers (`stmttest`, `engine`, `drivercheck`) so step 2 can safely add `count(*)` to the generated workloads.

### What I did

- **Probed vendored SQLite 3.54.1** to confirm every finding and settle precedence before editing code: confirmed `select count(*) from t where a = count(*) and k = COUNT(*)` gives `1/1: misuse of aggregate: count()` (differing from s4ql's `COUNT()`), `"count"(*)` and `count(*)` both give `misuse of aggregate: count()`, `no such table`, `no such column`, `row value misused`, and result-column alias length limits precede `misuse of aggregate:`, while bound-argument/literal length limits come after it; confirmed `min()`/`max()`/`min(*)` give `wrong number of arguments to function min()` (not aggregate misuse); and confirmed `checkMisusedAggregate`'s `EXCLUDED.b`, implicit-column padding, and non-aggregate `SELECT` `WHERE` ordering (`count(*) = 1 and a = (select * from u)` vs `a = (select * from u) and count(*) = 1`).
- **Finding 1 (`/internal/engine/operator.go`, `/internal/engine/aggregate_test.go`, `/internal/engine/README.md`, `/docs/todo/aggregates.md`):** Replaced `lastAggregateInFilter` with `aggregateInFilter`, which returns SQLite's `misuse of aggregate: <Name>()` when every aggregate in `WHERE` has the same `Name.Value` byte for byte (including `"count"(*)` paired with `count(*)`), and refuses as `s4ql: not supported: second aggregate with a different name in WHERE (at offset N)` at the first differing aggregate in text order (`ValueFirst`-aware), following the precedent in `/internal/engine/subquery.go`. Replaced the old text-order difference in `/docs/todo/aggregates.md` and `/internal/engine/README.md`.
- **Findings 2 and 3 (`/internal/sql/stmt/stmttest/arithmetic.go`, `/internal/sql/stmt/stmttest/selectlist.go`, `/internal/engine/selectlist_test.go`, `/internal/engine/simulation_test.go`, `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`, `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`):**
  - Added `case stmt.ExprAggregate: return "integer", nil` in `expressionClass` (`/internal/sql/stmt/stmttest/arithmetic.go`) so `ArithmeticRefusals` does not panic on `ExprAggregate` operands, with regression test `TestArithmeticRefusals_aggregate` in `/internal/sql/stmt/stmttest/arithmetic_test.go`.
  - Added `stmttest.SecondAggregateRefusal` in `/internal/sql/stmt/stmttest/selectlist.go` (tested in `/internal/sql/stmt/stmttest/selectlist_internal_test.go`).
  - Added `prepareRefusals` in `/internal/engine/selectlist_test.go`, used it in `pair.checkListed` and in `run.listed` (`/internal/engine/simulation_test.go`, before `if !refusedOrFailed`), and updated `pair.listedPrepare` (and its callers in `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go` and `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`) to return `(string, []string)` and call `stmttest.ArithmeticRefusals` directly so prepare failures do not hide scalar correlated subqueries.
- **Findings 4 and 5 (`/internal/sql/stmt/stmt_test.go`, `/internal/sql/stmt/check_test.go`):** Updated `expressionColumns` to collect `stmt.ExprExcluded` alongside `stmt.ExprColumn`, added implicit-column `Insert` padding (matching `checkUpsert`) and `q.HasTable()` guard in `checkMisusedAggregate`, and replaced the permissive code-1 check with exact prediction of earlier structural errors (`%d values for %d columns`, `table %s has %d columns but %d values were supplied`, `ON CONFLICT clause does not match...`, `too many columns in result set` with `*` expansion, and `row value misused` respecting non-aggregate `WHERE` short-circuiting) and strict verification of `misuse of aggregate function <name>()` / `misuse of aggregate: <name>()` otherwise.
- **Finding 6 (`/internal/sql/stmt/recognize.go`, `/internal/sql/stmt/check_test.go`):** Replaced `isCountStar` in `isCondition` with an `isAggregateName` check so all unquoted/double-quoted aggregate calls before `IS NULL` / `IS NOT NULL` route through the same aggregate refusal and `countStar` paths as beside any other operator, deleting `isCountStar`.
- **Finding 7 (`/internal/engine/aggregate_test.go`):** Switched the telemetry and access subtest to an unforced `engine.Options` instance (confirming a plain `select k from t` draws `"forward"` or `"backward"` while `select count(*)` draws none outside and inside a read-only transaction), and kept forced-`Backward` forward-scan checks separately. Proved it catches `c.e.reading(true)` planted in `/internal/engine/engine.go` and `/internal/engine/tx.go`.
- **Findings 8, 9, and 10 (`/internal/sql/stmt/stmt.go`, `/internal/sql/stmt/recognize.go`, `/internal/sql/stmt/README.md`, `/internal/sql/stmt/check_test.go`, `/internal/engine/aggregate_test.go`, `/docs/todo/aggregates.md`):** Updated `Condition`, `condition`, `inCondition`, and `isCondition` doc comments; narrowed `isAggregateName` for `min`/`max` from `args <= 1` to `args == 1` (with matching docs and tests); added an `UPDATE` step to the write-transaction subtest in `/internal/engine/aggregate_test.go`; and fixed the evaluation-error comments and fixture.

### Why

- Refusing differently-named aggregates in `WHERE` of an aggregate `SELECT` enforces `/docs/spec.md`'s exact error-message guarantee without imitating SQLite's planner, while preserving SQLite's exact error whenever all aggregates share the same `Name.Value`.
- Fixing `expressionClass` and the prepare-error refusal rules in all three comparison harnesses ensures step 2 can generate `count(*)` queries (including aliases, correlated subqueries, and length limits) without panics or false rejections, while still failing if a refusal regresses.

### What worked

- Every finding was reproduced red before fixing or verified by planting the fault: `TestArithmeticRefusals_aggregate` and `pair.checkListed` panicked in `expressionClass`; `TestCheck` failed on `EXCLUDED.b`, `IS NULL` after other aggregate forms, and `min()`/`max()`; planting the omitted padding in `checkMisusedAggregate` failed `TestCheck` on `insert into t values(1,2,3) on conflict(k) do update set a=count(*)`; and planting `c.e.reading(true)` in `engine.go` and `tx.go` failed `TestEngine_countStar` immediately.
- All full test suites (`./internal/sql/...`, `./internal/engine/...`, `go test -short .`, `internal/sqlite/crosscheck`), `make lint`, and `-race -count=50` runs passed cleanly.

### What didn't work

- Initial `isCondition` check placed `quotingName(fn.Name)` inside `isAggregateName(asciiLower(dequote(fn.Name)), ...)` where `dequote` does not strip backticks, making the branch dead; `TestCheck` on `` `count`(*) is null `` caught it (`Expected "s4ql: not supported: name in backticks (at offset 22)", but got "s4ql: not supported: function call (at offset 22)"`), and checking `quotingName(fn.Name) == ""` first removed the dead branch and kept non-double-quoted function calls consistent with `lower(a) is null`.
- Initial `TestEngine_countStar` simulation helper used engine key `"0/0"` instead of `"/0"` (empty `attempt.node` string), failing with `the statement 0, "select count(*) as n from e where n > 0", ran on no engine of the run`.
- `go test -count=1 -fuzz='^FuzzCheck$' -fuzztime=3m ./internal/sql/stmt/` hit three pre-existing non-aggregate issues before completing 3 full minutes:
  1. Known `CREATE INDEX` unclosed block comment after 8.2M execs (74.5s): `"CREATE INDEX A/**/oN\"0\"(A)/*;": sqlite: malformed database schema (A) - near "/": syntax error (code 11)`.
  2. Pre-existing `randomblob` huge literal OOM/hang on 12 workers after 9.6M execs (104.5s): `fuzzing process hung or terminated unexpectedly: exit status 2` on `UPDATE t1 SET x = randomblob(220416100)`.
  3. Pre-existing `CREATE TABLE ... DEFAULT (0  )` trailing spaces mismatch after 9.8M execs (152.6s): `Expected "[[integer:0 text:A text:INT integer:1 text:0   integer:1 integer:0]]", but got "[[integer:0 text:A text:INT integer:1 text:0 integer:1 integer:0]]"` on `CreAte tABle A(A int primArY keY defAult(0  ))striCt,without rowid`.
  With those three pre-existing shapes skipped locally (reverted before commit), `go test -count=1 -fuzz='^FuzzCheck$' -fuzztime=3m -parallel=4 ./internal/sql/stmt/` ran 10,711,656 execs for a full 3 minutes with zero failures.

### What I learned

- In `drivercheck`, `pair.arithmeticRefusals` returns `nil` whenever `o.PrepareContext` fails, so `listedPrepare` must call `stmttest.ArithmeticRefusals` directly to catch scalar correlated subqueries that preempt SQLite's `misuse of aggregate:` error.
- In a non-aggregate `SELECT`, SQLite's `resolveExprStep` aborts on `count(*) = 1` before walking later conditions or `ORDER BY`, whereas `count(*) is null` leaves the error pending so a later wide scalar subquery still hits `row value misused` first.

### What was tricky

- Keeping `prepareRefusals` / `listedPrepare` strict enough not to hide differences: `SecondAggregateRefusal` must apply only when SQLite reports `misuse of aggregate: ...` and no `alias in WHERE` / `correlated subquery` refusal came first, and never when SQLite reports `string or blob too big` (where result-column alias length beats `aggregateInFilter`).

### Self-review

Dispatched two independent read-only competing reviewers (`Code Reviewer A` and `Code Reviewer B`, `Model: "pro"`, using `lead` since `research` is unavailable in this harness) over `git diff 6d51a3de`:

- **Consensus (both reviewers):**
  1. `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`: the negative regression test passed `runs = nil` and `failed: "Query"` to `p.checkListed`, hitting `len(got.runs()) != len(runs)` at line 80 before reaching `listedRun` / `listedPrepare`. **Fixed** by passing `[][]any{nil}` and `failed: "query"`, asserting `"the rules refuse it with one of"`, and covering both `alias in WHERE` and `second aggregate with a different name in WHERE`.
- **Single-reviewer findings verified and fixed:**
  2. Reviewer A: `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` predicted `row value misused` and `too many terms in ORDER BY clause` unconditionally for all `*stmt.Select`, even when an earlier non-`IS NULL` `count(*)` in a non-aggregate `SELECT`'s `WHERE` causes SQLite to abort with `misuse of aggregate function count()` first (verified against vendored SQLite 3.54.1). **Fixed** by walking `s.Where` in order, breaking on non-`IS NULL` aggregates in `!aggSelect`, dropping the unreachable `ORDER BY` branch, and adding both orderings to `/internal/sql/stmt/check_test.go`.
  3. Reviewer B: `checkMisusedAggregate` checked `len(s.Results) > 2000` without expanding `r.Star` by `colCount[table.Fold()]`. **Fixed** by summing `colCount[table.Fold()]` for each `r.Star`.
  4. Reviewer A: the second evaluation-error check in `/internal/engine/aggregate_test.go` had `insert into t values (3, 1, 9223372036854775807)` with `where 10 / a = 1 and b + 1 > 0`, so `10 / 1 = 1` short-circuited on row `k=3` before `b + 1` could overflow even in backward order. **Fixed** to `(3, 10, 9223372036854775807)`.
  5. Reviewer B (nitpick): updated stale doc comments on `run.listed`, `namedRefusals`, and `listedRun` to mention overrides before `misuse of aggregate: ...`.
- **Targeted checks (`[comments]`, `[constants]`):** Both reviewers found no context leakage and no new single-use package-level constants or variables.

### What warrants review

- `git diff 6d51a3de`: especially `aggregateInFilter` (`/internal/engine/operator.go`), `prepareRefusals` / `listedPrepare` across `engine`, `simulation_test.go`, and `drivercheck`, `checkMisusedAggregate` (`/internal/sql/stmt/stmt_test.go`), and `isCondition` / `isAggregateName` (`/internal/sql/stmt/recognize.go`).

### Future work

- Step 2 of `docs/todo/aggregates.md`: add `count(*)` to the generated workload of `stmttest`, planted bugs in simulations, and mutation testing.
- Pre-existing issues found by `FuzzCheck` (unrelated to `count(*)`): unclosed block comment in `CREATE INDEX` (`"CREATE INDEX A/**/oN\"0\"(A)/*;"`), `UPDATE t1 SET x = randomblob(220416100)` worker hang/OOM in `checkExpressions`, and `CreAte tABle A(A int primArY keY defAult(0  ))striCt,without rowid` trailing spaces in `pragma table_xinfo` vs canonical text.
