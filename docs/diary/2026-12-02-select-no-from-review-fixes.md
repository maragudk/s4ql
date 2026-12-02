# Diary: the fixes after the review of pull request #303 (a select without FROM)

The independent review of #303 found the production code correct and asked for two small test fixes (M1, M2), named four low findings, and found that `FuzzSQL` fails about half the time on an input from step 1, because of a bug in the test. This entry covers the fixes and the landing of #303.

## Step 1: tests for the review's findings, and the fix of the pair

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:** You make the fixes after the independent review of pull request #303 of the Go project s4ql (`maragu.dev/s4ql`), and then land the pull request. [...] Part 1: the fixes [...] M1 [...] M2 [...] Low, with tests [...] Low, a judgement call [...] Part B of the review: a bug in the test from step 1, on `main` today. [...] Docs [...] Part 2: landing [...]
**Interpretation:** Add a test for each untested fault the review planted, show each fails under its fault, fix the differential pair so that an evaluation error of the select list is judged by SQLite's quirk instead of compared exactly, record it all in `docs/todo/select-list.md`, add one clause to the README's status, then take #303 through CI and merge it.
**Inferred intent:** Merge step 2 of the select list with no known gap in its tests, and stop `FuzzSQL` from failing at random on a legal difference between two scan orders.

### What I did

- M1: `select k, nope` and `select nope, k` in the errors subtest of `TestEngine_selectList` (`/internal/engine/results_test.go`), and `select v1, nope` in `TestEngine_errors` (`/internal/engine/engine_test.go`). Planted `n.Columns[len(n.Columns)-1]` in `/internal/engine/results.go`: both fail.
- M2: `select ? + 1` and `select 1, ? + 1 as n` with a text of 1,001 bytes under a limit of 1,000 in the length subtest. Planted the two checks of `withoutTable` swapped: the subtest fails with `Expected "18/18: string or blob too big", but got "not supported"`.
- Low (a): a new subtest cancels the context before `Query` (fails there with `context.Canceled`) and between `Query` and the rows (the rows give `context.Canceled` and no row). Planted `oneRow.rows` without its `ctx.Err()`: it fails.
- Low (b): `select 4 ;`, `select 4 /* e */ ; -- f`, `select 1, 'x' -- tail\n;\n`, and `select 1 /* a */ ;` in the rows subtest. Planted the review's P1 (`r.next >= len(r.tokens)-1` in `/internal/sql/stmt/recognize.go`): fails with `Expected "columns "4 ", rows ["4"]", but got "columns "4 ; ", rows ["4"]"`.
- Low, judgement call: the code already names the first refused clause (`select 1 group by 1 order by 1` gives "GROUP BY clause"); only the test was missing. Added that and `select 1 window w as () order by 1 limit 1` ("WINDOW clause") and `select 1 order by 1 limit 1` to the refusals subtest. Planted `case core.OrderBy != nil:` without `r.isNext`: fails.
- Rewrapped the comments of `withoutTable` and of `checkSelectList` in `drivercheck` (review L5).
- Part B: `stmttest.ArithmeticSites` (`/internal/sql/stmt/stmttest/arithmetic.go`) gives a site for each expression of the select list (`ArithmeticSite.Result`, the number from 1), `SiteGuard` guards it by the whole `where`, `JustifyWithin` adds no access conditions for it, and `QuirkQuery` needs a row of the table for such an expression without a column in a select from a table. In `/internal/engine/differential_test.go`, `pair.bothWays` takes a select by `listed(s)` beside `expressed(s)`, and `listedBothWays` fails the pair where the select list is the only arithmetic and one path gives no error. The checks of text that model SET and the `where` use `unlistedSites`. Two inputs added to the committed corpus of `FuzzSQL` (`64c5199df97a24fa`, the review's input with `bool(true)`, and `9521d7c735622771`, `select .2/(1 - v1) from t1` with `bool(false)`), and a subtest of `TestPair_arithmetic` on the review's smallest example.
- Docs: a heading "The review of pull request #303" in `/docs/todo/select-list.md`, the open item on the `FuzzSQL` input rewritten, three new open items (the two loosenings of `drivercheck`, and the looseness left in the judgement of the select list), and one sentence in the "Status" section of `/README.md`.

### Why

Each planted fault that no test caught is a real fault that could land unseen. The `FuzzSQL` failure is a legal difference between two scan orders that the pair took for a fault, so the pair, not the engine, had to change, and it had to stay exact: an error is accepted only where SQLite's own result of that operator shows the quirk for a row that the `where` holds for.

### What worked

- Planting each fault with `sed` or a small Python replace and restoring with `git checkout <file>` was quick and left no residue.
- The review's smallest example, `select 1 / k + k * 2 from t` on the rows 0 and 9223372036854775807, made a clean test: without the select-list sites, the steps of the pair fail at once ("which is at no operator of the statement").
- The committed corpus input failed 11 of 20 runs without the fix and 0 of 20 with it (`go test -count=20 -run '^FuzzSQL$/^64c5199df97a24fa$' ./internal/engine/`).

### What didn't work

- The first version followed the brief literally and made `expressed` true for a select-list expression. The self-review (two reviewers on opus, low effort) found that this loosened `bothWays`: its branch returned `""` whenever the other instance gave no evaluation error, so an evaluation error of the instance beside rows of the other path passed. That return is right for a `where`, whose access may stop an error, and wrong for the select list, which both paths compute on the same rows. It also turned off `everyPath` (which rebuilds the query without the select list, so it never depended on it), sent such selects to the tallies of `reachOfArithmetic`, and let `textTooLongWithin` and `constantTooLong` treat a constant text of the select list as computed before any row. Fixed by keeping `expressed` as it was and adding `listed`, `listedBothWays`, and `unlistedSites`.
- A constant division by zero is refused by the pass: `stmt.Check("select 1 / 0 from t")` gives `s4ql: not supported: division by zero (at offset 11)`; the test uses `1 / (1 - 1)`.
- `select 1 having 1 order by 1 limit 1` is no refusal case: SQLite gives `1/1: HAVING clause on a non-aggregate query`. Replaced with a `window` clause.
- A worktree-isolated agent's shell refused a compound command with `cd`, `mkdir` outside, `cp`, and `rm` in one line ("this command is too complex to verify that it stays inside the worktree"); split into plain commands.
- `go test ./internal/sqlite/crosscheck/...` from the root fails with `directory prefix internal/sqlite/crosscheck does not contain main module`: it is a module of its own, run from its directory.

The runs after the last change, one at a time: the new subtests with `-race -count=20` (pass); `go test -count=1 -short ./internal/engine/ ./internal/sql/... .` and the module `internal/sqlite/crosscheck` (pass); `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` (pass, 402 s, also before the self-review fix, 401 s); `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/` (pass, 177 s); `FuzzSQL` for 90 s (602,142 executions, 97 new interesting inputs, no failure) and its committed corpus through the plain run (pass); `go test -count=1 ./internal/sql/mutation/` (pass; `equivalent.txt` names none of the changed functions); `make lint` (0 issues).

### What I learned

- A select list is computed on the same rows by every path (a `limit` needs a total order, and `limit 0` computes nothing on any path), only in another order. So two paths may fail with different errors, but never one with an error and the other with rows. That is the exact rule `listedBothWays` checks.
- `everyPath` runs `orderedOf`, which drops the select list, so the gate of `expressed` there is about the `where` only.

### What was tricky

Every consumer of `ArithmeticSites` interprets a site by `Set` and `Where`, and several assume a site is of SET or the `where`. Adding select-list sites changed what they see; the ones that judge (as opposed to count) now use `unlistedSites`.

### What warrants review

- `pair.bothWays` and `listedBothWays` in `/internal/engine/differential_test.go`: the fall-through for a select whose arithmetic is only in its select list, where the other path gives another error than an evaluation error (judged by the text branch or compared exactly).
- `QuirkQuery` in `/internal/sql/stmt/stmttest/arithmetic.go`: the condition for a site without a column.

### Future work

- The looseness recorded as open in `/docs/todo/select-list.md`: earlier result columns of the same row and rows past a `limit` are not modelled, and a text too long by one path beside an evaluation error by the other, both only in the select list, is still compared exactly, since `textIn` ignores the select list.
- Review L6 (the spec's wording for a text that SQLite rejects with an error that is not a syntax error and that s4ql does not support) is a question for Markus.
