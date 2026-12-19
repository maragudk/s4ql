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
