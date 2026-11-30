# The engine's simulation judges a scalar subquery that finds more than one row

The step of [subquery-rows.md](subquery-rows.md) that makes `TestSimulation` of the engine judge `ErrSubqueryRows` (builder subquery-rows-sim, branch `subquery-rows-sim`). The lead merges this record into that file.

## Built

- **`classify`** reads the error with `stmttest.EvaluationOf`, as `errAnswer` of the pair does, so that the attempt's `answer.eval` holds the kind `stmttest.ErrSubqueryRows` and the offset of the subquery's opening parenthesis, moved into the statement's own text for a text of several statements (`unshifted`). A message that `stmttest` cannot read is a violation.
- **`run.subqueryRows`** judges an attempt with the error on the state that it saw, from SQLite's model of that state, for a statement of its own (the loop of `refused` in `run.verify`) and in a transaction (`run.verifyTxs`), before the rules of types and of arithmetic, which no longer see it:
  - the error must be at the first subquery, in the order of the conditions, that finds two rows or more after its LIMIT, with the subqueries before it known (`newSubqueryCall`, `subqueryCall.rowsError`);
  - no rule that the engine checks before it computes the subqueries may refuse the statement: `subqueryRuleOf` without the SET of an update, as the pair has it, and for a select or a delete with arithmetic none of `arithmeticRefusals`; an update with arithmetic is not held to `arithmeticRefusals`, since they hold its SET, which the engine checks after;
  - an update or a delete in a read-only transaction never has it;
  - a statement without a subquery, or that SQLite does not prepare, never has it.
- A value is judged as before by `run.flattened` through `subqueryCall.check`: NULL for no row, the value of the one row, and a value of a subquery that finds two rows or more is the violation "gives the subquery".
- **Stricter than the pair:** `pair.checkArithmetic` holds an evaluation error of a statement with arithmetic to no refusal of its types; the simulation requires none of `arithmeticRefusals` for a select or a delete with the error, since `build.bind` checks the types (`build.types`) before it computes the subqueries (`build.compute`), and the select's path checks its LIMIT and its total order before them too. The runs at the default and the nightly's size agree.
- **What it cannot judge:** whether an update with arithmetic that fails with the error should have been refused first by the WHERE part of its rules, since `arithmeticRefusals` holds its SET too, which comes after; which error comes where a row of a subquery before its second has an evaluation error of its own (left to `run.arithmetic`, as the pair leaves it to `pair.justify`); a subquery that the statement does not compute is NULL and not observed, so its rows are not judged; the direction of a subquery's scan where its access does not deliver its order, which decides only which error comes.
- **Deleted:** nothing reachable was left in the simulation's checks: the tie kinds had gone with the order under a LIMIT, and the earlier step made `run.flattened` exact. Two comments that still spoke of SQLite's candidates (the hook of `ObserveSubqueries` in `run.open`, and the refused statements of their own in `run.verify`) and one in `run.verifyTxs` are rewritten.

## Counts

- New floors in `TestSimulation.kinds`, a third of the totals of 2026-11-30: 6 for "subqueries of their own: subquery that gave ErrSubqueryRows" (20), and 13 for "subqueries in a transaction: subquery that gave ErrSubqueryRows" (39); and by statement, which `subqueryKinds` counted as "statements with subqueries refused otherwise" before, 8 for "selects with subqueries that failed with ErrSubqueryRows" (25), 6 for updates (18), and 5 for deletes (16). Nearly all come from the cells of the profile `subquery` (4 and 11 in the default, 14 and 23 in the hammer). The floors of a value of NULL and of one row stood already and held.
- No floor of `TestSimulation.kinds` moved. `TestSimulation.tsv` is recounted: sequences go another way after a write that fails now. Totals that moved by more than a fifth: "subqueries in a transaction: subquery whose value was NULL" 512 to 433, "subqueries of the log: subquery whose value was NULL" 148 to 121, "selects with subqueries that gave rows" 52 to 42, "deletes with subqueries that changed rows in a transaction" 25 to 19, "updates with subqueries that changed rows of their own" 28 to 22, "updates with subqueries that changed rows in a transaction" 35 to 45.
- `README.md` of the engine: the paragraph of the simulation says how the error is judged, and the count of the kinds of slice 15 in `TestSimulation.kinds` is 46 (it said 47, stale since the tie kinds went).

## For the generators

- Rows of the recount that fell below three, in cells of the profile `subquery`, by sequences that go another way and not by the rule itself: `default/subquery` "crash, then an empty cache" 3 to 0, "fault: write applied after its caller gave up" 3 to 0, "selects with WHERE of their own that give rows, compared with SQLite" 3 to 0; `hammer/subquery` "statements with RETURNING of their own through Query whose outcome is unknown" 3 to 0.
- Two kinds removed from `TestSimulation.kinds` by the order under a LIMIT, still near zero: "deletes with subqueries that changed rows of their own" (was 12) is 1 at the default size now, and "selects with subqueries that gave rows in a read-only transaction after a write was committed" (was 10) is 1.
- Wanted: more generated subqueries that find two rows outside the profile `subquery`, so that the mixed profile reaches the error, and statements whose error comes after a first subquery that found one row.

## Planted faults in `build.value`

Each at the default size of `TestSimulation`, then restored:

- The first row's value in place of the error (`break` at the second row): seed 3200544 (default) and 9600576 (hammer) fail by `subqueryCall.check` in a transaction, "gives the subquery 1 the value ..., and SQLite finds the rows [...] for it, so that it fails with ...".
- The error already at one row: seed 3200032 (default) and 9600000 (hammer) fail by `subqueryCall.rowsError`, "is of a call whose subqueries each find one row or none".

## `TestSimulation_plantedBugs`

Run once at its default size, which stops a bug at its second seed found by its own violation: all 48 pass, the nine of slice 15 among them, each found within two to four seeds of the profile `subquery`. `lastRow` hides the error, and is found by "gives the subquery" (a value where SQLite finds two rows); `orderIgnored` is still found by "gives the subquery" in four seeds. Their pinned least numbers at 1000 seeds, and the comments of the bugs that still speak of candidates and ties, are not re-measured here.

## Runs

- `go test -count=1 -run '^TestSimulation$' ./internal/engine/` (default, idle, and hammer): passes in about 37 s. `make lint`: no issues.
- At the nightly's size, `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/`: passes in 5 min 9 s. Its totals of the error: 131 of their own and 242 in a transaction; 144 selects, 119 updates, and 110 deletes.

## Self-review

A review of the diff found: the stricter check of arithmetic for a select or a delete (kept, since the engine checks the types before it computes the subqueries, and written down above); no check of the rules before the subqueries for an update with arithmetic (left, written down above); `subqueryKinds` counted the error as "refused otherwise" (fixed, with floors of its own); a message that `stmttest` cannot read gives a second, misleading violation by the rules of types or of arithmetic (left: the first violation names the cause); the wording "refused for the type of its value" of a statement of its own whose state the log does not have, also for an evaluation error (as before, for arithmetic too).
