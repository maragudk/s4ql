# Diary: fail a scalar subquery that finds more than one row

Markus decided on 2026-11-30 that a subquery used as one value fails when it finds more than one row. SQLite takes the first row, which is arbitrary without an order; the SQL standard, PostgreSQL, and MySQL give an error, and it fits the spec's "SQLite's answer or an error". This diary follows a chain of small builders on the branch `subquery-rows`: the first does the engine and its hand-written tests, and later ones adapt the generated checks, one check each.

## Step 1: the error in the engine and the driver, the forward scan, and the hand-written tests

**Author:** subquery-rows (builder)

### Prompt Context

**Verbatim prompt:** You are a builder on s4ql (`maragu.dev/s4ql`, repo `maragudk/s4ql`): a Go SQL database with its own SQL engine, whose results are judged against SQLite as an oracle. You are the **first of a chain of small builders on one branch**. Your part is the engine's code and its hand-written tests only; later builders adapt the generated checks, one check each. [...] **A subquery used as one value fails when it finds more than one row.** [...] **The error is one of s4ql's own**, of the kind that s4ql gives where it refuses to copy SQLite's answer for an expression (such as arithmetic on text or integer overflow) [...] **It is an error of evaluation, decided from the rows** [...] **The subquery stops at its second row.** [...] **A scalar subquery's scan no longer draws a direction.** [...] its scan runs forward by its access, always. [...] Remove from the scalar subquery's path the draw and any tie-break that only served "which row is first", if it is cleanly separable; note what you leave. [...] **The generated checks are not your part.** [...] run each once at its default size, and list in `docs/todo/subquery-rows.md` which tests fail, with one example failure line each and the function that judges the case [...] (The full brief is in the lead's session; the parts above are the ones that decide the design.)

**Interpretation:** Add an evaluation error of s4ql's own for a scalar subquery's second row, mapped through the driver like the arithmetic errors; make the subquery read forward without a draw and stop at its second row; adapt and add hand-written tests in the engine and through `database/sql`; record the rule in the roadmap and a new todo file; list, without fixing, the generated checks that now fail.

**Inferred intent:** Make the value of a subquery never depend on an order that nothing fixes, and make which error a failing subquery gives deterministic, so that the generated checks can later compare it exactly and lose their tie excuses.

### What I did

Read `docs/spec.md`, `docs/todo/operators.md`, `docs/todo/limit-order.md`, and `internal/engine/subquery.go` whole, and the rest by `grep`. The subquery is computed once per run, in `build.compute`, before the statement reads a row, by `build.value`. Correlated subqueries are refused, so "evaluated per outer row" cannot happen; `exists` and `in (select ...)` are not supported; a scalar subquery stands only in the `where` of a select, an update, or a delete.

- `/internal/engine/errors.go`: `ErrSubqueryRows` and `subqueryRowsError{offset}`, whose `Is` matches `ErrSubqueryRows` and `expr.ErrEvaluation`. Message: `s4ql: subquery used as a value gave more than one row (at offset N)`, N the opening parenthesis.
- `/internal/engine/subquery.go`: `build.value(ctx, in, offset)` reads up to two rows (one with `limit 1`) and fails at the second. Without a LIMIT, the subquery's ORDER BY is not built into its access (`inside.order` stays empty, `limited` false), so nothing is sorted and its rows come by the access of its conditions.
- `/internal/engine/access.go`: `reading.inner` gives `e.reading(false)` with `backward` false, so no draw, also not from the seeded sequence, and forward under any forced direction.
- `/errors.go`, `/s4ql.go`: `s4ql.ErrSubqueryRows`, mapped in `publicError` before the branch of `*expr.Error`; the docs of `ErrEvaluation` and of the errors list it.
- `/internal/engine/bugs.go` and the engine's README: the meanings of `lastRow`, `firstNotNull`, and `orderIgnored` under the rule, and the README's sections on subqueries and on the order under a LIMIT.
- Tests: in `/internal/engine/subquery_test.go`, the 20 calls of `subqueryReads`/`subqueryWrites` whose subquery finds several rows moved to `subqueryRowsCalls`, checked directly; the tie rounds of the first subtest removed; new subtests for none/one/two rows, a third row not read, an earlier evaluation error, the unused ORDER BY, LIMIT 0/1/2/?, every statement kind through Exec and Query, transactions, and 50 runs. `TestEngine_report`, `TestReport_span`, `TestFilter`, `TestSubqueries` adapted or extended; `TestSubquery` in `/conn_test.go` got a subtest through `database/sql`.
- Docs: `/docs/todo/subquery-rows.md` (new, indexed in `/docs/todo.md`), the item removed from `/docs/todo/operators.md`, the rule in `/docs/roadmap.md` under slice 15.

### Why

Making the error match `expr.ErrEvaluation` gives it every effect of an evaluation error (outcome, count of changes, transaction, the excuses' `ofRow`) without a branch in the engine. Building no ORDER BY without a LIMIT is what makes "forward by its access" true and the subquery stream to its second row; with a LIMIT the order is total and must be kept, and it may be delivered backward by an index.

### What worked

A throwaway test that ran every call of the old lists on an instance and printed those that gave `ErrSubqueryRows` (in and outside a transaction) found the 20 calls to move without reasoning about each. The expected events in `TestEngine_report` were all right on the first run after predicting them by hand. Reverting `reading.inner` to a draw made the 50-run subtest and `TestFilter` fail, so the tests do see the draw.

### What didn't work

- A shell command with a here-doc python script that held `!=` in its text was refused by the worktree guard: "this command is too complex to verify that it stays inside the worktree". Writing the script to the scratchpad and running it separately worked.
- `go test -count=1 ./internal/engine/ -run TestZZClassify | grep ROWS` printed nothing: `fmt.Println` output of a passing test shows only with `-v`.
- In `TestReport_span`, `update t set w = w / 0` gave `not_supported`, not an evaluation error, on the fake table; `delete from t where 10 / (w - 10) > 0` gives the division by zero.
- My first expected offsets for `10 / y` were wrong (46, actually 49), and `select * from t` without `order by` comes in a drawn order, so the state helper needed `order by k`.

### What I learned

- `TestEngine_subquery` is hand-written, but it judges through the pair of the generated checks (`pair.step`), which does not know the new error; the calls with several rows had to leave the pair and be checked directly.
- The seeded draws of an engine (`Options.Directions`) were consumed by every subquery; now they are not, so the directions of later queries of a seeded engine shift.

### What was tricky

Deciding what "forward by its access, always" means with a LIMIT whose total order an index delivers backward: the order must be kept there, so the scan reads backward. And whether the forced paths of the tests should still apply to a subquery: they do (the access code is shared and worth exercising), so which error comes can differ between paths, as it already can for a query.

### What warrants review

`build.value` in `/internal/engine/subquery.go` (the loop, `stop`, and the planted bugs in it), `reading.inner`, and the claim that not building an ORDER BY without LIMIT is safe: its names are still looked up in `subqueries.names`, before the build. The list of failing generated checks in `/docs/todo/subquery-rows.md`.

The self-review (the `code-review` skill, at medium, over `origin/main...HEAD`) found six things. Two are the known state of the branch: CI goes red until the generated checks are adapted, so the branch must not be merged before; and `orderIgnored` now changes a value only with `limit 1` and an ORDER BY its access does not deliver, so its pinned counts need a new shape of the bug or of the generated subqueries (recorded under "Open" in the todo). A subquery that the statement does not compute (a condition that is never true, LIMIT 0, a read-only write) does not fail; that is slice 15's existing rule, kept and now recorded. Stale text fixed: the doc of `ErrEvaluation` (which promised an operator in every message), the comments of `outcomeOf` and `ran`, and a paragraph of the engine's README on the planted bugs. The shift of the seeded draws is recorded in the todo and in the last commit message.

### Future work

The generated checks, one builder each; a planted bug of the new rule; removing the tie excuses of subqueries; a sentence for the spec, proposed in the report.
