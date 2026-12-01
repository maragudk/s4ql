# Diary: exact errors of an update and a delete

The engine's differential pair accepted any evaluation error of a write that SQLite's result of the failing operator justified for some row. Since 2026-11-30 the spec says an outcome that depends on the order is judged as SQLite's for s4ql's written order, and the roadmap's section "Order of rows and expressions" states that order. This task makes the pair require the first failure in that order, for an update and a delete without a subquery.

## Step 1: the walk, the judgement, and the planted faults

**Author:** builder exact-write-errors

### Prompt Context

**Verbatim prompt:** make the engine's differential check judge which evaluation error an update or a delete gives exactly, by s4ql's written rules of order
**Interpretation:** for a write without a subquery, walk the rows of the model's access forward, the conditions and the values of SET in the roadmap's order, the operators of each expression left, right, then itself, and ask SQLite for each operator alone where it shows a quirk; the engine's error must be the first such failure, and must come where one is due. Leave `stmttest.Justify` as it is for its other callers, keep a case loose only where the model cannot decide it, and prove that the check bites with five planted faults.
**Inferred intent:** close the gap between the written rules of order and what the tests check, so that a fault in the order of a write cannot pass as "some justified error".

### What I did

- Wrote `stmttest.FirstFailure` in `/internal/sql/stmt/stmttest/arithmetic.go`, beside `Justify`, with `WriteAccess`, `Failure`, and `ErrNoAccess`. It builds CASE expressions whose value is the code of the first failing step (four times the step number plus the kind, 0 for NOT NULL), and asks SQLite three queries: the constants; the WHERE of each row of the access in its order; the change of each row in the order of the change. It applies the roadmap's choice between one pass and every WHERE first, NOT NULL in the order of the table, and the rule for a constant NULL. `TestFirstFailure` in `/internal/sql/stmt/stmttest/arithmetic_test.go` pins each rule against a real SQLite.
- Wrote `pair.writeOrder` in `/internal/engine/expression_test.go` and called it from three branches of `pair.checkArithmetic`: an evaluation error, success, and any other error. Split `pair.modelAccess` and `rangeOf` out of `pair.accessRange`.
- Added `writeOrderCases` to `arithmeticCases`: seven writes on fresh rows in a transaction that is rolled back, each with two rows or operators that fail differently.
- Added tallies and floors to `/internal/engine/testdata/reached/TestDifferential.kinds` and `TestConn_differential.kinds`, removed the floor of "arithmetic of a write whose evaluation error the model's access judges", which nothing reaches now, and recounted both `.tsv` files with `S4QL_RECOUNT=1`.
- Wrote `/docs/todo/exact-errors.md`, indexed it, updated two items of `/docs/todo/generated-workload.md` and the paragraph of `/internal/engine/README.md` that said the pair did not yet check the first row and operator.

### Why

`Justify` asked only "does this operator show the quirk for some row the rule may evaluate". The rules of order decide exactly one row and one operator, so the check could not see an engine that reads backward, computes SET or a WHERE in another order, or computes the right operand first.

### What worked

- Three queries per write instead of one per row and operator: the pair's run time did not change measurably (`TestDifferential` about 40 s before and after).
- Deciding constants even without the model's access removed every "access that the model does not take" at the default size: they were all constants that overflow in SQLite, which s4ql fails before any row.
- Each of the five planted faults fails a hand-written case of `writeOrderCases`.
- `TestDifferential_plantedBugs` and `TestSimulation_plantedBugs` passed at the default size (125 s) and under `-short` (72 s) without a change to any list.

### What didn't work

- The first CASE had no WHEN for a write without a WHERE, and SQLite refused it: `the walk of ... : 1/1: near "else": syntax error` from `go test -count=1 -run '^TestPair_arithmetic$' ./internal/engine/`. An empty CASE is now the constant `0` or `null`.
- The first walk numbered the rows with `row_number() over (...)` over `*`, and 36 writes of the profile `arithmetic` failed it with `18/18: string or blob too big`. Splitting it into two queries made it worse (49), which showed the cause was not the record: the lowered length limit of 1,000 bytes bounds the text of the statement, and the walk's queries are longer. The walk runs through `oracle.unlimited` now.
- Planting fault (a) by `case !query: how.backward = true` in `Engine.reading` first seemed to change nothing in `TestPair_arithmetic`, because the hand-written cases then ran on rows that earlier cases had changed (row 1 was gone). Moving them onto fresh rows in their own transaction made them fail as expected. Planting in `build.node` or behind a flag set in `Conn.write` did not work either: `build.reach` overwrites the scan's direction, and a write in a transaction does not go through `Conn.write`.
- The first test of a NaN result used the literal `9e999`, which the pass refuses: `s4ql: not supported: infinite real number (at offset 21)`. The case was dropped: no column holds an infinity in s4ql.

### What I learned

- The engine's message tells only the kind, the operator's spelling, and the node's offset, which is the start of the left operand, not the operator's token. Two rows that fail at one operator with one kind are not told apart, so a fault of order shows only where rows or operators fail differently.
- SQLite gives NULL for `inf - inf` where s4ql gives "real result that is not finite", so `stmttest.Quirk`'s reading of NULL as a division by zero is not the evaluator's. The walk reads a division by zero from a zero right operand.

### What was tricky

- Measuring a planted fault in writes alone: the filter and the evaluator are shared with selects, whose own checks find (c) and (d) first. The faults were restricted to writes for the measurement, (c) by `!b.how.drawn && b.how.path == (path{})` in the filter, and (d) by a flag set in `Engine.reading`.
- The generated sequences rarely show a fault of order: at the default size `TestDifferential` caught none of the five through the new judgement, and `TestConn_differential` caught (a), (b), and (c) once each.

### What warrants review

- `FirstFailure`'s one-pass rule: `onePass` is false when a set column is in the read key, which always holds the primary key; the change order is then the primary key.
- The default branch of `pair.checkArithmetic`: any error but `string or blob too big` fails where the walk's first failure is an evaluation error, but an update that sets the key and met `UNIQUE constraint failed` after a changed row, which stays loose.
- Validate with `go test -count=1 -run '^(TestDifferential|TestConn_differential|TestPair_arithmetic)$' ./internal/engine/` and `go test -count=1 -run '^TestFirstFailure$' ./internal/sql/stmt/stmttest/`.

### Future work

- A generator of writes whose rows fail at different operators, so that the generated sequences catch faults of order themselves.
- The same judgement for selects (with the drawn direction), subqueries, upserts, `ExecAll`, the simulation, and the driver check, which keep `stmttest.Justify`.

## Step 2: self-review and the run at the nightly size

**Author:** builder exact-write-errors

### Prompt Context

**Verbatim prompt:** make the engine's differential check judge which evaluation error an update or a delete gives exactly, by s4ql's written rules of order
**Interpretation:** review the diff with competing reviewers, fix what matters, and run `TestDifferential` once at the nightly's 400 sequences with the final code.
**Inferred intent:** hand in a check that is right, not only one that passes.

### What I did

- Ran the `code-review` skill at medium effort over the branch. It reported three findings, and I fixed all three in `/internal/engine/expression_test.go`:
  - `pair.writeOrder` failed the whole run with `t.Fatalf` on any error of the walk, while its comment said such a write stays loose. The walk repeats each operand's text and arguments in the CASE of its operator, so a long chain of operators could pass SQLite's limit on arguments (32,766) or on the depth of an expression. A walk that SQLite refuses is now loose under "loose, a walk that SQLite refuses"; any other error of the walk still fails the test.
  - A path that forces only the direction (`Engine.SetPath(engine.Path{Backward: true})`) makes a write read backward, and `Engine.Forced` does not report it. I added `Engine.Directed` to `/internal/engine/export_test.go`, and a forced direction is loose like a forced path.
  - A write whose first failure in the walk was a NOT NULL constraint was counted as judged without being compared. Now the engine must give SQLite's `NOT NULL constraint failed` of the walk's column there, and a success or another error fails.
- Recounted both `.tsv` files. The floors stay; the tally of a first failure that came now counts NOT NULL too (130 and 101).
- Ran `go test -count=1 -p 3 -v -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` with the final code. It passed in 15 minutes 22 seconds of wall time (921 s of test time, on a machine with other runs), more than the 6 minutes the brief expected. No statement failed the rules of order. The tallies: 9,169 writes judged, 1,317 whose due first failure came, 283 loose for a text or a record too long, 16 loose for a new key after a change, and none for an unmodelled access, a forced path, or a walk that SQLite refuses.

### Why

The first finding was a real mismatch between the comment and the code, with an input that s4ql accepts. The other two were cases that the tally counted as judged and the judgement did not check.

### What worked

The review's three points were concrete and each fix was small. `TestDifferential`, `TestConn_differential`, and the `TestPair_*` tests pass after them (157 s together).

### What didn't work

`make lint` failed with `Error: parallel golangci-lint is running`, from another run on the machine. `golangci-lint run --allow-parallel-runners` ran, and found one issue, `QF1012: Use fmt.Fprintf(...) instead of WriteString(fmt.Sprintf(...))` in `/internal/sql/stmt/stmttest/arithmetic.go`, which is fixed.

### What I learned

A worktree-isolated agent cannot run a shell command that writes a heredoc outside the worktree or chains several git restores; edits go through the Edit tool and one command per fault.

### What was tricky

Nothing beyond step 1.

### What warrants review

The NOT NULL comparison reads SQLite's error text: `19/1299: ` and the suffix `.` plus the column's name.

### Future work

As in step 1.
