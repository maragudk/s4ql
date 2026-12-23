# Diary: `coalesce` and `case`

Neither `coalesce` nor `case` is supported, neither has a rewrite, and both are among the most used forms in application SQL. This piece of work builds them, with `ifnull`, `nullif`, and `iif`, wherever an expression may stand today.

## Step 1: Build `coalesce` and `case`

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-case-coalesce/brief.md and carry it out.

**Interpretation:** Build the four functions and both forms of `case` in the statement pass, the evaluator, and the engine, with SQLite's laziness: what is not needed is not computed, so its error does not come. Conditions inside them are those of a `where` as it is today. Decide what branches of different types give. Then check it all: hand tests, a search of my own against SQLite, a profile `conditional` for every generated check, at least eight planted bugs, and an oracle that is itself tested.

**Inferred intent:** An application can turn a missing value into a value, and count with `sum(case when ...)`, without s4ql ever giving another answer than SQLite.

### What I did

I built it from the text down to the row. `/internal/sql/stmt/recognize.go` reads the four functions, their alias `if`, and both forms of `case` into nodes of `stmt.Expression`, with conditions inside them as `ExprCompare`, `ExprIsNull`, `ExprIn`, and `ExprAnd`. `/internal/expr/expr.go` computes them lazily and knows the types of all values that one may give. The engine got two classes for values of several types, a refusal with advice wherever it compares, orders, or stores them, and defaults with new operators and functions of the commit format. The hand tests are in `/internal/engine/case_test.go` and `/internal/expr/choice_test.go`.

For the checks I wrote the profile `conditional` in `/internal/sql/stmt/stmttest/conditional.go`, taught the rules in `choices.go` there which operands are computed, wired it into the engine's differential tests, the simulation, and the driver's generated test, and planted nine bugs through `/internal/expr/fault.go`.

### Why

The evaluator decides laziness in one place, so every statement that takes an expression has it. The planted bugs live there for the same reason: a fault of the evaluator shows in every place, and the checks have to find it in at least one.

### What worked

The search of my own ran the profile's statements against SQLite in every order of reading. In 1,500 sequences it compared about 153,000 calls and found no wrong value. Its only failures, 36 sequences, were of the oracle: the name of a result column is the text of its expression, and SQLite refuses to prepare one that is longer than the length limit. `pair.checkJoinModel` now expects that.

### What didn't work

Planting faults in the checks themselves found a hole. With `stmttest.ComputedWhere` turned round (`is null` written as `is not null`), 200 sequences reported nothing: `failed 0 of 200`. The profile drew no select of columns alone, whose errors in the `where` are the ones that this rule judges. I added them, and the same fault failed 3 of 200.

`TestConn_differential` failed twice in the judge of the advice, with `the engine refuses the join with ""`. A transaction that is rolled back takes the profile's tables with it, so the refused statement gave `no such table`; and a write in a read-only transaction fails before its types are looked at.

Recounting `/internal/engine/testdata/reached/TestDifferential.tsv` moved two rows of the profile `selectlist` by one, and the driver's file moved rows of `aggregates` and `joins`. The recount of `main` moves them too: these tests draw the directions of the scans at random. I kept the rows of `main` for every other profile.

### What I learned

SQLite computes a constant part of an operand before it decides whether the operand is taken, when the part holds no function. So SQLite can fail with `string or blob too big` where s4ql gives a value. `sumStep` of SQLite forgets an integer overflow at a real after it, which no column of one type could show before.

### What was tricky

The types. `coalesce(r, 0)` with a real `r` gives an integer on some rows, and s4ql compares exact types. I let such values through wherever nothing compares, orders, or stores them, and refuse them elsewhere from the types alone, on every row, so that the answer does not depend on the data. The message says to write `0.0`.

### What warrants review

`expr.Bound.Values` and `expressionClass` in `/internal/engine/expression.go`, where a mix meets nothing, not even NULL. `stmt.Expression.Always`, which decides what `do update` computes before the insert. The eighteen new numbers in `/proto/s4ql/v1/commit.proto`, whose meaning can never change.

### Future work

An expression before `is null` in a `where` stays refused, and the refusal names no rewrite. A subquery inside `coalesce` is refused with the advice of two statements. Both are in `/docs/todo/expressions.md`.
