# Diary: the engine's simulation judges a subquery that finds more than one row

Since the branch `subquery-rows`, a scalar subquery that finds a second row fails with `ErrSubqueryRows`. The differential checks judge it exactly; `TestSimulation` failed, since it sent the error to its rules of types and of arithmetic. This step makes the simulation judge it.

## Step 1: judge `ErrSubqueryRows` in `TestSimulation`

**Author:** builder subquery-rows-sim

### Prompt Context

**Verbatim prompt:** make the engine's simulation test judge the new subquery rule
**Interpretation:** `TestSimulation` passes at its default size and at the nightly's, and an `ErrSubqueryRows` is checked against SQLite's rows of the subqueries on the state that the statement saw; no generator or workload changes; floors move only with a reason; plant two faults in `build.value` to see the checks bite.
**Inferred intent:** the branch `subquery-rows` cannot be merged until every generated check judges the rule, and the simulation is one of them.

### What I did

Reproduced the failure: `go test -count=1 -run '^TestSimulation$' ./internal/engine/` failed at seed 3200544 (default) and 9600576 (hammer) with `... gives "s4ql: subquery used as a value gave more than one row (at offset 141)", and the rule for the type of a value ""`.

In `/internal/engine/simulation_test.go`: `run.classify` reads the error with `stmttest.EvaluationOf` into `answer.eval` (before `unshifted`, so the offset is in the statement's own text). A new `run.subqueryRows` requires the error at the first subquery that finds two rows (`subqueryCall.rowsError`), no rule before the subqueries (`subqueryRuleOf` without SET; `arithmeticRefusals` for a select or a delete with arithmetic), and no error for a write in a read-only transaction. `run.verify` (statements of their own) and `run.verifyTxs` call it first for such an attempt. Events "subqueries of their own/in a transaction: subquery that gave ErrSubqueryRows", and `subqueryKinds` counts the error by statement. Floors in `/internal/engine/testdata/reached/TestSimulation.kinds`, a recount of the `.tsv`, a sentence in `/internal/engine/README.md`, and the record in `/docs/todo/subquery-rows-simulation.md`.

### Why

The simulation's model is SQLite on the state that a transaction or a statement saw, which is what `newSubqueryCall` needs, so the pair's helpers apply as they are.

### What worked

Reusing `newSubqueryCall`, `rowsError`, `subqueryRowsOf`, and `subqueryRuleOf` from `subquery_test.go`: the judgement is about 30 lines. The two planted faults were caught at the first failing seed of each environment: the first row's value in place of the error by `subqueryCall.check` ("so that it fails with"), the error at one row by `rowsError` ("is of a call whose subqueries each find one row or none"). The run at the nightly's size passed in 5 min 9 s.

### What didn't work

My first plant for "the first row's value" was `if found == 2 && false`, which reads on and gives the second row's value; I replaced the `return` by `break` to plant what the brief asked. My first run at the nightly's size failed only on the floors: `the runs reach "selects with subqueries that failed with ErrSubqueryRows" 0 times in all, and testdata/reached/TestSimulation.kinds requires 8 of them` — the binary was built before I added the kinds' counting, but read the edited `.kinds` file at its end. No seed failed; the rerun with the final code passed.

### What I learned

The engine calls `ObserveSubqueries` only when every subquery is computed, so an attempt that fails at a subquery has no recorded values, and `run.flattened` does nothing for it. `build.bind` checks the types before `build.compute`, so the simulation can be stricter than the pair about arithmetic refusals of a select or a delete.

### What was tricky

Nothing in the simulation's checks was left to delete: the tie kinds had gone with the total order under a LIMIT, and the step before made `run.flattened` exact. Only stale comments about candidates remained.

### What warrants review

`run.subqueryRows`: the branch for arithmetic (stricter than `pair.checkArithmetic`; an update with arithmetic is checked by no rule before its subqueries). The new floors in `TestSimulation.kinds`.

### Future work

`TestSimulation_plantedBugs` passes at its default size, which stops at two own finds; the comments of `lastRow` and `orderIgnored` and their least numbers at 1000 seeds are for the builder of the planted bugs. The generators: more subqueries that find two rows outside the profile `subquery`.
