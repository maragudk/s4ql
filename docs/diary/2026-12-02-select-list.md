# Diary: expressions and aliases in the select list

The first of three steps of a richer select list: a result column of `select ... from <table>` may be any expression that s4ql supports elsewhere, with an alias after AS, and ORDER BY may name an alias. Everything gives SQLite's answer or an error.

## Step 1: the statement pass

**Author:** builder (select-list)

### Prompt Context

**Verbatim prompt:** The lead's brief, of which the product owner's words were: "Leave out count(*) for now, otherwise agreed". The brief asks for expressions and `as` aliases as result columns, e.g. `select v1 + 1 as n, lower(v2), v1, * from t1 where v1 > ? order by n limit 3`; aliases in ORDER BY by SQLite's rule; `Rows.Columns()` with SQLite's names; refusals with s4ql's own error of an alias without AS, an alias in single quotes, an alias in WHERE, every aggregate, DISTINCT, a select without FROM, EXISTS, and an expression or alias in RETURNING.
**Interpretation:** Extend `stmt.Check` first, so that the engine has a typed form to build on, with tests at the pass's layer against SQLite.
**Inferred intent:** A select list as rich as the expressions s4ql already evaluates, with the answers of SQLite, column names included.

### What I did

Before writing code I probed SQLite 3.54.1 with a throwaway test package (deleted before committing) for the facts that the design depends on:

- The name of an unaliased expression is the text from its first token up to the start of the next token, with trailing spaces trimmed, comments inside and after it kept: `v1 + 1 -- hi` and `v1+1/*x*/`. `(v1+1)` keeps its parentheses, `?` is `?`, `null` is `null`, `-1` is `-1`.
- In ORDER BY an alias wins over a table column (`select k as v1, v1 as k from t1 order by v1` orders by `k`), the first of two equal aliases wins, and matching ignores case.
- In WHERE a table column wins over an alias, and an alias resolves where no column has the name.
- A select-list expression cannot refer to an alias: `no such column: n`.

In `/internal/sql/stmt/stmt.go`, `Select` got `Results []ResultColumn` beside `Columns`. A list of `*` alone or of columns alone without aliases stays in `Columns`, so every statement that was supported before gives the same `Select`, and the generators in `stmttest`, `drivercheck`, and the simulator stay untouched. `ResultColumn` has `Star`, `Column`, `Value` (a `Term`), `Alias`, and `Text`, SQLite's name of an unaliased value. `OrderColumn.Result` is the number of the result column whose alias the name is, 0 for a table column.

In `/internal/sql/stmt/recognize.go`, `selectList` and `result` read the list, `aliasOf` and `orderTarget` resolve ORDER BY, and a duplicate target (`order by n, v` where `n` is an alias of `v`, or `order by n, n`) is `column named twice`. New names in the vocabulary: `* of a table`, `alias without AS`, and `comparison as a result column`.

The tests: new and changed cases in `/internal/sql/stmt/check_test.go`, a subtest that runs 26 supported select lists through `verify`, and in `/internal/sql/stmt/stmt_test.go` a new `checkResults` that checks the meaning of every supported text with `Results` against SQLite, and `checkResultPositions` for the offsets and `Text`.

### Why

The pass resolves the alias of ORDER BY because it is textual: it needs only the select list, not the table. Keeping plain lists in `Columns` kept the change away from the generators that another builder is changing on `upsert-workload`.

### What worked

`checkResults` checks the pass's tree with SQLite instead of with a second model: it runs src, and a text that writes each value with every operator in parentheses, without aliases, and orders by what `OrderColumn.Result` names. With a column of the table of the same name as an alias, SQLite orders src by the alias, and the reference by what the pass says, so a wrong `Result` shows. Planted faults (see below) were caught.

### What didn't work

- The first reference text kept the aliases (`resultList` with aliases), so its ORDER BY resolved the alias again in SQLite and checked nothing. Seen when `select v as w, w as v from t order by v` failed with differently ordered rows; fixed with a flag that leaves aliases out of the reference.
- `checkResults` first appended the LIMIT's argument for a literal LIMIT too: `Expected "1", but got "2"` on the parameter count of the reference.
- The near misses of `TestGenerate_nearMisses` held 14 forms that are now supported, such as `select *, * from %[1]v`; removed.
- Compound shell commands (a heredoc after `cd`, or `sed` chained with `cp`) were refused by the worktree guard: "this command is too complex to verify that it stays inside the worktree". I wrote scripts to files in the scratch directory and ran single commands.

### What I learned

SQLite gives `ORDER BY` a literal integer as the number of a result column, so a reference text that orders by the value of an aliased integer literal must not write the integer: it writes `cast(1 as any)`.

### What was tricky

`(v)`, a column in parentheses, stays `parentheses`, as everywhere in arithmetic; only parentheses around an operator are taken.

### What warrants review

- `stmt.Select.Columns` vs `Results`: every consumer must read `Results` first. Only the engine reads a `Select`.
- The fault and test pairs of this step: taking the last alias of two in `aliasOf` fails the subtest of supported select lists (`select v + 1 as n, w + 1 as n from t order by n desc`); `aliasOf` always 0 fails four `checkCases`; trimming only spaces from `Text` fails `select v + 1\t\n, w + 1 -- c\n, x from t`.

### Future work

The engine reads `Results` in the next step.

## Step 2: the engine

**Author:** builder (select-list)

### Prompt Context

**Verbatim prompt:** the lead's brief, as in step 1 ("Leave out count(*) for now, otherwise agreed").
**Interpretation:** compute expressions and aliases of the select list in the engine, with SQLite's names, declared types, errors and order, computing values when a row is given.
**Inferred intent:** the engine answers every select-list form that the pass now accepts exactly as SQLite does, or refuses it with s4ql's error.

### What I did

`engine.Project` got `Results []ResultColumn` and `OrderColumn` a `Result` number, both from `engine.NewPlan`, and `engine.Format` prints them. The new `/internal/engine/results.go` holds `resultList` (the names, the columns with SQLite's names and declared types, the lookups of aliases, the lengths and the types), `resultRows`, which computes each result column when its row is given, and `sortRows`, which sorts in memory where the ORDER BY names the alias of an expression. `build.ordered` in `/internal/engine/operator.go` now runs, in this order: the names of WHERE and ORDER BY, `build.refusedNames` (the new refusal "alias in WHERE", or "correlated subquery", whichever comes first in the text), the lengths of the select list, then of WHERE, then of LIMIT, the types of the select list before those of WHERE, `totalOrder`, and the sort before the limit. `/internal/engine/subquery.go` takes an outer alias as a correlated name. `/internal/engine/results_test.go` has `TestEngine_selectList`, against SQLite on two engines (by key and scanning all).

### Why

The brief's rules: values computed when the row is given, except an expression that ORDER BY sorts by through its alias, which is computed for every filtered row before the first; refusals before any value, in text order; SQLite's error codes and messages.

### What worked

Probing SQLite with the throwaway `internal/zzprobe` test settled each question in a minute: TOOBIG for a name of a result column longer than the limit comes after every name error; the declared type of an aliased plain column is the column's; in WHERE a table column wins over an alias.

### What didn't work

The first run of `go test -count=1 -run 'TestEngine_selectList' ./internal/engine/` failed on several of my own expectations, not the engine: `(i) + 1` is refused as "parentheses"; `select 1 / 0 from t ... limit 0` is refused by the pass ("division by zero"), so the cases use `12 / (k - 3)`; a LIMIT under an ORDER BY of only an alias of an expression is refused as an order that can tie; the type messages are "column of type TEXT in arithmetic" and "column of type BLOB in a call of lower". A literal longer than the limit alone in the select list (`select '<1001 a>' as n from e`) gives `string or blob too big` in s4ql before any row and nothing in SQLite, which computes it only when a row reaches it; that is the recorded rule "a text without a column fails before any row", so the test pins s4ql's answer there.

Then `go test -count=1 -short ./internal/engine/ ./internal/sql/...` failed in `TestDifferential`, `TestDifferential_plantedBugs`, `TestSimulation_plantedBugs`, and stmttest's `TestSequence_arithmetic` and `TestSequence_text`, all for one reason: `stmttest.ArithmeticRefused` holds `"select %[2]v + 1 from %[1]v"` and `stmttest.TextRefused` `"select lower(%[2]v) from %[1]v"`, each as "result column other than a column or *", and the pass now accepts both; the engine then refuses them by type ("the engine does not support a statement that the pass supports: s4ql: not supported: column of type TEXT in arithmetic"). The fix is to replace each by a RETURNING form, which is still refused, but stmttest is outside the brief and the attempt to edit it was denied, so it waits for the lead.

### What I learned

SQLite's sorter computes result columns before the first row without LIMIT and defers them with LIMIT, so its timing of a later-row error differs from s4ql's rule; the brief's rule is the one implemented.

### What was tricky

The order of checks: the select list's names come first, then WHERE's, then ORDER BY's, but the lengths and types of the select list come before those of WHERE, and s4ql's own refusal of an alias in WHERE must come after all of SQLite's name errors yet before any length or type.

### What warrants review

`sortRows` keeps every filtered row in memory, unbounded. `orderKeys` drops the alias of a plain value (a literal or parameter) as a sort key, since it orders nothing. The primary-key tie-break of `sortRows` is reversed when the scan runs backward.

### Future work

The two lines of stmttest, then the driver's tests, the planted faults of the engine, and the docs.
