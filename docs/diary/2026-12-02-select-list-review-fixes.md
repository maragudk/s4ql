# Diary: fixes after the review of pull request #297 (the select list, step 1)

The independent review of #297 found the production code correct and asked for three small test fixes (M1 to M3) and a few low ones before the merge. This diary covers those fixes and the landing of the pull request.

## Step 1: tests for M1 to M3, the low findings, and the todo file

**Author:** builder (review fixes)

### Prompt Context

**Verbatim prompt:** "You make the fixes after the independent review of pull request #297 of the Go project s4ql (`maragu.dev/s4ql`), and then land the pull request. [...] Part 1: the fixes (tests and comments; no change of behaviour) [...] For each of M1 to M3: plant the fault the review describes, see the new test fail, take the fault out, and name the pair in your report. [...] Part 2: landing [...]"
**Interpretation:** add three groups of statements to `TestEngine_selectList`, prove each catches its planted fault, clean up the low findings, record the review in `docs/todo/select-list.md`, then wait for CI and merge.
**Inferred intent:** close the gaps in the tests that the review proved, so the feature lands with tests that back its rules.

### What I did

In `/internal/engine/results_test.go`:

- M1, in the subtest on sort keys computed before the first row: `select k, 12 / (k - 3) as n from t where k <> 3 order by n` and `... where k > 3 order by n, k limit 1`, each through `same` with a check that SQLite gives rows.
- M2, in the order subtest: `select k, r / 4 as n from t order by n, k` (the existing reals give 0.375, -0.125, 0.5, which share the integer part 0, so no new row in `newSelectListTrio` was needed), and a table `bs` made in the subtest with blobs out of insertion order, `x'01'` twice (a tie that `n` breaks), `x'0100'` and `x'01ff'` with `x'01'` as their prefix, `x''`, and NULL, ordered by `b, n` ascending and `b desc, n`.
- M3, beside the old statement: `select k, i as n, -i as n from t order by n, k`.

Planted, one at a time, and taken out:

- `sortRows` placed under the `filter` in `build.ordered` (`/internal/engine/operator.go`): fails the M1 statement with "evaluation error" where SQLite gives `["1,-6" "2,-12" "4,12" "5,6"]`.
- `compareKey` comparing two reals by `int64` truncation: fails the `r / 4` statement (3, 1, 2, 4, 5 against SQLite's 3, 2, 1, 4, 5).
- `compareKey` with blobs reversed: fails the `bs` statement.
- `aliasOf` in `/internal/sql/stmt/recognize.go` taking the last match: fails the `i as n, -i as n` statement.

Low findings: removed `resultList.first` from `/internal/engine/results.go`; `item` now returns `k-1` and gives an internal error if `*` is at or before result column k. Fixed the comment example to `select 12 / (k - 3) from t order by k limit 0` and rewrapped it and the doc comment of `selectOf`. Dropped `exists` from the undecided list of `/docs/roadmap.md`. Recorded the review, the open items (the exact list of what `excusedSelectList` lets through, comparisons as values and `exists`, `(v)` alone, the strict alias-after-`*` refusal) in `/docs/todo/select-list.md`.

### Why

The review showed the fuzzed pairs cannot catch these faults (they compare rows as a multiset and excuse every evaluation error), so the hand-written engine test is the only line of defence until the generated checks of the select list exist.

### What worked

Every planted fault failed exactly the intended subtest on the first try. The existing reals of `t` already gave the shared-integer-part case once divided by 4.

### What didn't work

Nothing failed unexpectedly. `make lint` printed only its recipe lines; its exit code was 0.

### What I learned

With the blob order reversed, the output happens to look almost like insertion order (1, 2, 5, 3, 6, 4), which is why a test on table `t` alone (inserted with blobs roughly ascending in some places) is weak; a table whose insertion order differs from both directions of the blob order is the robust choice.

### What was tricky

Keeping or removing `first`: keeping it would leave a field whose only job is a case the statement pass refuses. Removing it makes `item` depend on that refusal, so the dependence is now explicit in `item`'s comment and checked with an internal error.

### What warrants review

The code-review skill at low effort over `02f3bb6e..HEAD` reported no findings. 
The new internal-error branch of `resultList.item` is unreachable today by design. The `bs` table is created inside the order subtest, so it exists only in that subtest's trio.

### Future work

The open items now in `/docs/todo/select-list.md`, chiefly replacing `excusedSelectList` with rules when the generated checks of the select list are built.
