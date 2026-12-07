# Review of PR #267, `exact-constant-text` (head b0bea404)

Reviewer: independent sub-agent, 2026-12-01. Nothing fixed, pushed, or commented. Engine unchanged by the PR, confirmed (`git diff origin/main...HEAD` touches tests, testdata, and docs only).

## Verdict

Merge as is. No finding must be fixed before merging. The new checks require the rule's first failure, derived from SQLite and the walk, never from the engine's answer. Each fault that the PR claims to catch was caught by the check it names, because of the fault. What gets through is either already recorded as open by the builder, or allowed by the spec ("SQLite's answer or an error"). The doc findings below are small and can go in a follow-up.

## Findings

### Low: `excusedTextConstant` accepts a later subquery's constant whatever the earlier subqueries' rows give (record as open; widen the existing open item)

- `pair.textDifference` / `pair.constantTooLong` (`internal/engine/expression_test.go`) count a too-long text without a column in any computed subquery, not only the statement's own and the first computed subquery's. By the roadmap, a later subquery's constants come after the rows of the subqueries before it. So an engine that gives that constant's `string or blob too big` before the first subquery's row error, or where an earlier subquery's failure should have stopped it, gets the excuse whenever SQLite gives no row.
- Planted fault 7b (every subquery's constants computed before any subquery reads a row) passed everything: the hand tests of the pair and of the engine (`TestEngine_*` has no pin of this order either), `TestDifferential`, `TestSimulation`, and the driver's `TestGenerated`. Probe: `select k from t where u = (select s from t where n > 0) and v = (select s from t where v = lower(? || ?))` on two rows with `n = 1`. By the rule, the first subquery fails at its second row before the second subquery's constant is computed. The planted engine gives `string or blob too big`, and the pair accepts it.
- The builder recorded "the constants of a later subquery stay loose" as open (text-functions.md, exact-errors.md). That item covers `pair.constantOrder` not deciding. It does not say that the excuse grants it, or that no hand test of the engine pins the order. Suggest one line in the open item, and a `TestEngine_subquery`/`TestEngine_text` pin of "a later subquery's constants after the first's rows". In practice it matters little: the generator reached the shape 0 times at the default size (measured with a temporary counter).

### Low: an engine that computes a subquery the rules do not compute is caught only where SQLite does not compute that constant (record as open, or accept)

- `pair.constantOrder` skips an uncomputed subquery (right), and then nothing requires "no error" of the engine there. Planted fault 4 (an uncomputed subquery's constants computed anyway): the engine then gives `string or blob too big` where SQLite also gives it (SQLite hoists a constant without a call), so the pair names no difference. The hand cases of `excusedTextHoisted` in `TestPair_text` failed only on their direct pin of the engine's error (`is.Equal(t, c.err, p.last.err)`, line 2912), not on the pair's judgement (`p.step` returned "").
- Where the constant has a call, which SQLite does not hoist, the pair does catch it by the comparison with SQLite. A probe of `select k from t where k is null and u = (select s from t where v = lower(? || ?))`, its LIMIT 0 form, and the same as a delete failed all three with the fault in place. The default `TestDifferential` reached neither shape and passed.
- In both shapes where the pair is blind, the engine gives SQLite's own error, which the spec allows. It is a deviation from s4ql's rules of order, not from the oracle.

### Low: planted fault 3 was caught by the generated run only through an exact excuse count

- With fault 3 in place (the error of a constant of a computed subquery comes after the outer statement's first row), the default `TestDifferential` failed only on `textfunctions gives "excused: text without a column ..." 8 times, and testdata/reached/TestDifferential.tsv pins 7`. No check named the fault. The hand tests caught it properly, through `pair.constantOrder` ("should require the error of a constant that the rules compute before any row ..."). The exact pins of excuses are deliberate, so this is a catch, but by accident: at the default size the generator writes few subqueries whose constant fails while the outer access reads no row.

### Low (docs): `docs/todo/text-functions.md` gives the old order of the excuses

- In "The rules of the pair" → "Where the engine fails, SQLite must have given no row and changed none. Then, in this order:", the list still reads `excusedTextSubquery`, (the removed three), `excusedTextOrder`, `excusedTextConstant`. The code (`pair.textDifference`) and the new section use `excusedTextConstant`, then `excusedTextSubquery` (only for a subquery that the rules compute), then `excusedTextOrder`. The bullet of `excusedTextSubquery` there also lacks "that the rules compute".
- The reworded bullet "The checks adapted, each by the smallest change true to the rule, and made exact since, in [...], who makes the judgement ..." no longer parses: the "who" clause belonged to the old wording. The same section also keeps "`excusedTextInPlace` and `excusedTextLimitZero` ... stay" (around line 121), which is historical but now false.

### Low (docs): `exact-errors.md` step 3 "Kept loose" leaves out the statements with a long leaf

- `pair.constantOrder` and `pair.upsertParts` decide nothing where `pair.leafTooLong` holds. At the default size that was 10 statements (mixed 1, arithmetic 1, several 1, textfunctions 7), counted with a temporary counter that has since been removed. They fall back to `pair.justify`, which accepts a constant's evaluation error. Planted fault 7 confirms it: with a leaf's error made to come after the constants, the probes `select k from t where n = 1 / ? and u = ?` (args 0 and 1,200 bytes) and `update t set n = 1 / ? where u = (select s from t where v = ?)` got the division by zero, and the pair accepted it. text-functions.md lists this under Open. exact-errors.md's step 3 says "no text is loose any more", which is true of the writes that `pair.writeOrder` judges, but its "Kept loose" list should name this case too, or point to text-functions.md.

### Nit

- `pair.constantOrder` and `pair.upsertParts` count a refused walk under `writeOrderRefused` ("exact write errors: loose, a walk that SQLite refuses"), though a select is no write. It fired 0 times at the default size.

## A: do the checks require the rule and nothing else?

- `stmttest.FirstFailure` / `walk.computedOnce` / `walk.where` / `walk.set` match the roadmap. Leaves come first. Then the constants: SET, then WHERE, each side in text order (`sidesOf` follows `ValueFirst`), each expression's operators in post-order, text and arithmetic in one CASE. Then the rows. On a row, a part without a column inside an expression with a column is a step before the operator that holds it (`walk.where` and `walk.set` call `operators` only on sides with a column, and `quirkCode` no longer drops a concatenation or call without a column). The parts of DO UPDATE (`computedOnce` with `parts`) take the largest parts without a column in text order, as the engine's `build.parts` does (it sorts by `Span.Start`, which matches this traversal).
- `pair.constantOrder`: the failure comes from `stmttest.ConstantFailure` over SQLite, and `gave` compares the engine's answer with it (the kind, operator, and offset for an evaluation error; `string or blob too big` for a text, whose message names nothing). It never takes the engine's answer as given. The first computed subquery comes from `pair.uncomputed`, which is `limitZero` plus `computesNone`. `computesNone` matches the engine's `never(bounds(others))` (it skips conditions computed for each row, the key `is null`, and a NULL plain value or NULL constant expression).
- `pair.upsertParts`: the same, through `UpsertPartsFailure`. It does not decide where a refusal is due, in a read-only transaction, or with a long leaf. Where it decides, SQLite is not run, so the states stay equal.
- The exemptions look at the walk (`f.Constant`, `walked.LongRecord`) or at SQLite (`constantTooLong`, `tooLongAlone`), not at the engine's answer alone. The one wider than the rule is `excusedTextConstant`'s later-subquery case (above).
- The loose fallbacks at the default `TestDifferential`: a walk that SQLite refuses fired 0 times; a record that may be too long 13 times (1+3+9); a new key 1. Not decided and not counted: a long leaf in `constantOrder` 10 times; a later subquery with a long constant 0 times; `upsertParts` 0 times in generated runs, since the generator writes no upsert (as the builder says).

## B: planted faults

Each was planted alone and removed with `git checkout` before the next. The battery: the hand tests of the pair (`TestPair_text|arithmetic|upsert|subqueryTooLong`), the hand tests of the engine (`TestEngine_text|upsert|arithmetic|subquery|tooBig`), the default `TestDifferential`, the default `TestSimulation`, and the driver's `TestGenerated`. Probes went through a temporary pair test (deleted).

| # | Fault | Pair hand tests | Engine hand tests | TestDifferential | TestSimulation | Driver TestGenerated | Verdict |
|---|---|---|---|---|---|---|---|
| 1 | WHERE constants before SET in an update (`build.change`) | FAIL, by the fault: `writeOrder` on `update m set i = 1 / ? where s = ? \|\| ?` and an arithmetic case | FAIL (pins) | FAIL, by the fault: `writeOrder` on a generated arithmetic update (the old check also caught it) | pass | pass | caught |
| 2 | A constant text's too-long error computed per row (so none on an empty table) | FAIL, by the fault: `writeOrder` and `constantOrder`, 9 cases | FAIL (pins) | FAIL, by the fault: `constantOrder`/`writeOrder` "first failure is ... in lower/\|\|/hex, before any row", 7 statements | pass | pass | caught |
| 3 | A computed subquery's constant error comes after the outer statement's first row | FAIL, by the fault: `constantOrder` on `... u = (select s from t where v = lower(? \|\| ?))` | FAIL (pins) | FAIL, by accident: an exact excuse count, 8 against 7 | pass | pass | caught (hand), by accident (generated) |
| 4 | An uncomputed subquery's constants computed anyway | FAIL only on the direct pin of the engine's error; `p.step` accepted it (SQLite also fails) | FAIL (pins) | pass | pass | pass | caught by pins; by the pair only with a call (probe) |
| 5a | DO UPDATE parts computed after the insert | FAIL, by the fault: `upsertParts` ("NOT NULL ... and by the rules of order the first failure is integer overflow ..., before the insert") | pass | pass (no upserts) | pass | pass | caught |
| 5b | DO UPDATE parts computed only on a conflict | FAIL, by the fault: `upsertParts` with key 9, text and arithmetic | FAIL (pins) | pass (no upserts) | pass | pass | caught |
| 6 | The last failing constant's error, not the first (in `build.constants` and `evalConstants`) | FAIL, by the fault: `constantOrder` on `select k from t where k = 1 / ? and u = ? \|\| ?` | FAIL (pins) | FAIL, by the fault: `constantOrder`/`writeOrder` on 5 generated statements | pass | pass | caught |
| 7 | A long leaf's error after the constants' errors | probes not caught: `select ... n = 1 / ? and u = ?`, `update ... set n = 1 / ? where u = (select ... v = ?)`; the suite failures came from collateral (refusals before the leaf, subquery literals) | FAIL (collateral) | FAIL (collateral: the plant also swallowed the error on paths that skip `computeAndReach`) | pass | pass | not caught (open, recorded by the builder) |
| 7b | Every subquery's constants computed before the first subquery's rows | pass | pass | pass | pass | pass | not caught (open; recorded only as "later subquery loose") |

The simulation and the driver's check caught none, as expected: neither lowers the length limit or generates an upsert, and the driver justifies an evaluation error by SQLite alone (recorded open).

## C: the count files

- The new floors are a third of the default count: "a text without a column too long, due and given" floor 5 for a total of 16 (textfunctions 15, arithmetic 1); "exact constant errors" floor 16 for 50 in `TestDifferential` and floor 10 for 30 to 31 in `TestConn_differential`. My default run gave exactly the recorded per-profile numbers (10/15/6/19). At more sequences, only the floors are checked (`Reached.Least`), and the builder's run at 400 sequences passed. There is room to spare.
- No required kind was removed without a reason. "loose, a text without a column too long" became the new judged kind, with the reason in `.kinds`; the old kind can no longer be produced (`writeOrderLongText` is gone). The exact rows of the removed excuses went to `excusedTextConstant` with matching sums (mixed 2+1 = 3; textfunctions 3+2+1+1 = 7), and the diary accounts for the one row of `excusedTextOrder` (its constant branch).

## D: docs against code

Nothing is said to be exact that is not, apart from the two doc findings above: the stale order of the excuses in text-functions.md, and the "Kept loose" list of exact-errors.md, which leaves out the leaf case. The engine README's counts (eight excuses; three where the engine fails, five where SQLite fails) match the code.

Unrelated, already on main: `gofmt -l` lists `internal/engine/expression_test.go` and `differential_test.go`. The first is a blank line before `}, writeOrderCases(), keyChanges())`, present on main before this PR.
