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
