# Diary: the fixes after the review of pull request #265

Pull request #265 (branch `refuse-before-compute`) made every "not supported" refusal come before any value is computed. An independent review (`/Volumes/990/s4ql/refuse-before-compute-review-2026-12-01.md`) found one failing CI job, inexact wording on the order of a too-long literal, labels it took for dead, and two open items. This diary covers the fixes; the work itself is in `/docs/diary/2026-12-01-refuse-before-compute.md`.

## Step 1: Fix the review's findings

**Author:** builder (sub-agent of the lead)

### Prompt Context

**Verbatim prompt:** (excerpt of the brief) "You fix the findings of an independent review on pull request #265 of `maragudk/s4ql` (branch `refuse-before-compute`). The task is small. Do not merge the pull request. [...] 1. Must fix: CI job `test` fails in `TestEquivalent` [...] 2. Wrong comments. [...] 3. Dead labels. [...] 4. Record as open in `docs/todo/refusals.md` [...]"
**Interpretation:** Four points: rename the equivalent mutants that moved to `insert.checkTypes`; establish by probe when `string or blob too big` of a literal comes before a refusal and make the texts exact, with a hand case and, if cheap, an exact `pair.leafTooLong`; remove the dead event labels; record the open items and make the roadmap's read-only sentence exact.
**Inferred intent:** Get #265 to green and leave its documentation exact, without widening the engine change.

### What I did

- `/internal/sql/mutation/equivalent.txt`: renamed the 11 entries of the conversion and type conditions from `insert.check` to `insert.checkTypes`. The NOT NULL entry stays `insert.check`. `update.check` (line 647, `position != u.key`) still matches its code. The prose of one `update.runIn` entry said "update.check gives the new key the class of the key column"; that is now `update.checkTypes`. `go test -count=1 ./internal/sql/mutation/...` passes.
- I probed 27 statements at limit 1000 in a temporary test, outside and inside a read-only transaction. The engine's order, from `build.change`, `build.ordered` and `build.doUpdate`:
  - An argument, a literal alone (a value of `set` or of a condition, also in a subquery) and the count of a `limit` are measured with the lengths. That comes after the refusals of a subquery's shape (`subs.widths`, `subs.uncorrelated`) and before every other refusal of the build.
  - A literal inside an expression of `set` is measured in `update.bind`, before `update.checkTypes`. In a read-only transaction `set` is not bound, so it is never measured: `update t set n = lower('<L>')` gives the read-only error.
  - A literal inside an expression of `where` (either side, also in a subquery) is measured in `build.types`. That is after the types of `set`, condition by condition among the refusals of `where`. `update t set s = 1 where s = lower('<L>')` gives "not supported"; `update t set n = 1 where n = 'x' and s = lower('<L>')` gives "not supported"; with the conditions swapped it gives too big.
  - A refusal of the statement pass (number in a concatenation) comes before every length.
- I fixed the texts: the comment of `pair.leafTooLong` and the bullet above `pair.checkArithmetic` in `/internal/engine/expression_test.go`, the same bullet in `/internal/engine/upsert_test.go`, and the doc comment of the update and the select in `/internal/engine/engine.go`. The select's sentence had the same inexactness. I also fixed the bullet of `/docs/todo/refusals.md`.
- I added two cases to the subtest "should compute the constants of SET, then of WHERE, then of each subquery..." of `TestEngine_text`. `update t set u = 1 where u = lower('<1001>')` gives "not supported" (SQLite: too big). `update t set u = 1 where u = '<1001>'` gives too big on both sides.
- I left `pair.leafTooLong` as it is and recorded it as open.
- The labels "refused of their own" and "refused in a transaction" are not dead, so I renamed them to "failed of their own" and "failed in a transaction". I added a comment there and a note in `/internal/engine/testdata/reached/TestSimulation.kinds`.
- `/docs/todo/refusals.md` now records as open the `leafTooLong` width, the read-only asymmetry of `do update`, and the missing upsert generators (pointing to `upserts.md`). It also says exactly what a read-only transaction does for update versus `do update`. `/docs/roadmap.md`'s sentence in "Order of rows and expressions" now says what the engine does for `set` and `where` of both statements in a read-only transaction.

### Why

The CI job failed only because of stale keys. The texts claimed one rule ("before the refusals") that the engine follows for only some literals. The hand case pins the case the review found.

### What worked

The probe as a throwaway test in `internal/engine`, logging `answer.err` and `message`, settled the order in one run.

### What didn't work

- `git checkout -B refuse-before-compute origin/refuse-before-compute` failed with `fatal: 'refuse-before-compute' is already used by worktree at '.../agent-aa420493901447bda'`. I worked on the local branch `refuse-before-compute-review-fixes`, tracking the same remote branch, and pushed with `git push origin HEAD:refuse-before-compute`.
- A shell heredoc that wrote the probe file and ran it in one command was refused by the worktree guard ("too complex to verify that it stays inside the worktree"). Writing the file with the Write tool and running the test separately worked.

### What I learned

`refused[k]` in the simulation's verify holds statements that failed with an evaluation error as well as refused ones. So "refused" in an event label there was a misnomer before this PR too.

### What was tricky

Making `pair.leafTooLong` exact would need the position of each refusal in the engine's order. That means where each refusal of `stmttest.ArithmeticRefusals` sits relative to each literal: in `set` or `where`, and which condition. The rule gives a set without positions, so it is the open item "an order for `ArithmeticRefusals`", not a small change. I therefore did not plant the fault the brief named for the exact case.

A code review at low effort over `origin/refuse-before-compute...HEAD` found nothing: the diff changes only comments, docs, test cases, and test labels. The checks passed: `make lint`, `go test -count=1 -short ./internal/sql/... ./internal/engine/ ./`, and `TestDifferential`, `TestSimulation`, and `TestSimulation_plantedBugs -short` at default sizes. The `.tsv` count files did not change. I did not run `-sequences 400`, since no judgement changed what it accepts.

### What warrants review

- Check the wording in `engine.go` against `build.change`: newUpdate/values (lengths), then bind and checkTypes (write only), then `build.types` per condition.
- The renamed equivalents: `go test -count=1 ./internal/sql/mutation/...`.

### Future work

- An exact `pair.leafTooLong`, together with an order for `stmttest.ArithmeticRefusals`.
- Upsert generators (`docs/todo/upserts.md`).
- Decide whether `do update` checks its `where` types before the read-only error.
