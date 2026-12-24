# The select list

A richer select list, in three steps. Step 1, built on 2026-12-02 on branch `select-list`, is expressions and `as` aliases as result columns of `select ... from <table>`. Markus agreed the step with the words "Leave out count(*) for now, otherwise agreed". Step 2, built on 2026-12-02 on branch `select-no-from`, is a `select` without `from`. Step 3, built on 2026-12-03 on branch `select-exists`, is a comparison and `exists` as values. The aggregates come later.

## Step 1: expressions and aliases

```sql
select v1 + 1 as n, lower(v2), v1, * from t1 where v1 > ? order by n, v1 limit 3;
select k as key, s || '!' from t1 order by key desc;
```

### What is supported

- A result column is any expression that s4ql evaluates: a literal, `null`, a `?`, a column, arithmetic, `||`, `lower`, and `hex`. Such columns mix with plain columns and `*`, in any number and order.
- A result column, a plain column included, may have an alias with `as`. A name in double quotes is an alias like any other.
- `?` in the select list is numbered in the order of the text, so before those of the `where`.
- `order by` may name an alias, by SQLite's rule: an alias wins over a column of the table with the same name, and of two equal aliases the first wins. The alias of a plain column orders by that column, which an index may deliver. The engine sorts by an expression alias in Go up to 1 MiB of rows, and beyond that in a [read spool](operators.md#spooling-reads). The alias of a literal or a `?` orders nothing and is dropped as a key; an `order by` of such aliases alone gives the rows as a select without `order by` does.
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
- **Rows that tie** in such a sort follow the primary key in the drawn direction, even when the scan uses a secondary index.
- **Plain values.** A literal or a `?` alone as a result column is computed once before the access, with the other values without a column, so a literal that is too long fails before any row.

### Differences from SQLite

Accepted by the lead on 2026-12-02 as SQLite's answer or an error:

- A literal longer than the length limit, alone in the select list, such as `select '<1,001 bytes>' as n from e`, fails in s4ql before any row, also on an empty table, where SQLite computes it only when a row reaches it and gives no error. This is the rule "a text without a column fails before any row" of the roadmap.
- Without `limit`, SQLite's sorter computes the result columns of every row before it gives the first, so an error of a later row comes before any row. s4ql gives the earlier rows first and then the error, by the rule above. With `limit`, SQLite defers them as s4ql does.
- SQLite gives `null` for a division by zero, where s4ql gives its evaluation error, as everywhere.
- A part without a column of an expression with a column, such as `? || ?` in `select ? || ? || s from e`, is computed with it on each row, so on an empty table s4ql gives no error where SQLite computes the part once before any row and gives `string or blob too big` for a text too long. This is the open item of [text-functions.md](text-functions.md) on such parts, now also in the select list.

### Open: SQLite's sorter record

Found on 2026-12-22, and older than the read spool. SQLite sorts by an alias of an expression with a record of the keys and the result columns, and gives `string or blob too big` where that record passes the length limit, though each value fits. s4ql gives the rows. In `select k, s || 'x' as n, lower(s) as m from t order by n, k`, an `s` of 502 bytes does this at a limit of 1,000. At SQLite's limit of 1,000,000,000 bytes it takes a row of that size. The sort by an aggregate checks the record already (`sorterLength` in `internal/engine/spool.go`).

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

- **The excuse of the fuzzed pairs is replaced by rules in both pairs**: in the engine's in [step 4](#step-4-the-workload-and-the-judgement-by-rules), and in `drivercheck`'s in [step 5](#step-5-the-drivers-generated-test-judges-by-rules), where what stays loose is listed.
- **A comparison or `is` as a result column** was built in step 3, with `exists`; see [Step 3](#step-3-comparisons-and-exists-as-values).
- **`(v)` alone stays refused.** SQLite makes no node for parentheses, so `select (k) from t` is named `k`, with the declared type of `k`; named by its text, as other expressions are, it would be `(k)` with no declared type. Supporting it means unwrapping parentheses around a bare column to the column, with its name and declared type, and naming every other expression in parentheses by its text.
- **The refusal "alias after * in ORDER BY" is stricter than it needs to be.** It refuses also where the table has no column of that name, such as `select *, k + 1 as n from t order by n`, which SQLite orders by the alias. The engine knows the table and could decide this case.
- **Mutation testing** of this step is not done. The planted bugs of the simulation are in [step 6](#step-6-the-simulation-runs-the-select-list-with-planted-bugs).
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

- A `*` anywhere in the list: `no tables specified`, also after a name that SQLite does not find (`select x, *`). Since step 3, the `no such table` of the first subquery of `exists` in the text comes before it, and no other error of a subquery does; see [Step 3](#step-3-comparisons-and-exists-as-values).
- A name: `no such column: x`, for the first in the text, also where a table has a column of that name, and with the question about a string literal for a name in double quotes. An alias is no name there: `select 1 as a, a` gives `no such column: a`.
- Above 2,000 result columns: `too many columns in result set`, before both, where a `*` counts as no column (`select 1, ..., 1, *` with 2,000 values gives `no tables specified`, with 2,001 the error of the columns).
- Then the lengths and the types of the list, as in step 1, and SQLite's syntax errors before everything, such as `incomplete input` for `select 1 where`.

### What is refused

Each with s4ql's `not supported` error, at the first token of the clause:

- `where`: "WHERE without FROM", also where SQLite gives `no such column` for a name of the select list (`select k where 0`), since that is no syntax error.
- `order by`: "ORDER BY without FROM".
- `limit`: "LIMIT without FROM".
- Everything step 1 refuses keeps its name: an alias without `as` ("alias without AS"), aggregates and `count(*)` ("function other than lower or hex"), `distinct` ("DISTINCT or ALL"), a comparison or `is` ("comparison as a result column"), `(1)` ("parentheses"), `exists` ("EXISTS"), and so do the other clauses after a select list, such as `group by` ("GROUP BY clause") and `union` ("compound SELECT"). Step 3 has since taken a comparison, `is null`, `is not null`, and `exists` as result columns; see [Step 3](#step-3-comparisons-and-exists-as-values).
- **A subquery without `from`** stays refused as "SELECT without FROM", at its closing parenthesis: `where k = (select k)`. Its select list takes only a column or `*`, which without a table is a correlated name (refused) or `no tables specified`; supporting a value there, such as `(select 1)`, needs the select list of a subquery to grow first.

### The rules decided

- **A read like any other.** The engine projects one row of no values (`engine.oneRow`) in the read transaction of every query, so the statement needs the instance to serve, refuses with `ErrNotServing` where it does not, and fails after a stop or a close as any read does. There is no path that answers without the instance.
- **The order of the checks.** `too many columns in result set`, then `no tables specified`, then `no such column`, then the lengths of the list, then its types (`engine.build.withoutTable`). Since step 3, the errors of the tables of its subqueries come after the first of these, and with a `*` only the table of the first subquery is looked up; see [Step 3](#step-3-comparisons-and-exists-as-values).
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

- **Mutation testing** of this step is not done. The planted bugs of the simulation are in [step 6](#step-6-the-simulation-runs-the-select-list-with-planted-bugs).
- **`where`, `order by`, and `limit` without `from`** stay refused until something needs them; SQLite takes them, and `where` gives zero or one row.
- **A subquery without `from`**, as above.
- **`FuzzSQL` found `select .2/(1 - v1) as n from t1 order by n`** (input `64c5199df97a24fa`, with `bool(true)`), whose two instances give an overflow and a division by zero, by the rules and by the path. It was a bug in the test from step 1, and is fixed; see the review of pull request #303 above.
- **The judgement of an evaluation error of the select list is looser than the rules in two ways.** A site of the select list is guarded by the whole `where` only, so `justify` accepts an error of a later result column of a row whose earlier result column fails first (`select k * 2, k + k from t` on the largest `k` accepts an overflow at `k + k`), as it does for SET; and it does not leave out the rows past a `limit`. Where one path gives a text too long and the other an evaluation error, of a select whose text and arithmetic are both only in its select list, the pair still compares the messages exactly, since `textIn` does not look at the select list. Each is to be replaced when the generated checks of the select list bring rules, as `pair.checkArithmetic` has for the `where`.
- **`pair.quoted` in `drivercheck` accepts the pinned build's error at any stage after Prepare,** for an update, a delete, an insert, and a select of columns only. A wrong s4ql that returned the columns from `Query` and gave `no such column` only from `Rows.Next` would pass. The engine tests fix the stage, so this is low. A select with a value or an alias, and a statement with EXISTS, take the pinned build's error at the step before any row since step 5.
- **`pair.checkArguments` in `drivercheck` judges by SQLite's count of parameters** since step 5, for every statement that SQLite prepares; for one that it does not, by `engine.Check`'s count, as before.

## Step 3: comparisons and EXISTS as values

```sql
select k, v = 1, v is null, v <> ? as n from t;
select exists (select * from migrations);
select k from t where exists (select * from u) and k > ?;
```

glue's migration library checks its state with `select exists (select * from migrations)`.

### What is supported

- A comparison (`=`, `==`, `!=`, `<>`, `<`, `<=`, `>`, `>=`) or `is null` / `is not null` as a whole result column, such as `select k, v = 1, v is null, v <> ? as n from t`, also without `from`: `select 1 = 1, null is not null`. Its value is SQLite's 1, 0, or `null`. A `null` on either side of a comparison gives `null`; `is null` and `is not null` never give `null`. It is computed for each row when the row is given, as the expressions of step 1 are.
- `exists (select ...)` as a whole result column, with and without `from`: `select exists (select * from migrations)` and `select k, exists (select x from u where x = ?) as e from t`.
- `exists (select ...)` as a whole condition of a `where`, alone or joined by `and`, also beside a scalar subquery, in a `select`, an `update`, and a `delete`: `select k from t where exists (select * from u) and k > ?` and `delete from t where exists (select * from u where x = 'z') and k = 1`.
- The select list of the subquery of `exists` may be `*`, columns, or expressions of literals, `?`, arithmetic, text, and comparisons. Its `order by` and `limit` follow the rules of the scalar subquery.
- The names and declared types follow step 1: the alias, or SQLite's text of the result column, and no declared type. Through the driver, such a column scans into `bool`, `int64`, and `sql.NullBool`.

### What SQLite gives, and s4ql with it

- A table that does not exist: `no such table`, before any `no such column`. SQLite finds the table of the statement and then the tables of all its subqueries, in the order of the text, before it looks up any name.
- A name in the select list of `exists` that its table does not have: `no such column`. SQLite resolves the names of that list although it never computes it.
- An alias of the outer select list inside an `exists` of the select list: `no such column`, since an alias is no name there.
- More than 2,000 result columns in the select list of `exists`, a `*` counting as the columns of its table: `too many columns in result set`, once the table of the subquery is found. So each subquery gives, in the order of the text, the `no such table` of its table and then the error of its columns: `select exists (select * from nope), exists (select 1, ..., 1 from u)` gives `no such table: nope`, and with the two the other way round, `too many columns in result set`.
- A select without `from`: `too many columns in result set` of its own list. Then, with a `*` anywhere in the list, SQLite looks up the table of the first subquery in the text and stops: its `no such table` replaces `no tables specified`, and otherwise `no tables specified` comes, whatever the later subqueries and the columns of the first. So `select *, exists (select * from nope)` gives `no such table: nope`, while `select *, exists (select * from u), exists (select * from nope)` and `select *, exists (select 1, ..., 1 from u)` with 2,001 values give `no tables specified`. Without a `*`: the errors of its subqueries, in the order of the text, each its `no such table` and then its `too many columns in result set`; then `no such column`.
- SQLite's syntax error, where the text is one, before everything.

### What is refused

Each with s4ql's `not supported` error, at the first token of the refused form unless said:

- `not` before anything, so also `not exists`: "NOT operator".
- `and` as a value, such as `select v = 1 and w = 2 from t`: "AND as a value", at the start of the result column.
- `or` as a value, such as `select k, v = 1 or w = 2 from t`: "OR as a value".
- Parentheses around a comparison or a value, such as `select (v = 1) from t` and `select (1 = 1) + 1`: "parentheses".
- A comparison as an operand, such as `select 1 = 1 = 1`: "comparison as an operand".
- `exists` as an operand, such as `select exists (select k from u) + 1 from t`: "EXISTS as an operand".
- `is` with a value other than `null`: "IS with a value other than NULL"; `is distinct from`: "IS DISTINCT FROM".
- `in (select ...)`: "IN". Since the piece of work [IN of a list](in-list.md) it is "IN of a subquery as a value", and `in` of a list is a value.
- A scalar subquery as a result column, such as `select (select k from u) from t`: "subquery".
- An alias inside the select list of the subquery, such as `exists (select k as x from u)`: "alias in a subquery".
- A subquery inside the subquery of `exists`: "subquery in a subquery".
- `exists` in `returning`: "result column other than a column or *"; in `set`, `values`, and `do update`: "EXISTS"; in `order by`: "ordering term other than a column".
- A subquery of `exists` without `from`, such as `select exists (select 1)`: "SELECT without FROM", at the closing parenthesis, as for every subquery without `from`.
- An `exists` of the select list whose height and that of its select together pass SQLite's limit of 1000: "expression deeper than SQLite's limit", at `exists`. The statement pass counts the select list of `exists` in the height of its select, as SQLite does, and SQLite gives `Expression tree is too large (maximum depth 1000)` once it resolves the names. `select exists (select 1 + 1 + ... from u)` takes 499 ones and refuses 500. An `exists` of a `where` counts the same way, and is "WHERE deeper than SQLite's limit".
- Two types compared, such as `select i = 'x' from t`: "an integer compared with text". An integer with a real is refused too ("a real compared with an integer"), as in a `where`. An argument of another type is refused when the statement runs ("text compared with an integer"). A literal `null` meets every type. The refusal comes before any value is computed, the select list's before the `where`'s. In the `where` of the subquery of `exists`, the messages of a `where` hold, such as "an integer literal compared with the column u.x of type TEXT".
- A correlated name in `exists`, in its select list, its `where`, or its `order by`: "correlated subquery". An alias of the outer select list is a correlated name inside an `exists` of the `where`, as for a scalar subquery.
- A `limit` in `exists` without an `order by` that leaves no two rows tied, as every `limit` (`totalOrder`, unchanged).
- Aggregates and `distinct`, as in step 1.

### The rules decided

- **A subquery like the others.** The subquery of `exists` is numbered with the scalar subqueries, in the order of the text. It is not correlated. It runs once, after every check of the statement and before the statement gives or changes a row, in the statement's transaction.
- **The order of the subqueries** is that of the text (`build.compute` in `internal/engine/subquery.go`), by the rule under "Order of rows and expressions" in the roadmap: every subquery of a statement, scalar or `exists`, is computed once, in the order of the text, before the statement reads or changes a row, so the `exists` of the select list come before the subqueries of the `where`. The first subquery that fails gives its error. An `exists` that gives 0 does not stop the others. The telemetry lists the subqueries in that order. (Until the review of this step the order was copied from SQLite's planner; see "The review of pull request #305" below.)
- **When no subquery is computed.** A `select` with `limit 0` computes none, and neither does a write in a read-only transaction. Another condition that is never true, such as `k = null`, `k = ?` bound to `null`, or `k is null` on the primary key, does not keep the subqueries from being computed.
- **Before the first row, not at it.** SQLite runs a subquery of the select list inside its loop, once, at the first row that it gives, so it never runs it on an empty table or where no row passes the `where`. s4ql computes it before the first row, by the rule of the roadmap. So where no row passes, s4ql may give an error where SQLite gives no row: an evaluation error of its own, or SQLite's own `string or blob too big`. "SQLite's answer or an error" allows that direction.
- **The value of `exists`** is 1 if a row of its table passes its `where`, and 0 otherwise. With `limit 0` it is 0 and reads nothing.
- **The rows of `exists`.** It reads forward by the access of its `where`, draws no direction, evaluates its `where` row by row in that order, and stops at the first row that passes. So an evaluation error of a row before that row fails the statement, and one of a row after it does not come.
- **The select list of `exists`** is looked up, with SQLite's `no such column`, and its types are checked, with s4ql's refusals. It is never computed. The length of a literal there is not checked, since SQLite computes none; the length of an argument is, since SQLite binds it.
- **The `order by` of `exists`** is looked up and checked, and not built.
- **In a `where`,** `exists` is a condition of its own (`stmt.OpExists`). Where it is 0, the statement reads by no access (`none`).
- **A select without `from`** gives its errors in SQLite's order, as above (`build.withoutTable`; `inner.find` gives those of each subquery), and computes its subqueries before its one row. Its event records no access, so nothing of what its subqueries read.
- **`and` as a value stays refused,** and is open.
- **A scalar subquery as a result column is not built.** glue does not need it, and its name, its declared type, and its errors in a select list would be rules of its own.
- **Telemetry.** No new attributes; `statement.subqueries` and its attributes count `exists` too.
- **The plan.** `engine.Exists`, which `Format` prints as `exists (subquery N)`. A comparison prints as `(v = 1)`, and a test for `null` as `v IS NULL`. `engine.NewPlan` no longer panics for a select without `from` that has subqueries.
- **The value of a comparison** comes from the evaluator in `internal/expr` (`placeCompare`, `compare`).

### How it is checked

- The statement pass: the cases "The select list, step 3" in `checkCases` of `internal/sql/stmt/check_test.go`, each accepted text run in SQLite by the meaning checks of `TestCheck`. Three near misses of `TestGenerate_nearMisses` changed to forms that stay refused (`isnull`, `not exists`), in a commit of their own. The subtest "should count the select list of EXISTS in the height of its select, as SQLite does" of `TestCheck` runs each edge of the depth in SQLite: the most that is supported runs there, and one more gives SQLite's `Expression tree is too large (maximum depth 1000)`.
- The evaluator: `TestBound_Eval_comparison`, against SQLite, and `TestCheck_comparison` in `internal/expr`.
- The engine, each subtest on an engine that reads by key and one that scans all, against SQLite:
  - in `TestEngine_selectList`, the plan and three subtests: every operator and both forms of `is` on every type, with `null` on either side; the refusals of two types; and the errors of names;
  - in `TestEngine_subquery`, five subtests: 1 and 0 with and without `from` and in the `where`, with arguments in SQLite's order beside a scalar subquery; the errors of names in SQLite's order, with the column limit of `exists` and the order of a select without `from`, and the correlated names; the refusals and the lengths; the rule of evaluation errors, the order of computation, and when nothing is computed ("should compute EXISTS once, before the first row, ..."), the order also against SQLite by its own `string or blob too big`, of a row of `u` of 600 bytes read with `hex(x)` under a length limit of 1000 (since the review of pull request #305 the order and when nothing is computed are pinned by the subtest named in that section below, and this one keeps the rule of evaluation errors); and update, delete, and a transaction that changed the table, committed and rolled back.
- The driver: three subtests of `TestSelectList` in `conn_test.go`: names, declared types, scans into `bool`, `int64`, and `sql.NullBool`, and glue's check before and after a migration; a prepared statement run again after the table changed and in a transaction; and SQLite's errors and the refusals.
- The fuzzed pairs: 12 seeds of `FuzzSQL`, and the sequence "comparisons and EXISTS as values" of `drivercheck`, of 22 calls, which are also seeds of `FuzzSequence`.
- The judgement of the fuzzed pairs changed. The models of both pairs knew scalar subqueries only and panicked on a condition of EXISTS, which has no column: `stmttest.BoundValue of the term of subquery 1, which has no value of its own`, and an index out of range in `stmttest.WhereCases` and in `pair.checkQuotedSubquery`. A statement with `exists` is now judged by `pair.checkExists`, as a select list is: SQLite's answer, with the rows as a multiset, or, where SQLite gives rows or changes, a refusal, an evaluation error, or a text too long of s4ql, excused as `excusedExists`. A write that s4ql fails in this way runs in SQLite in a savepoint that is rolled back, in the engine's pair, or is probed without its changes, in `drivercheck`.
- Both pairs also excuse, as `excusedExistsRefusal`, a write with `exists` that s4ql refuses, for instance with "a real literal for the column t1.v1 of type INT", where SQLite fails on a row that it writes: with `UNIQUE constraint failed`, `NOT NULL constraint failed`, `string or blob too big`, or the `cannot store REAL value in INT column` of a strict table. s4ql refuses before it reads a row, and SQLite fails only as it writes one. `FuzzSQL` found it with `updAte t1 set v1=.000 where eXists(seleCt*from t1)`. That input and one with `.100` are in its corpus, and `exists-refusal-unique` and `exists-refusal-store` are in that of `FuzzSequence`.
- Planted one at a time and taken out, each failing the tests named:
  - `exists` always 1: two subtests of `TestEngine_subquery`, two of `TestSelectList`, and the `drivercheck` sequence;
  - the select list of `exists` computed: two subtests of `TestEngine_subquery`;
  - `exists` reading every row instead of stopping at the first that passes: the evaluation-error subtest of `TestEngine_subquery`;
  - a comparison with `null` giving 0: the values subtest of `TestEngine_selectList`, eight cases of `TestBound_Eval_comparison`, `TestSelectList`, and the `drivercheck` sequence;
  - `<` and `<=` swapped: the values subtest of `TestEngine_selectList` and four cases of `TestBound_Eval_comparison`;
  - the arguments of `exists` bound from the wrong position: two subtests of `TestEngine_subquery`;
  - `exists` of the select list run once per row: the evaluation-error subtest of `TestEngine_subquery`;
  - the subqueries computed in the order of the text, the select list's `exists` first, as the first version of this step did: the same subtest, against s4ql's own errors and against SQLite's `string or blob too big`;
  - the `exists` of the `where` of a select not computed beside `k = null`, as the first version did: the same subtest, against SQLite;
  - no column limit in the select list of `exists`, and `no tables specified` before the `no such table` of a subquery, as the first version had them: the names subtest of `TestEngine_subquery`;
  - the select list of `exists` left out of its height, as the first version had it: the depth subtest of `TestCheck`;
  - two types compared without a refusal: the refusal subtests of `TestEngine_selectList` and `TestEngine_subquery`, a seed of `FuzzSQL`, nine cases of `TestCheck_comparison`, `TestSelectList`, and the `drivercheck` sequence.
- The long runs, on the code after the review's fixes: `go test ./internal/sql/...` in 46 s; `TestDifferential -sequences 400` in 408 s; `TestSimulation` with 100 seeds in 179 s; `FuzzSQL` and the `FuzzSequence` of `drivercheck` for 90 s each (491,000 and 6,600 runs), after the first runs of `FuzzSQL` had found the two refused writes above. `TestSimulation_plantedBugs` was not run: the workload writes no `exists` and no comparison as a value, and `build.compute` gives its statements the same values as before.

### The review of pull request #305

- **What the review found.** The order of the subqueries above copied cases of SQLite's planner: by kind, a stop at an `exists` of 0, `k = null` treated otherwise than `k is null` on the key, and selects otherwise than writes. A reader could not predict it from the text, the code did not match the roadmap in two places (the `exists` after one of 0 were still computed, and only a test for `null` of the key counted, not of any column that takes none), and in writes it was not SQLite's order: `delete from t where exists (select * from u where k > 9) and k = (select k from u where hex(x) = '')` changed nothing in s4ql where SQLite fails with `string or blob too big`, since SQLite computes the scalar subquery of a write's search before its loop (M1). The skip of slice 15 beside a condition that is never true was wrong as well: `select k from t where s = null and i = (select k from u where hex(x) = '')`, and the same `delete`, gave no row in s4ql where SQLite fails, since SQLite computes the subquery as the key of its search of the index on `i` (M4, a difference from SQLite that slice 15 had). A refusal of a later result column before the `exists` of a select without `from` was not tested (M3), nor that an `exists` of 0 reads by no access (L1).
- **The decision**, the lead's, by the spec's "SQLite's plan is not part of the oracle": every subquery of a statement, scalar or `exists`, is computed once, in the order of the text, before the statement reads or changes a row, and none with `limit 0` or for a write in a read-only transaction. So s4ql never gives or changes rows where SQLite fails inside a subquery; where SQLite's plan gives rows without reaching a subquery that fails, s4ql gives the error. The rule is in the roadmap, under "Order of rows and expressions", and [subquery-rows.md](subquery-rows.md), step 10, has what it changed for the scalar subqueries.
- **Removed:** the order by kind and the stop at an `exists` of 0 in `build.compute`, the skip beside a condition that is never true (also slice 15's), `build.write`, and the checks of `computesNone` and of the driver check's `pair.computesNone` for such a condition. `never` keeps the `exists` of 0, for the access: it is computed before the access, and the statement then reads no row, as for `k = null`.
- **What changed against `main`**, against SQLite 3.54.1, with a row of `u` of 600 bytes and a length limit of 1000:
  - M4, `select k from t where s = null and i = (select k from u where hex(x) = '')`, and the same `delete`: no row before, SQLite's `string or blob too big` now, as SQLite;
  - beside `k = null`, `k = ?` of `null`, or `k is null` on the key, a scalar subquery that fails, by a second row, an evaluation error, or a text too long, now fails a select, an update, or a delete that gave no row and changed nothing before; SQLite gives rows or no rows there, or its own error where its plan reaches the subquery;
  - the statements that are new with this pull request: `exists` and the scalar subqueries in the order of the text; an `exists` of 0 no longer stops the others, so `select k from t where exists (select * from u where k > 9) and k = (select k from u where hex(x) = '')` fails where SQLite gives no row, and M1's `delete` fails as SQLite does.
- **The tests**, each with a planted fault that made it fail, taken out after:
  - the subtest "should compute every subquery once, scalar or of EXISTS, in the order of the text, ..." of `TestEngine_subquery`, which replaces the pinned planner cases: the order of the text across kinds in a select, an update, and a delete; every subquery after an `exists` of 0; beside `k = null`, `s = ?` of `null`, and `k is null`; none with `limit 0`, as a literal and as an argument; none for a write in a read-only transaction; and against SQLite, the statements where SQLite fails too (M1, M4, and others), those where SQLite gives rows or no rows and s4ql the error, and one where s4ql's overflow comes before SQLite's `string or blob too big`. Faults: the `exists` before the scalar subqueries; the `exists` of the select list after the `where`; a stop at an `exists` of 0; the skip beside a condition that is never true (which also failed `TestEngine_report`, `TestEngine_arithmetic`, `TestEngine_text`, and the differential pair's new check); `limit 0` ignored; the read-only write computing its subqueries;
  - M3, two cases of the refusal subtest of `TestEngine_subquery`, `select exists (select * from u where 10 / (k - 1) > 0), 1 = 1.0` and the same with `k = 1.0 from t`: fault, the `exists` computed in the type check of the list, before the later items, without `from` and with it;
  - L1, an `exists` of 0 after `10 / (k - 1) > 0` in a select, a delete, and an update, which the engine by key answers as SQLite and the engine that scans all fails on the row of `k` 1, and a case of `TestEngine_report` with an `exists` of 0 before a scalar subquery: fault, `never` ignoring an `exists` of 0;
  - L2, a select with three `exists` in its list and `from`: fault, the second `exists` of the list taking the value of the first.
- The expressions without a column of the `where` come before every subquery, also before an `exists` of the select list (`build.constants`, as the roadmap says of them): two cases of the same subtest, with an overflow of `9223372036854775807 + 1`; fault, those expressions computed after the subqueries.
- **Telemetry.** `statement.subqueries.*` list the subqueries in the order of the text, which is now also the order in which they are computed; a statement beside a condition that is never true has them now, since its subqueries are computed.
- The planted faults of the first round above that name "the order of the text, the select list's `exists` first" and "the `exists` of the `where` not computed beside `k = null`" tested the copied order, and are superseded by those of this section.

### Open

- **`and`, `or`, `not`, and parentheses as values,** and `in (select ...)` as a value, stay refused. `in (select ...)` is a condition since [IN of a subquery](in-list.md#step-4-x-in-select--and-x-not-in-select-). `in` and `not in` of a list are values since the piece of work [IN of a list](in-list.md).
- **A scalar subquery as a result column** is not built, for the reason under the rules above.
- **Mutation testing** of step 3 is not done. The planted bugs of the simulation are in [step 6](#step-6-the-simulation-runs-the-select-list-with-planted-bugs).
- **`totalOrder` is stricter than `exists` needs.** It refuses a `limit` in `exists` without a total order, though the value of `exists` does not depend on which rows a `limit` of 1 or more keeps. It could take any such `limit`.
- **The type refusals inside `exists` come in another order than the outer select's.** Inside `exists` the order is its `where`, its `limit`, then its select list (`subqueries.existsTypes`); the outer select checks its select list before its `where`. This is a detail of s4ql's own refusals, since SQLite gives none of them.
- **The event of a select without `from` has nothing of what its `exists` read,** so glue's `select exists (select * from migrations)` has no `statement.rows_read`.

## Step 4: the workload and the judgement by rules

The generators of `internal/sql/stmt/stmttest` write every form of steps 1 to 3, in the area `selectlist` and the profile `SelectList` (slot 17), off in every other profile, so that their digests stay. `TestDifferential` judges each form by s4ql's rules, through `pair.checkListed` in `internal/engine/selectlist_test.go`, which replaced `checkSelectList`, `checkExists`, and the excuses `excusedSelectList`, `excusedExists`, and `excusedExistsRefusal` in the engine's pair. `drivercheck` keeps its own.

### The rules decided

- **What the judgement requires.** The refusals of `stmttest.ArithmeticRefusals` and `stmttest.SelectListRefusals`, or none; then a literal or argument too long, then the expressions without a column of the `where` (`stmttest.ConstantFailure`); then every subquery in the order of the text, an `exists` as `stmttest.ExistsWalk` walks it forward by the model's access, a scalar subquery as SQLite finds it; then the rows of a select in the order of the engine's access (`engine.Rows.Access`), each passing row's result columns computed as it is given, up to the `limit` (`stmttest.RowWalk`); with an `order by` of an alias of an expression, the key of every passing row computed before any row is given, and the rows sorted by the `order by`, then the primary key or its reverse. The rows before a failure must be SQLite's in that order, and the failure the first that the walk finds. Names and declared types must be SQLite's (`oracle.columnNames`). A write is judged by `pair.writeOrder` and then compared with SQLite.
- **An exec of a select** reports no access, so it is judged with the access of the same call through `Query`, which changes nothing, in either direction, since each call draws its own, or in the one direction of an access that delivers the `order by`.
- **The access of a listed select** must be the model's choice (`pair.checkAccess`), since its rows are judged by it.
- **A scalar subquery that the rules see fail** with `ErrSubqueryRows` must fail; a value of the engine fails the pair.
- **Every listed write is walked** (`pair.writeOrder`), whatever the engine gave, and in two passes (`stmttest.WriteAccess.TwoPass`), since the engine reads a write with a subquery so.
- **A name of a result column longer than the length limit**, which SQLite refuses as it prepares the text, comes after s4ql's refusals of names: an alias in the `where` and a correlated name, of `exists` or of a scalar subquery.
- **The literals of the select list** count for `string or blob too big` before every refusal of types (`pair.leafTooLong`), and a result column that names a column the table lacks gives no access (`stmttest.ChosenAccess`, `stmttest.KeyAccess`).
- **`stmttest.ChosenAccess` resolves an `order by` of aliases** as the engine does (`stmttest.AccessOrder`): an alias of a column orders by that column, one of a literal, a parameter, or `exists` by nothing, and one of another expression leaves the access as for no `order by`.
- **A statement whose `order by` the pass refuses** ("column named twice", "alias after * in ORDER BY"), which the area writes as a fault, is not `Call.Supported`.
- **The count of changes after a failed write** is SQLite's after its failure where the engine gives SQLite's error, and the one before the statement after an error of evaluation or a text too long that the rules decide, which SQLite need not give.

### How it is checked

- **Each kind of `reached: listed:` is shown to be needed**: with the shape that gives it removed from the generator, `TestDifferential` fails on that kind at the default size. EXISTS failing, EXISTS giving 1, the subquery area, LIMIT 0, and a select without FROM each have a shape of their own; without EXISTS the run fails on "gave 0" as well; without the division a later row and a key of a sort fail; without failing arithmetic the first row fails; without aliases first in the `order by` a key and a sorted alias fail; without long texts and blobs "too long" fails; without any select list or EXISTS all thirteen fail, among them "no row" and "rows".
- **Eight planted faults of the engine** are each caught at the default size, by the profile's sequences: result columns computed before the `limit`, a sort key computed only for returned rows, a subquery skipped beside a `where` that is never true, the last of two equal aliases winning in the `order by`, a comparison with NULL as a result column giving 0, `exists` giving 1 where its `where` passes no row, subqueries computed in the reverse order, and the declared type of an aliased column dropped. Of the judgement, a scalar subquery that gives the first of two rows is caught by 9 of the 80 sequences of the profile, and `pinByPlace` and `unturnedBound` by 24 and 6.
- **The rates of the area**: a failure at a later row is drawn in two selects in three of a table with a number, with its alias first in the `order by` one time in two, and then without its other `where` one time in two. At the default size a later row fails 31 times (floor 10) and a key of a sort 20 times (floor 6).
- **Counts at 400 sequences** (`go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400`): the run passes in 445 s, and counts EXISTS failed before any row 744, EXISTS gave 0 7,524 and 1 6,498, a failure at a later row 292 and at the first row 1,082, a key of the sort failed 226, a literal or an argument too long 244, a scalar subquery failed before any row 164, a select of LIMIT 0 472, sorted by an alias of an expression 1,036, without FROM 1,280, no row 4,920, and rows 2,644. `TestSimulation` at 100 seeds passes (its sequences are unchanged), and `FuzzSQL` ran 90 s, 806,054 executions, without a failure.

### Open

- **What stays loose.** An evaluation error in the `where` of a scalar subquery is justified by `stmttest.Justify` and not walked. A write that gave `string or blob too big` that the walk does not decide (a record too long) is compared with SQLite's answer. The known difference of [slice 13](slice-13.md) under a lowered length limit also covers a write whose sorted subquery SQLite refuses with `string or blob too big`, where s4ql succeeds: `pair.checkListed` then runs SQLite again with each subquery replaced by its checked value (`pair.listedFlatten`). The refusal branch accepts any refusal of the union, and `string or blob too big` beside any refusal, whatever the engine's order. An `exists` takes its value from the model's walk, not from SQLite's `exists(...)`.
- **Other paths.** Listed statements run on the other instance by the rules' path only; before this step `bothWays` ran select lists on the forced paths of `otherPaths` too. The judgement reads by the reported access, so it could take them.

## Step 5: the driver's generated test judges by rules

`TestGenerated` of `drivercheck` runs the profile `SelectList`, 120 sequences, and judges every select with a value or an alias in its select list, and every select, update, and delete with EXISTS, by s4ql's rules, through `pair.checkListed` in `internal/sqlite/crosscheck/drivercheck/selectlist_test.go`. It replaced `checkSelectList`, `checkExists`, `missingWithoutFrom`, and the excuses `excusedSelectList`, `excusedExists`, and `excusedExistsRefusal` of the driver's pair. `FuzzSequence` and `TestSequences` go through the same judgement, since it sits in `pair.compare`. It found no fault in s4ql.

### The rules decided

- **What the judgement requires, run by run, through `database/sql`.** In this order: another number of arguments than SQLite counts parameters (`pair.sqliteParameters`, the count of the pinned build of SQLite on a copy of the schema, by the first parameter that it refuses to bind; s4ql's own count where the pinned build does not prepare the text) gives s4ql's error with both numbers, and an argument of an unsupported Go type its refusal; a text that the pinned build of SQLite does not prepare on a copy of the tables (`pair.pinnedPrepare`, through `internal/sqlite`) gives that error, at the step before any row, so a name in double quotes that is no column must fail at `Query` or `Exec`, not at `Next`; the refusals of `stmttest.ArithmeticRefusals` and `stmttest.SelectListRefusals`, or none; a write in a read-only transaction SQLite's error. Then the expressions without a column of the `where` (`stmttest.ConstantFailure`), a `limit` of 0 that computes nothing, and the subqueries in the order of the text: a scalar subquery by SQLite's rows of it, failing with `ErrSubqueryRows` at its offset on a second row, and an `exists` walked forward by the rules' access (`stmttest.ExistsWalk`). Then the rows of a select, walked in SQLite by the access that the rules choose, with their result columns computed as each is given, up to the `limit`; with an `order by` of an alias of an expression, every key computed before the first row, and the rows sorted by the keys, then the primary key or its reverse.
- **What each call must show.** A `Query` gives SQLite's rows in that order, each scanned into the same Go types as mattn's, with SQLite's column names and declared types (`Rows.Columns`, `ColumnTypes`), and a failure at a row through `Rows.Err`, after exactly the rows before it. A failure of a constant or a subquery comes from `Query` itself; one of a key of the sort from `Rows.Err`, before any row. A `QueryRow` gives the first row, its failure at `Scan`, or `sql.ErrNoRows`. An `Exec` of a select computes every row: it fails where the walk fails, and otherwise gives SQLite's `changes()` and `last_insert_rowid()` on a pinned connection or in a transaction. A prepared statement is judged in each run with that run's arguments, against the tables before that run. A write with EXISTS is walked by `stmttest.FirstFailure` in two passes with the subqueries' values put in (`stmttest.Flatten`): an evaluation error must be the walk's first failure, and the statement does not run in SQLite, so the count of changes stays that before it on both sides; a NOT NULL error must be the walk's first failure too, and the statement runs in SQLite, which must give the same error and so the same count of changes; a write without a failure runs in SQLite once and is compared.
- **The access, which the driver cannot see.** The judge takes the rules' own choice, `stmttest.ChosenAccess`, on the schema that SQLite reports (`sqlite_schema` and `pragma_index_xinfo`), with the literal `where` and `order by` of the select. A select without an `order by` that the access delivers may be read in either direction, since s4ql draws one per query: the run must match the walk of one of the two (`stmttest.AccessText`). An access that delivers the `order by`, a `get`, and no access at all have one direction. No outcome is accepted that neither direction gives.
- **New helpers of `stmttest`**: `Flatten`, `AccessKey`, `AccessRange`, `AccessText`, and `LiteralTerm`, in `internal/sql/stmt/stmttest/access.go`, which the judge needs to walk an access as SQLite queries.
- **Rows left open in a transaction.** A select whose rows stay open while the transaction goes on is judged by the same rules when they are closed, with the first row read when it was opened.
- **Floors.** `TestGenerated.kinds` has a floor for each kind of `reached: listed:`, at a third of the totals of 2026-12-03. A write with EXISTS that fails by the rules is reached twice in the profile, so its floor is in `TestGenerated`, as for the other rare kinds.

### What stays loose

- **The refusal** may be any of the union of the two lists of refusals, in an order of s4ql's own, as in the engine's pair: the rules do not say which comes first.
- **An `Exec` of a select through the pool** is checked to succeed or fail as the walk says, but its count of changes is not compared, since `changes()` is that of whichever connection `database/sql` took.
- **A `QueryRow`** shows no columns, so its names and declared types are not checked; `Query` checks them.
- **A write that s4ql runs to its end** is compared with SQLite's own run of it, not walked row by row, as the other writes of the driver's pair are. An update that changed a row's key before it failed with UNIQUE is accepted with SQLite's error, since the walk does not model the index, where SQLite's run of it fails with a constraint too, so that both counts of changes are 0 (`listed: loose, ...`, not reached in the profile).
- **The value of a scalar subquery** is SQLite's, read by a query of its own, so a scalar subquery that SQLite cannot give alone fails the test rather than pass. An evaluation error inside the `where` of a scalar subquery is not walked: it must be one that SQLite's own result of its operator justifies (`stmttest.Justify`), as in the engine's pair; `TestSequences` has one ("the select list"), and the profile writes none.
- **Not reached by the profile**: a failure of an expression without a column of the `where` (`stmttest.ConstantFailure`), which the judge orders first, and s4ql's error of another number of arguments or of an argument's type for a listed statement. `pair.closeRows` judges a listed select left open in a transaction again at its close, so its kinds count twice.
- **A walk query that SQLite refuses**, such as an expression near SQLite's limit of depth that the walk's `case` nests deeper, fails the test as an error of the test, as in the engine's pair.

### How it is checked

- **Eight planted faults of s4ql** each fail `TestGenerated`, the first seven in the profile's 120 sequences: an alias dropped from the names of the columns, the declared type of an aliased column dropped, sorted rows given in the order of the scan, a comparison with NULL giving 0, `exists` giving 1 where no row passes, result columns computed for every row before the first is given, and the arguments of the first run kept in a rerun of a prepared statement with EXISTS; and a count of parameters one too low for a statement with two or more, in both `engine.Check` and the run, which `pair.checkArguments` caught in the profile `arguments` only since it counts with SQLite.
- **Each kind is needed:** with the shape that gives it removed from the generator, `TestGenerated` fails on it. Without a select without FROM, "a select without FROM" fails; without the division that fails at a row, "a failure at a later row" and "a key of the sort failed"; without both kinds of alias first in the `order by`, "a select sorted by an alias of an expression" and "a key of the sort failed" (each kind of alias alone still reaches the floors); without EXISTS in the `where`, "EXISTS failed before any row", "gave 0", "gave 1", "a write as SQLite runs it", "a write in a read-only transaction", "a prepared statement run again", and the rare "a write failed by the rules".
- **A judgement fixed by a wider run.** 2,000 sequences of the profile after `TestGenerated`'s own, and 1,000 of `mixed`, found that the judge accepted a NOT NULL error of a write with EXISTS without running it in SQLite, whose count of changes then stayed the insert's before it: a `drop index` after it gave 1 in SQLite and 0 in s4ql (seed 16657). It was the judge, not s4ql; the sequence "a write with EXISTS that fails on NOT NULL" of `TestSequences` fails without the fix.
- **Runs.** `TestGenerated` passes in about 50 s on a quiet machine, and in 336 s under `-race` on a loaded one. The wider run then passes in 212 s, with 72,619 calls of the profile compared with SQLite, and counts: SQLite's error at prepare 9,180, refused by the rules 4,660, EXISTS gave 0 7,670, gave 1 5,835, and failed 675, a scalar subquery failed 142, LIMIT 0 470, without FROM 1,388, sorted by an alias 1,085, through Exec 1,120, rows 2,773, no row 4,928, a failure at the first row 765 and at a later row 165, a key of the sort 179, a write as SQLite runs it 3,466, a write failed by the rules 62, a write in a read-only transaction 626, a prepared statement run again 2,086. `FuzzSequence` ran 90 s, 4,183 executions on a loaded machine, without a failure, so nothing was added to its corpus.

## Step 6: the simulation runs the select list, with planted bugs

`TestSimulation` of `internal/engine` runs the profile `SelectList` in the default environment (10 seeds) and the hammer environment (30 seeds), as the profile `upserts` runs, and not in the idle one, whose kinds are those of the lease. `run.listed` in `simulation_test.go` judges every statement that `listedStatement` reports by the parts of `pair.checkListed`, on the state that it saw and on the engine that ran it, and `TestSimulation_plantedBugs` plants fifteen bugs of the select list.

### The rules decided

- **Where the simulation judges a listed statement by the rules:** of its own when compared with SQLite, refused or failed, and in the log; and in a transaction, succeeded, refused, failed, or with SQLite's error. A listed statement runs in SQLite as it is, not flattened, since its subqueries are judged by the values that the engine computed, and the rows of a listed select are not compared again by `differs`, which writes an `order by` into a window of SQLite, where an alias is no column.
- **The parts of the judgement:** a refusal must be one of `arithmeticRefusals` and `listedRefusals`; a text that SQLite does not prepare may not succeed, refuse, or fail at evaluation, but for a refusal of a name before SQLite's `string or blob too big` (`namedRefusals`); a write in a read-only transaction gives SQLite's error only; the rest is `pair.listedOutcome`. A query not read to its end is judged by its refusal alone. An `Exec` of a select that succeeded is judged too (`run.listedExec`).
- **The access of an `Exec`**, which the simulation cannot run again through `Query`, is the model's (`pair.modelEngineAccess`) on an engine that reads by the rules. On an engine that forces a path an evaluation error must be justified by SQLite's rows, and a success is taken, counted as "listed: loose, an exec of a select on a forced path".
- **An `exists` on an engine that forces a path is walked by that path,** forward (`pair.forcedAccess`, through `engine.PathAccessOfSelect` and `Engine.ForcedPath`), and not by every row. The cause: seed 3203825 of the default environment, a write transaction whose engine forced the index `A B` read an `exists` by that index, and met a row whose `where` overflows before a row that passes, where the walk by the primary key found the passing row first. This changes the differential test's judgement only where its forced instance forces an index, which none does.
- **No floor for "the first failure by the rules of order, due and given"** in `TestSimulation.kinds`: the profile reaches it about twice in a run. `TestDifferential` has a floor for it.

### The planted bugs

Each on the profile `SelectList` in the hammer environment, which found every one in more seeds than the default environment on the first 200, with the number of the first 1,000 seeds that find it on 2026-12-04, after the merge of #321, and how many of those by its own violation, its first in `TestSimulation_plantedBugs`:

| Bug | Seeds of 1,000 | Its own violation | Also found by |
| --- | --- | --- | --- |
| `unsortedAlias` | 162, 120 of them by its own violation | "and the rules, in their order" | the rows in another order than the rules', or other rows under a LIMIT, whose result columns fail where the rules' do not |
| `descAscends` | 116, 89 of them by its own violation | "and the rules, in their order" | as `unsortedAlias` |
| `tiesForward` | 37, 24 of them by its own violation | "and the rules, in their order" | as `unsortedAlias`; thin, see below |
| `listBeforeLimit` | 151, 105 of them by its own violation | "before its failure, and the rules" | a failure of a row past the LIMIT, before rows that the rules give, or where the rules fail nowhere |
| `keyFailsLate` | 132, 82 of them by its own violation | "before a key of the sort fails" | rows given before the key's error, or another error first, of a result column of a row that the bug sorts first |
| `nullComparesZero` | 271, 249 of them by its own violation | "and the rules, in their order" | the rows, or the rows before a failure |
| `notNullIsNull` | 359, 337 of them by its own violation | "and the rules, in their order" | as `nullComparesZero` |
| `existsAlways` | 945, 903 of them by its own violation | "and the model chooses no row" | the access of a select whose WHERE the model finds false, the rows, and every write with EXISTS that changes rows that SQLite does not change, with what follows from them |
| `existsComputesList` | 228, 125 of them by its own violation | "the engine reports no access of a query that failed on no subquery" | a failure where the rules fail nowhere or later, or at another subquery |
| `existsReadsOn` | 121, 60 of them by its own violation | "the engine reports no access of a query that failed on no subquery" | as `existsComputesList` |
| `limitZeroComputes` | 174, 164 of them by its own violation | "a select of LIMIT 0 computes nothing" | also a scalar subquery of a select of LIMIT 0 that fails, outside the select list |
| `subqueriesReversed` | 49, 34 of them by its own violation | "by the rules of order subquery" | the error of a later subquery where an earlier one fails |
| `existsAgain` | 72, 58 of them by its own violation | "rows in SQLite, and its caller was told" | the count of changes of an update or a delete, and the rows that differ after it |
| `noFromTwice` | 755, each by its own violation | "and the rules, in their order" | the rows |
| `aliasLost` | 983, each by its own violation | "and the columns are" | the names of the columns |

- **`tiesForward` is thin:** it needs two rows that tie on every key of the `order by` and a backward scan, which the engine draws for half of the queries. The first 100 seeds find it once, so the default run takes 200 seeds for it (`wider`).
- **Two bugs beyond those asked for:** `existsReadsOn`, and `tiesForward` beside `descAscends` for the order of a sort. None asked for was dropped.
- **The cost** at 1,000 seeds, on a Mac Mini: 1,771 s for the fifteen, 911 s in the first shard of the nightly and 861 s in the second. `nullCompares` took 103 s here and 188 s in the nightly of 2026-12-03, so the fifteen add about 28 and 26 minutes to the shards of the nightly, which took 70 and 84 minutes for 48 bugs that night, before the seven of upserts, under the limit of 150 minutes a shard.

### Open

- **Mutation testing** of the select list is not done.
- **An `Exec` of a select on an engine that forces a path** is judged loosely, as above: the event of the statement does not carry its access.
