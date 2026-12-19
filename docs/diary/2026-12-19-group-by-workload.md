# Diary: Grouped queries in the generated checks

## Step 1: Generate groups and filters

**Author:** group-by-workload

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-by-workload/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Extend the aggregates profile with grouped queries, HAVING, scalar subqueries, and refusals. Check the results against SQLite in the prescribed order, repair the prepare error predictions, and require measured coverage of the branches.

**Inferred intent:** Detect wrong group boundaries, orders, and errors in the same transactional workloads that check the ungrouped aggregates. Leave the new planted bugs and shard decisions to the next builder.

### What I did

In /internal/sql/stmt/stmttest/groups.go I used a stream of the aggregates profile to open a third of the sequences without the totals fixture with grouped queries. The script shuffles inserts and reads, repeats setup in batches, and mixes scalar reads and writes with direct queries.

### Why

An unstructured sequence rarely keeps six specific values in a group through its writes. The extra rows let the checks observe group boundaries and errors after a successful group.

### What worked

`go test ./internal/sql/stmt/stmttest -run 'TestGroupSequence|TestNewSequence'` passed. The first three seeds that pin the digest did not draw this opening.

### What didn't work

`go test ./internal/sql/stmt/stmttest -run TestGroupSequence` first gave `undefined: groupSequence`. After implementation the combined command gave `in call to is.NotNil, type error of err does not match *T (cannot infer T)`, then `s4ql: not supported: division by zero (at offset 108)`. I used a boolean assertion and a computed zero.

### What I learned

Literal division by zero fails at the statement pass. A denominator of `2 - 2` exercises evaluation.

### What was tricky

A rollback can leave a partial table or no index. The oracle must use the indexes and data actually present.

### What warrants review

Check the ordered inputs, signed zero, and changes of cardinality after deletes.

### Future work

Model the access, each group's answer, and preparation errors. Count only compared results.

## Step 2: Compare ordered groups and prepare errors

**Author:** group-by-workload

### Prompt Context

**Verbatim prompt:** “No new excuse and no tolerance.”

**Interpretation:** Predict one exact outcome per possible direction of a scan.

**Inferred intent:** Check the rows before a failure as closely as a successful result.

### What I did

In /internal/sql/stmt/stmttest/groups.go I used SQLite's dense_rank to enumerate groups and an ordered input with LIMIT -1 per rank. I checked constants first, grouping terms before aggregation, and aggregate terms afterwards. I fitted grouping keys in /internal/sql/stmt/stmttest/rule.go and checked reversal bounds in /internal/engine/groups_test.go. The driver compares scans alongside rows. Both checks now stop a SELECT name walk at a wide scalar and retain any earlier refusal of a correlated aggregate result.

### Why

SQLite may choose a different index or sort, and a single failing result can hide its earlier rows. A scalar must stop at its second passing group.

### What worked

The prepare tests in both packages passed the combinations of wide, correlated, and misused aggregate subqueries. The quick differential, transaction, and simulation runs passed. The driver probe of 360 aggregate seeds passed.

### What didn't work

`go test ./internal/engine -run '^TestPair_selectList$/should_check_competing'` first gave `operation not permitted` for the Go cache and then `the engine gives not supported (s4ql: not supported: correlated subquery (at offset 36)), and SQLite 1/1: row value misused`. The latter was the recorded oracle gap. The quick run of `go test -count=1 -short -run '^(TestConn_differential|TestDifferential|TestSimulation)$' ./internal/engine/` gave `the plan reads "a scan to an upper bound, sorted", and the rule "a scan to an upper bound"` when an ordinary WHERE check ran on the grouped result. Grouped queries now check the full access in their own comparison.

### What I learned

The simulation checked overflow twice. A focused probe gave `at commit 5 gives 1/1: integer overflow, and in SQLite columns "g INT, sum(i) ", rows ["1,9223372036854775807" "2,3"]`. The ordered SQLite input had already overflowed. Running the text again left the order to SQLite. I set the existing flag for a checked overflow. `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 9600947 -workload hammer` passed.

### What was tricky

A reversed index scan, reversal within each prefix, and a reversed sort describe the same draw with different fields. The order of rows inside a group stays forward in all three.

### What warrants review

Check the matching of each access against the direction and the comparison of the rows before the first error. The original probe of 9,360 statements was unavailable. The regression matrix permutes a wide scalar with one or two conditions from six forms in both checks.

### Future work

Measure the reached kinds and require floors for them.
