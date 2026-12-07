# Review of PR #265, refuse-before-compute (c333f958)

Reviewer: independent sub-agent, 2026-12-01. Diff: `git diff origin/main...HEAD`. Tests run at default size only: the engine's hand tests, `TestDifferential`, `TestSimulation`, `TestConn_differential`, the driver's `TestGenerated`, and `stmttest`. All passed on the unchanged branch.

Verdict: **merge after one fix.** The engine change is correct, and claim 1 holds as far as I could find. One required CI job fails.

## Findings, by severity

### 1. Must fix: CI job `test` fails, `TestEquivalent` in `internal/sql/mutation`

`internal/sql/mutation/equivalent.txt`, lines 375 to 399, names mutants of the conversion and type conditions under `insert.check` (`typ == s4qlpb.Type_TYPE_INTEGER`, `f == math.Trunc(f)`, `math.Abs(f) < 1<<63`, the constants `1<<63`). That code moved into the new `insert.checkTypes`, so the generator no longer makes those keys. CI on PR #265 (run 46694568609, job `test`) fails:

    no such mutant: internal/engine/operator.go insert.check condition: typ == s4qlpb.Type_TYPE_INTEGER => false

It fails locally too, on another of the keys each run (`go test -run '^TestEquivalent$' ./internal/sql/mutation/`). Fix: rename the moved entries to `insert.checkTypes`. The code is unchanged, so they stay equivalent. Line 425 (`position == i.key => false`) is the NOT NULL check, which is still in `insert.check`, so leave it. `update.check` line 647 still matches its code.

### 2. Open, low: upserts are guarded only by hand-written cases

Planted fault 2 (in `build.doUpdate`, `insert.checkTypes` called after `build.parts`) is caught only by `TestEngine_upsert` and by `TestPair_upsert`, whose statements are a fixed list (`upsertCases`). `TestDifferential`, `TestSimulation`, `TestConn_differential`, and the driver's `TestGenerated` all pass with the fault in place. This is not a fault of this PR: the generators of `stmttest` write no upserts yet, as `docs/todo/upserts.md` already records. Until they do, the new branches of `pair.checkUpsert` and `stmttest.UpsertRefusals` are exercised only on that fixed list. Can stay open. A line in `docs/todo/refusals.md` pointing at the open item in `upserts.md` would help.

### 3. Low: the `leafTooLong` exemption, and the wording around it, are wider than the engine's order

`pair.leafTooLong` (`expression_test.go`), `docs/todo/refusals.md`, and the comment above `pair.checkArithmetic` say that SQLite's `string or blob too big` of a literal or an argument "comes with the lengths, before the refusals". That holds for arguments and for plain literals. It does not hold for a too-long literal inside an expression of WHERE: `expr.Program.Bind` sees that literal in `build.types`, after `update.checkTypes`. A probe at limit 1000 showed:

- `update t set s = 1 where s = lower('<1001 bytes>')` gives `not supported` (the type of SET).
- `update t set n = 1 where s = '<1001 bytes>'` gives `string or blob too big`.

The check accepts both answers for the first statement, so an engine that wrongly gave a too-long computed text instead of the refusal would pass there. That needs a computed text that is too long and a long literal inside a WHERE expression in the same statement. In practice it is negligible. Fix the wording, or narrow the exemption to arguments and plain literals. Can be recorded as open.

### 4. Open, low: a read-only transaction treats `do update` differently from `update`

In a read-only transaction, an update's WHERE type refusal comes before `attempt to write a readonly database`. For `insert ... on conflict (k) do update set n = 1 where excluded.s = 1`, the engine gives the read-only error, because `build.doUpdate` returns before any type check when it is read-only. The proposed row's type is not checked there either, which is the same as for a plain insert. This was the behaviour before the PR. The roadmap paragraph's sentence on read-only transactions mentions only the types of SET. If the asymmetry is intended, say so there or in `refusals.md`; if not, record it as open.

### 5. Nit: dead event labels in the simulation

`run.flattened` now fails every refused statement that has computed values before it counts the event. So the labels `"refused of their own"` and `"refused in a transaction"`, at `simulation_test.go` lines 2381 and 2581, can no longer produce an event. The `.kinds` file says so correctly. The labels could become `""` or a comment.

### 6. Note: some planted faults are caught thinly at default size

Planted fault 4 failed one sequence of `TestDifferential` and no other generated check. Planted fault 5 passed `TestSimulation` and `TestConn_differential`. The hand tests caught both directly, and the nightly runs ten times as many sequences. No action needed.

## Claim by claim

**Claim 1 (complete?).** I listed every refusal site of the engine: each `stmt.ErrNotSupported` and `*stmt.NotSupportedError` in `errors.go`, `operator.go`, `subquery.go`, and `total.go`, plus `expr.Program.Bind`. I also listed every computation site: each `Eval` (in `build.constants`, `update.evalConstants`, `build.parts`, `condition.holds`/`per`, and `update.newRow`), each subquery computation (`build.compute` and `build.value`), each row read (`finds`, the scans, and `insertNew`/`get`), and each access (`build.reach`).

On every build path (select in `build.ordered`, update and delete in `build.change`, upsert in `build.doUpdate`), each refusal comes before the first of those. Inserts and `do nothing` compute nothing, because `buildValues` takes only literals and `?`. `Program.Bind` only types the expression and checks the length of literals. Expressions cannot hold case, cast, or subqueries, because `stmt` has no such kinds; SET holds only a literal, `?`, null, a column, arithmetic, `||`, `lower`, and `hex`.

I probed 34 statements on an empty table and on one with rows, each both outside and inside a write transaction. They covered update, delete, select, `do update`, and `do nothing`, with and without `returning`, with `? / ?` and 0, a too-long `? || ?`, a subquery of more than one row, `limit` refusals in the statement and in a subquery, and NOT NULL. Every statement with a refusal due gave "not supported".

The only other order is NOT NULL before the type for a plain insert and for `do nothing`. That reads no row and computes nothing, and it is the documented SQLite order.

**Claim 2 (order).** Confirmed in `build.change`: `update.bind`, then `update.checkTypes`, then `build.types` and `subs.total`, then the constants, the subqueries, and the access. In a read-only transaction neither bind nor `checkTypes` runs, so the WHERE refusals come before the read-only error, which `Conn.writeIn` gives after the build.

**Count of changes.** A refusal raised during the build goes through `built`, and one raised in check went through `checked`. Both give `Result{}` for "not supported", so the count is unchanged. NOT NULL stays in check and still sets the count to 0.

**Claim 3 (checks).** Every planted fault was caught directly by at least one generated check, except fault 2, for the reason in finding 2. See the table.

**Claim 4 (removed kinds).**
- The `TestDifferential.kinds` kind, an evaluation error "real result that is not finite" in an update with arithmetic with a column in WHERE: the arithmetic profile's count went from 3 to 2. Such an error can come from a constant of SET that is computed before the run. Now the SET type refusal comes first for those statements, so the drop is real, not a generator that stopped. The similar kind "without a column in WHERE" is still reached (several: 5).
- The two `TestSimulation.kinds` kinds: these events are counted in `run.flattened` only after the new early return for a refused statement. So they can no longer occur, as the file says.

**Claim 5 (docs).** The roadmap paragraph matches the code, apart from finding 4. Two smaller inaccuracies:
- The `update` doc comment in `engine.go` lists `string or blob too big` "for a value of SET and then of WHERE" before the refusals. That is true for plain values, not for literals inside expressions (finding 3).
- `docs/todo/refusals.md` matches the code.

## Planted faults

Each fault was planted alone and removed with `git checkout` before the next. "Direct" means the failure message names the fault itself, such as "the rules refuse it first with ..." or "computed N subqueries ... which it refused". "Accident" means the test failed for an unrelated reason that the plant caused.

| # | Planted fault | Hand tests | TestDifferential | TestSimulation | TestConn_differential | driver TestGenerated |
|---|---|---|---|---|---|---|
| 1 | `build.change`: `update.evalConstants` before `update.checkTypes` (SET still before WHERE) | caught: `TestEngine_arithmetic` (2 subtests), `TestPair_arithmetic` | caught, direct: "evaluation error / string or blob too big, and the rules refuse it first", 8 sequences | caught, direct, 3 profiles | caught, direct | caught, direct: "s4ql's rule refuses it first with LIMIT without ORDER BY" |
| 2 | `build.doUpdate`: `row()` (`insert.checkTypes`) after `parts`, `evalConstants`, and `constants` | caught: `TestEngine_upsert` (direct), `TestPair_upsert` | not caught | not caught | not caught | not caught (no upsert generator) |
| 3 | `build.change`: where a SET refusal is due, compute the subqueries (`build.compute`) first | caught: `TestEngine_subquery` "refuse the type of SET before any subquery" | caught, direct: "the engine gives the subquery 1 the value null, and SQLite does not run it, or s4ql refuses it" | caught, direct: `run.flattened` "computed 1 subqueries ... which it refused" | caught, direct | crude plant: failed by accident (an internal error of the plant). Refined plant: not caught. It needs a SET refusal together with a failing subquery, which the default run did not generate |
| 4 | `build.change`: where a SET refusal is due and a constant of SET gives a too-long text, answer `string or blob too big` | caught: `TestEngine_text` (direct) | caught, direct, 1 sequence only | not caught | not caught | not caught |
| 5 | `build.ordered` (select): constants of WHERE computed before `limitCount`, `subs.total`, and `totalOrder` | caught: `TestEngine_arithmetic` (direct) | caught, direct, 4 sequences | not caught | not caught | caught, direct |
| 6 | `build.change`: SET types also checked in a read-only transaction, before the read-only error | caught: `TestEngine_arithmetic` (2 subtests), `TestPair_arithmetic` | failed by accident (the access the engine reports, through the read-only build) | caught, direct | caught, direct | caught, direct |

All 6 were caught by at least one test, and none went uncaught. Fault 2 was caught only by the hand tests, because the generators write no upserts.
