# Diary: Grouping by expressions

## Step 1: Order the inputs through a read spool

**Author:** group-by-expression

### Prompt Context

**Verbatim prompt:** **`group by` an expression** over the table's columns, alone and mixed with columns: arithmetic, comparisons, the functions the engine has, `case` if it has it, and whatever else its expressions support; by the expression itself and by SQLite's rules for an alias or a position if SQLite has such for `group by` and they are worth supporting (check; refuse what you leave out).

**Interpretation:** Compute the grouping keys on the forward access, spool the inputs, and stream one group at a time. Use the existing second sort when ordering by an aggregate. Test both directions against SQLite, check limits and errors, plant seven faults, search at least 3,000 statements, and measure a large read.

**Inferred intent:** A different draw may change the order of groups but must never change the order of inputs within a group.

### What I did

Read the two earlier diaries and traced the GROUP BY sorter and HAVING rewrite in `/internal/sqlite/c/sqlite3.c`. In `/internal/sql/stmt/recognize.go` I matched whole grouping subtrees while the literal tokens were available. In `/internal/engine/spool.go` I shared the fill and drain loop with the result sorter. A grouping spool keeps the evaluated keys and only the other columns that aggregate arguments read. The payload preserves the original type and bits. The direct column path still reads the cache in grouping order.

### Why

An error building a later key precedes even the first aggregate argument.

### What worked

SQLite's EXPLAIN showed the WHERE comparison, the moved HAVING comparison, and the grouping multiplication before SorterInsert. AggStep ran after SorterSort.

### What didn't work

The first `go test -run '^TestEngine_groupExpression$' ./internal/engine` gave `s4ql: not supported: GROUP BY other than a column (at offset 36)`. The first `go test -count=1 ./internal/sql/stmt/...` gave `"GROUP BY other than a deterministic expression of columns" is not in the vocabulary of the README`. Updating the vocabulary in `/internal/sql/stmt/README.md` resolved it. The initial driver test failed to compile with `in call to is.NotNil, type error of err does not match *T (cannot infer T)`. It now checks the error interface directly.

### What I learned

SQLite keeps the key of the first row in registers across the group. It copies that key to the last matching result. The other occurrences can read the row chosen by the last distinct extremum. SQLite finds that extremum by analyzing the select list, ORDER BY, and HAVING in that order. The engine can keep its argument evaluation order and track this choice separately.

### What was tricky

The key must survive the round trip with its sign of zero intact. Adding a bare tie-breaker to the SQLite oracle changed the result for a sort by an extremum. The query then took the key from the winner of the extremum. Unary plus on the extra tie-breaker kept the order and left SQLite's choice of result alone.

### What warrants review

Check the grouping sort's payload and the ordering of errors across both spools.

### Future work

The generated workload and permanent planted bugs follow separately.

## Step 2: Check SQLite's choice of row and both sorter records

**Author:** group-by-expression

### Prompt Context

**Verbatim prompt:** **Which value the group's key shows** when its rows differ in representation (1 and 1.0, 0.0 and -0.0) is what SQLite shows when it reads the rows in s4ql's order: find its rule, and give the same or refuse the cases where it cannot be had.

**Interpretation:** Compare the representations as well as which rows group together.

**Inferred intent:** Even results that differ by a single bit must agree with the oracle.

### What I did

I checked the engine against the pinned SQLite binding on 32,640 queries. The temporary test combined 16 grouping expressions, ten aggregates, seven orders, two HAVING variants, and applicable limits over full, primary, and descending secondary accesses in both directions. An ordered inner select gave SQLite the inputs of each access. I added driver tests in `/conn_test.go` for the shared budget, a transaction after its own inserts, and a temporary-file write failure.

### Why

An input spool and a result spool can be open at the same time. Exceeding their common budget leaves the transaction usable. A local I/O fault stops the instance.

### What worked

The final `go test -count=1 -overlay .group-by-expression/search.json -run '^(TestGroupSearch|TestWidths|TestGroupBench)$' -v ./internal/engine` matched all 32,640 queries. For 300,000 rows, `select v/100,sum(k) from t group by v/100 order by v/100` returned 3,000 groups in 909 ms. It spooled 8,385,344 logical bytes. HeapAlloc sampled every 5 ms rose from 5,470,112 to a high of 11,341,888 bytes, including the test's result collection.

I ran `go test -count=1 -overlay .group-by-expression/$fault.json -run '^(TestEngine_groupExpression|TestGroupNumericKeys)' ./internal/engine` for seven temporary changes. TestEngine_groupExpressionOrder caught reversed arrival order, the last key in place of the first, the two signs of zero split, and a missing draw. TestGroupNumericKeys caught 1 and 1.0 split. TestEngine_groupExpressionErrors caught late HAVING and an error in a later key given after a row. None of the changes is in the tree.

The full package suite passed in 10m41s, with the root and both S3 packages run separately under `-short`. The nightly sizes passed with 400 differential sequences per profile in 18m23s and 100 simulation seeds in 7m31s. These runs began before the review fixes. After the fixes I repeated the affected packages with `-short` (4m37s), the SQLite crosscheck (43s), and the focused tests under `-race -count=50` (37s). Build, vet, lint, and browser compilation passed again.

### What didn't work

The first `go test -count=1 -run '^TestGroup(Probe|Search)$' -v ./internal/engine` got `real -0,20` instead of `real 0,20` with `order by n,a`. I corrected the choice of representative. The next comparison added the alias to a sort by the extremum, changing the sign in SQLite. Ordering ties by `+a` corrected the oracle.

The Codex review found the missing parameter count. `go test -run '^TestEngine_groupExpressionParameters$' ./internal/engine` gave `wrong number of arguments`. The review also found the order of extrema, the two logical record widths, and the name lookup in a scalar without LIMIT. `go test -count=1 -run '^TestEngine_groupExpression(Record|Extremum|Parameters)$' ./internal/engine` got `real 0` for `real -0` and success for `18/18: string or blob too big`. `go test -count=1 -run '^TestEngine_groupExpression(Record|Errors)$' ./internal/engine` gave `1/1: no such column: a` instead of `1/1: no such column: b`. Each has a regression test.

### What I learned

SQLite can reuse a lookaside buffer when it builds a record. In the 80 width checks under a 1,000-byte limit, a 550-byte value and its lowercase copy fit the same buffer even though the record exceeds the limit. The engine refuses an oversized input record up to 1,200 bytes. This case requires a lowered internal test limit.

### What was tricky

The logical grouping record can count a column that the engine never has to store. The output record can count an ORDER BY key that the engine already has in order. Both checks are independent of the bytes charged to the spool budget.

### What warrants review

The Codex review covered the change before the fixes above. The other review families run separately. Compilation checked the browser build. Chromium is unavailable here.

### Future work

The generated grouping oracle still requires column keys. I replaced a now-supported example in its refusal list with a bare column outside the grouping expression. The generated workload and permanent planted bugs of step 6 remain open.

## Step 3: Count the sort keys of a grouped scalar subquery

**Author:** group-by-expression

### Prompt Context

**Verbatim prompt:** Then search around point 1: a few hundred grouped scalar subqueries with `order by` and without `limit`, by columns and by expressions, in `select`, `update`, and `delete`, with widths around a length limit of 1000, against SQLite; zero differences other than refusals.

**Interpretation:** Reproduce both length errors from review, check the equivalent writes and column groups, and verify that building the input spool twice keeps one direction per key.

**Inferred intent:** A subquery can ignore the requested order for its scan and still need that order to know which records SQLite measures.

### What I did

I retained the keys for both length checks in `/internal/engine/total.go`. The output check in `/internal/engine/spool.go` also covers groups that stream from the scan. I marked oversized records as execution errors, reset the input directions at each build, and reworded comments on numeric equality and matching expressions.

### Why

SQLite adds LIMIT 1 to a scalar subquery. Its ORDER BY can put a source column in the input record or add a key and a sequence number to the result record. The sequence alone can take a record from 1,000 to 1,001 bytes.

### What worked

The temporary comparison `go test -count=1 -overlay .group-by-expression/search.json -run '^TestScalarWidths$' -v ./internal/engine/` covered 37 inner queries, 21 text widths from 480 through 996 bytes, and three outer statements. Of 2,331 runs, 1,347 succeeded, 741 gave matching errors, 72 hit the lookaside refusal, and 171 hit the refusal for an optional sort. Every supported outcome and change count matched SQLite. A control run of 460 top-level queries with and without LIMIT 1 had 88 refusals and no differences among the other 372.

### What didn't work

Before the fix, `go test -count=1 -run '^(TestEngine_groupExpressionRecord|TestBuild_groupedRows)$' ./internal/engine/` gave `want "18/18: string or blob too big" got ""` and `Expected slice of length 1, but got 2`. After the length checks changed, the same command gave `Expected "0", but got "1" (type int64)` for the change count after UPDATE. With the execution error markers removed, `go test -count=1 -overlay .group-by-expression/red.json -run '^TestEngine_spoolRecord$' ./internal/engine/` gave the same count error after DELETE. The comparison also carried the count from a refused write into the next select. I reset both counts with a one-row update before each trial.

### What I learned

For a table with primary key k, SQLite's EXPLAIN shows a second sort for `group by v,k order by v,k` and none for `group by k,v order by k,v`. The primary key already keeps each group together in both queries.

### What was tricky

When matching lists of plain columns give an optional sort, the engine refuses an oversized result record. Guessing whether SQLite sorted could give a result where SQLite failed or an error code where SQLite succeeded.

### What warrants review

I checked the diff for changes to scan order and the three paths that report an oversized record. The input spool, streamed output, and output spool each have a failed write checked against SQLite. The focused tests passed 50 times under the race detector.

### Future work

The generated workload and planted bugs of step 6 remain open.
