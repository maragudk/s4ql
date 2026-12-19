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

## Step 3: Require the outcomes that were compared

**Author:** group-by-workload

### Prompt Context

**Verbatim prompt:** “Floors at about a third of what is reached, as the other kinds have.”

**Interpretation:** Count a grouping path only when its answer or error has been checked.

**Inferred intent:** A change in the workload should be visible when a branch stops being exercised.

### What I did

I added 34 kinds to each of the four checks and seven more to the three that run transactions. I counted both directions of the primary key, five kinds of index and the cache sort. I counted an early HAVING filter saving a group only when SQLite would have overflowed for that group's input. The counts and their floors are in the files of each check in testdata/reached.

### Why

A scalar can return NULL for no groups, and a query can return before the group that fails. The counters distinguish a nonempty scalar from an empty one and require a complete ordered comparison for the access and error counts.

### What worked

The nightly differential run took 1,365.12 seconds and the simulation 807.37 seconds. Each of the 22 aggregate bugs met both requirements in 1,000 seeds, with 10,255 clean replays without the fault. The [results](../../internal/engine/README.md#results) give the counts. The broader temporary matrix of 1,776 placements of a wide scalar passed in each harness.

### What didn't work

The first recount with `S4QL_RECOUNT=1` gave `no run reaches "reached: count(*): ok, all rows with WHERE", which is required, three times`. The transaction check reached `max(x) with NULL left out` twice, and the driver reached `min/max winner last` three times against a floor of four. I added aggregate seeds and kept every prior hand-written floor. The full test run gave `aggregates_internal_test.go:261: Expected "0", but got "1" (type int)` for the order of a grouped query. I kept the old assertions for ungrouped aggregates and required ordered and limited groups. The package rerun, race test, vet and lint passed.

### What I learned

The run of `minTakesNull` gave `seed 3635 finds the bug by another violation`. Under `-replay 3635 -workload hammer` statement 239 fails on overflow in the subtraction of the minimum from the maximum. With `-bug minTakesNull` the minimum is NULL and the difference is NULL. I added that specific detection and ran the 1,000 seeds again. The required result without the fault is unchanged.

### What was tricky

For grouped scalars in SELECT after a write, each simulation environment reached fewer than three cases. Together they reached four successes and three second-group failures. I required their combined sample without counting it in the totals again.

### What warrants review

The OpenAI reviewer found that a scalar failure could come after output. Changing just the prefix before ErrSubqueryRows reproduced it. Both harnesses now reject the leaked row. A partial ordering now earns coverage only with tied explicit terms. The measured changes to the affected parts of the slowest race shard and the driver were about 24 and 33 seconds in paired runs. The browser build IDs were identical.

### Future work

Plant grouping faults and measure their distribution across the nightly shards. Check especially reversal within a prefix, a boundary between groups, early HAVING and the second passing group of a scalar.
