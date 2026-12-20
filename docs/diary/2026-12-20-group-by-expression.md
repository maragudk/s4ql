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
