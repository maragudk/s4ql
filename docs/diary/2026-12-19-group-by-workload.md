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

## Step 4: Draw grouped rows and queries and check the direction of each scan

**Author:** group-by-workload

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-by-workload-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

“Lead here. Read the answer at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-by-workload-2/answer-1.md and carry on.”

**Interpretation:** Generate the grouped workload from its seed, close the gaps in the comparisons and prove that three faults fail even on a short run.

**Inferred intent:** A replay should expose a wrong order even if the rows and the access agree with each other.

### What I did

I changed `/internal/sql/stmt/stmttest/groups.go` to draw 10 to 14 rows and vary the grouping columns, filters, order and limits. I kept six inputs to the sums, index prefixes with ties, a cache sort with ties, and queries aimed at overflow, early filtering, refusals and scalar results. The digest includes seed 211, which opens with `batches`. I added five kinds in each of the four checks and set their floors at a third of the counts.

The engine checks read the direction from the statement report on Rows and preserve it across errors. The driver pairs the statement event with the context of each call. The checks now handle single-row accesses, grouped scalars that select just a key, and correlations in GROUP BY and HAVING.

### Why

A single NULL never tests equality between two NULL keys. If two groups never tie on the explicit order, the order of the remaining terms cannot change the result. Comparing the scan to the draw also catches a scan that always runs forward.

### What worked

I ran `go test -overlay .workload/NAME.json -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 40` separately for `null`, `partial` and `ignored`. All three failed on seed 211. Separating NULLs gave `got [null,1] (), and the rules, in their order, [null,4]`. Skipping reversal under the sort left h forward in `group by j, h order by j desc`. With the floors disabled, ignoring the draw gave `backward true: got access a scan of every row, in order` for `group by k`.

The nightly differential and simulation passed. The [22 planted bugs](../../internal/engine/README.md#results) each met both requirements in 1,000 seeds, with 10,206 clean replays. The full engine, SQL and crosscheck suites, 50 race-enabled repetitions of the focused tests, build, vet, lint and browser check passed.

### What didn't work

`go test -count=1 -run '^(TestGroupSequence|TestPair_groups)$' ./internal/sql/stmt/stmttest ./internal/engine/` first gave `groups_internal_test.go:42: Not true` and `the engine gives "s4ql: subquery used as a value gave more than one row (at offset 24)", which comes after subquery 1, which SQLite does not run, or s4ql refuses`. Grouped scalars now use the same comparison whether or not they call an aggregate.

`S4QL_RECOUNT=1 go test -count=1 -run '^(TestDifferential|TestConn_differential|TestSimulation)$' -timeout 40m ./internal/engine/` gave `the runs reach "reached: groups: sort forward" 5 times in all, and testdata/reached/TestDifferential.kinds requires 24 of them`. I added targeted sorts. In `/internal/sqlite/crosscheck`, `S4QL_RECOUNT=1 go test -count=1 -run '^(TestGenerated|TestPair_groups)$' -timeout 20m ./drivercheck/` gave `no run reaches "reached: groups: scalar in SELECT ErrSubqueryRows after own writes", which is required, three times`. Raising the sample from 420 to 600 gave seven and kept the floor of four.

### What I learned

`go test -overlay .probe-workload/overlay.json -v -count=1 -run '^TestGroupZeroStorageProbe$' ./internal/engine/` showed two positive zeros in both stores and two zero bit patterns inside `sameGroup`, with and without an index. The lead deferred that fault to grouping expressions. The forced full scan of seed 3201715 in `go test -overlay .workload/debug.json -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 3201715 -workload default` gave `forced missing "select * from \"reGExp\" where -(\"action\") > ?" [2]`. Reconstructing the unary minus changed its spelling. The check can use the forced full scan directly.

### What was tricky

The 1,000-seed runs gave `seed 9267 finds the bug by another violation` and the same message for 18195, 8243 and 15987. I ran `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay SEED -workload hammer` with and without each `-bug`. With `countOutsideTx` the reader missed the new index and sorted one committed row. With `aggSubqueryOwnChanges` the scan revisited a changed key until the seventh multiplication overflowed. On 8243, `sumReverse`, `sumWrap` and `sumFinalOverflow` moved overflow from the sum to the addition of 3. On 15987, reversing the inputs caused overflow before the next group's division by zero. I added those specific symptoms in `/internal/engine/simulation_test.go` and reran all five bugs.

### What warrants review

The Codex reviewer found an empty grouped scalar that counted as a single group. `go test -count=1 -run '^TestPair_groups$' ./internal/engine/` reproduced `Expected "0", but got "1" (type int)`. The comparison now propagates emptiness for key-only groups. I also clarified when to omit ORDER BY from the scalar plan. The affected tests on race shard 1 took 93.57 seconds against 88.74 before, and the driver's generated check took 56.72 against 49.63.

### Future work

Before step 6, require a group with both signs of zero from an expression and plant the fault that separates them. The open item is in `/docs/todo/aggregates.md`.

## Step 5: Draw bounds and pins and distinguish NULL in HAVING

**Author:** group-by-workload

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-by-workload-3/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Widen the grouped workload after three faults survived the second review. Resolve the type of a grouped scalar from its selected result, then check five faults in separate overlays.

**Inferred intent:** The short differential run should catch a wrong group, filter or scan direction before the tests check coverage.

### What I did

In `/internal/sql/stmt/stmttest/groups.go` I drew pins and ranges along each physical key and filters on a column with no leading index. I added pairs of text keys that differ only in case, blobs with and without a trailing zero, and two spellings of the same REAL. The queries include a key by itself, an alias in ORDER BY, a key added to a sum, a missing primary key, nullable comparisons, NOT IN and LIMIT 0 before a failing constant HAVING. I set 15 new floors at a third of each of the four counts.

### Why

A bound on j must disappear when the scan pins j and visits g. A NULL result of a comparison must exclude the group. Counting only the HAVING terms in the query would miss the difference between a false comparison and one that actually gave NULL. The oracle asks SQLite for that distinction and checks a folded rank for case pairs that both reach the result.

### What worked

I ran `go test -overlay ~/scratch/s4ql/group-by-workload/NAME.json -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 40` for five overlays. Keeping the bounds lost `8,null,4` on seed 435. Seed 211 returned an extra NULL group when NULL passed HAVING, lost A under case folding and combined the sums of x'ff00' and x'ff' when the comparison ignored trailing zeros. Skipping reversal after a pin failed the access comparison on seed 339.

The nightly differential and simulation passed. The [22 planted bugs](../../internal/engine/README.md#results) each met both requirements in 1,000 seeds, with 10,222 clean replays. The full engine, SQL and crosscheck suites, 50 race-enabled repetitions of focused tests, build, vet, lint and browser check passed.

### What didn't work

`S4QL_RECOUNT=1 go test -count=1 -run '^(TestDifferential|TestConn_differential|TestSimulation|TestPair_groups)$' -timeout 40m ./internal/engine/` gave `the runs reach "reached: groups: LIMIT cuts groups" 45 times in all, and testdata/reached/TestDifferential.kinds requires 46 of them`. I added a descending order with LIMIT 2 on the alias. Simulation then gave `no run reaches "groups: partial ORDER BY pin forward", which is required, three times`. Adding idle seeds missed both that case and the grouped scalar DELETE error after writes. Doubling the hammer aggregate sample reached them four and five times.

In `/internal/sqlite/crosscheck`, `S4QL_RECOUNT=1 go test -count=1 -run '^(TestGenerated|TestPair_groups)$' -timeout 20m ./drivercheck/` gave `no run reaches "reached: groups: scalar in DELETE one group after own writes", which is required, three times`. The driver now finishes the shuffled opening when it exceeds 48 calls.

### What I learned

An integer literal in a REAL column is a refusal under the exact type rules. I tested that separately from equal REAL values. A literal zero divisor is also a static refusal. `go test -count=1 -run '^TestPair_groups$' ./internal/engine/` gave `s4ql: not supported: division by zero (at offset 38)`. The LIMIT test uses `1 / (2 - 2)` so that evaluating the HAVING term causes the error.

### What was tricky

A grouped scalar has a result list even when the query calls no aggregate. Reading column zero in that case assigned the integer type of k to a selected text key. The checks now resolve the actual result and distinguish an unqualified key, a plain term and an expression.

### What warrants review

The Codex reviewer found two cases. `go test -count=1 -run '^TestAggregates$/should_resolve' ./internal/sql/stmt/stmttest/` gave `Expected "false", but got "true" (type bool)` for a plain key alias in WHERE. I now check whether the alias refers to an aggregate. `go test -count=1 -run '^TestArithmeticRefusals$' ./internal/sql/stmt/stmttest/` gave `panic: runtime error: index out of range [0] with length 0` for a grouped literal. Plain terms now use their bound values.

The affected tests of race shard 1 took 92.78 seconds locally against 91.19 before. The generated driver check took 70.98 against 67.66 with the same long run active in both measurements.

### Future work

The signed-zero fault still needs grouping expressions as recorded in `/docs/todo/aggregates.md`.
