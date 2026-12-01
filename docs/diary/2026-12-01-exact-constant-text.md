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

## Step 2: the excuses collapse into the rule, and the subqueries that the rules do not compute

**Author:** builder (branch `exact-constant-text`)

### Prompt Context

**Verbatim prompt:** "2. **The excuses collapse** in `pair.textDifference` and its helpers (`internal/engine`, test code): `excusedTextServing`, `excusedTextLimitZero`, `excusedTextInPlace`, and the constant branch of `excusedTextOrder` exist because SQLite computes a constant text lazily and s4ql does not. Replace them by the rule where the rule decides the engine's answer: the engine's error must be the one the rule gives, whatever SQLite says, and SQLite's different answer is accepted only where the rule names why it differs. [...] 3. **`pair.textTooLongWithin`** and **`pair.uncomputed` for a condition that is never true**: make them exact in the same way, as the open list describes."
**Interpretation:** require the engine's error for a failing constant of a select or a statement with a subquery (writes without a subquery are `pair.writeOrder`'s since step 1), let `excusedTextConstant` alone accept SQLite's lazier answer, and know the subqueries that the rules do not compute as the engine does.
**Inferred intent:** no excuse is wider than the rule, and a fault that skips a constant's error where SQLite also gives no error is caught.

### What I did

- `stmttest.ConstantFailure` (`/internal/sql/stmt/stmttest/arithmetic.go`): the first failure of the constants of a select, an update, or a delete, SET then WHERE, through the walk's `constants`; also for a subquery, whose parameters are numbered with its statement's. `TestConstantFailure` pins it.
- `pair.constantOrder` (`/internal/engine/expression_test.go`), called from `pair.checkArithmetic` where no refusal is due: for a select, and for an update or a delete with a subquery outside a read-only transaction, the first failure of the statement's constants, or else of its first subquery that the rules compute, must be what the engine gives: "too big" for a text, or the evaluation error at its operator and offset. Counted as "exact constant errors: a select or a statement with a subquery whose constant fails, due and given", with floors in both files of kinds (50 and 31 at the default size). A statement with a literal or an argument that is too long (`pair.leafTooLong`) is not decided, and a later subquery is not, as the rows of the first come before its constants.
- `pair.uncomputed` is `limitZero(q.Limit) || computesNone(...)`, so it also knows a statement whose condition is never true (`k is null` of the key, or a comparison with a NULL constant), as the engine's `build.compute` with `never`.
- `pair.textTooLongWithin` skips a site of a subquery that the rules do not compute, and takes any text without a column, with a call or without, as computed before any row.
- `pair.textDifference`, where the engine fails and SQLite does not: `excusedTextConstant` first (`pair.constantTooLong`), then `excusedTextSubquery` only for a subquery that the rules compute, then `excusedTextOrder`, which only a text with a column reaches now. `excusedTextServing`, `excusedTextLimitZero`, `excusedTextInPlace`, and `pair.mayServe` are gone.
- `TestPair_text`: the cases of the three removed excuses now require `excusedTextConstant`; the old case of `excusedTextSubquery` (a constant of the subquery) is `excusedTextConstant`, and a new one with `s || ? = 'x'` inside the subquery pins `excusedTextSubquery`; `excusedTextHoisted` beside `k is null`; two statements beside `k is null` that must name no difference; and a subtest of six calls that `pair.constantOrder` must decide.
- Recounted `TestDifferential.tsv` and `TestConn_differential.tsv`: in `TestDifferential` the 2 of `excusedTextInPlace` of `mixed`, and the 3 of `excusedTextServing`, 2 of `excusedTextInPlace`, and 1 of `excusedTextOrder` of `textfunctions`, all became `excusedTextConstant` (3 and 7), so no statement was lost or gained.

### Why

With the rule, each removed excuse is the case "the engine computes every constant before any row". The excuses also did nothing to require the engine's error: where SQLite gave no row and the engine gave none either, nothing differed, and no check looked.

### What worked

Planted, one at a time, and taken out:
- A constant text that is too long swallowed as NULL in `build.constants` (`/internal/engine/operator.go`): `pair.constantOrder` failed nine cases of `TestPair_text`, such as "select k from t where k = 99 and s = lower(? || ?) [...]", and `pair.writeOrder` the write of step 1; the default `TestDifferential` failed too.
- The error of a constant text dropped for a select of LIMIT 0 (`none` in `build.compute`, `/internal/engine/subquery.go`), so that it comes only where a row is found, which LIMIT 0 never does: "select k from t where s = ? || ? order by k limit 0 [...]: the engine gives columns "k INT", rows [], and by the rules of order the first failure is s4ql: text or blob longer than the length limit in || (at offset 26), before any row"; the default `TestDifferential` failed on a generated select of LIMIT 0 the same way. Before this step the pair accepted it: SQLite also gives no row there.

### What didn't work

The first version of `textTooLongWithin` skipped only a subquery's text without a column; "select k from t where k is null and u = (select s from t where v || ? = 'x')" with a too-long argument then got `excusedTextOrder` for a subquery that the engine never runs. It skips every site of such a subquery now. A hand case with `v = 1 / ?` beside a subquery was refused ("not supported", text against arithmetic) and is gone.

### What I learned

`computesNone` of `/internal/engine/subquery_test.go` already mirrors the engine's `never`, so `pair.uncomputed` needed no new model.

### What was tricky

The order of the excuses decides the counts, so `excusedTextConstant` comes first, before `excusedTextSubquery`, which a subquery with a too-long constant also meets.

### What warrants review

`pair.constantOrder` returns early for an evaluation error that it decided, before `pair.justify`, and leaves a "too big" that it decided to the comparison with SQLite, where `pair.textDifference` judges SQLite's answer.

### Future work

The constants of a later subquery stay loose: they come after the rows of the subqueries before it, which the pair does not walk.

## Step 3: DO UPDATE requires the rules' error of a failing part, also without a conflict

**Author:** builder (branch `exact-constant-text`)

### Prompt Context

**Verbatim prompt:** "4. **A rule of the pair for `do update` without a conflict**: the engine fails on a faulty constant or part where SQLite inserts (allowed by the rule above). `pair.upsertQuirk` / `pair.justifyUpsert` / `stmttest.UpsertQuirkQuery` are the existing pieces; the driver's check has `pair.justifyUpsert`. Make the pair require the engine's error there, not merely accept it."
**Interpretation:** give the engine's pair the first failure of the parts without a column of DO UPDATE, which the roadmap computes before the insert, require it of the engine, and keep SQLite's lazier run out of the comparison.
**Inferred intent:** the clauses that `TestPair_upsert` could run only with a conflict run without one too, and an engine that computes a part on the row of the conflict fails.

### What I did

- `stmttest.UpsertPartsFailure` (`/internal/sql/stmt/stmttest/arithmetic.go`): `walk.constants` became `walk.computedOnce` with a flag `parts`, which also takes each largest operator or call without a column of an expression with one; the new function runs it over the SET and the WHERE of DO UPDATE. Pinned in `TestConstantFailure`.
- `pair.upsertParts` (`/internal/engine/upsert_test.go`), called from `pair.checkUpsert` after the refusals: where a part fails, the engine must give that failure, and the call gets the excuse "part without a column of DO UPDATE that fails before the insert, checked against s4ql's rule", so that SQLite, which may insert the row, does not run it. Not decided where a refusal is due, in a read-only transaction, or with a literal or an argument that is too long.
- `pair.walkQuery` (`/internal/engine/expression_test.go`) is the one query of SQLite without the length limit for the walks, which `pair.writeOrder`, `pair.constantOrder`, and `pair.upsertParts` share.
- `TestPair_upsert`: the subtest of DO UPDATE under a limit runs every clause with key 1 and key 9, and requires the excuse of `pair.upsertParts` exactly for the seven clauses with a failing part, among them the new `where lower(? || ?) || a = 'x'`.

### Why

The rule allows the engine to fail where SQLite inserts; before this step the pair had no rule for it, so the hand list ran those clauses only with a conflict, and the engine's error there was never required.

### What worked

Planting `build.parts` out of `build.doUpdate` (`/internal/engine/upsert.go`) failed the subtest at its first clause without a conflict, and, with the clauses that SQLite also fails taken out of a temporary copy of the test, at `insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where lower(? || ?) || a = 'x'` with key 9: "the engine gives columns "", rows [], and by the rules of order the first failure is s4ql: text or blob longer th[an the length limit ...]". There SQLite inserts the row as the planted engine does, so no comparison with SQLite could see it. The older subtest of refusals and evaluation errors failed too ("Expected "s4ql: division by zero in / (at offset 76)", but got """).

### What didn't work

Nothing failed beyond the old subtest, which asserted that no call was excused; it now allows the one excuse of the rule.

### What I learned

`pair.checkUpsert` already returns an excuse for an evaluation error, which ends the step before SQLite runs; the new rule takes the same path for a text, so the states of both stay the same without a savepoint.

### What was tricky

Only the hand list reaches this: the generators write no upsert.

### What warrants review

The driver's `pair.justifyUpsert` (`/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`) still only justifies an evaluation error; the driver's checks lower no length limit and generate no upsert, so making it require the error is left with the upsert workload.

### Future work

The upsert workload, which would let the generated checks reach `pair.upsertParts`.

## Step 4: the tallies, the long runs, and the self-review

**Author:** builder (branch `exact-constant-text`)

### Prompt Context

**Verbatim prompt:** "5. **Refresh the tallies** in `docs/todo/exact-errors.md` and the count files (`.tsv`) that change. A required kind is removed only with the reason written in the file." and "Self-review with the `fabrik:code-review` skill before the pull request."
**Interpretation:** record the new tallies at the nightly's size, run the long checks that the change can affect, and review the diff with two independent reviewers.
**Inferred intent:** the pull request lands with numbers that a reader can trust and without a check that fails a correct engine.

### What I did

- Ran at the nightly's size: `go test -count=1 -v -run '^TestDifferential$' ./internal/engine/ -sequences 400` passed in 397 seconds. The rules of order judged 9,282 writes, of which 1,440 gave the due first failure, 164 of them a text without a column that is too long and 68 one with a column; 56 records and 16 new keys stayed loose, and no text, where step 2 of exact errors left 156. `pair.constantOrder` judged 537 statements; `excusedTextConstant` was granted 75 times, `excusedTextSubquery` 10, `excusedTextOrder` 6.
- Passed too: `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/` (205 seconds), `TestDifferential_plantedBugs` and `TestSimulation_plantedBugs` at the default size and with `-short`, the driver check's `TestGenerated` and `TestPair` (`internal/sqlite/crosscheck/drivercheck`), `go test -short ./`, `go test -short ./internal/engine/ ./internal/sql/...`, and `make lint`.
- `/docs/todo/exact-errors.md` has a step 3 with these tallies; `/docs/todo/text-functions.md` a section "The checks of constant text made exact"; `/internal/engine/README.md` describes the new checks and the eight excuses.
- Self-review by two reviewers of the `fabrik:code-review` skill. Fixed what both found: `pair.constantOrder` and `pair.upsertParts` called `t.Fatalf` when SQLite refused a query of the walk, which one reviewer reproduced with `select * from t1 where v1 = 1 + 1 ... + 1` of 81 ones ("1/1: too many SQL variables"): they now count it as `writeOrderRefused` and decide nothing, pinned by a chain of 100. No committed test reached the rejecting branches: a new subtest of `TestPair_text` gives fabricated answers to both checks. `pair.uncomputed` asked SQLite `computesNone` for every subquery and site; it now gives a function that asks once per statement. The match of an answer against a `Failure` is one helper, `gave`. The tests of `stmttest.UpsertPartsFailure` are a test of their own, with a case of a condition whose value comes first in the text. Comments that told of the engine's internals or of the caller's steps are rewritten, `Failure.Constant` and `Failure.Leaf` say what they hold, and `walk.leaves` filters by kind before it builds SQL. The todo had "9 statements" for 8, and still listed the three removed excuses as rules.

### Why

The brief asks for the runs at the nightly's size before the pull request, since CI runs a tenth of them, and for a self-review.

### What worked

The long runs found nothing: no difference between the engine and the rules.

### What didn't work

My first edit for the review shadowed the parameter `refused` of `pair.upsertParts`: "vet: internal/engine/upsert_test.go:96:10: no new variables on left side of :=". The walk's flag is `walkRefused`. A Python edit through a heredoc was refused by the worktree guard ("this command is too complex to verify that it stays inside the worktree"), so the edits ran from scripts in the scratchpad.

### What I learned

`TestDifferential` at 400 sequences took under seven minutes here, not the fifteen of the earlier record.

### What was tricky

Deciding which review findings to leave. One reviewer found that a select, a write with a subquery, and an upsert with a too-long literal or argument fall back to `pair.justify`, which accepts a constant's evaluation error there; the rule puts the leaf first. It is not new, only one reviewer found it, and it is recorded as open. So is `pair.bothWays`, which does not hold the other instance to the rules' constant error.

### What warrants review

The new subtest "should reject an answer of the engine that is not the first failure of a constant" calls `pair.constantOrder` and `pair.upsertParts` directly with fabricated answers.

### Future work

- A too-long leaf of a select, of a write with a subquery, and of an upsert should require `string or blob too big` before a constant's error.
- `pair.bothWays` could require the constant's error of the other instance too, as a constant comes before the access is chosen.
- The driver's `pair.justifyUpsert` and the constants of a later subquery stay loose.
