# The select list

A richer select list, in three steps. Step 1, built on 2026-12-02 on branch `select-list`, is expressions and `as` aliases as result columns of `select ... from <table>`. Markus agreed the step with the words "Leave out count(*) for now, otherwise agreed". Step 2, built on 2026-12-02 on branch `select-no-from`, is a `select` without `from`. Step 3 is `exists`, with a comparison as a result column; the aggregates come later.

## Step 1: expressions and aliases

```sql
select v1 + 1 as n, lower(v2), v1, * from t1 where v1 > ? order by n, v1 limit 3;
select k as key, s || '!' from t1 order by key desc;
```

### What is supported

- A result column is any expression that s4ql evaluates: a literal, `null`, a `?`, a column, arithmetic, `||`, `lower`, and `hex`. Such columns mix with plain columns and `*`, in any number and order.
- A result column, a plain column included, may have an alias with `as`. A name in double quotes is an alias like any other.
- `?` in the select list is numbered in the order of the text, so before those of the `where`.
- `order by` may name an alias, by SQLite's rule: an alias wins over a column of the table with the same name, and of two equal aliases the first wins. The alias of a plain column orders by that column, which an index may deliver. The alias of an expression is sorted in memory. The alias of a literal or a `?` orders nothing and is dropped as a key; an `order by` of such aliases alone gives the rows as a select without `order by` does.
- `Rows.Columns()` gives the alias, the name of the column as the table stores it, or, for an expression without an alias, SQLite's name: the text of the expression as written, from its first token up to the next token, with trailing white space trimmed and comments kept. The declared type is that of the column for a plain column, also with an alias, and empty for an expression, as in SQLite.

### What is refused

Each is refused with s4ql's `not supported` error, at the offset of the refused text, and gives SQLite's syntax error first where the text is one. The refusals of the statement pass come before any value is computed, in the order of the text.

- An alias without `as`, such as `select v1 + 1 n`: "alias without AS".
- An alias written as a string, such as `select v1 as 'n'`: "single-quoted name"; in brackets or backticks: "name in brackets" and "name in backticks", as before.
- A name of `order by` that is the alias of a result column after `*`, such as `select *, k as i from t order by i`: "alias after * in ORDER BY". SQLite names each column of `*` by its name, as an alias, so where the table has a column of that name, that column wins over the later alias, and the statement pass, which does not know the table, cannot tell. Found by the self-review, where s4ql gave other rows than SQLite under `limit 2`. An alias before `*` wins, and is supported.
- An alias used in the `where`, such as `select v1 + 1 as n from t1 where n > 5`: "alias in WHERE". SQLite takes the name for the alias where the table has no column of that name, so s4ql refuses it as not supported and never gives `no such column`. Where the table has a column of that name, the name is the column, as in SQLite. The refusal comes after all of SQLite's errors of names (the select list, then the `where`, then the `order by`). A correlated name and an alias in the `where` are refused in the order of the text, the first one only, also of two aliases in one condition. In a subquery, an alias of the outer select is a correlated name: "correlated subquery".
- Every aggregate, `count(*)` included: "function other than lower or hex", as before.
- `distinct`: "DISTINCT or ALL", as before.
- A comparison or `is` as a result column, such as `select v1 = 1`: "comparison as a result column", since the evaluator has no comparison as a value yet.
- An expression in parentheses alone, such as `select (v1)`: "parentheses", as in `where`.
- An expression or alias in `returning`: "result column other than a column or *", as before.
- A `select` without `from` and `exists` stay refused, as before.

### The rules decided

- **The order of the checks.** The names of the select list, then of the `where`, then of the `order by`, each in the order of the text, with SQLite's `no such column`. Then s4ql's refusals of a name of the `where`, as above. Then SQLite's `string or blob too big` for a result name longer than the length limit, then for a literal or argument of the select list, then of the `where`, then of the `limit`. Then the types of the select list, then of the `where`, then of the `limit`. Then the order under a `limit`, by `totalOrder`. SQLite gives `string or blob too big` for a name of a result column (alias, column name, or text of an expression) longer than the limit when it prepares the statement, after all of its errors of names.
- **More than 2,000 result columns,** each `*` counting as the columns of its table, give SQLite's `too many columns in result set`, once the table is found and before the tables of the subqueries and any name, as SQLite gives it. This holds for a plain select list too, which had no such check before.
- **When a value is computed.** A result column is computed when its row is given, after the `where`, the order, and the `limit`. So `select 12 / (k - 3) from t order by k limit 0` gives no error, and the error of the third row comes from the third `Next`, after two rows. The exception: an expression that `order by` sorts by through its alias is computed for every row that passes the `where`, before the first row is given, and its error comes before any row.
- **A total order.** `totalOrder` stays the one rule. The alias of a plain column of the primary key counts as that column, and an expression never makes an order total. So `select k + 1 as n from t order by n limit 1` is refused as an order that can tie.
- **Rows that tie** in a sort in memory come in the order of the primary key, or its reverse where the scan runs backward, as the cache's sort orders them.
- **Plain values.** A literal or a `?` alone as a result column is computed once before the access, with the other values without a column, so a literal that is too long fails before any row.

### Differences from SQLite

Accepted by the lead on 2026-12-02 as SQLite's answer or an error:

- A literal longer than the length limit, alone in the select list, such as `select '<1,001 bytes>' as n from e`, fails in s4ql before any row, also on an empty table, where SQLite computes it only when a row reaches it and gives no error. This is the rule "a text without a column fails before any row" of the roadmap.
- Without `limit`, SQLite's sorter computes the result columns of every row before it gives the first, so an error of a later row comes before any row. s4ql gives the earlier rows first and then the error, by the rule above. With `limit`, SQLite defers them as s4ql does.
- SQLite gives `null` for a division by zero, where s4ql gives its evaluation error, as everywhere.
- A part without a column of an expression with a column, such as `? || ?` in `select ? || ? || s from e`, is computed with it on each row, so on an empty table s4ql gives no error where SQLite computes the part once before any row and gives `string or blob too big` for a text too long. This is the open item of [text-functions.md](text-functions.md) on such parts, now also in the select list.

### How it is checked

- The statement pass: `checkCases` and `checkResults` in `internal/sql/stmt` compare each supported text with SQLite, its names, its rows, and its errors, and each refused text with its refusal.
- The engine: `TestEngine_selectList` in `internal/engine/results_test.go` compares two engines (by key and scanning all) with SQLite: names, declared types, rows, the order of rows under `order by`, the errors of names in their order, the refusals and their offsets, the types, the timing of an evaluation error, `limit 0`, an `order by` key computed before the first row, `totalOrder`, and `string or blob too big` for names, literals, and arguments.
- The driver: `TestSelectList` in `conn_test.go` through `database/sql`: `Columns()` and `DatabaseTypeName`, scanning each type and `null`, parameters in the select list, directly and prepared, the order by an alias, a later row's error after the earlier rows, `limit 0`, and the refusals.
- Planted one at a time and taken out, each failing the tests named:
  - the text of an expression not used as its name: four subtests of `TestEngine_selectList` and the names subtest of `TestSelectList`;
  - the declared type of an aliased column dropped: five subtests of `TestEngine_selectList` and two of `TestSelectList`;
  - a column of the table winning over an alias in `order by`: the order subtests of both;
  - `desc` ignored in the sort in memory: the order subtests of both;
  - `null` sorted last in ascending order: the order subtest and the `limit` subtest of `TestEngine_selectList`, and the order subtest of `TestSelectList`;
  - every result column computed before the first row is given: the timing subtests of both;
  - an error of a sort key ignored, as `null`: the sort timing subtest and the length subtest of `TestEngine_selectList`, and the timing subtest of `TestSelectList`;
  - the refusal of an alias in the `where` before the names of the `order by`: the names subtest of `TestEngine_selectList` and the refusals subtest of `TestSelectList`;
  - an alias in the `where` taken as `no such column`: two subtests of `TestEngine_selectList` and the refusals subtest of `TestSelectList`;
  - the alias of a column of the key not counted by `totalOrder`: the order and `limit` subtests of both;
  - no `string or blob too big` for a long name: the length subtest of `TestEngine_selectList`;
  - an outer alias in a subquery not taken as correlated: the `where` subtest of `TestEngine_selectList`;
  - a type of the select list not refused before those of the `where`: the types subtest of `TestEngine_selectList`.
- The generated checks do not write expressions or aliases in the select list yet; `stmttest.ArithmeticRefused` and `stmttest.TextRefused` now refuse a result column in `returning` instead of in a select.
- The pairs of arbitrary texts, `FuzzSQL` and `FuzzSQL_core` in the engine and `FuzzSequence` and `TestSequences` in `drivercheck`, judge a select with `Results` by `pair.checkSelectList`: SQLite's answer, with the rows as a multiset, or, where SQLite gives rows, a refusal, an evaluation error, or `string or blob too big`, excused as `excusedSelectList`. Their models read only `stmt.Select.Columns`, so without it they took such a select for `select *`; a self-review found 17 of 22 such texts failing in the engine's pair. Seeds of `FuzzSQL` and a sequence of `drivercheck` hold select lists.

### The review of pull request #297

An independent review on 2026-12-02 found no statement where s4ql gives another answer than SQLite, and no refusal or error in the wrong place, in about 230 probes through both engines. Of 17 faults it planted, three that matter were caught by no test, and the fixes added a test for each, in `TestEngine_selectList`, each failing under its fault:

- Sort keys computed for rows that the `where` rejects (the `sortRows` under the `filter`): `select k, 12 / (k - 3) as n from t where k <> 3 order by n`, and the same with `where k > 3 ... order by n, k limit 1`, which give SQLite's rows and no division by zero.
- `compareKey` comparing reals by their integer part, or blobs in reverse: `select k, r / 4 as n from t order by n, k`, where three reals share the integer part 0, and `select k, i + 1 as n, b from bs order by b, n` on a table of blobs out of insertion order, one a prefix of another, the empty blob, and a tie.
- The last of two equal aliases winning (`aliasOf` in `internal/sql/stmt`): `select k, i as n, -i as n from t order by n, k`, whose two aliases order the other way round. Before, only `TestCheck` in `internal/sql/stmt` caught it.

Of its low findings, `resultList.first` was removed: an ORDER BY of an alias after `*` is refused, so the item of the result column that an ORDER BY names is always its number less one, and `resultList.item` now gives an internal error if a `*` comes before it. The example of a comment that `totalOrder` would refuse (`limit 0` without `order by`) now has its `order by k`, and the roadmap lists `exists` as planned only, no longer also as undecided.

### Open

- **The sort in memory has no bound.** `sortRows` in `internal/engine/results.go` holds every row that passes the `where` before it gives the first, as the rows of `returning` are held; see [operators.md](operators.md).
- **The excuse of the fuzzed pairs is loose.** `excusedSelectList` is to be replaced by rules, as `pair.checkArithmetic` does for `where`, when the generated checks of the select list are built. In both pairs (`internal/engine/differential_test.go` and `internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`), the review found that an engine wrong in any of these ways still passes:
  - any refusal where SQLite gives rows, with any message, at any offset, for any reason, such as a wrong refusal of a `limit` under a total order;
  - any evaluation error where SQLite gives rows, on any row and at any time, such as keys or result columns computed for rows that should not have them;
  - any `string or blob too big` where SQLite gives rows, also for a short name or value;
  - the wrong order of rows, since rows are compared as a multiset: `desc` ignored, `null` placed wrong, keys compared in the wrong order, the wrong comparison of reals or blobs, and a column winning over an alias, wherever no `limit` is involved;
  - wrong rows before an error, since the rows before an error and the position of the error are not compared;
  - values that the call never reads: through `Exec`, and in the driver's pair the rows of `QueryRow`, which are dropped on both sides.
  What the excuse keeps: where SQLite gives an error, the engine must give exactly that error, and where both give rows, the names, declared types, and multiset of rows must match.
- **A comparison or `is` as a result column** is refused only because neither `stmt.Expression` nor the evaluator in `internal/expr` has a node that yields a value of 0, 1, or `null`; comparisons exist only as conditions of a `where`. Such a node would refuse operands of different types, and `is` and `is not` would never give `null`. `select exists (...)` needs the same node, so building comparisons as values first shares that work.
- **`(v)` alone stays refused.** SQLite makes no node for parentheses, so `select (k) from t` is named `k`, with the declared type of `k`; named by its text, as other expressions are, it would be `(k)` with no declared type. Supporting it means unwrapping parentheses around a bare column to the column, with its name and declared type, and naming every other expression in parentheses by its text.
- **The refusal "alias after * in ORDER BY" is stricter than it needs to be.** It refuses also where the table has no column of that name, such as `select *, k + 1 as n from t order by n`, which SQLite orders by the alias. The engine knows the table and could decide this case.
- **The generated checks,** the planted bugs of the simulation, the driver's generated test, and mutation testing of this step are not done. The generators of `internal/sql/stmt/stmttest` write no expression or alias in the select list.
- **The tie-break in reverse** of `sortRows`, for a scan that runs backward, is not observable in a test, since an order that ties gives its rows as a multiset.
- **The event of a query sorted in memory** has no `statement.order`, since the access orders nothing; the engine's README says that a query with `order by` has it.
- **Two forms of a select list.** `stmt.Select.Columns` and `Select.Results`, and the plan's `Project.Columns` and `Project.Results`, stand side by side, with two operators and two lookups of `order by`. The models of the generated checks read `Columns == nil` as `*`, which a select with `Results` breaks once the generators write one. Since formats break freely, `Results` could become the only form.

## Step 2: a select without FROM

```sql
select 1;
select 'test' as value;
select ? + 1 as n, lower(?), null;
```

glue's ping is `select 1`, and its tests use `select 'test' as value`.

### What is supported

- `select` and a select list without `from` gives exactly one row. A result column is any value that step 1 takes: a literal, `null`, a `?`, arithmetic, `||`, `lower`, and `hex`, each with an alias with `as` or without one.
- It runs wherever a select runs through the driver: `Query`, `QueryRow`, and `Exec`, prepared and run again with other arguments, outside a transaction, and in a write and a read-only transaction.
- The names and declared types follow step 1: the alias, or SQLite's name of the expression, and no declared type. The name of the last value of a statement without a semicolon runs to the end of the text, comments included, as SQLite names it: `select 4 /* e */` names its column `4 /* e */`.

### What SQLite gives, and s4ql with it

- A `*` anywhere in the list: `no tables specified`, also after a name that SQLite does not find (`select x, *`).
- A name: `no such column: x`, for the first in the text, also where a table has a column of that name, and with the question about a string literal for a name in double quotes. An alias is no name there: `select 1 as a, a` gives `no such column: a`.
- Above 2,000 result columns: `too many columns in result set`, before both, where a `*` counts as no column (`select 1, ..., 1, *` with 2,000 values gives `no tables specified`, with 2,001 the error of the columns).
- Then the lengths and the types of the list, as in step 1, and SQLite's syntax errors before everything, such as `incomplete input` for `select 1 where`.

### What is refused

Each with s4ql's `not supported` error, at the first token of the clause:

- `where`: "WHERE without FROM", also where SQLite gives `no such column` for a name of the select list (`select k where 0`), since that is no syntax error.
- `order by`: "ORDER BY without FROM".
- `limit`: "LIMIT without FROM".
- Everything step 1 refuses keeps its name: an alias without `as` ("alias without AS"), aggregates and `count(*)` ("function other than lower or hex"), `distinct` ("DISTINCT or ALL"), a comparison or `is` ("comparison as a result column"), `(1)` ("parentheses"), `exists` ("EXISTS"), and so do the other clauses after a select list, such as `group by` ("GROUP BY clause") and `union` ("compound SELECT").
- **A subquery without `from`** stays refused as "SELECT without FROM", at its closing parenthesis: `where k = (select k)`. Its select list takes only a column or `*`, which without a table is a correlated name (refused) or `no tables specified`; supporting a value there, such as `(select 1)`, needs the select list of a subquery to grow first.

### The rules decided

- **A read like any other.** The engine projects one row of no values (`engine.oneRow`) in the read transaction of every query, so the statement needs the instance to serve, refuses with `ErrNotServing` where it does not, and fails after a stop or a close as any read does. There is no path that answers without the instance.
- **The order of the checks.** `too many columns in result set`, then `no tables specified`, then `no such column`, then the lengths of the list, then its types (`engine.build.withoutTable`).
- **When a value is computed.** A literal or a `?` alone with the lengths, before any row; an expression when the row is given, so its evaluation error comes from the first `Next`, through `Rows.Err`, or from `QueryRow.Scan`, and through `Exec`. `select 1 / (1 - 1)` is s4ql's division by zero, where SQLite gives `null`, as everywhere.
- **A literal or argument too long** gives `string or blob too big` before any row, by the rule for a text without a column; SQLite gives it at its one row, so the answers agree.
- **Telemetry.** The event has `statement.kind` select and the empty `statement.table`, as a drop index has, and none of the attributes of an access (`statement.access`, `.rows_read`, `.direction`, `.order`), since it reads no table; the span has no collection name.
- **The plan.** A `Project` over a `Values` of one row of no values, which `Format` prints as `values ()`. `stmt.Select.Table` is the zero `Name`, which `Select.HasTable` reports. `engine.NewPlan` panics for a select without a table that has a WHERE, an ORDER BY, a LIMIT, or a subquery, so that a pass that let one through gives no row that ignores it.

### How it is checked

- The statement pass: cases in `checkCases` and a subtest of `TestCheck`, each accepted text run in SQLite by `checkWithoutFrom` (the error for `*` and a name, else one row with its names and the values of a parenthesized reference text and of the canonical text). The near miss `select v` of `TestGenerate_nearMisses` became `select v where 1`.
- The engine: seven subtests of `TestEngine_selectList` on two engines (against SQLite: rows and names with arguments of each type, the errors in their order, the refusals, the types of arguments, the timing of an evaluation error, the length limit; and a context that has ended), the plan, three cases of `TestEngine_errors`, a subtest of `TestEngine_report` (the read transaction, the refusal without the lease, the event), and `TestBuild` for the plans that no statement gives.
- The driver: five subtests of `TestSelectList` in `conn_test.go`.
- The fuzzed pairs: seeds of `FuzzSQL`, and the sequence "a select without FROM" of `drivercheck`, which runs in both kinds of transaction. A select without FROM with `Results` goes through `pair.checkSelectList` and its excuse, which covers the evaluation errors; one with `*` or a name compares SQLite's error exactly. In `drivercheck`, whose second build of SQLite has DQS on, the first name in double quotes of a select without FROM gets the pinned build's error through `pair.quoted` (`missingWithoutFrom`), and `QueryRow` compares its one row. An error of a select list that SQLite gives when it prepares the text and s4ql when it runs the statement, `no such column`, `no tables specified`, and `too many columns in result set`, is excused there as for every statement (`atPrepare`), and a select list run with another number of arguments than its parameters is judged by `pair.checkArguments`.
- Planted one at a time and taken out, each failing the tests named:
  - two rows: three subtests of `TestEngine_selectList`, `TestEngine_report`, two subtests of `TestSelectList`;
  - no row: four subtests of `TestEngine_selectList`, `TestEngine_report`, three subtests of `TestSelectList`;
  - `where` read and ignored: three cases of `TestCheck`, the refusals subtests of `TestEngine_selectList` and `TestSelectList`;
  - the first argument bound twice: three subtests of `TestEngine_selectList`, three of `TestSelectList`;
  - `no tables specified` replaced by a refusal: `TestEngine_errors`, `TestEngine_report`, the errors subtest of `TestEngine_selectList`, two subtests of `TestSelectList`, and both runs of the `drivercheck` sequence;
  - `no such column` before `no tables specified`: `TestEngine_errors`, the errors subtests of `TestEngine_selectList` and `TestSelectList`;
  - expressions computed before the first row: the timing subtests of `TestEngine_selectList` and `TestSelectList`;
  - the row given without the read transaction: `TestEngine_report` and the subtest of `TestSelectList` on an instance that does not serve;
  - the name of the last value cut at its last token: a subtest of `TestCheck` and the rows subtest of `TestEngine_selectList`.

### The review of pull request #303

An independent review on 2026-12-02 found no statement where s4ql gives another answer than SQLite, and no reachable panic, in about 230 probes through both engines and 45 through the driver. Of seven faults it planted, four were caught by no test; the fixes added a test for each, each failing under its fault:

- `no such column` naming the last name of a plain list instead of the first: `select k, nope` and `select nope, k` in the errors subtest of `TestEngine_selectList`, and `select v1, nope` in `TestEngine_errors`.
- The types of the list checked before its lengths: `select ? + 1` and `select 1, ? + 1 as n` with a text argument over the limit in the length subtest, which give `string or blob too big`, not the refusal of text in arithmetic.
- `engine.oneRow` ignoring a context that has ended: a new subtest cancels the context between `Query` and the rows, and the rows must give `context.Canceled` and no row; a context cancelled before `Query` fails there, in the read transaction.
- "ORDER BY without FROM" refused also where another clause comes first: `select 1 group by 1 order by 1` ("GROUP BY clause") and `select 1 window w as () order by 1 limit 1` ("WINDOW clause") in the refusals subtest. The code already named the first clause in the text; only the test was missing.

The name of the last value before a semicolon (`select 4 ;`, `select 4 /* e */ ; -- f`, `select 1, 'x' -- tail` and a semicolon on the next line) is now in the rows subtest of `TestEngine_selectList` too, which fails when the name runs to the end of the text before a last semicolon. A statement of several in one text has no engine or driver test of its names: `Query` refuses a second statement, and `ExecAll` gives no columns, so only the statement pass (`TestCheck`) sees them.

Two comments were rewrapped (`withoutTable`, and `checkSelectList` in `drivercheck`).

**The failing `FuzzSQL` input was a bug in the test, from step 1.** `select .2/(1 - v1) as n from t1 order by n` fails two rows of `t1` with an overflow and a division by zero, and which comes first depends on the direction of the scan, which is drawn for each query; the rules allow both. `pair.bothWays` accepts two different evaluation errors only for a statement that `expressed` reports, and neither `expressed` nor `stmttest.ArithmeticSites` looked at `Select.Results`, so the messages were compared exactly. Now `bothWays` takes such a select too (`listed`), and `ArithmeticSites` gives each expression of the select list a site (`ArithmeticSite.Result`), guarded by the whole `where`, as SET is. `pair.justify` then accepts the other run's error only where SQLite's result of that operator shows the quirk for a row that the `where` holds for; an expression without a column in the select list of a select from a table needs such a row too (`QuirkQuery`). Where the select list is the only arithmetic, both paths compute it on the same rows, so an evaluation error by one path and no error by the other fails the pair (`listedBothWays`). `expressed` stays as it was, so the other checks that it gates (`everyPath`, `checkAccess`, the tallies of `reach`) are unchanged, and the checks of text that model SET and the `where` skip the sites of the select list (`unlistedSites`). The engine did not change. The input and `select .2/(1 - v1) from t1` are in the committed corpus of `FuzzSQL`, and a subtest of `TestPair_arithmetic` runs the review's smallest example, `select 1 / k + k * 2 from t` on the rows 0 and 9223372036854775807, with the directions of the scans from a fixed seed, and requires that both errors are accepted, that the pair reached two different errors, and that three wrong ones and an error by one path beside rows by the other are not.

### Open

- **The generated checks** do not write a select without FROM; the planted bugs of the simulation, the driver's generated test, and mutation testing of this step are not done.
- **`where`, `order by`, and `limit` without `from`** stay refused until something needs them; SQLite takes them, and `where` gives zero or one row.
- **A subquery without `from`**, as above.
- **The excuse of the fuzzed pairs** (`excusedSelectList`) now also lets through any refusal, evaluation error, or `string or blob too big` of a select without FROM where SQLite gives its row, as it does for step 1, without checking that SQLite's own value justifies the error.
- **A name in double quotes in an expression of a select with FROM** (`select "nope" + 1 from t`) still fails `drivercheck`'s `checkSelectList` against the build with DQS on, from step 1; `pair.quoted` could take it as it now takes a select without FROM.
- **`FuzzSQL` found `select .2/(1 - v1) as n from t1 order by n`** (input `64c5199df97a24fa`, with `bool(true)`), whose two instances give an overflow and a division by zero, by the rules and by the path. It was a bug in the test from step 1, and is fixed; see the review of pull request #303 above.
- **The judgement of an evaluation error of the select list is looser than the rules in two ways.** A site of the select list is guarded by the whole `where` only, so `justify` accepts an error of a later result column of a row whose earlier result column fails first (`select k * 2, k + k from t` on the largest `k` accepts an overflow at `k + k`), as it does for SET; and it does not leave out the rows past a `limit`. Where one path gives a text too long and the other an evaluation error, of a select whose text and arithmetic are both only in its select list, the pair still compares the messages exactly, since `textIn` does not look at the select list. Each is to be replaced when the generated checks of the select list bring rules, as `pair.checkArithmetic` has for the `where`.
- **`pair.quoted` in `drivercheck` accepts the pinned build's error at any stage after Prepare.** A wrong s4ql that returned the columns from `Query` and gave `no such column` only from `Rows.Next` would pass. The engine tests fix the stage, so this is low.
- **`pair.checkArguments` in `drivercheck` lets s4ql's own parameter count judge itself.** Each run of a select list with another number of arguments than its parameters must give `engine.Check`'s error, so a miscount by the statement pass would be repeated by the check and excused. Before step 2 such a select list was compared with mattn's driver. The engine and driver tests that bind arguments in a select without FROM would catch a miscount.
