# Audit of 2026-11-30: where order decides an outcome, against the spec entry "SQLite's plan is not part of the oracle"

Read-only audit by a sub-agent at `main` b13bf880. Line numbers are of that commit. Not verified by the lead beyond reading.

Overall: `docs/roadmap.md` states only the rule for scan direction (line 91, 502, 627). No order rule that decides an error or the rows taken is in the roadmap; they live in `internal/engine/README.md` and `docs/todo/`.

## Cases, widest excuse first

1. **Which row and which operator give an evaluation error (arithmetic, upserts).**
   - Rule: engine README:737 ("for each row that it found, in the order of the key ... computes the values of SET in the order of the text"), :766; arithmetic.md:138 (SET before WHERE, order of the text, left then right).
   - Deterministic for writes (forward, README:574). For selects it depends on access and, under LIMIT, on the drawn direction.
   - Excuse: `stmttest.JustifyWithin` / `Justify` (internal/sql/stmt/stmttest/arithmetic.go:572-602): accepts an error at any operator that shows the quirk for any row the earlier conditions hold for; never asks whether the row is first in s4ql's visiting order or whether an earlier operator fails first. Used by: engine pair (expression_test.go:474), simulation (simulation_test.go:2703, no guard), driver check (drivercheck_test.go:3053), ExecAll (several_test.go:809), upserts (upsert_test.go:53, `upsertQuirk`).
   - Exact check: walk rows in s4ql's order (model's access, forward for writes, seeded direction for reads), walk operators in s4ql's order, ask SQLite for each operator alone, require exactly the first failure. No known fault. Gaps recorded in generated-workload.md:35, :38.
2. **Which rows a `select ... limit` without `order by` takes, and whether it reaches a failing row.**
   - Rule: only README:736. Depends on per-query direction.
   - Excuses: `ordered.compare` (orderby_test.go:138-148) accepts any subset of the unlimited rows; `pair.due` (expression_test.go:536-545, 564) skips due errors of a select that hit its LIMIT; `excusedTextLimit`, `excusedTextLimitFirst` (expression_test.go:1903-1910; `limitedAfter`/`limitedBefore` at 2153/2169); driver's `reopened` (drivercheck_test.go:1868).
   - Exact check: direction is known from the seed and recorded in the engine's event (ci.md:7), so ask SQLite for `order by <access key> <dir> limit n`. generated-workload.md:37 proposes this.
3. **Which row a scalar subquery without a deciding `order by` takes, and the errors of rows it reads first.**
   - Rule: roadmap:699 only. Depends on direction.
   - Excuses: `subqueryCandidates` (subquery_test.go:601-699) accepts the value of any matching row; `pair.bothWays` with `subqueryErrorOfOne` (differential_test.go:2365-2380) and text twin (2347-2363); `pair.due` skips subqueries; driver avoids with `q.Decide()` (drivercheck_test.go:5279), `excusedEvaluation` unpinned (5420-5427); ExecAll accepts another row's error from the other instance's seed (several-statements.md:74, :81).
   - **Known fault let through (ci.md:7):** a fault that drops a subquery's error in one direction, where the write changes nothing, is not seen (2 of 400 sequences catch it, only where a row changes).
4. **When a constant text is computed, and which rows a text condition is evaluated on (`string or blob too big`).**
   - Today's rule copies SQLite's code generation (text-functions.md:79-84, `sqlite3ExprCodeRunJustOnce`, `OP_Once`; README:864) with listed exceptions (text-functions.md:90-104, 140).
   - Eleven excuses in `pair.textDifference` (expression_test.go:1963): Serving, InPlace, LimitZero, Subquery, Order excuse s4ql failing; Null, Propagated, Hoisted, Access excuse s4ql giving no row (text-functions.md:116-130).
   - Needs a rule of s4ql's own first ("compute every constant text before any row" is a candidate; it is in no `docs/todo` file, only in exports). `mayServe` still exists in operator.go.
5. **Constants of arithmetic (computed once, before the access).** Rule in arithmetic.md:73; deterministic; close to exact (`pair.due`), but `Justify` accepts a constant of a subquery with `limit 0` (generated-workload.md:44).
6. **Order in which an update changes its rows (NOT NULL, too big, UNIQUE).** Rule in README:415, update-order.md steps 2-3; deterministic; already exact: `pair.checkUpdateOrder` (differential_test.go:3920), `excusedPlannerOrder` (897-904, 1312) judges row by row in SQLite in s4ql's order. Gap is reach: the workload reaches the case 0 times.
7. **Upserts.** One row per insert; order within the row (WHERE, then SET in text order; upserts.md:44) judged by `upsertQuirk` with the looseness of case 1.

## Stale sentences

- roadmap.md:699 ("whichever row comes first, as SQLite documents"); :502 ("Any order of such rows is one SQLite could give too"); :327, :406 ("Rows come in the order that SQLite gives them").
- update-order.md:3 ("in SQLite's order"), and its section "Open: where SQLite's planner decides ..." is answered by the spec: the rules' order stays, `excusedPlannerOrder` is the rule.
- internal/engine/README.md:415, :574, :738.
- text-functions.md:79, :96.

## Suggested order of work

1. Write the order rules into the roadmap (none is there).
2. Cases 2 and 3 together: one model (access plus direction gives the visiting order; SQLite gives the first failing row) closes `subqueryCandidates`, the LIMIT skip in `pair.due`, `ordered.compare` for LIMIT, and the `bothWays` excuse.
3. Case 1 for writes: forward, so first row and first operator can be required exactly.

## Decisions of the same day that change this

- A `limit` without `order by` is refused (agreed, `docs/todo/operators.md`): case 2 mostly goes away.
- Open with Markus: must the order under a `limit` be total; then the scalar subquery that can find several rows.

## Not looked at

`internal/simulator`, `site/`, worktrees; `slice-NN.md` in depth; READMEs of `stmttest` and `core`; the simulation's checks of text; the driver check's text excuses in detail.
