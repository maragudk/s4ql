# Exact errors

The piece of work that makes the checks judge which evaluation error a statement gives exactly, by s4ql's rules of order, where they accepted any error that SQLite's result of the failing operator justifies. The rules are in [the roadmap](../roadmap.md#order-of-rows-and-expressions), and the spec says since 2026-11-30 that an outcome that depends on the order is judged as SQLite's for that order.

## Step 1: an update and a delete without a subquery in the engine's pair (builder exact-write-errors, branch `exact-write-errors`)

### Built and tested

- **`stmttest.FirstFailure`**, in `internal/sql/stmt/stmttest/arithmetic.go` beside `Justify`, gives the first failure of an update or a delete without a subquery by the rules of order: the expressions without a column, those of SET and then of the WHERE; then the rows of the access forward, by the key of its index and then the primary key, or the primary key; on each row the conditions in the order of the text, both sides of each and then the comparison, up to the first that is not true; within an expression each operator after its left and then its right operand. A delete and an update that sets a column of the primary key or of the index that it reads by, or has RETURNING, evaluate the WHERE of every row first, and the update then changes the rows in the order of the primary key; another update changes its rows in one pass, in the order of the key of its access. A change computes the values of SET in the order of the text and then checks NOT NULL of the columns that it sets, in the order of the table, where a value has a column; where none has, a NULL for a column that does not take it fails on the first row that the WHERE holds for. `TestFirstFailure` pins each rule on a real SQLite.
- **The walk asks SQLite three queries, not one per row and operator.** One computes the expressions without a column in a CASE. One gives, for each row of the access in its order, the code of the first operator that fails in its WHERE, or that the WHERE holds, or not. One gives, for each row in the order of the change, the code of the first failure of its change. A code is eight times the number of the step plus the kind (four times before `randomblob` added a fourth kind, on 2026-12-04). Neither query puts a whole row in a record, which could be longer than the length limit: a first version numbered the rows with a window over `*` and failed on the rows of texts near the limit.
- **`pair.writeOrder`**, in `internal/engine/expression_test.go`, judges with it in `pair.checkArithmetic`, before `pair.justify` and `pair.due`. An evaluation error of the engine must be the walk's first failure, of its kind, at its operator, at its offset, which is all that the message tells: two rows that fail at one operator with one kind are not told apart. Where the walk finds a first failure, the engine must give it, and no other error and no success: an evaluation error as above, or SQLite's `NOT NULL constraint failed` of the walk's column. The access is the model's, `stmttest.ChosenAccess` of `pair.modelAccess`, split out of `pair.accessRange`.
- **The walk runs without the length limit** (`oracle.unlimited`). The limit of 1,000 bytes of half the sequences bounds the text of a statement too, and the walk's queries are longer; a text that is too long is judged by the rules of text.
- **Without the model's access,** or with a path that the test forces, the walk still decides an expression without a column that fails, which comes whatever the access, and gives `stmttest.ErrNoAccess` otherwise.
- **`writeOrderCases`** in `arithmeticCases` of `TestPair_arithmetic`: seven writes on the rows of `arithmeticRows`, in a transaction that is rolled back, each with two rows or two operators that fail with different errors. Each of the five planted faults below fails one of them.
- **Tallies with floors**, a third of the totals of the first recount of 2026-12-01: "exact write errors: an update or a delete judged by the rules of order", 907 in `TestDifferential` (floor 302) and 540 in `TestConn_differential` (floor 180); "exact write errors: the first failure by the rules of order, due and given", 97 (floor 32) and 96 (floor 32), evaluation errors alone then, and 130 and 101 since it counts a first NOT NULL that came too; and the loose case of a text or a record too long, 38 in `TestDifferential` (floor 12). `TestPair_arithmetic` requires the first two once. The tally "arithmetic of a write whose evaluation error the model's access judges" of `pair.justify` is reached by none of the generated tests any more, and its floors are removed from both files of kinds.

### Decisions

- **The kind of a quirk is read from SQLite's result with the operands,** as the evaluator gives it: a division by an integer or a real 0 is a division by zero; a real from two integers is an overflow; NULL or an infinity from two operands that are not NULL is otherwise a result that is not finite, as for `9e999 - 9e999`, which SQLite gives as NULL. `stmttest.Quirk`, which `Justify` uses, takes NULL from any operator for a division by zero; the walk does not. A real column holds no infinity in s4ql, so the case is not reached.
- **The rows of the two queries are matched by their primary key,** as SQLite prints it; s4ql's tables have one column of the key.
- **The planted bugs needed no change of their lists:** `TestDifferential_plantedBugs` and `TestSimulation_plantedBugs` pass at the default size and under `-short`.

### What the planted faults showed

Each was planted in the engine in turn and taken out again, and `TestDifferential` and `TestConn_differential` ran at the default size, and `TestPair_arithmetic`:

| Fault | `TestDifferential` | `TestConn_differential` | `TestPair_arithmetic` |
|---|---|---|---|
| (a) a write reads its access backward | none | 1 sequence | the hand-written case |
| (b) the values of SET in reverse | none | 1 | generated and hand-written |
| (c) the conditions of a WHERE in reverse, in writes alone | none | 1 | generated and hand-written |
| (d) the right operand before the left, in writes alone | none | none | generated and hand-written |
| (e) an update that evaluates every WHERE first changes in one pass | none | none | generated and hand-written |

Planted in selects too, (c) and (d) are found by the other checks of selects first. The generated sequences rarely hold a write whose rows or operators fail with different errors, which a fault of order needs to show: the hand-written cases close it for now, and a generator aimed at such writes is open below.

### Kept loose, each counted

Each is judged by `pair.justify` and `pair.due` as before, behind a named tally. At the nightly's size, 400 sequences of each profile of `TestDifferential`, which passed on 2026-12-01 in 15 minutes, the rules of order judged 9,169 writes, of which 1,317 gave the first failure that was due; 283 wrote a text or a record too long (the tally that step 2 replaces) (24 of `mixed`, 23 of `arithmetic`, 5 of `several`, 231 of `textfunctions`), 16 met a new key after a change, and none had an access that the model does not take, a forced path, or a walk that SQLite refuses.

- **A write that gave `string or blob too big`** ("loose, a text or a record too long"): 38 in `TestDifferential` at the default size, 4 of `arithmetic` and 34 of `textfunctions`, and none in `TestConn_differential`. Which text comes first is the rules of text's, which the roadmap marks open; the text checks (`pair.textDifference` and its excuses) are untouched. The walk models no text that is too long, and no record that is too long. Replaced in step 2, since it hid every fault of order in such a write.
- **An update that sets the key and gave `UNIQUE constraint failed` after it changed a row before the walk's first evaluation error** ("loose, a new key that may meet another before the evaluation error"): the walk does not look up the new keys. Once in the generated calls of `TestPair_arithmetic` and once in `TestConn_differential` at the default size, below the three times that a floor needs.
- **A write whose access the model does not take, and whose expressions without a column do not fail** ("loose, an access that the model does not take"): none at the default size. A constant that SQLite cannot give a value of one row, as one that overflows, fails in s4ql before any row, which the walk decides.
- **An instance that reads by a path or in a direction that the test forces** ("loose, a path that the test forces"): `-scanall` and `Engine.SetPath`, which the generated tests do not use. A forced backward direction makes a write read backward, so `Engine.Directed` in `export_test.go` reports it beside `Engine.Forced`.
- **A write whose walk SQLite refuses** ("loose, a walk that SQLite refuses"): none at the default size. The walk repeats the text of each operand in the CASE of its operator, so a long chain of operators can pass SQLite's limits on the number of arguments or the depth of an expression where the statement itself does not. Any other error of the walk fails the test.

### Open

- **The generated workload rarely shows a fault of order in a write.** None of the five faults above fails `TestDifferential` at the default size. A generator of writes whose SET or WHERE fails at different operators, or with different kinds, on different rows of the access would raise it, and would move the digests of the profiles that it touches.
- **Selects, statements with a subquery, upserts, and several statements in one `Exec`** are judged by `stmttest.Justify` and `JustifyWithin` as before, through `pair.justify`: a select also where the other instance reads by another path; the error of a statement of `ExecAll` in `several_test.go`; and an upsert by `pair.upsertQuirk`. A select needs the direction that the engine drew; a subquery needs its value in the walk's access.
- **The simulation** (`run.arithmetic` in `simulation_test.go`) and **the driver check** (`pair.checkEvaluation` in `drivercheck_test.go`) use `stmttest.Justify` and have no model of the access. `stmttest.FirstFailure` takes the access and SQLite's rows through a function, so either could use it once it has a model of the access.
- **The length of a record and the uniqueness of a new key** of an update are not in the walk exactly. Since step 2, a record is bounded from above, and a text with a column that is too long is a step.

## Step 2: the fixes of the independent review (builder exact-write-errors-fixes, branch `exact-write-errors`)

The review of 2026-12-01 found that the exemption of `string or blob too big` depended only on the engine's answer, and hid a fault of order: with writes planted to read backward, `update m set s = s || s where i + 1 > 0` on the rows `(1, 9223372036854775807, 'x')` and `(2, 0, <600 y>)` under a limit of 1,000 gave "too big" from row 2 instead of the overflow of row 1, and passed.

### Built and tested

- **A concatenation and a call with a column are steps of the walk.** `stmttest.FirstFailure` takes the length limit, and a step fails as `expr.ErrTooLong` where SQLite would allocate more than the limit: a concatenation the bytes of its result, `lower` one byte more than its argument, and `hex` twice its argument and one byte more, as the evaluator's README says. The lengths are bytes, `length(cast(... as blob))`, not characters. Steps without a column are not added: when a text without a column is computed is open.
- **`FirstFailure` gives a `stmttest.WriteWalk`:** the first failure, and two reports that depend on the statement and the rows, not on the engine's answer. `LongText`: a literal, an argument, or a concatenation or a call without a column, also inside an expression with a column, is longer than the limit. `LongRecord`: a row that the update changes before the first failure, or any where none fails, has a new record that may be longer than the limit: its values with the most that SQLite's record spends on each (9 bytes for the type and length, 8 for a number) and 9 for the length of the header.
- **`pair.writeOrder` judges `string or blob too big` like any failure.** It is due and given where the walk's first failure is a text that is too long ("exact write errors: a text with a column too long, due and given"). The message names no operator, so it is not checked further. Otherwise it is loose only where `LongText` holds ("loose, a text without a column too long") or `LongRecord` holds ("loose, a record that may be too long"), and fails the test where neither does. A first failure of a text that is too long that the engine does not give fails the test as any due failure does.
- **Hand-written cases.** `TestFirstFailure` pins the lengths of each operation at the limit and one byte from it, bytes against characters, and both reports. `TestPair_arithmetic` has a limited instance with the review's statement, a condition with a column before a too-long text, a too-long text that comes, and one write of each loose case. `writeOrderCases` has a constant of SET against one of the WHERE, a part without a column inside an expression with a column, the values of SET before NOT NULL, a change in one pass before the WHERE of the next row, and the review's three statements of a NULL constant in SET.
- **The roadmap** states that a NULL constant of SET fails once the update finds a row only where no value of SET has a column, and is checked with NOT NULL of each row otherwise; what finding a row means; and that a part without a column inside an expression with a column is computed with it on each row. Each clause was checked against the engine first.

### What the planted faults showed

Each was planted in the engine in turn and taken out again:

| Fault | Where | Caught by |
|---|---|---|
| Writes read backward | `Engine.reading`, `case !query` | The review's statement in `TestPair_arithmetic`: "the engine gives 18/18: string or blob too big, and by the rules of order the first failure is s4ql: integer overflow in + (at offset 30)" |
| Conditions last to first | `filter.holds` | `delete from m where i + 1 > 0 and hex(s) = 'a'`: "too big", where the overflow at offset 20 was first |
| The constants of WHERE before those of SET | `build.change` | `update n set j = 9223372036854775807 + 1 where k > 10 / (1 - 1)`: the division by zero at offset 51, where the overflow at 17 was first |
| NOT NULL after each value of SET | `update.newRow` | `update n set u = i + 0, j = 10 / (k - k) where k = 6`: NOT NULL of `n.u`, where the division by zero at 28 was due |
| Every WHERE first in a one-pass update | `build.changeOrder` | `update n set j = 10 / (k - 1) where 10 / (k - 2) <> 0`: the division by zero at 36, where that at 17 was first |

The right operand before the left, where the right is the too-long text, cannot be shown: s4ql refuses text in arithmetic, so no operator has an arithmetic operand and a text operand, and two too-long texts give the same message.

### Kept loose, each counted

At the default size of `TestDifferential`, the 38 writes that gave `string or blob too big` before this step are now 10 judged texts with a column, 15 texts without a column that are too long, and 12 records that may be too long; `TestConn_differential` lowers no limit and has none. At the nightly's size, 400 sequences of each profile, which passed on 2026-12-01 in 14 minutes, the rules of order judged 9,240 writes, of which 1,388 gave the first failure that was due; 71 of those were a text with a column that is too long. Left loose were 156 texts without a column that are too long and 56 records that may be too long, 212 in all, where step 1 left 283 loose; no walk was refused.

- **A text without a column that is too long.** The walk does not model it, so it may come before the walk's first failure. Since 2026-12-01 the roadmap computes it as every other constant, and making the walk exact is open in [text-functions.md](text-functions.md#constant-text-by-s4qls-own-rule). Most are a concatenation of two arguments of 600 bytes, or an argument longer than the limit.
- **A record that may be too long.** The walk does not compute SQLite's record, and its bound is up to about 9 bytes for each column above it. A write whose real record fits the limit and whose bound does not is left loose too.

### Open

- **The message of `string or blob too big` names no operator,** so two texts that are too long on one row or on two are not told apart. The engine drops the `*expr.Error` when it turns `expr.ErrTooLong` into SQLite's error (`fromExpr`); keeping it in the chain would let the check compare the operator and the offset.

## Step 3: a text without a column is a step (builder exact-constant-text, branch `exact-constant-text`)

The rules of order compute a text without a column as every other expression without a column since 2026-12-01 ([text-functions.md](text-functions.md#the-checks-of-constant-text-made-exact)), so the walk now knows its place.

### Built and tested

- **`stmttest.FirstFailure`** makes a concatenation and a call without a column a step: among the expressions without a column, before any row, in one sequence with arithmetic, and as a part of an expression with a column, on each row before the operator that holds it. A literal or an argument longer than the limit fails before anything (`Failure.Leaf`). `WriteWalk.LongText` is gone, and so is the loose kind "exact write errors: loose, a text without a column too long": its writes are judged, as "exact write errors: a text without a column too long, due and given", which takes over its floor in `TestDifferential.kinds`.
- **`pair.constantOrder`** judges what `pair.writeOrder` leaves: a select, and an update or a delete with a subquery outside a read-only transaction, must give the first failure of its expressions without a column, `stmttest.ConstantFailure`, or else of those of its first subquery that the rules compute, before anything of its rows. Kind "exact constant errors: a select or a statement with a subquery whose constant fails, due and given": 50 in `TestDifferential` and 31 in `TestConn_differential` at the default size, floors 16 and 10.
- **`pair.upsertParts`** requires the failure of the first part without a column of DO UPDATE, `stmttest.UpsertPartsFailure`, before the insert, with a conflict and without one. Only `TestPair_upsert` reaches it, as the generators write no upsert.

### Kept loose, each counted

At the nightly's size, 400 sequences of each profile of `TestDifferential`, which passed on 2026-12-01 in 7 minutes, the rules of order judged 9,282 writes, of which 1,440 gave the first failure that was due: 164 a text without a column that is too long, and 68 one with a column. Left loose were 56 records that may be too long and 16 new keys that may meet another before the evaluation error; no text is loose any more, where step 2 left 156. `pair.constantOrder` judged 537 selects and statements with a subquery.

- **A record that may be too long** and **a new key that may meet another**, as in steps 1 and 2.
- **The constants of a later subquery** than the first that the rules compute: the rows of the subqueries before it come first, and the pair does not walk them.
- **A statement with a literal or an argument that is too long** (`pair.leafTooLong`): `pair.constantOrder` and `pair.upsertParts` decide nothing there, and the statement falls back to `pair.justify`, which accepts a constant's evaluation error. It was 10 statements at the default size of `TestDifferential`: 1 of `mixed`, 1 of arithmetic, 1 of several statements, and 7 of `textfunctions`. A planted engine that gave a leaf's error after the constants' errors passed on `select k from t where n = 1 / ? and u = ?` and on `update t set n = 1 / ? where u = (select s from t where v = ?)`. See the open items of [text-functions.md](text-functions.md).

### Open

- **The driver's check** (`pair.justifyUpsert` and `pair.checkEvaluation`) still justifies an evaluation error by SQLite's result alone. It lowers no length limit, so the rules of text do not reach it.
