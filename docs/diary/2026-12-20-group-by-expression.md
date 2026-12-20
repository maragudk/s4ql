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
