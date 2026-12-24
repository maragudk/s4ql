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

## Step 2: Review and follow-up

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1; the brief asks for a review by three model families, its follow-up, and long runs on the final code.

**Interpretation:** Let Claude, OpenAI, and Gemini review the branch, reproduce each finding, fix what is right with a test that fails first, and let them review again where engine code changed.

**Inferred intent:** Find what my own search could not, since my generator and my code share my blind spots.

### What I did

The first round found faults that 1,500 generated sequences had not. I reproduced each against SQLite, wrote the statements into `/internal/engine/case_test.go` and `/internal/sql/stmt/check_test.go`, saw them fail, and fixed them. Then I taught the profile `conditional` to draw what it had missed: a `-` before a form, a sum of integers and reals inside another expression, a term of `group by` inside a `case`, a comparison with NULL, `and` without a column in `do update`, and three more refusals. The two rounds after that looked at the fixes. The third found two refusals whose advice was wrong for some tables: `1 = 1` in place of `true` where a column has that name, and `0.0` in place of `0` in the default of an INTEGER column. It also found that the profile could still draw a sum that overflows, so I took the large values out of what it stores.

During the third round the lead asked me to move the profile to slot 26, since other branches take the slots 21 to 25. I moved it, counted what it reaches again, and ran the search and the planted bugs again.

### Why

A generator only finds faults in statements that it draws. Each fault of the first round was in a combination that it did not, so the list of what it draws was as much at fault as the code.

### What worked

Three families looked at different things. All three found the four internal errors by reading. Only one saw that `group by g is null` with `case when g is null` in the select list fails, and that the advice to drop the operand of `case g when g > 1` gives another answer.

### What didn't work

These statements gave an internal error on the first commit:

- `insert ... on conflict (k) do update set g = case when 1 = 1 and 2 = 2 then excluded.g end`: `AND at the root`. `build.parts` took the `and` for an expression of its own.
- `select sum(coalesce(r, 0)) + 1 from t`: `a value of type real in a column of type number`.
- `select k from t where coalesce(r, 0) = null`: `a value of an expression of type *engine.Null`.
- `select case when g is null then 1 else 0 end, count(*) from t group by g is null`: `aggregate as a condition`.

`-case when ... end` was refused as `CASE`, and `max(coalesce(lower(?), h))` with NULL gave an answer that the rule of exact types refuses. The oracle had the same fault in `do update` as the engine: it computed the second side of a constant `and` before the insert.

At 1,000 seeds the planted bugs failed at first, since a seed found the bug by a symptom that was not in its list, such as `changes no row, is in no commit, and changes 1 rows in SQLite`. I added those that a wrong value in a `where` causes. After the move to slot 26 two more seeds did it. In seed 10458 `caseLastTrue` broke an `if` of five arguments, and the pattern looked for `case` only. In seed 9658 `nullifSecond` broke `update goods set g = nullif(g, 1)`, and a later select of the same transaction read the value. I traced the statements of that seed before I accepted reads inside a write transaction. One seed of the longer search failed in the oracle: SQLite gave `integer overflow` for `sum(h)` in the order of the groups, which that model does not take. The profile now stores no value that a sum can overflow by.

### What I learned

An advice is a claim about meaning. `leave the condition out` is right for `1 is null` after `when` and wrong for `1 is not null`, and `>= and <=` is the opposite of `not between`. Each advice now has a test that runs both statements.

### What was tricky

The condition of a `case` that is also a term of `group by` is a slot of the finished group, and a slot has a type and no form. The evaluator had to look at the form before the group replaced it.

### What warrants review

`expr.Slot.Values` and its `valueSort`, which keep that a value may be of several types where the argument makes it one. `build.parts` in `/internal/engine/upsert.go`. `pair.groupedAfterComputed` in the driver's test, which now compares every row, and still leaves the order and the errors to the engine's tests.

### Future work

`select distinct` came to `main` after this branch was cut. It compares values, so it must refuse values of several types as `order by` does.

The advice for a subquery inside a `case` is to pass its result as an argument. Where the same `case` is also a term of `group by`, the two arguments are two parameters, and s4ql refuses the column as one outside `group by`.
