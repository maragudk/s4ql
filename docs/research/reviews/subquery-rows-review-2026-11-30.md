# Independent review of branch `subquery-rows` at 9f904327 (2026-11-30)

No fault found in the engine's rule through `database/sql` (two rows give the error, one its value, over table and index; `limit 1`, `2`, `?`; prepared statement with alternating arguments; inside a transaction; read-only transaction; updates and deletes see the state before the statement; an error of a row before the second comes first; `errors.Is` matches both kinds; no draw in production).

## Findings to fix before the merge

1. **Nothing pins the order of two subqueries that both fail, in the checks or in the roadmap.** `build.compute` (`internal/engine/subquery.go`, the loop from about line 450) fails at the first in text order. `docs/roadmap.md` (about line 703) covers only the rows inside one subquery. The spec requires such an order rule in the roadmap. A planted pre-pass that computes the subqueries last to first passed every test (engine suite, root suite, driver check). Reproduce with `t(k, v)` rows `(1,1), (2,1)`: `select k from t where k = (select k from t where v = 1) and v = (select v from t)` gives the error at offset 26 (the first subquery). Fix: one sentence in the roadmap, slice 15; hand cases where both subqueries fail (in `TestEngine_subquery` and the driver check's `TestPair`), and one where the first fails by division by zero and the second by rows.
2. **Neither the engine pair nor the simulation checks that the error comes only from a statement that computes its subqueries.** `subqueryCall.rowsError` (`internal/engine/subquery_test.go`, about line 1088) and `run.subqueryRows` (`simulation_test.go`, about line 2748) have no counterpart of the driver check's `pair.computesNone`. Planted: `none` ignored at `subquery.go` about line 439, so a select with `limit 0` computes its subqueries anyway; only one `TestPair` subtest of the driver check fails. The outer `limit 0` cases at `subquery_test.go:136-150` use a subquery that does not fail. Reproduce: `select k from t where v = (select v from t) order by k limit 0` on two rows must give no row and no error. Fix: a hand case in `TestEngine_subquery`, and the rule in `rowsError` (and `run.subqueryRows`) if it is small.
3. **Floors in `internal/engine/testdata/reached/TestSimulation.kinds` at or just under their totals** (hammer counts swing with interleaving): "selects with LIMIT and without ORDER BY with SQLite's error" floor 62 with total 62 (margin 0); "statements with a subquery of another type than its column, refused" floor 82, total 83 plus idle; "statements with a correlated subquery, refused" floor 39, total 40 plus idle. Lower them with a margin (the file's usual third, or what its comments say is the convention), with the reason beside each.
4. **Wrong example in the record:** `docs/todo/subquery-rows.md` about line 40 says `select * from t where k = (select k from t) and k > 5 and k < 3` gives no row and no error. It fails with `ErrSubqueryRows`, because `never` (`internal/engine/access.go` about line 260) only knows comparisons with NULL. The code is right; correct the example.

## Acceptable for now (recorded, not to fix here)

- The generated checks do not judge which error comes: "read every row instead of stopping at the second" and "`reading.inner` draws again" are caught only by hand subtests of `TestEngine_subquery` (5 and 4).
- SET refusal accepted instead of the error in the pair and the simulation (the driver check's `dueSubqueryRows` is strict there); `pair.due` gives no due error for a row of a subquery; the driver check does not judge later runs of a prepared write.
- Generators: arithmetic and text inside subqueries fell about 40% (for example "arithmetic with a column in a subquery of a delete, not supported" 13 to 7); subqueries on another table fell (deletes 58 to 44, selects 65 to 56); "ORDER BY decides the first of several rows" fell 25 to 30%. No kind is starved.

## Planted faults

- Error at the third row; `limit 1` gives the error at two rows; subquery recomputed after the statement's own change: caught by engine, root, and driver check.
- Read all rows; `reading.inner` draws again: caught only by hand subtests in `TestEngine_subquery`.
- No match of `ErrEvaluation`: caught by the engine tests (the public mapping hides it at the root, by design).
- Select with `limit 0` still computes subqueries: one `TestPair` subtest only (finding 2).
- Two subqueries checked last to first: nothing (finding 1).
