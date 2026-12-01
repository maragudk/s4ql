# Diary: the generated checks judge a text without a column exactly

Since the step "Constant text by s4ql's own rule" (`/docs/todo/text-functions.md`), the engine computes a text without a column as every other expression without a column: once, before the access and before any row, SET first, then WHERE, then each computed subquery, in the order of the text, in one sequence with arithmetic. The checks still treated it loosely: the walk of `stmttest.FirstFailure` left it out of its steps, and `pair.textDifference` had excuses that exist because SQLite computes such a text lazily. This piece of work makes the checks judge it by the rule. Test code and docs only.

## Step 1: a text without a column is a step of the walk

**Author:** builder (branch `exact-constant-text`)

### Prompt Context

**Verbatim prompt:** "You make the generated checks of s4ql's SQL engine judge a text without a column exactly, now that the engine computes it by one rule. Test code and docs only: if you find that the engine must change, stop and report. [...] 1. **`stmttest.FirstFailure` takes a constant text as a step** (`internal/sql/stmt/stmttest/arithmetic.go`, `WriteWalk`): today a text without a column that is too long makes the walk loose (`LongText`; the tally in `exact-errors.md` says 156 of 400 sequences). Under the rule it is a step in the constant sequence with a known place, so `pair.writeOrder` (`internal/engine/expression_test.go`) can require the engine's error exactly. Do the same for whatever else is loose only because a constant text was not a step."
**Interpretation:** make the walk model a too-long text without a column (and a too-long literal or argument) at its place, drop `WriteWalk.LongText`, and have `pair.writeOrder` require the engine's error there.
**Inferred intent:** no write that fails with `string or blob too big` is left loose because of a constant text, so a fault in the order of constants is caught.

### What I did

- `/internal/sql/stmt/stmttest/arithmetic.go`: `walk.quirkCode` makes a concatenation and a call a step whether or not it has a column. In `walk.constants` that puts a whole text without a column in the one CASE of the constants, in the order of the text with the arithmetic; in `walk.where` and `walk.set` it puts a part without a column of an expression with a column on each row, before the operator that holds it. `walk.longText` became `walk.leaves`, which gives a `Failure` with the new field `Leaf` (and `Constant`) for the first literal or argument longer than the limit, before any constant, as the engine refuses an argument when it binds it and a literal when it binds its expression or measures it alone. `WriteWalk.LongText` is gone.
- `/internal/engine/expression_test.go`: `pair.writeOrder` lost both branches of `writeOrderLongText`; a `string or blob too big` whose walk's first failure is a constant text or a leaf counts as the new kind `writeOrderConstantTooLong` ("exact write errors: a text without a column too long, due and given"). The limited subtest of `TestPair_arithmetic` gained `delete from m where i + 1 > 0 and s = ? || ?` (the constant before the overflow of row 1), `delete from m where k = 99 and s = lower(? || ?)` (an access that reads nothing), and the two orders of SET and WHERE with text against arithmetic.
- `TestFirstFailure` has eight new cases for these, replacing the three that asserted `LongText`.
- `/internal/engine/testdata/reached/TestDifferential.kinds`: the floor of "loose, a text without a column too long" is renamed to the new kind, with the reason; `TestDifferential.tsv` recounted (`S4QL_RECOUNT=1 go test -count=1 -run '^TestDifferential$' ./internal/engine/`): the 15 loose writes of `textfunctions` are now 15 judged and due-and-given, and one more write of `arithmetic` is judged.

### Why

The rule fixes the place of a constant text, so the walk can know it. While it did not, any write with such a text that gave "too big" was loose, which hid a fault of order: an engine that computed WHERE's constants before SET's passed `update m set i = 1 / ? where s = ? || ?`.

### What worked

Planting the constants of WHERE before those of SET in `build.change` (`/internal/engine/operator.go`) failed the new hand case: "the engine gives 18/18: string or blob too big, and by the rules of order the first failure is s4ql: division by zero in / (at offset 17), before any row". The old check took the same statement as loose (`LongText`). The default `TestDifferential` caught the fault too, but on an arithmetic statement that the old check also caught.

### What didn't work

My first hand cases used `1 / 0` with literals, which the statement pass refuses: "s4ql: not supported: division by zero (at offset 21)". They use `1 / ?` with 0 now.

### What I learned

The 15 writes left loose at the default size all gave the error that the rule gives; none was wrong. The record check (`LongRecord`) stays loose, as it was.

### What was tricky

A part without a column inside an expression with a column, such as `? || ?` in `s || (? || ?)`, is now the failing step on the row, not the outer concatenation. The message of "too big" names no operator, so the pair cannot tell them apart, but the walk's `Failure` is now the true one.

### What warrants review

`walk.leaves` measures every literal and argument of SET and WHERE, also those inside an expression with a column, in the order of the text. The engine checks arguments before literals; the message names neither, so the order among leaves does not matter to the pair.

### Future work

Steps 2 to 5 of the brief: the excuses of `pair.textDifference`, `pair.textTooLongWithin` and `pair.uncomputed`, the rule of DO UPDATE without a conflict, and the tallies.
