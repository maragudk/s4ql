# The select list

A richer select list, in three steps. Step 1, built on 2026-12-02 on branch `select-list`, is expressions and `as` aliases as result columns of `select ... from <table>`. Markus agreed the step with the words "Leave out count(*) for now, otherwise agreed". The later steps are a `select` without `from` and `exists`, and the aggregates.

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
