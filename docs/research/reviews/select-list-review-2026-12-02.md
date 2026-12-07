# Review of pull request #297: the select list, step 1

Reviewed on 2026-12-02 at `origin/select-list` against `origin/main`, without changing the branch.

## Verdict

**Merge after named fixes.** None of the fixes is in the production code. I found no statement where s4ql gives SQLite a different answer, and no refusal or error in the wrong place. Three gaps in the tests would let real faults through, and they should be closed before the merge, or else recorded in `docs/todo/select-list.md` as a condition of the merge. Each takes a few lines of test (M1 to M3 below). The low findings can be fixed with them or later.

## How it was checked

- I read the code files of the diff whole (`internal/engine/results.go`, the diff of `operator.go`, `plan.go`, `subquery.go`, `total.go`, `internal/sql/stmt/recognize.go`, `stmt.go`) and the tests and docs that matter.
- I ran about 230 probe statements against the oracle, through both engines (by key and by full scan) of `newSelectListTrio`, with a probe helper in the style of `TestEngine_selectList`. The helper logs every difference of columns, names, declared types, rows, or row order, and sorts each into one of three kinds: a refusal, an evaluation error, or a real difference.
- I planted 17 faults, one at a time, and ran `TestEngine_selectList`, the root package's `TestSelectList`, and, for faults in the statement pass, `TestCheck` in `internal/sql/stmt`. No long runs were repeated.

## Point 1: a different answer than SQLite

None found. Every one of the roughly 230 probes gave SQLite's answer, a refusal, or an evaluation error that the spec allows (division by zero, integer overflow, an infinite real). The probes covered:

- **`order by` an alias or a column, in every combination:**
  - an alias equal to a column's name, in either order with that column;
  - the same alias twice, and two aliases that differ in case (`as n` and `as N`);
  - an alias of one column that is another column's name (`select k, i as s, s as i from t order by i, k`);
  - an alias before `*` (it wins) and after `*` (refused);
  - a quoted alias, ordered by a bare name in another case (`as "KEY" ... order by key`) and the other way round;
  - `order by "n"`, and an alias that equals a column only after case folding, which made the order differ from the column's (`select k, lower(s) as S from t order by s, k`);
  - `desc`, NULL, ties, text, reals, `-0.0`, and values near 1e300;
  - the index order against the sort in memory (`where i = 10` and `where i >= 7` with `order by n`);
  - `limit` under a total order and under one that can tie, also `select k + 0 as k ... order by k desc limit 2`, which is correctly refused because an expression never makes an order total;
  - an alias of a literal, of `?`, and of `?` bound to NULL.
- **Values and types:** arithmetic on integers and reals, `||` with NULL (refused), each type of argument as a plain `?`, `lower(?)` and `hex(?)` with non-text arguments (refused), and parameters in the select list mixed with parameters in a subquery of the WHERE and in the LIMIT, where the numbering is correct.
- **Names:** expressions with no spaces, with tabs and newlines, and with comments before, inside, after, and right before `from`. Also a trailing `-- c`, `;`, quotes inside literals, `.5`, `5.`, `1.50`, `x'AB'`, `- k`, `-9223372036854775808`, an alias `"a""b"`, a non-ASCII alias, and uppercase `AS`.
- **SQLite's syntax errors** among the new forms (`select k as from t`, `select k,, s from t`, `select * k from t`, `select k as order from t`, and others) give SQLite's error.

Three things the probes showed, none of them a fault:

- `select (k) from t` is named `k` with declared type `INT` in SQLite, because parentheses make no node there. The refusal "parentheses" is therefore what keeps s4ql's answer right; see point 3.
- `select '<600 bytes>' || '<600 bytes>' from e` under a limit of 1,000 bytes gives no error in SQLite either, so an expression without a column, computed per row, does not diverge on an empty table.
- An alias of a literal in `order by` with a LIMIT (`select 1 as n, k from t order by n limit 1`) is refused as an order that can tie, which is right.

## Point 2: refusals and errors in the wrong order or at the wrong time

None found:

- **The order of the checks:** the statement pass refuses before any name. Inside the engine the order is: the names of the select list, then of the WHERE, then of the ORDER BY, then the refusal of an alias in WHERE or of a correlated name (whichever comes first), then the lengths, then the types, then `totalOrder`, and only then the computed constants and the rows.
- **Values:** no value of the select list is computed before a refusal. `resultList.lengths` evaluates only plain literals and arguments, which have no error but `string or blob too big`, and that error is due there.
- **Rows that are not returned:** sort keys are computed for every row that passes the WHERE, as SQLite's sorter does, and the other result columns only for rows that are given. Under `limit 0` nothing is computed, because `limit` does not start its source.
- **SQLite's name errors against s4ql's refusals:** these matched in every probe, such as `select i + 1 as n from t where n = 1 and k = (select k from nope)` and `select k + 1 as n from t where nope = 1 and n = 1`.

## Findings

### High

None.

### Medium

**M1. No test computes a sort key behind a WHERE that would fail it, so computing keys for every row read, the filtered-out rows included, goes unnoticed.** This is planted fault P1 below: the `sortRows` is placed under the `filter` in `build.ordered` (`internal/engine/operator.go:1362-1371`). The fault breaks the documented rule "computed for every row that passes the `where`" (roadmap, "The rows"; `docs/todo/select-list.md`, "When a value is computed"):

```sql
select k, 12 / (k - 3) as n from t where k <> 3 order by n
```

SQLite gives four rows. With the fault, both engines give a division-by-zero error. With `where k > 3 ... limit 1`, the engine that scans everything fails and the engine that reads by key does not. No targeted test catches it. The fuzzed pairs cannot catch it either, because `excusedSelectList` excuses every evaluation error. **The fix:** add the statement above to the subtest "should compute an expression that ORDER BY sorts by through its alias ..." (`internal/engine/results_test.go:249`), expecting SQLite's rows, and the same to `TestSelectList`.

**M2. The comparison of the sort in memory is not tested for reals that share an integer part, or for blobs.** These are planted faults P3 and P4 in `compareKey` (`internal/engine/results.go:478-488`):

- Comparing reals by their truncated integer part passes every test, because no two reals of the test table share an integer part (1.5, -0.5, 2.0, 1e300). The statement `select k, r / 4 as n from t order by n, k` shows the fault: s4ql gives the rows 3, 1, 2, 4, 5 and SQLite gives 3, 2, 1, 4, 5.
- A reversed blob comparison also passes every test. A blob reaches the sort in memory as a column key beside an expression key: `select k, i + 1 as n, b from t order by b, n` shows it.

Today's code is correct. It reuses the `compare` of `operator.go:434`. But nothing would catch a regression in `compareKey`, and the fuzzed pairs compare rows as a multiset. **The fix:** add the two statements to the order subtest (`results_test.go:131`), and a row with a real such as 1.25 to `newSelectListTrio`, or a second key in the test that has one.

**M3. No engine or driver test tells "the first of two equal aliases wins" from "the last wins".** This is planted fault P2 (`aliasOf` in `internal/sql/stmt/recognize.go` takes the last match). The engine test that should catch it, `select k, i as n, i + 1 as n from t order by n, k` (`results_test.go:150`), orders by two keys that are monotonic in each other, so either alias gives the same order. Only `TestCheck` in `internal/sql/stmt` catches the fault, through `checkResults`. That is enough today, but the engine test claims coverage it does not have. **The fix:** a second alias that orders differently, such as `select k, i as n, -i as n from t order by n, k`.

### Low

- **L1. `resultList.first` and the indirection of `resultList.item` are dead in effect** (`results.go:74-75, 111, 156-162`). Since the statement pass refuses an alias after `*` in ORDER BY, the result column that an ORDER BY names never has a `*` before it, so `first[k-1]` is always `k-1`. Planted fault P11 (`return k - 1`) is equivalent and survives every test. Either drop the field or keep it with a comment that it serves the time when the engine, which knows the table, decides the alias after `*`.
- **L2. A comment's example is refused** (`results.go:37`). It reads "So `select 12 / (k - 3) from t limit 0` gives no error". Without ORDER BY, that LIMIT is refused by `totalOrder`. `docs/todo/select-list.md` and the roadmap have the right example, `... order by k limit 0`. The same line, and the doc comment of `selectOf` (`recognize.go:734-736`), run past the width at which the rest of the file is wrapped.
- **L3. The roadmap names `exists` twice** (`docs/roadmap.md:127-129`): as "Planned next" (step 2), and again in the "Undecided" list that follows it.
- **L4. The refusal "alias after * in ORDER BY" is stricter than it needs to be.** It refuses also where the table has no column of that name, such as `select *, k + 1 as n from t order by n`, which SQLite orders by the alias. A refusal is allowed. The engine knows the table and could decide this case later; worth a line in the open items of `docs/todo/select-list.md`.
- **L5. The code-review skill was applied in part.** I did its two targeted checks (comments that look outward, and constants used in one place) myself, and found nothing: the two new `excusedSelectList` constants follow the existing pattern of the pairs' excused kinds. I did not spawn the skill's two competing reviewer agents, because the review above already covers the diff in depth and the brief asks to spend compute only where it is warranted.

## Planted faults

| # | Fault | File | Caught by |
| --- | --- | --- | --- |
| P1 | Sort keys computed for rows that fail the WHERE (`sortRows` under `filter`) | operator.go | **not caught** (M1) |
| P2 | `aliasOf` takes the last equal alias, not the first | recognize.go | only `TestCheck` (stmt); engine and driver tests pass (M3) |
| P3 | Reals in the sort compared by their truncated integer part | results.go `compareKey` | **not caught** (M2) |
| P4 | Blobs in the sort compared in reverse | results.go `compareKey` | **not caught** (M2) |
| P5 | `desc` leaves NULL first | results.go `sortRows.compare` | `TestEngine_selectList` (order), `TestSelectList` (order) |
| P6 | `desc` ignored for a column key inside the sort in memory | results.go `sortRows.compare` | `TestEngine_selectList` (order) |
| P7 | Keys compared last to first | results.go `sortRows.compare` | `TestEngine_selectList` (order, LIMIT), `TestSelectList` (order) |
| P8 | A plain `?` of the select list takes the last argument | results.go `lengths` | `TestEngine_selectList` (parameters), `TestSelectList` (scan of each type) |
| P9 | The name of a second equal alias folded to lower case | results.go `newResultList` | `TestEngine_selectList` (columns), `TestSelectList` (names) |
| P10 | The text of an expression trimmed of spaces only, not newlines or tabs | recognize.go `result` | only `TestCheck` (stmt) |
| P11 | `item(k)` returns `k-1`, ignoring `first` | results.go | not caught: an equivalent mutant (L1) |
| P12 | The alias in WHERE that is refused is the last in the text, not the first | results.go `lookup` | `TestEngine_selectList` (WHERE refusals) |
| P13 | LIMIT applied before the sort in memory | operator.go | `TestEngine_selectList` (order, LIMIT) |
| P14 | `*` beside other result columns swaps its first and last column | results.go `newResultList` | `TestEngine_selectList` (three subtests), `TestSelectList` (names) |
| P15 | In a subquery, an outer alias wins over a column of the subquery's table | subquery.go `lookup` | `TestEngine_selectList` (WHERE subtest) |
| P16 | The alias of a literal orders by the first column of the table | results.go `orderKeys` | `TestEngine_selectList` (order) |
| P17 | Sort not stable, no primary-key tie-break | results.go `sortRows` | not caught, and not a fault: rows that tie may come in any order |

Of the 17 planted faults, 12 were caught and 5 were not. The 3 uncaught faults that matter are P1, P3, and P4. The other 2 cannot be faults: P11 is equivalent to the code, and P17 is a legal order. P2 and P10 are caught only in the statement pass. Every file was restored after each fault, and `git status` was clean at the end.

## Point 3: comparison and parentheses as result columns

**Comparison and `is`:** the refusal is not forced by soundness. The feature was only left out.

- **Why it is missing:** comparisons exist only as WHERE conditions (`stmt.Condition`: a column, an operator, a term). Neither `stmt.Expression` nor the evaluator in `internal/expr` has a comparison node that yields a value.
- **The refusal is sound:** it comes from the statement pass, before any name or value, and only for a comparison at the top of a result column. A comparison deeper inside an expression is refused by the expression reader as a "binary operator" or for its parentheses.
- **What supporting it takes:** a value node that gives the integer 0 or 1, or NULL. Under s4ql's rule it would refuse operands of different types. `is` and `is not` would never give NULL.
- **Why it matters for `exists`:** `select exists (...)` needs a value node that gives 0 or 1, the same kind of node. Building comparisons as values first would share that work.

**`(v)` alone:** also not forced in general, but there is a trap in it.

- **The trap:** SQLite makes no node for parentheses, so `select (k) from t` is named `k` and has declared type `INT` (a probe confirmed it). Run with the rule of `ResultColumn.Text`, it would be named `(k)` with no declared type: a wrong name and a wrong declared type. The refusal is what prevents that.
- **What is safe:** `(k + 1)` alone would be correct by the text rule today. Parentheses inside an expression, such as `(i + 1) * 2`, are already supported.
- **What supporting it takes:** unwrapping parentheses around a bare column to the column itself, with its name and declared type, and then naming every other parenthesized expression by its text.

## Point 4: what `excusedSelectList` lets through

In both pairs (`internal/engine/differential_test.go:1219`, `internal/sqlite/crosscheck/drivercheck/drivercheck_test.go:2456`), an engine that is wrong in any of the following ways still passes:

- **Any refusal where SQLite gives rows:** any message, at any offset, for any reason. An engine that refused every select with `Results`, or wrongly refused a LIMIT under a total order, passes.
- **Any evaluation error where SQLite gives rows,** on any row and at any time. An engine whose arithmetic failed on every row passes, and so does one that computed keys or result columns for rows it should not (P1), or computed every result column before the first row.
- **Any `string or blob too big` where SQLite gives rows,** also for a short name or value.
- **The wrong order of rows:** rows are compared as a multiset, so `desc` ignored, NULL placed wrong, keys compared in the wrong order, the wrong comparison of reals or blobs (P3, P4), and a column winning over an alias all pass when no LIMIT is involved. Under a LIMIT, the multiset differs and is caught, but `totalOrder` refuses most such statements with an expression key.
- **Wrong rows before an error:** where the engine gives some rows and then an error, the rows before the error are not compared, nor is the position of the error.
- **Values the call never reads:** values through Exec are never compared, and in the driver's pair the rows of `QueryRow` are dropped on both sides, so the values of a `QueryRow` are not compared at all.

What the excuse does keep: where SQLite gives an error, the engine must give exactly that error, and where both give rows, the columns (names and declared types) and the multiset of rows must match. In short, the pairs check names, declared types, the multiset of values, and SQLite's errors. They do not check order, timing, or whether a refusal or an evaluation error was due.
