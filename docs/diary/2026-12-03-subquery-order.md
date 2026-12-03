# Diary: every subquery computed in the order of the text (the fixes after the review of #305)

The independent review of pull request #305, step 3 of the select list, found that the order in which a statement computed its subqueries copied cases of SQLite's planner. The lead replaced it with a rule of s4ql's own, and this step builds it, brings the models of the tests to it, adds the tests the review asked for, and lands the pull request.

## Step 1: the rule, the models, the tests, and the docs

**Author:** builder (select-exists-review-fixes)

### Prompt Context

**Verbatim prompt:** "You make the fixes after the independent review of pull request #305 of the Go project s4ql (`maragu.dev/s4ql`), and then land the pull request. [...] The lead has decided to replace it with the review's rule S1, in s4ql's own terms: > **Every subquery of a statement, scalar or `exists`, is computed once, in the order of the text, before the statement reads or changes a row. None is computed when the statement has `limit 0`, or when it is a write in a read-only transaction.**" The brief then lists eight parts (the rule in the engine, the models of the tests, the pinned planner cases, new hand-written tests with planted faults, M3, the two uncaught planted faults, telemetry, docs), the long runs, and the landing.
**Interpretation:** Rewrite `build.compute` to compute every subquery by its number, which is the order of the text, drop the never-true skip of slice 15 and the copied order, and bring every model that judged "the statement computes none" to only LIMIT 0 and the read-only write.
**Inferred intent:** A rule a reader can predict from the text, under which s4ql never gives or changes rows where SQLite fails inside a subquery.

### What I did

`build.compute` (`/internal/engine/subquery.go`) now walks `subqueries.all()`, whose order is the numbers of the subqueries and so the order of the text, the select list before the WHERE. It first maps each subquery of the WHERE to its condition (checking the number through `subqueries.at` or `existsAt`, which keeps the internal error "the subquery 2 of a statement with 1") and each EXISTS of the list to its item, then computes each, scalar by `build.value` and EXISTS by `build.exists`, and appends what each read to the scan's list for the event as it goes. The planted-bug hooks of scalar subqueries (`keepValue`, `noRowMatches`, `swapSubqueries`, the test hook `observe`) see the scalar values in the same order as before. A subquery that neither a condition nor the list names is an internal error, with a case in `TestSubqueries`. Removed: the call of `never` in `compute`, the field `build.write` and its settings for update and delete, and `ofSubquery`. `never` keeps its EXISTS clause: an EXISTS of 0 is computed before the access and then makes the statement read no row, as `k = null` does.

The models: `computesNone` (`/internal/engine/subquery_test.go`) and the driver check's `pair.computesNone` (`/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`) know only a select of LIMIT 0, and the driver's also the read-only write; neither asks SQLite any longer whether a value is NULL. `pair.uncomputed` is a plain closure over it. The differential pair (`/internal/engine/differential_test.go`) used to count "subquery that the engine did not compute, of an update or a delete"; no write can reach that now, so the pair fails a statement that succeeds without computing its subqueries where it is no select of LIMIT 0, and the kind is gone from `TestDifferential.kinds` and `TestConn_differential.kinds`. The reached counts were recounted with `S4QL_RECOUNT=1` for the engine's three tests and the driver check's `TestGenerated`; the floor of "statements with subqueries that succeeded, whose subqueries the engine did not compute" in `TestSimulation.kinds` fell from 37 to 6, a third of the 19 of the recount.

The tests: the pinned planner cases of `TestEngine_subquery` became the subtest "should compute every subquery once, scalar or of EXISTS, in the order of the text, ...", and the subtest of statements that compute none was split into LIMIT 0 (none) and beside a never-true condition (computed, failing with `ErrSubqueryRows`). M3 has two cases in the refusal subtest, L1 a case set beside the S1 subtest and a case in `TestEngine_report`, L2 a select with three EXISTS and FROM. `TestEngine_arithmetic`, `TestEngine_text`, and `TestPair_text` had cases that pinned the never-true skip; they now pin the computed subquery, and two excuse cases of `TestPair_text` whose cause the rule removed were dropped or moved to LIMIT 0. Docs: the roadmap's "Order of rows and expressions", slice 15, and step 3; `docs/todo/select-list.md` (a section for the review of #305), `docs/todo/subquery-rows.md` (step 10), notes in `slice-15.md` and `text-functions.md`, and the engine's README.

### Why

The spec says that SQLite's plan is not part of the oracle and that s4ql's order is written down as its own rule. The copied order was neither predictable nor SQLite's in writes (M1), and slice 15's skip gave no row where SQLite fails (M4).

### What worked

Every planted fault was caught by a hand-written test, each planted alone and taken out with `git checkout`:

- the EXISTS before the scalar subqueries (by kind): the S1 subtest, at `select k from t where k = (select ... overflow) and exists (... division)`;
- the EXISTS of the select list after the WHERE: the S1 subtest and `TestEngine_report`;
- a stop at an EXISTS of 0: the S1 subtest, `TestEngine_report`, and the EXISTS values subtest;
- the skip beside a condition that is never true: the S1 subtest, `TestEngine_report`, `TestEngine_arithmetic`, `TestEngine_text`, and the differential pair's new check in three subtests of `TestEngine_subquery`;
- LIMIT 0 ignored: the S1 subtest, `TestEngine_report`, `TestEngine_arithmetic`, `TestEngine_text`, and the pair;
- the read-only write computing its subqueries: the S1 subtest, `TestEngine_report`, and two other subtests of `TestEngine_subquery`;
- M3, the EXISTS computed in the type check of the list (`resultList.bind`), before the later items: the refusal subtest, without FROM and, planted for tables with columns, with FROM;
- P14/L1, `never` ignoring an EXISTS of 0: the S1 subtest (the engine by key) and `TestEngine_report`;
- P5/L2, the second EXISTS of a list with FROM taking the first one's value: the EXISTS values subtest.

### What didn't work

The first form of the S1 test put several statements in the list of "SQLite fails too" that SQLite answers with no row: `select exists (select * from u where hex(x) = '') from t where exists (select * from u where k > 9)` (SQLite computes an EXISTS of the list only at a row it gives) and `select k from t where exists (select * from u where k > 9) and k = (select k from u where hex(x) = '')` (the select of M1's shape; SQLite fails only the delete). They moved to the list where SQLite gives rows or no rows and s4ql the error. `select k from t where k = (select ... overflow) and exists (... hex(x) = '')` gives s4ql's overflow and SQLite's `string or blob too big`: it is pinned on its own as the evaluation error of s4ql's own in its order.

The L1 case first went through `w.same` and failed: `Expected "columns "k INT", rows []", but got "evaluation error"`, on the engine that scans all, which forces a full scan that tests no condition for being never true. Only the engine by key is compared with SQLite there; the other must fail with the division by zero.

My first plant of M3, the EXISTS computed before `list.lengths` in `build.withoutTable`, ran before the subquery's own lengths and types were bound and gave internal errors ("a comparison of a value of kind text with one of kind not set"), which is not the fault the review meant. Planting it inside `resultList.bind`, after the item's own `existsTypes`, gave the intended evaluation error in place of the refusal.

The worktree's isolation refused several compound shell commands with heredocs (`this command is too complex to verify that it stays inside the worktree`); edits went through the editor and a small splice script in the scratch directory instead.

### What I learned

The engine's `ScanAll` path is a forced full scan that ignores `never`, so a test of what the access skips can compare only the engine by key with SQLite.

### What was tricky

Which outcome SQLite gives depends on its planner, so each statement against SQLite had to be sorted by running it: SQLite fails where its plan reaches the subquery (a search key, a hoisted EXISTS of a select's WHERE, `k = null`, which it does not fold), and gives rows where it does not (`k is null` on the key, which it folds; an EXISTS of the list where no row passes; a scalar subquery of a write that is not its search key).

### What warrants review

`build.compute` and the new check of the differential pair. The recounted `.tsv` files moved widely, since the outcomes of statements with subqueries changed and the sequences after them with them; the exact counts that moved are only of `excusedSubqueryRows` (15 to 16, 52 to 59) and of an arithmetic excuse (134 to 136), and in the driver check `excusedSubqueryRows` 15 to 19, all from errors that the rule now gives beside never-true conditions.

### Future work

The review's low findings L4 (the column limit recognised by its message), L5 (the comment of `orderKeys`, the side effect of `existsAt`), and L6 (the type `sort` in `internal/expr`) are not touched.

## Step 2: the self-review's fixes, and the long runs

**Author:** builder (select-exists-review-fixes)

### Prompt Context

**Verbatim prompt:** "Self-review with the `fabrik:code-review` skill over your own commits (`git diff origin/select-exists...HEAD`) [...] Address what it finds", and the long runs of the brief, one at a time.
**Interpretation:** One reviewer on Opus over the four commits, then fix what matters, then the nightly-size runs on the final code.
**Inferred intent:** Land S1 with its checks at the nightly's sizes, so the first nightly after the merge does not find what no builder ran.

### What I did

The reviewer found no case where s4ql now gives other rows, values, or changes than SQLite, and judged the four models exact. I fixed: the simulation, which only counted a statement that succeeded without computing its subqueries, now fails one that is no select of LIMIT 0 (`run.flattened` in `/internal/engine/simulation_test.go`); `build.compute` checks that every subquery has a place also on its path that computes none; the comment of `compute` and the roadmap's rule say that the expressions without a column of the WHERE come before every subquery, also before an EXISTS of the select list, and two cases of the S1 subtest pin it; the floor of "subquery that the engine did not compute, of a select that gave no row" in `TestDifferential.kinds` fell from 22 to 9; the comment of `Sequence.subqueries` in `stmttest` no longer says that the never-true condition makes the statement compute no subquery; `pair.uncomputed`, which no longer used its pair, became the function `uncomputedOf`; a comment of `computesNone` no longer names its callers; three comments were rewrapped; and `ObserveSubqueries` says that its values leave out those of EXISTS. In the docs, two historical notes got a date, and the roadmap's step 3 lost its sentence of history.

Long runs, one at a time, on the final code but for the first two: `go test -count=1 ./internal/sql/...` passed (TestEquivalent among them; `internal/sql/mutation/equivalent.txt` names no function of the engine); `TestDifferential -sequences 400` in 408 s; `TestSimulation` with 100 seeds in 184 s; `TestSimulation_plantedBugs` with 1,000 seeds in 4,909 s, every planted bug found; `FuzzSQL` 90 s twice (619,000 and 722,000 runs), `FuzzSequence` of the driver check 90 s; the root package with `-short`, and the crosscheck module at CI's size (`TestGenerated` included), passed; the new and changed tests passed 20 times under `-race` in both modules; `make lint` and `make check-browser` passed. `make test-browser` was not run: no test of a browser package changed.

### Why

The brief requires the runs at the nightly's sizes before such a change lands, and the simulation needed the same guard as the differential pair, or the old skip could come back unseen there.

### What worked

Each new check was planted against: computing the expressions without a column after the subqueries failed the new cases (`select exists (...) from t where k = 9223372036854775807 + 1: s4ql: division by zero in / (at offset 37)`), and bringing the skip beside a never-true condition back failed `TestSimulation` on 3 of 20 seeds with "succeeded without computing its subqueries, and is no select of LIMIT 0".

### What didn't work

My first splice of the comment of the resolver in `/internal/engine/expression.go` dropped the sentence "A column of excluded, of DO UPDATE, is a column as any other"; the diff showed it, and I put it back before committing. A compound command that ran a fuzz test in the crosscheck module and then `git status` from the worktree's root was refused by the worktree isolation ("changes directory to a location computed at runtime before running git").

### What I learned

The simulation and the differential pair hold separate copies of the judgement of "the engine computed no subquery"; a change to the rule needs both.

### What was tricky

Nothing beyond the step before.

### What warrants review

The new violation in `run.flattened`: it is reached only for an attempt that succeeded and recorded no values, so an attempt of unknown outcome is not judged by it.

### Future work

None beyond the review's L4 to L6, which stay as they were.
