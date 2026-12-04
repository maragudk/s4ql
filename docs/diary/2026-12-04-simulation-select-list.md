# Diary: the engine's simulation runs the select list, and has planted bugs for it

`TestSimulation` and `TestSimulation_plantedBugs` in `internal/engine` skipped the profile `SelectList` since it was written (#306), because the simulation's model had no judgement of a select list of values and aliases, of comparisons and `is null` as values, of a select without `from`, or of `exists`. The differential test judges them through `pair.checkListed` in `/internal/engine/selectlist_test.go` since step 4 of the select list. This task switches the profile on in the simulation, makes its model judge those statements by the same rules, and plants bugs of the select list's code. The model is pull request #320, which did the same for upserts (`/docs/diary/2026-12-03-simulation-upserts.md`).

## Step 1: switch the profile on, and judge the select list by the rules

**Author:** builder (simulation-select-list)

### Prompt Context

**Verbatim prompt:** "Your task: the engine's simulation runs the select list's forms, and has planted bugs for them. 1. Switch the profile `SelectList` on in `TestSimulation`, in the environments where it makes sense (see which environments the profile `upserts` got and why). 2. Find the cause of every failure that follows. A fault in the engine is fixed in the engine with a hand-written test that fails without the fix. A judgement of the simulation is changed only where you can show the exact cause, written into `docs/todo/select-list.md`. Do not add an accepted symptom or an excuse for a class of failures you have not traced. The simulation's model must judge these statements by the rules (through `pair.checkListed` or what it is built from), under the simulation's conditions: faults injected, statements inside transactions, a lease lost, a statement that fails with a temporary error."

**Interpretation:** the simulation must run the profile's sequences, and a statement that `listedStatement` reports must be judged by the parts of `pair.checkListed` that judge an answer (its refusals and `pair.listedOutcome`), on the oracle of the state that the statement saw, wherever the simulation judges a statement: of its own, refused or failed, in the log, and in a transaction.

**Inferred intent:** the select list gets the scrutiny of the simulation (faults of the store, crashes, closes, the lease, transactions, the log and its replay), with the same rules as the differential test, so that the planted bugs of step 2 can show that it finds faults.

### What I did

- Before any change, a scratch test (`/internal/engine/scratch_sim_test.go`, never committed) ran a range of seeds of a profile in one environment and logged every violation without stopping. With the profile `selectlist` simply run, the first seed stopped the test with `t.Fatalf` in the old comparison: `select *, dense_rank() over (order by "N", "ÆØÅ") from "EXCLUSIVE" order by "N", "ÆØÅ": SQLite gives 1/1: no such column: "N"`. `orderedOf` writes the `order by` of the select into a window of SQLite, and an alias is no column there. Every listed select with an `order by` of an alias would do this, and the old checks had no rule for refusals of the select list, for `exists`, or for the order of evaluation either, so no seed of the profile could pass without a judgement of its own.
- `run.listed` in `/internal/engine/simulation_test.go` judges a listed statement on the state that it saw, as `run.upsert` does an upsert: a refusal or an evaluation error of a text that SQLite does not prepare is a violation, but for the refusals of a name before SQLite's `string or blob too big` of a long result name (`namedRefusals`); a refusal must be one of `arithmeticRefusals` and `listedRefusals`, and none may be missing; a write in a read-only transaction may give nothing but SQLite's error; and the rest is `pair.listedOutcome` on a `pair` whose instance is the engine that ran the statement (`run.engines`, by node and generation), with the values that its hook recorded for the scalar subqueries. A query that was not read to its end is judged by its refusal alone. What the pair counts becomes events of the run, "statements of the select list judged by the rules, ...".
- `run.classify` lets every refusal of a listed statement through to `run.listed` (`listedStatement(s)` beside `isUpsert(s)`). `run.verify` calls `run.listed` for the listed statements of their own that it compares with SQLite, those refused or failed, and those of their own in the log (as #320's review made it judge upserts there), and `run.verifyTxs` for those of a transaction, refused, failed, succeeded, or with SQLite's error. A listed statement runs in SQLite as it is, not through `run.flattened`, since `run.listed` judges the computed values of its subqueries, and the rows of a listed select that succeeded are not compared again by `differs`, which writes an `order by` of an alias into SQLite and fails. A select through `Exec` that succeeded is judged too (`run.listedExec`); the old checks compared no such select.
- `readRows` keeps the access of the rows and the rows given before a failure, and `run.classify` keeps them in the answer of an evaluation error, as `instance.queryValues` of the differential test does, since `pair.listedRows` judges the rows by the reported access and the rows before a failure.
- `pair.listedExec` judges an `Exec` of a select by the access of the same call through `Query`, which the simulation cannot run afterwards. An instance without a connection now takes the model's access (`pair.modelEngineAccess`, `stmttest.ChosenAccess` written as an `engine.Access`) where its engine reads by the rules, in both directions unless it delivers an `order by`. Where its engine forces a path, an evaluation error must be justified by SQLite's rows (`pair.justifyListed`) and a success is taken, counted as "listed: loose, an exec of a select on a forced path".
- The profile runs in the default environment (20 seeds) and in the hammer environment (60 seeds), as the profile `upserts` does, not in the idle one, whose kinds are those of the lease. The cells are larger than those of the upserts because two kinds are rare per seed: at 8 and 12 seeds, "a key of the sort failed" and "the first failure by the rules of order, due and given" were reached twice. A seed of the profile takes about 0.1 s.
- 19 kinds of the select list in `/internal/engine/testdata/reached/TestSimulation.kinds`, at a third of their totals, and the recount of `TestSimulation.tsv`, in which no row of another cell changed.

### Why

The rules of the select list are judged in one place, `pair.listedOutcome` and what it is built from; reusing them means the simulation judges exactly what the differential test judges, with the engine and the state of the simulation's own run.

### What worked

- With `run.listed`, 200 seeds of the default environment had one violation, and after its fix (below) 400 seeds of each of the default and the hammer environment had none.

### What didn't work

- The one violation, seed 3203825 (the 120th of the profile in the default environment): `the statement 51, "select ... from FAIL where "database" < (select query from fail order by query, database desc limit 1) and exists (select * from fail where database + ? > ?) order by "qUery" desc, "DATaBaSe" asc limit ?", of the transaction 7 (write), which began at commit 8: the engine computed no scalar subquery, and none fails by the rules`. The engine gave `integer overflow in + (at offset 307)`, in the `where` of the `exists`. It ran on an engine of the simulation that forces the path of the index `A B`. `pair.subqueryOutcomes` walked an `exists` on a forced engine by every row forward, and the forced engine read the `exists` by the index `A B`, in its order, so the first row whose `database + ?` overflows came before a row that passes, while the walk by the primary key found a passing row first. The cause is the judge: an engine that forces a path reads every access, the subquery's too, by that path. Fixed: `pair.subqueryOutcomes` walks the `exists` of a forced engine by the access of its path (`pair.forcedAccess`, through `engine.PathAccessOf` and the new `Engine.ForcedPath` of `export_test.go`), forward. The replay of the seed passes. The differential test's forced instances read every row (`ScanAll`), for which the walk is as before.

### What I learned

- `TestSimulation` at its own size takes about 45 s with the new cells.
- The kinds of the select list's events are counted only once they are in `TestSimulation.kinds`; before, the recount wrote none of them.

### What was tricky

- `pair.listedOutcome` and its helpers read `p.i.e` for `Forced` and `Directed`, so the simulation's pair needs the engine that ran the statement, also after its node crashed or closed: `run.engines` keeps each.

### What warrants review

- `run.listed` and its calls in `run.verify` and `run.verifyTxs`, and the condition of `differs` beside them.
- `pair.forcedAccess` in `subqueryOutcomes`, which changes the judgement of the differential test's forced instances where they force an index.
- `pair.listedExec` without a connection.

### Future work

- An `Exec` of a select on an engine that forces a path is judged loosely; the event of the statement does not carry its access.
