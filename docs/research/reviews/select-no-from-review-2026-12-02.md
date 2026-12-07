# Review of pull request #303: a select without FROM (step 2 of the select list)

Reviewed on 2026-12-02 at `origin/select-no-from` (branch `select-no-from-review`, worktree only, nothing changed or pushed). Code read whole: `internal/engine/results.go`, `operator.go`, `plan.go`, `errors.go`, `telemetry.go`, `internal/sql/stmt/recognize.go`, `stmt.go`, and the changes to `internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` and `internal/engine/differential_test.go`.

## Verdict

**Merge after named fixes.** No statement gives another answer than SQLite, no panic can be reached, and no rule is broken by the code. Two medium test gaps would let a real fault through. Each closes with one or two lines of test:

1. In `TestEngine_selectList` (errors subtest) and `TestEngine_errors`: a plain list of two names, such as `select k, nope`, which must give `no such column: k`.
2. In the length subtest of `TestEngine_selectList`: `select ? + 1` and `select 1, ? + 1 as n` with a text argument longer than the limit, which must give `string or blob too big`, not the refusal of the type.

The failure of `FuzzSQL` (Part B) is a fault of the test, from step 1. It does not block #303, but the pair will keep failing at random until the test is fixed.

## Findings

### High

None.

### Medium

**M1. No test of which name `no such column` names in a plain list without FROM.** `internal/engine/results.go:94`, `return nil, noSuchResultColumn(n.Columns[0])`. Planted `n.Columns[len(n.Columns)-1]`: no test fails (whole `internal/sql/stmt`, the targeted engine tests, `TestSelectList`). With that fault, `select k, nope` gives `no such column: nope`, where SQLite gives `no such column: k`. That is the wrong error. The tests cover a single name (`select nope`, `select k`), names in a list of values (`select 1, k, nope`, which goes through `Project.Results`), and 2,001 names (which give `too many columns`), but never a plain list of two different names. Only an arbitrary text of `FuzzSQL` could find it.

**M2. No test that the lengths of a select list without FROM come before its types.** `internal/engine/results.go`, `withoutTable`: `list.lengths` before `list.bind`. Planted the two in reverse order: no test fails. With that fault, `select ? + 1` with a text argument of 1,001 bytes under a limit of 1,000 gives `s4ql: not supported: argument 1 in arithmetic, which is text`, where SQLite gives `18/18: string or blob too big`, as the correct code does (checked on both). The order is documented ("then the lengths of the list, then its types"), and a statement that s4ql runs must give SQLite's error. The length subtest only uses arguments in places that take text, and the types subtest only uses short arguments.

### Low

**L1. The refusal of a clause without FROM is not tested where the clause is not the next token.** `internal/sql/stmt/recognize.go`, `withoutFrom`. Planted `case core.OrderBy != nil:` without `r.isNext(core.OrderBy.Order)`: no test fails. `select 1 group by 1 order by 1` would then name `ORDER BY without FROM` at offset 20 instead of `GROUP BY clause` at offset 9. Both are refusals, but the refusal should name the first refused clause in the text.

**L2. The check of the context in `oneRow.rows` is untested.** `internal/engine/results.go`, `oneRow.rows`. Planted the removal of `ctx.Err()`: the whole `internal/engine` package and `TestSelectList` pass. This is unlikely to matter, because the read transaction checks the context first, but the branch is dead as far as the tests know.

**L3. `pair.quoted` accepts the pinned build's error at any stage after Prepare.** In `drivercheck`, a run counts as correct if `r.failed` is not `""` and not `"prepare"`. So a wrong s4ql that returned the columns from `Query` and gave `no such column` only from `Rows.Next` would pass. Low, because the engine tests fix the stage.

**L4. `pair.checkArguments` lets s4ql judge itself.** Each run must give exactly the error of `engine.Check(src, n)`, so if the pass miscounted the parameters of a select list (for example a `?` counted twice), s4ql and its own check would agree, and the pair would excuse every run. Before #303 such a select list went to `checkSelectList` and was compared with mattn's driver. This matches how the pair already treats every other statement, and the engine and driver tests that bind arguments in a select without FROM would catch a miscount.

**L5. Comments.** In `results.go`, the doc comment of `withoutTable` wraps oddly ("as [newResultList] gives it on / a table of no columns; then the lengths and the types of / the list"). In `drivercheck_test.go`, the doc comment of `checkSelectList` has one line of about 150 characters after the edit ("order, unless oneRow, ..."). No comment looks outward or names an implementation behind an interface. The change adds no new package-level constant or variable that is used in only one place.

**L6. The spec does not settle point 2 (below).** The behaviour is consistent across the code base, but "Errors match SQLite's" and "What is not supported is rejected" both leave out a text that SQLite rejects with an error that is not a syntax error and that s4ql does not support. This is a question of wording for Markus, not a fault of #303.

## Part A, point 1: a different answer than SQLite

About 230 probes, through two engines (by key and scanning all) against SQLite, in the style of `TestEngine_selectList`, plus about 45 through `database/sql` against the driver's oracle in `s4ql_test.go`. None gave another value, type of value, column name, declared type, or number of rows than SQLite. What was tried:

- **Integer literals:** at the limits, `-9223372036854775808` (also `- 9223372036854775808` and `-/**/9223372036854775808`), `9223372036854775808` (refused as outside 64 bits), `-9223372036854775808 / -1` and `2 * 4611686018427387904` (evaluation errors where SQLite gives reals).
- **Reals and hex literals:** reals in every spelling (`1e3`, `1.e3`, `.5`, `5.`, `1e-3`, `00.10`, `4.9e-324`, `1.7976931348623157e308`, `-0.0`, `9007199254740993 * 1.0`); hex literals (refused, also `-0x8000000000000000`, where SQLite gives `hex literal too big`).
- **Text and blobs:** blobs, the empty blob, empty text, and `'it''s'`.
- **Arguments that s4ql refuses:** text with NUL and text that is not valid UTF-8 (refused when the statement runs).
- **Go types of arguments through the driver:** `int32`, `uint8`, a named integer type, a named string type, `float32`, `sql.NullInt64`, an invalid `sql.NullString`, `*int64`, an empty `[]byte`, and `""`. All gave SQLite's values. `bool` and `time.Time` are refused by the driver, as for every statement.
- **Arithmetic and `||`:** on literals, arguments, and `null`, at the overflow edges (`3037000500 * 3037000500`, `-9223372036854775807 - 2`); unary minus; unary plus (refused); nested expressions; and `lower` and `hex` on literals and arguments of each type.
- **Names:** comments, white space, the last column running to the end of the text (`select 1 -- end`, `select 1 /* end`, `select 1/**/`), a trailing semicolon, `select 1 /* a */ ;`, `select 1, 'x' -- tail\n;\n`, `;select 1`, aliases in double quotes, duplicate names (`select 1 as a, 2 as a`, `select ? as n, ? as n`), and keywords as aliases.
- **Calls:** `Query`, `QueryRow`, and `Exec`. A prepared `select ? + 1 as n, ? as v` was run six times with arguments of other types, including `nil` and an overflow on its fifth run, and gave SQLite's rows or the evaluation error from `Rows.Err`.
- **Several statements in one text:** `Exec("select 1; select 2")`, with arguments, and with a failing second statement. `Query` refuses the second statement.

The differences that remain are all allowed: refusals before any value (hex literals, integers outside 64 bits, `+`, a second sign, `null` in arithmetic, numbers and blobs in `||`, numbered and named parameters, `[a]`, `` `a` ``, `""`, digit separators, infinite literals); evaluation errors where SQLite gives a real, `null`, or an infinity; and `wrong number of arguments` where SQLite binds `null`, as for every statement.

## Part A, point 2: errors and refusals in the wrong order

The builder's deviation is real, and there are more of the same kind. `select k where 0`, `select * where 1` (SQLite: `no tables specified`), `select 1 order by k`, `select 1 limit k`, `select * limit 1`, `select 1 where k = (select 1)`, and `select t.*` (SQLite: `no such table: t`) all get s4ql's refusal where SQLite gives an error that is not a syntax error.

This is consistent with the code base, not a fault. The spec's sentence "Errors match SQLite's" covers "a statement that s4ql runs" and "text that is a syntax error in SQLite". "What is not supported is rejected" covers "a statement that SQLite accepts". A text that SQLite rejects with a non-syntax error, and that s4ql does not support, falls under neither, so the spec permits the refusal. Everywhere else the statement pass refuses before the engine looks for a table or a name:

- `select * from nosuch where k like 'a'` gives "LIKE, GLOB, REGEXP, or MATCH", where SQLite gives `no such table`.
- `select nope from t limit 1 offset 1` gives "OFFSET".
- `select nope from t group by k` gives "GROUP BY clause".
- `select distinct nope from t`, `... between ...`, `... collate nocase`, and `insert into nosuch values (1) on conflict do nothing` behave the same way.

The one place that puts SQLite's errors of names first is the refusal "alias in WHERE" of step 1, which the engine gives because only the engine can tell an alias from a column. Since the gap is in the wording of the spec, the lead may want to put it to Markus (L6).

## Part A, point 3: the panic in `engine.NewPlan`

The panic cannot be reached through the public path. `engine.NewPlan` is called only from `planOf`, after `check`, that is after `stmt.Check`. `recognizer.withoutFrom` builds the `Select` with only `Columns`, `Results`, and `Span`. It never sets `Where`, `OrderBy`, `Limit`, or `Subqueries`. A clause that is the next token is refused by name. Any other clause leaves tokens that `recognize` did not take, and its final check refuses them (`r.unexpected`). `Subqueries` are only filled by `statementWhere`, which runs only for a select with FROM, and a subquery without FROM is refused in `selectOf`.

These texts were tried, and each gave a refusal or SQLite's syntax error, never a panic: `select 1 where 1`, `select 1 order by 1`, `select 1 limit 1`, `select 1 limit 1 offset 1`, `select 1 window w as ()`, `select 1 having 1`, `select 1 where k = (select 1)`, `select 1 where (select 1)`, `select (select 1)`, `select 1 + (select 1)`, `select * where 1`, `select * order by 1`, `select * limit 1`, and `select t.* where 1`.

## Part A, point 4: planted faults

The builder's nine faults were not repeated. Each fault below was planted alone and the file restored with `git checkout`. The tests run were the whole `internal/sql/stmt` package; `TestEngine_selectList`, `TestEngine_errors`, `TestEngine_report`, `TestBuild`, and `TestNewPlan` in `internal/engine`; and `TestSelectList` in the root package. For P2 the whole `internal/engine` package was run by mistake (192 s).

| # | Planted fault | File | Caught by |
|---|---|---|---|
| P1 | The name of a value runs to the end of the text also when the next token is the last one (`r.next >= len(r.tokens)-1`), so `select 4 /* e */ ; -- f` is named `4 /* e */ ; -- f` | `internal/sql/stmt/recognize.go:1786` | Caught: `TestCheck`, `TestCheck_corpus`, `TestGenerate_mutants`, `FuzzCheck` seeds (no engine or driver test) |
| P2 | `oneRow.rows` ignores a context that has ended | `internal/engine/results.go`, `oneRow.rows` | **Not caught** (L2) |
| P5 | `no such column` names the last name of a plain list instead of the first | `internal/engine/results.go:94` | **Not caught** (M1) |
| P46 | The types of the list are checked before its lengths | `internal/engine/results.go`, `withoutTable` | **Not caught** (M2) |
| P70 | `ORDER BY without FROM` is refused also where another clause comes first | `internal/sql/stmt/recognize.go`, `withoutFrom` | **Not caught** (L1) |
| P90 | `too many columns in result set` is checked only for a list of `Results`, not for a plain list of names | `internal/engine/results.go`, `withoutTable` | Caught: the errors subtest of `TestEngine_selectList` |
| P11 | A `*` counts as one column without FROM (`tooManyResults(n, 1)`) | `internal/engine/results.go`, `withoutTable` | Caught: the errors subtest of `TestEngine_selectList` |

## Part A, point 5: the changes to the driver check

- **`missingWithoutFrom` with `pair.quoted`.** For the first name in double quotes of a select without FROM, s4ql must give the pinned build's `no such column: "x" - should this be a string literal in single-quotes?` in every run, not at Prepare. A wrong s4ql that gave rows, another name, or the error at Prepare fails. A `*` or more than 2,000 columns goes to the comparison with mattn's driver. What can slip through: the error given only from `Rows.Next`, after `Query` returned columns (L3).
- **`pair.quoted` itself** is unchanged in its judgement; it now also serves a select without FROM.
- **`atPrepare`, and the new `prepareKinds` `no tables specified` and `too many columns in result set`.** These now apply to every statement, and inside `checkSelectList`. The same error must come in every run, at Exec or Query, where SQLite gives it at Prepare. What can slip through: s4ql giving these two errors only when the statement runs and not at Prepare, which is the design (Prepare checks only the text). Nothing that changes an answer.
- **`checkArguments` for a select list run with another number of arguments than its parameters.** Every run must give exactly `engine.Check(src, n)`'s error, after Prepare. What can slip through: a miscount of the parameters of a select list by the pass, which s4ql's own check would repeat (L4).
- **`oneRow` in `checkSelectList`.** `QueryRow` now keeps its row for a select without FROM. This tightens the judgement.
- **What stays loose:** `excusedSelectList` still accepts any refusal, evaluation error, or `string or blob too big` of a select without FROM where SQLite gives its row. The builder records this in the open items of `docs/todo/select-list.md`.

## Part A, point 6: ordinary code review

- The code is small and readable. `withoutTable` checks in SQLite's order and reuses `newResultList`, `lengths`, and `bind` on a table of no columns, which keeps one path for names, lengths, and types.
- `HasTable` reads `Table.Raw != ""`. It is safe because an empty quoted name is refused ("empty name"), and `Raw` keeps its quotes.
- In the recognizer, `r.unexpected()` panics through `stop`, so the inner branch of `selectOf` never falls through to `withoutFrom` for a subquery. This is correct, but only the panic keeps it so. A `return` after it would read more plainly.
- `result()`: the condition `r.next == len(r.tokens)` holds only for the last value of a select without FROM and without a semicolon. It matches SQLite's parser, whose lookahead token at the end of the input points at the end of the text, and SQLite then trims only trailing white space.
- `queryOf` panics for a select without a table that has a clause. That is acceptable as an assertion, since it is unreachable (point 3).
- `withoutTable` returns an internal error for "a projection of no columns", which is unreachable.

## Part B: the failing fuzz input

**Reproduced.** The input (`seleCt.2/(1 - v1)As n from t1 order bY n`, `bool(true)`), written as a temporary seed file and removed afterwards, fails in about half of the runs of `go test -run '^FuzzSQL$/^zzreview$' ./internal/engine/`:

```text
the engine gives evaluation error ("s4ql: integer overflow in - (at offset 10)") as the rules choose,
and evaluation error ("s4ql: division by zero in / (at offset 6)") by the path {... Primary:true ... Backward:true ...}
```

**The cause.** `t1` holds the rows `v1 = -9223372036854775808` and `v1 = 1`. The first fails `1 - v1` with an overflow, and the second fails `.2 / 0` with a division by zero. `sortRows` computes the key `n` for each row in the order in which its source gives the rows, and a select reads its access forward or backward, drawn for each query. So forward gives the overflow first, and backward the division by zero.

The documented rules allow both. The roadmap's "Order of rows and expressions" says the key is computed "for every row that passes the `where`, before it gives the first row". It does not fix the order of those rows, and the access of a select is drawn forward or backward for each query. The spec requires that unspecified order to vary. Both instances follow the rules: the instance "by the rules" drew forward, and the other instance was forced backward.

`pair.bothWays` (`internal/engine/differential_test.go`, around line 2414) accepts different evaluation errors of the two instances only if `expressed(s)` holds. But `expressed` (`internal/engine/expression_test.go:26`) looks only at `set`, the `where`, and the `where` of subqueries, never at `Select.Results`. In the same way, `stmttest.ArithmeticSites`, which `pair.justify` uses through `JustifyWithin`, has no site for the select list. So a select whose only arithmetic is in its select list falls through to the exact comparison of messages.

**Engine or test: the test.** The same failure comes without `order by`. `select .2/(1 - v1) from t1` fails the pair with both `bool(true)` and `bool(false)` in most runs, because the result columns are computed as the rows are given, in the drawn direction.

**The smallest example.** One instance gives both errors, 20 times each in 40 runs of the same query:

```sql
create table t (k int primary key) strict, without rowid;
insert into t values (0);
insert into t values (9223372036854775807);
select 1 / k + k * 2 from t;  -- division by zero (k = 0 first) or integer overflow (k = max first)
```

`... as n from t order by n` behaves the same way.

**The proposed fix (not made).** Teach the pair that select-list arithmetic is arithmetic:

- Make `expressed` true for a select with an expression in `Results`.
- Give `stmttest.ArithmeticSites` a site for each expression of the select list, guarded by the whole `where` (the rows whose result columns or sort keys may be computed).
- `pair.bothWays` then accepts the other instance's error only if `pair.justify` finds a row where SQLite's result of that operator shows the quirk, as it already does for the `where`.

A narrower stopgap would accept two different evaluation errors of a select with `Results` when both are justified this way. No change to the engine is needed. Record it under step 1 in `docs/todo/select-list.md`, and fix the open item there that says only that the input "fails at `origin/main` too".
