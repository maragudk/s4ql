# Diary: `exists` and a comparison as a value (the select list, step 3)

Step 3 of the richer select list: a comparison and `is null` / `is not null` as a result column, with SQLite's value 1, 0, or null, and `exists (select ...)` as a result column and as a condition of a `where`. The migration library of glue checks its state with `select exists (select * from migrations)`.

## Step 1: design, and the statement pass

**Author:** builder (select-exists)

### Prompt Context

**Verbatim prompt:** The lead's brief, of which the product owner's words on the whole feature (expressions as result columns, `as` aliases, a select without `from`, `exists (...)`, and `count(*)`) were: "Leave out count(*) for now, otherwise agreed". The brief's task: "1. A value of 0, 1, or null from a condition ... 2. `exists (select ...)` as a result column, in a `select` with `from` and in one without ... 3. `exists (select ...)` as a condition of a `where` ... build it if it follows from 1 and 2 without new rules; otherwise refuse it ... 4. Names and declared types follow step 1 ... 5. Everything is judged against SQLite".
**Interpretation:** Give the statement pass and the evaluator a node of a comparison that yields a value, give the pass an `exists` node whose subquery joins the statement's subqueries in the order of the text, and teach the engine to compute `exists` once, before the first row, as it computes scalar subqueries.
**Inferred intent:** glue's migration library runs on s4ql, with nothing that SQLite answers differently.

### What I did

Gave `internal/sql/stmt` three kinds of expression, `ExprCompare`, `ExprIsNull`, and `ExprExists` (with `Expression.Operator` and `Expression.Subquery`), and a condition `OpExists` whose value is a `Term` naming its subquery. The recognizer (`/internal/sql/stmt/recognize.go`) takes a comparison or a test for NULL as a whole result column only, and EXISTS as a whole result column or a whole condition of a `where` joined by `and`. Every other place of them has a refusal of its own: "NOT operator", "AND as a value", "OR as a value", "comparison as an operand", "EXISTS as an operand", "alias in a subquery", and the existing "parentheses", "IN", "subquery". Then `internal/expr` got `placeCompare`, a sort for each operand, the refusal "X compared with Y" for two sorts that do not meet, and `compare` for the value (commit b284e3d5). Three near misses of `TestGenerate_nearMisses` that the pass now takes changed to forms that stay refused, in a commit of their own (ee62db75).

### Why

glue's `select exists (select * from migrations)` needs EXISTS in the select list without FROM; a comparison as a value is the same node in the evaluator.

### What worked

Numbering the subquery of EXISTS with the scalar subqueries, in the order of the text, kept the engine's `subqueries` structure as it was.

### What didn't work

`TestCheck_corpus` failed on `'TWOX' == (b || 'x')`: the check of the operator's position looked for the operator token directly between the operands, and found `(`. The check now skips parentheses there.

### What I learned

SQLite resolves the names of the select list of EXISTS although it never computes it, and it finds the tables of every subquery of a select, in walk order, before any name.

### What was tricky

The offsets of the refusals: the pass rejects at the next token, so "AND as a value" lands at the start of the result column, not at AND.

### What warrants review

The rule that a comparison of a column with a literal NULL is taken (`v = null` gives NULL) while `v = 'a'` on an INT column is refused: the sort of a literal NULL meets every sort.

### Future work

`and` and `or` as values, `not`, and parentheses around a condition stay refused; see `/docs/todo/select-list.md`.

## Step 2: the engine and the fuzzed pairs

**Author:** builder (select-exists)

### Prompt Context

**Verbatim prompt:** (the same brief) "It follows the rules of the scalar subquery: it runs once, before the statement gives a row, in the statement's transaction. Its select list ... is not computed. Its `where` is computed row by row in scan order, and exists stops at the first row that passes."
**Interpretation:** Plug EXISTS into the existing machinery of scalar subqueries in `/internal/engine/subquery.go`: names, lengths, types, `totalOrder`, and `compute`.
**Inferred intent:** One rule for every subquery, so that nothing about EXISTS needs a rule of its own.

### What I did

- `/internal/engine/plan.go`: `Exists{Number, Offset}`, for a result column and for the value of an `OpExists` condition; `NewPlan` no longer panics for a select without FROM with subqueries.
- `/internal/engine/subquery.go`: `inner.exists`, `subqueries.existsAt`, a path of `subqueries.names` for any select list (columns, `*`, expressions), `existsLengths` and `existsTypes` for its select list, `build.exists` (a forward scan with the filter that stops at the first row), and `compute` now computes the select list's EXISTS first, then the WHERE's subqueries.
- `/internal/engine/results.go`: `resultItem.exists`, resolved in `newResultList`; `lengths` and `bind` take the build; `withoutTable` finds the subqueries' tables, checks, and computes them.
- `/internal/engine/operator.go`: `walkConditions`, `values`, and `types` handle `*Exists`; `holds` reads its value; `access.go`'s `never` treats an EXISTS that is not 1 as never true, so the access is `none`.
- `/internal/engine/expression.go`: the operand of `is null` in the select list is pending as in a call, as SQLite's walk goes on there.
- Tests: four subtests of `TestEngine_selectList` and five of `TestEngine_subquery`, on the engine by key and the engine that scans all, against SQLite.
- The pairs: `pair.checkExists` in `/internal/engine/subquery_test.go` and in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`, seeds of `FuzzSQL`, and a `drivercheck` sequence "comparisons and EXISTS as values".
- The driver: three subtests of `TestSelectList` in `/conn_test.go`.

### Why

Every rule of the scalar subquery carries over, so EXISTS needed no new rule beyond its value and where it stops.

### What worked

`never` makes an EXISTS of 0 give the access `none`, so a select with a false EXISTS reads no row of its table, as SQLite does.

### What didn't work

- `FuzzSQL` panicked on its new seeds: `panic: stmttest.BoundValue of the term of subquery 1, which has no value of its own` in `pair.reducedSelectOf`, and the update test through the pair panicked in `stmttest.WhereCases` (`index out of range [0] with length 0`) on the condition of EXISTS, which has no column. The models of the pair know scalar subqueries only; a statement with EXISTS now goes to `pair.checkExists` before them.
- `drivercheck` panicked the same way in `pair.checkQuotedSubquery`; the same branch fixed it.
- My first tests expected `exists (select * from u order by x desc limit 1)` to run; `totalOrder` refuses it ("LIMIT under an ORDER BY that can tie"), as the brief says it stays.

### What I learned

SQLite computes a subquery in the select list lazily, inside the loop, so on an empty table it never runs. s4ql computes it once before the first row, by the rule of the roadmap; the difference shows only as an evaluation error of s4ql that SQLite does not have.

### What was tricky

A write that s4ql refuses but SQLite runs: the pair must not let SQLite's state move. The engine's pair runs the write in a savepoint and rolls it back; `drivercheck` probes each failed run with `upsertProbe` and runs the others for real.

### What warrants review

The excuse `excusedExists` is as loose as `excusedSelectList`: any refusal, evaluation error, or text too long of s4ql where SQLite gives rows passes.

### Future work

The generated checks of EXISTS, which would let the excuse become rules.

## Step 3: long runs, self-review, and its fixes

**Author:** builder (select-exists)

### Prompt Context

**Verbatim prompt:** (the same brief) "Self-review with the fabrik:code-review skill over `git diff origin/main...HEAD`, with Opus reviewers." and the long runs: "`go test -count=1 ./internal/sql/...`", "`-sequences 400`", "`S4QL_ENGINE_SIM_SEEDS=100`", FuzzSQL and FuzzSequence for 90 s.
**Interpretation:** Run the long checks, have two independent reviewers compare the branch against SQLite, and fix what holds up.
**Inferred intent:** Trust in correctness: s4ql gives SQLite's answer or an error, and SQLite's errors where SQLite gives one.

### What I did

- Long runs, first round: `./internal/sql/...` failed only on `TestEquivalent` (already fixed in cac20af9); `TestDifferential -sequences 400` passed in 402 s; `TestSimulation` with 100 seeds in 180 s.
- FuzzSQL for 90 s found `updAte t1 set v1=.000 where eXists(seleCt*from t1)`: s4ql refuses "a real literal for the column t1.v1 of type INT", SQLite gives `19/1555: UNIQUE constraint failed`. A second run found the same with `.100` and `19/3091: cannot store REAL value in INT column`. Both pairs now excuse, as `excusedExistsRefusal`, a refused write with EXISTS where SQLite fails on a row it writes, since s4ql refuses before it reads a row. Seeds in both pairs; the drivercheck seed failed with the excuse taken out.
- Two Opus reviewers. Fixed, each with a red test first:
  - the subqueries are computed in SQLite's order: the EXISTS of the WHERE, then its scalar subqueries, then the EXISTS of the select list (`build.compute`); the reads stay in the order of the text for the event;
  - a select computes the EXISTS of its WHERE beside `k = null` or a NULL argument, as SQLite does before its loop; `k is null` on the key, which SQLite folds, LIMIT 0, and an update or a delete still compute none; an EXISTS that gives 0 stops the others;
  - `too many columns in result set` for the select list of EXISTS (`inner.find`);
  - in a select without FROM, a subquery's `no such table` replaces `no tables specified`, and its `too many columns` does not (probed in sqlite3);
  - the statement pass counts the select list of EXISTS in its height, and refuses an EXISTS of the select list whose height and its select's pass 1000;
  - stale comments that said "scalar subqueries", a comment in `stmt` that referred to the engine's lookups, long comment lines, and the comment of `build.exists` that contradicted the LIMIT refusal.
- A writer updated `docs/todo/select-list.md`, the roadmap, and the READMEs of `engine` and `stmt`.
- Long runs again on the fixed code: `./internal/sql/...` 46 s, `-sequences 400` 408 s, `TestSimulation` 100 seeds 179 s, FuzzSQL 90 s (491,000 runs) and FuzzSequence 90 s (6,600 runs), the root package and the crosscheck module with `-short`, the new tests with `-race -count=30`, `make lint`, `make check-browser`, and `make test-browser` for `internal/simulator/engine`: all pass.

### Why

"Errors match SQLite's" in the spec: where SQLite gives an error, s4ql gives the same one. Three of the findings were s4ql giving an answer where SQLite gives an error.

### What worked

Probing SQLite directly with sqlite3 and a `.read` file settled each order question in one run, including two that differed from the reviewers' guesses (the limit after an AND is 499, not 498; a subquery's `too many columns` does not replace `no tables specified`).

### What didn't work

A shell command with a here-document into a path outside the worktree was refused as unverifiable; scripts and SQL files go to the scratch directory with Write and run from there.

### What I learned

SQLite computes an uncorrelated EXISTS of a select's WHERE before its loop, as a constant term, but the same EXISTS of an update or a delete inside its loop: `update t ... where k = 99 and exists (...)` with no row of k 99 never computes it. And an EXISTS that gives 0 skips the loop, so the scalar subqueries after it are never computed.

### What was tricky

The rule "a statement that can give no row computes none" was right for scalar subqueries and wrong for the EXISTS of a select's WHERE, and only SQLite's own `string or blob too big` shows it, because SQLite has no other error of evaluation.

### What warrants review

- `excusedExists` stays loose; the generated checks are to replace it.
- A select-list EXISTS is still computed before the first row, so s4ql may give an error where SQLite gives no row (allowed by "SQLite's answer or an error").

### Future work

- `totalOrder` refuses a LIMIT in EXISTS without a total order, which the value of EXISTS does not need (both reviewers).
- The event of a select without FROM records nothing of what its EXISTS read (both reviewers).
- The order of the type refusals inside EXISTS (its WHERE before its select list) differs from the outer select's.
