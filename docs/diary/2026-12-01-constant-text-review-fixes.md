# Diary: the fixes after the review of constant text (PR #262)

Pull request #262 gives a text without a column the rule of every other expression without a column: computed once, before the access and before any row. An independent review (`/Volumes/990/s4ql/constant-text-review-2026-12-01.md`) found nothing to fix in the production engine, but a hole in the excuses of the differential pair, and one case where s4ql and SQLite leave different tables after an upsert. The lead decided on both fixes; this diary continues the work of `docs/diary/` on the branch `constant-text`, in a file of its own.

## Step 1: close the third hole in the excuses of text

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "Close the third hole in the excuses. In `pair.textDifference` (`internal/engine/expression_test.go`), in the branch where SQLite fails and the engine does not, no excuse checks whether the statement holds a text without a column, too long on its own, that the rule computes before any row. [...] **The fix:** at the top of that branch, name no excuse (return \"\") when some site of `stmttest.ArithmeticSites(s)` is a text without a column, too long on its own, outside a subquery that `p.uncomputed` skips. That is the loop that already grants `excusedTextConstant`, so one helper serves both branches. Pin every statement above in the subtest \"should name no difference\" of `TestPair_text`. **Prove it:** take the fix out and show that the new pins fail; put it back."
**Interpretation:** factor the loop that grants `excusedTextConstant` into a helper, call it at the top of the laxer branch, and pin the review's eight statements.
**Inferred intent:** the pair must not accept an engine that wrongly gives no row where the rule says it must fail.

### What I did

Added the eight statements of the review to "should name no difference where the cause that a rule names is not there" in `TestPair_text`, ran them before the fix, then added `pair.constantTooLong` in `/internal/engine/expression_test.go` and called it in both branches of `pair.textDifference`. Commit ff2cd184.

### Why

By the rule, a statement with such a text fails in the engine whatever the rows, so an empty answer from the engine there is a fault, and no excuse may name it.

### What worked

The red run, with the subtest's `is.Equal` turned into `t.Errorf` for the run only, showed all eight pins failing, each with the excuse the review predicted: three as `excusedTextNull`, two as `excusedTextHoisted`, two as `excusedTextPart`, and one as `excusedTextPropagated`. With the fix all of `TestPair_*` passed, and `TestDifferential` at default size passed with its pinned counts unchanged, as expected: the real engine fails on these statements, so the laxer branch was never reached in the generated runs.

### What didn't work

The first run of the pins stopped at the first case, because `is.Equal` stops the test: `expression_test.go:2758: Expected "", but got "comparison with NULL, which makes the engine read no row, beside a text that SQLite finds too long"`. To show each pin fail I swapped in `t.Errorf` for one run and restored the file from a copy.

### What I learned

The laxer branch of `textDifference` is gated on `p.i.changes == 0` for a write, and the setup of `TestPair_text` leaves the count at 1 from its inserts, so the delete and update pins would not have reached the branch at all. The subtest now steps `delete from e`, which changes nothing, before each call.

### What was tricky

Seeing that the write pins would have passed for the wrong reason (the gate on the count of changes) without the extra step.

### What warrants review

That `constantTooLong` skips only subqueries that `pair.uncomputed` names (LIMIT 0), which is the same blind spot `excusedTextConstant` had: a subquery beside a condition that is never true is still treated as computed. That leans strict (names no excuse), so it cannot hide a fault.

### Future work

None beyond the open item on uncomputed subqueries already in `docs/todo/text-functions.md`.

## Step 2: compute every part without a column of DO UPDATE before the insert

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** "In `do update`, compute every part without a column before the insert. [...] The rule, which goes into the roadmap's section in its style: **in `do update`, every part without a column of `set` and of `where` is computed before the insert, in the order of the text, in one sequence with its expressions without a column; an error of one fails the statement before it changes anything, whether or not a row has the key.**"
**Interpretation:** a walker in `build.doUpdate` that binds and computes, in text order, every largest subtree without a column of SET and WHERE, before the insert; hand tests; two plants; run the part clauses in the pair without a conflict.
**Inferred intent:** remove the one case where s4ql and SQLite leave different tables, with an error where SQLite gives an answer as the only allowed difference.

### What I did

Added `build.parts` in `/internal/engine/upsert.go`: it collects each expression of SET and both sides of each condition of WHERE, walks to the largest operator or call without a column (a literal or parameter alone is skipped, since its length is checked at bind and it computes nothing), sorts the parts by `Span.Start`, and binds and computes each against the combined table. `build.doUpdate` calls it after the type refusals and before `update.evalConstants` and `build.constants`, which then compute nothing new. A new subtest of `TestEngine_upsert` pins the reproduction, arithmetic parts, the order, a read-only and a write transaction; the old subtest's part cases now fail without a conflict too; `TestPair_upsert` runs `set a = ? || ? || a` and `where ? || ? || a = 'x'` without a conflict; the root package's `TestText` pinned the old insert and now pins the error. Commits bc24f586 and d798f069 (documents).

### Why

Before, `insert ... on conflict (k) do update set u = ? || ? || excluded.u` without a conflict inserted the row in s4ql, where SQLite fails with `string or blob too big` and inserts nothing, so the tables differed afterwards.

### What worked

Sorting the parts by their span gives the order of the text across SET and WHERE, also for a condition whose value comes first in the text, without tracking it. The two plants each failed as required: without the call of `build.parts` the reproduction failed in both subtests that have it (`upsert_test.go:864: Expected "18/18: string or blob too big", but got "columns "", rows []"`); with WHERE's parts before SET's, `set a = ? || ? || a where m = (2 / ?) + m` gave `evaluation error` in place of `string or blob too big`, beside two older order cases.

### What didn't work

- My first try at the second plant cast every value of SET to `*Arithmetic` and panicked: `panic: interface conversion: engine.Expr is *engine.Integer, not *engine.Arithmetic`. The working plant walked WHERE before SET and skipped the sort.
- I first expected the offset of the division in `set m = (2 / ?) + excluded.m` at 81; it is 71.
- I checked `i.changes == 0` after an evaluation error; the engine leaves the count of the last write there (1), as for every evaluation error, and only `string or blob too big` sets it to 0. The arithmetic and order cases now check the table instead.
- The oracle's rows print text quoted and NULL as `null`, so the expected rows read `"\"1\",\"p\",null"`.
- `go test -short .` failed in `TestText`: `conn_test.go:3228: Expected nil error, but got "string or blob too big"`, the old answer pinned; adapted.

### What I learned

SQLite's answers for the new cases, under a limit of 1,000 with arguments of 600 bytes: the concatenation parts fail in SQLite with and without a conflict, as in s4ql; `set m = (2 / ?) + excluded.m` with 0 inserts the row without a conflict and sets `m` to NULL with one (1 change each), where s4ql gives the division by zero.

### What was tricky

The part is computed again on the row of the conflict. That is harmless (the first run would have failed already), and avoids plumbing to store values.

### What warrants review

That `build.parts` leaves nothing out: a condition's `Expression` and its `*Arithmetic` value are walked; a `Column` alone or a literal value is no part; subqueries are refused in DO UPDATE by the statement pass.

### Future work

Open in `docs/todo/text-functions.md`: the order of the type refusal of SET, and the general rule for parts in every statement.
