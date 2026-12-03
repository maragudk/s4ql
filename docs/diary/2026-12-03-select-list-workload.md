# Diary: the workload of the select list

The pull requests #297, #303, and #305 built the richer select list: expressions and aliases as result columns, ORDER BY an alias, SELECT without FROM, comparisons and tests for NULL as values, and EXISTS as a value and in the WHERE of a select, an update, and a delete. The generators of `internal/sql/stmt/stmttest` wrote none of these forms, and the engine's fuzzed pair judged them loosely, through `excusedSelectList`, `excusedExists`, and `excusedExistsRefusal`. This task makes the workload write the forms and makes `TestDifferential` judge them exactly, by rules, on the pattern of the upserts' workload (#283).

## Step 1: the generator writes the forms

**Author:** builder (select-list-workload)

### Prompt Context

**Verbatim prompt:** The lead's brief (condensed here, its constraints kept): "The generators of `stmttest` write the forms: expressions of every kind as result columns, mixed with columns and `*`; `as` aliases; `order by` an alias (of a column, of an expression, asc and desc, with and without limit, of a literal and of a parameter); two result columns with the same name; select without from; comparisons and is null / is not null on every type, with null; exists as a result column and in a WHERE (alone, joined by `and`, beside a scalar subquery, twice, over an empty table, with a WHERE that passes no row, with arguments), in select, update and delete; at a low rate, the refusal and error shapes [...]. Follow the pattern of #283: a new area with its own stream and a profile, off in every other profile, so that existing digests stay as they are, and a constructor that gives the old sequences for the checks that are not ready." Then: "`TestDifferential` judges every form exactly, by rules and not by the loose excuses", tighten the fuzzed pair, add kinds, prove each kind and rule by removing shapes and planting faults, and run the long runs.
**Interpretation:** First build the workload: an area `selectlist` with its own stream, a profile at the next free slot (17), and the generator's hooks for the select list, the ORDER BY of an alias, and EXISTS in a WHERE.
**Inferred intent:** A workload that reaches every form so that a judge by rules can then be strict about each.

### What I did

- `/internal/sql/stmt/stmttest/stmttest.go`: a hook `Generator.Results`, which gives the select list of a select and whether it has no FROM; the generator writes it through `Generator.results` (in `/internal/sql/stmt/stmttest/expression.go`), with the typed form the statement pass gives: `Columns` for a list of plain columns, nil for `*` alone, otherwise `Results`, each value without an alias named by its text up to the next token. The last value of a select without FROM is named by the text up to the semicolon or the end, set in `Generator.statement`. A condition of `OpExists` is written as `exists (...)` from `Generator.Inner`, and a subquery may have a select list of its own. A term of ORDER BY that names an alias gets `OrderColumn.Result`. `Generator.where` now takes the arguments before it, since a select list may have parameters.
- `/internal/sql/stmt/stmttest/selectlist.go`: the sequence's side. `Sequence.results` draws a select list for SelectList selects in four, with `*`, columns, literals and `?`, arithmetic (also failing, of overflow, division by zero, and a real that is not finite), text (also at the length limit and a byte either side), comparisons, tests for NULL, and EXISTS, each with an alias one time in two, and one select in eight without FROM. `Sequence.existsSelect` draws the select of an EXISTS: of the statement's table or of any name (also no table or an empty one), with a WHERE that passes no row, that fails for some rows, or none, and sometimes ORDER BY and LIMIT. `Sequence.existsWhere` adds one or two EXISTS to the WHERE of a select, an update, and a delete, and as a fault an alias in WHERE. `Sequence.aliasOrder` puts aliases in front of the ORDER BY. `SelectListRefused` holds texts that the pass refuses.
- `/internal/sql/stmt/stmttest/profile.go`: `Profile.SelectList`, the area `selectlist`, and the profile `SelectList` at slot 17, with the subquery area on, so that EXISTS meets a scalar subquery.
- `/internal/engine/simulation_test.go` and `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` skip the profile, as both skip or judge the upserts.
- `/internal/sql/stmt/stmttest/selectlist_internal_test.go`: `TestSequence_selectList` checks that the pass reads each statement as the generator typed it, and that 10 sequences reach every form at least ten times.

### Why

The pattern of #283 keeps every other profile's sequences as they were: an area that is off draws nothing, so the digests of the 17 profiles before it in `TestNewSequence` did not change, and only the new one was added.

### What worked

The typed-form check found three slips at once, each with a short fix: the span of a condition of EXISTS starts at the keyword `exists`, not at its parenthesis; the select without FROM must not write a gap after its last value, since the statement's span ends at its last token; and a value without a column compared with a value is refused by the pass (`s4ql: not supported: value compared with a value`), so a failing WHERE of a subquery compares its column with the failing constant instead.

### What didn't work

`go test -count=1 -run 'TestSequence_selectList' ./internal/sql/stmt/stmttest/` failed first with `s4ql: not supported: column named twice (at offset 356)`: the pass refuses an ORDER BY that names an alias of a column and then that column (`select v as n from t order by n, v`). `Sequence.aliasOrder` now drops a term that orders by what an earlier one orders by, as `orderIdentity` resolves it, and one of an alias after `*`, but for faults of the area.

### What I learned

The pass refuses, besides what the brief names, a term of ORDER BY that resolves to the same column as an earlier one through an alias, and any name of an alias after `*` in ORDER BY, also when no column of `*` has that name.

### What was tricky

Numbering: the hooks number the subqueries in the order they draw them (`Sequence.inner`), the generator in the order of the text (`Generator.subqueries`). The select list's EXISTS comes first in the text, so the typed form numbers them first, and `Generator.Inner` maps the one to the other.

### What warrants review

`Sequence.aliasOrder`: the key that it appends behind an alias with a LIMIT, and the dropping of a key whose name is the alias of an expression, which would not make the order total.

### Future work

The judgement of `TestDifferential`, the next step.

## Step 2: the judgement by rules

**Author:** builder (select-list-workload)

### Prompt Context

**Verbatim prompt:** (as in step 1) "`TestDifferential` judges every form exactly, by rules and not by the loose excuses", tighten the fuzzed pair, add kinds, prove each kind and rule by removing shapes and planting faults, and run the long runs.
**Interpretation:** Replace the engine pair's loose routes for the select list and EXISTS with one judge that computes, from SQLite's state and s4ql's rules alone, what each instance must give.
**Inferred intent:** Trust in correctness of the new select list: every outcome justified by a rule, not by "SQLite gives rows and s4ql some error".

### What I did

- `/internal/engine/selectlist_test.go`: `pair.checkListed` and its helpers (`listedOutcome`, `subqueryOutcomes`, `flattenListed`, `listedRows`, `listedExec`, `listedGiven`, `accessRange`, `oracle.columnNames`). `pair.step` sends every statement with a select list or EXISTS there; `checkSelectList`, `checkExists`, and the three excuses are gone.
- `/internal/sql/stmt/stmttest/selectlist.go`: `SelectListRefusals`, `RowWalk`, `ExistsWalk` (with LIMIT 0), and `Sequence.divisionAtRow`, a value that fails at the row of a stored value. `/internal/sql/stmt/stmttest/rule.go`: the texts of comparisons, tests for NULL, and EXISTS; `OrderedName`; `AccessOrder`, which `ChosenAccess` now uses.
- `/internal/engine/differential_test.go`: `answer.before`, the rows given before an iteration error; `pair.listedTooBig`; the profile runs twice as many sequences. Kinds of `listed:` outcomes in `/internal/engine/testdata/reached/TestDifferential.kinds`, a third of their totals; both `.tsv` files recounted.
- Planted two faults in the engine and saw `TestDifferential` fail at the default size, then took them out: rows of a sort given in scan order (`sortRows`, seed 273: "the engine gives the rows [...], and the rules, in their order, [...]"), and `exists` reading past its first passing row (`build.exists`, seed 369: "by the rules of order subquery 2 fails first, s4ql: division by zero").

### Why

Each excuse let any refusal, evaluation error, or text too long pass where SQLite gave rows; the judge now names the one failure the rules allow, and the rows before it.

### What worked

The walk queries of `stmttest` (`FirstFailure`, `ConstantFailure`) carried over to rows of a select with small additions; the engine's reported access made the order of a select's rows exact.

### What didn't work

- The first runs panicked in `stmttest.WhereCases` (`index out of range [0] with length 0`, `/internal/sql/stmt/stmttest/rule.go:836`): `pair.reach` does not know EXISTS or the refusals of a select list, so the judge calls it only for statements with neither.
- `differential_test.go:3319`: "the engine chooses a scan, and the model a scan of the index ... sorted": the access model read an `order by` of an alias as a column. Fixed with `AccessOrder`.
- "the engine reports no access of a select that failed on no subquery": an exec of a select reports none; `engine.AccessOf` then panicked ("engine: a scan of a table of AccessOf") on a statement with EXISTS, so the judge re-runs the call as a query instead.
- "SQLite counts 1 changes, and the engine's results 0" after `UPDATE ... SET abort = NULL` on a NOT NULL column: the judge had restored the count from before the statement after its rollback, where SQLite sets it to 0 on a broken constraint.
- `TestConn_differential`: `Expected "", but got "8/8: attempt to write a readonly database"`: `oracle.setChanges` writes a temporary table, which a read-only transaction refuses; the judge of a read-only write no longer runs in a savepoint.
- "the engine does not support a statement that the pass supports: s4ql: not supported: column named twice": the area's faults of ORDER BY were marked supported.
- `FuzzSQL/seed#427` panicked in `expressionClass` on a parameter without an argument; `SelectListRefusals` gives none for another number of arguments.

### What I learned

The tally file of `TestDifferential` holds only the kinds listed in its `.kinds` file, besides the excuses.

### What was tricky

A failure at a later row is rare: most selects of the area meet empty or one-row tables, and stored values far from 0 overflowed the subtraction at every row.

### What warrants review

`listedRows`: the read order for a sorted access without keys, and the argument order of the walk queries. The counting of changes in `checkListed`.

### Future work

See the Open items of step 4 in `/docs/todo/select-list.md`: the remaining planted faults, the long runs, `FuzzSQL` for 90 s, and the self-review.
