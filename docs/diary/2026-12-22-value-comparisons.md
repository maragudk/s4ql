# Diary: comparisons between values

A condition whose two sides are both values, such as `where (select count(*) from u) > 0` and `where ? = 1`, was refused. This piece of work supports it wherever a comparison is supported.

## Step 1: Build comparisons between values

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-value-comparisons/brief.md and carry it out.

The lead's answer to my question, later in the same conversation: "Lead here. Option A: make changes 1 to 4 in internal/sql/stmt/stmttest on this branch, and nothing else in that package. The other builder has not started its next round, so whoever merges second recomputes the digests. Conditions: (1) each replaced text must still be refused and the lists keep their length, so that no seed draws a different number of values; show it by the detecting seeds of two planted bugs in each profile whose digest moved, before and after, being identical. (2) List every digest that moved in the report. (3) The panic in whereRefusals on a condition without a column is a fault of the oracle that the generated statements can now reach: fix it and add a test that fails without the fix. Then carry on with the rest of the brief. Thank you for reverting and asking."

**Interpretation:** Take comparisons, `in`, and tests for NULL whose left side has no column, in every place that takes a comparison. Find by running SQLite when it tests them, give its rows or an error, and refuse the rest.

**Inferred intent:** An application should be able to guard a statement by a count or by an argument, without s4ql ever giving another answer than SQLite.

### What I did

The recognizer in /internal/sql/stmt/recognize.go gives such a condition its left side as `stmt.Condition.Tested`, a term, where it refused it before. In /internal/engine/operator.go, `build.fixedTypes` checks the classes of the two sides, and `settle` tests the condition once, after the constants and the subqueries are computed and before the access is chosen. `emptied` then says whether a false one leaves no row to read, on the forced paths too. A condition that calls `randomblob` stays one that is tested for each row.

/internal/engine/value_test.go has the hand tests, `TestEngine_values`, and a search, `TestEngine_valueSearch`, which draws statements with such conditions and runs each on SQLite as well.

### Why

SQLite tests a constant condition in `sqlite3WhereBegin` before it opens the table, and one with a subquery in its loops. s4ql already computes every constant and every subquery before the first row, so it can find each outcome there, and has only to respect the place in the text of a condition with a subquery.

### What worked

Each of the six faults that the brief named failed at least one test when I put it in through a `go test -overlay`, so none of them was ever in the tree.

### What didn't work

I first edited `internal/sql/stmt/stmttest`, which the brief told me to keep out of. I noticed, reverted it, and asked. The lead allowed four changes. One of them was a fault of the oracle: a condition without a column gave `panic: runtime error: index out of range [-1]` in `whereRefusals`.

`go test -count=1 ./internal/sql/stmt/` failed one near miss at a time, such as `"update asc set CAST = 204.375 where 1 = 1", a near miss of slice 1, is supported`. Each such form is now one that stays refused. My own hand tests expected `1 / 0` to fail when it runs, but the statement pass refuses a literal zero as a divisor, so the tests pass the zero as an argument. `make lint` found `SA4026: in Go, the floating-point literal '-0.0' is the same as '0.0'`, so a test that was to bind a negative zero had bound a positive one.

`TestEquivalent` in /internal/sql/mutation failed with `no such mutant`, because the refactoring of `build.compute` renamed what its keys quote.

The first version was wrong, and my search of 100,000 statements did not see it. A false condition with a subquery emptied the statement wherever it stood, so `where s || ? || ? = '' and (select count(*) from u) > 5` gave no row where SQLite gives `string or blob too big`. The judge of the search had put the values of the subqueries in their place and then had SQLite test them first, as s4ql did. The Claude reviewer found it by running statements against SQLite. With the judge corrected, the search failed on eight statements of its first 4,000, and my first fix still failed, because `build.access` only ever saw the conditions that `bounds` had left it.

### What I learned

SQLite replaces `5 is null` by 0 while it parses, and may then drop the conditions beside it before it looks up their names. So a literal before IS stays refused. A `?` or a subquery there is not replaced.

SQLite tests a condition with a subquery in its loops, and may compute the constants of a later subquery before the first one. s4ql keeps its own recorded order, so it can give another of the two errors, or an error where SQLite gives rows.

### What was tricky

The order of the names. A comparison ends SQLite's walk at the first missing name, and a test for NULL goes on, so `where x is null and (select y from u) is null` names `y` in a `select`, and `x` in a `delete`.

Judging the search. SQLite's planner reorders conditions, so a condition that would fail may be tested or not. The judge flattens the subqueries to their values and tests the conditions in the order of the text through a CASE before it calls a difference a fault.

### Self-review

`fabrik:code-review` ran with Claude (fable) and OpenAI (gpt-6.3-astra, xhigh). Gemini gave `Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 3h45m59s.`, so it did not review. The two found the fault above, and both found that an `in` between values could give `string or blob too big` for a write in a read-only transaction, where SQLite refuses the write. Most of the other findings were about the tests: the check of the statement pass ran without its limits on memory, its tables had columns named after tables, seeds of `FuzzSQL` had parameters without arguments, and the judge excused errors that it had no reason to excuse. All are fixed.

### What warrants review

The judge `pair.checkValues` in /internal/engine/value_test.go: it accepts an evaluation error or a text that is too long of s4ql's own where a recorded rule can give it, counts such statements, and does not justify each. Read `build.testedNames` in /internal/engine/operator.go against the names in the last subtest of `TestEngine_values`.

### Future work

The generated workloads draw no comparison between values. /docs/todo/expressions.md lists the functions of `stmttest` that have to read `Condition.Tested` first.
