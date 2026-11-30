# Diary: the driver check judges a subquery that finds a second row

The engine of branch `subquery-rows` fails a scalar subquery used as one value with `s4ql.ErrSubqueryRows` once it finds a second row. The engine's differential checks judge it already; this step makes the driver check in `/internal/sqlite/crosscheck/drivercheck` judge it, through `database/sql`, against mattn's SQLite. The record is `/docs/todo/subquery-rows-driver.md`.

## Step 1: judge the error, the values, and the order of errors in the driver check

**Author:** subquery-rows-driver (builder)

### Prompt Context

**Verbatim prompt:** make the driver's generated check judge the new subquery rule
**Interpretation:** `TestGenerated`, `TestSequences`, and `TestPair` of the driver check must pass with the rule judged as exactly as the check's model allows: the error only where SQLite finds two rows or more for the subquery that the offset names, a value only where every computed subquery finds one row or none; remove what the rule makes unreachable without changing a generator; add tallies and floors; write hand-written cases; plant faults in `build.value` and see the check catch them.
**Inferred intent:** the branch must not merge before every generated check judges the new rule, and the driver check is the one that sees s4ql only through its public API.

### What I did

- Ran the check on the branch first: `go test -count=1 ./drivercheck/` from `/internal/sqlite/crosscheck` failed at seed 44 of `subquery` with `query row: scan failed with s4ql: subquery used as a value gave more than one row (at offset 155)` against SQLite's row. `s4qlText` no longer stopped on the message, since step 2 taught `stmttest.EvaluationOf` the kind; the comparison did.
- `pair.compare` sends a statement with a subquery to `pair.checkEvaluation` when a run gives an evaluation error; there `pair.subqueryRowsWrong` judges `ErrSubqueryRows` (SQLite prepares it, the rules before SET refuse nothing, `pair.computesNone` says it computes, a select runs in SQLite, the offset is that of the first subquery that finds two rows by `pair.subqueryRows`). `pair.dueSubqueryRows` fails a run that came past its subqueries where one finds two rows. `subqueryRefusal` got a `set` parameter. `s4qlText` checks the sentinel against the message, and `messageKind` reads the kind without its offset.
- `reachSubquery` uses `pair.subqueryRows`, and counts ties only under LIMIT 1. `reopened` no longer excuses a select without LIMIT that has a subquery.
- New kinds with floors, recounted `TestGenerated.tsv`, two `TestPair` subtests. Planted both faults of the brief in `/internal/engine/subquery.go` and restored it.
- Self-review with two reviewers; fixed what they found (see below) and recorded the rest.

### Why

Through `database/sql` the check cannot see which subqueries s4ql computed, so it has to rebuild that from SQLite: the rows of each subquery alone on the state of the run, and a model of the engine's rule of which statements compute none.

### What worked

- Running the subquery as a select of its own (`stmttest.SelectText` with its ORDER BY, LIMIT applied in Go) gives the rows the rule needs, on the same connection and transaction state.
- Both planted faults failed `TestGenerated` at default size and `TestPair`: returning the first row's value in place of the error (seed 44 of `subquery`, "SQLite finds the rows ... so that it fails with"), and the error already at one row ("whose subqueries each find one row or none in SQLite").
- Six recounts gave identical `.tsv` files.

### What didn't work

- `stmttest.WhereRule` panics on a WHERE with arithmetic: `panic: stmttest: WhereRule of a condition with an arithmetic expression or a column alone, whose refusals come in the engine's own order: see ArithmeticRefusals`. `pair.subqueryRows` now skips it for such a WHERE.
- `insert into t1 values (1), (2)` is not supported, so the first `TestPair` subtest ran on empty tables and failed oddly (`Expected slice of length 1, but got 0`); single-row inserts fixed it.
- Judging later runs of a prepared write by replaying the runs before them in SQLite, in a transaction or savepoint that is rolled back, broke seed 335 of `textfunctions`: `"SEleCt\f*  from  \"'\"; -- end" ...: s4ql gives exec: 1 affected, last insert id 0 and SQLite exec: 0 affected, last insert id 0`. The replay changes the count of changes of mattn's connection, which a later select through Exec reports. Removed; recorded as a gap.
- I first pinned the excuse of an evaluation error exactly, after six equal runs; a reviewer pointed out that a QueryRow of a select with arithmetic and without ORDER BY still reads its first row in a drawn direction, so it went back to a floor.

### What I learned

- s4ql computes a constant expression of the WHERE before the subqueries and fails the statement on an evaluation error there (`build.constants`); only a lazy text that is too long becomes a condition of each row. So SQLite's NULL for such an expression means s4ql computes no subquery.
- mattn's Exec of a statement with RETURNING gives the count of the statement before, so `execByQuery` exists; `checkEvaluation` did not use it for the runs it sends to SQLite.

### What was tricky

- The order of errors: subqueries come after every rule but SET, and before every row, so a SET refusal and SQLite's constraint errors of a row are only correct where no computed subquery finds two rows.
- The state of SQLite for a run: every run of a select and the first of a write share the state before the call; later runs of a write do not.

### What warrants review

- `pair.computesNone` against `never`, `bounds`, and `condition.perRow` in `/internal/engine/access.go` and `/internal/engine/operator.go`.
- `pair.dueSubqueryRows`'s list of outcomes that came past the subqueries.
- The README paragraph on the driver check in `/internal/engine/README.md` (reworded).
- Validate with `go test -count=1 ./...` from `/internal/sqlite/crosscheck`, and the two new subtests with `-race -count=20`.

### Future work

- For the generators: `Sequence.Decide` is no longer needed by the driver check; three per-profile rows fell below three; deletes whose subquery fails are rare (twice). Details in the record.
- A shared helper in `stmttest` for the rows of a subquery and the judgement of the error, which both the engine's tests and the driver check copy now.
- Later runs of a prepared write, and an evaluation error of a row after the subqueries, are not judged against the rule.
