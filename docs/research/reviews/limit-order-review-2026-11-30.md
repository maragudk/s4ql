# Independent review of branch `limit-order` at 3ad35934 (2026-11-30)

The rule itself (`totalOrder`, `internal/engine/total.go`): no fault found. `OrderRule` in `stmttest` is written independently of it.

## Findings, most serious first

1. **The driver check only checks the rule when s4ql refuses.** `pair.orderRefusal` is reached only through `checkRefused`/`typeRefusal`, after s4ql has refused (`internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`, about lines 2720 and 3427). If s4ql accepts a statement that `OrderRule` says must be refused, the driver check sees nothing unless the rows differ. With the fault "the check is skipped for subqueries" planted in `totalOrder`, `go test ./drivercheck/` passes. Fix: when s4ql and SQLite both succeed on a statement that SQLite prepares, require `p.orderRefusal(s, o) == ""`. The engine side checks both directions (`checkType`, `internal/engine/differential_test.go` about 3665).
2. **Coverage lost that ties do not explain.** Counts at CI size, main against the branch: `TestSimulation` "deletes with subqueries that changed rows of their own" 12 to 0; `TestSimulation` "selects with subqueries that gave rows in a read-only transaction after a write was committed" 10 to 0; `TestDifferential` "subquery on the left of != in a select" 3 to 0. All three floors were removed from the `.kinds` files. None is about ties; the cause is the draws that `Sequence.keyed` moves, or the extra refusals of selects with subqueries. Regain them (lower odds, a profile tweak) instead of dropping them.
3. **No hand-written test pins "refused before any value is computed".** With the refusal moved after `b.compute` (and after the SET constants of an update), only the generated `TestDifferential` and `TestConn_differential` fail. Suggested cases: `select k from t where k = 1 + ? limit 1` with `math.MaxInt64` must give the LIMIT refusal, not `integer overflow`; the same with a subquery; an update with `set n = ? + 1` whose `where` holds a subquery with an unordered `limit`. The case at `internal/engine/expression_test.go:1590` got an `order by k` added, which removed exactly this pin.
4. **The driver check has no floor for "excused: a LIMIT whose ORDER BY can tie".** Reached 48 times at CI size (`TestGenerated.tsv`: mixed 4, order 15, subquery 24, arithmetic 4, textfunctions 1), no floor in `TestGenerated.kinds`.
5. **Tie excuses that can no longer be reached were kept** (by the brief; the next task removes them): `ordered.compare` (`internal/engine/orderby_test.go:148ff`) still accepts any part of a tied group under a LIMIT, and `reachOrder` still counts "LIMIT that cuts a group of rows that tie"; the `limited` skip in `pair.due`; `excusedTextLimit`, `excusedTextLimitFirst`; the `reopened` LIMIT case in the driver check.
6. **Error order in arithmetic statements is loose** (older than this branch): `ArithmeticRefusals` adds `OrderRule` to a set accepted as "one of", so neither the engine's `TestPair_arithmetic` path nor the driver check notices whether the order refusal comes before or after the arithmetic refusals.

## Planted faults and what caught them

- Any ORDER BY accepted; everything accepted; key must be the last term: caught by engine, root, and driver check.
- No check for subqueries: engine and root catch it; the driver check does not (finding 1).
- Refusal after computing: only `TestDifferential` and `TestConn_differential` (finding 3).
- Subquery checked against the outer table's key: engine and driver check catch it; root does not.
- `k + 0` counted as the key: cannot be planted, the statement pass refuses expressions in ORDER BY.

## Notes

- The direction draw is still needed in the engine: selects without ORDER BY, and tied rows of subqueries without LIMIT. No dead code in the engine.
- Composite keys are refused by `create table`, so only `TestTotalOrder` covers them.
- Not looked at: nightly sizes, the simulator, the generators' digests, `keyTurned` in depth, README and roadmap wording, whether the "sorted" share rising in `TestPair_orderBy` matters.
