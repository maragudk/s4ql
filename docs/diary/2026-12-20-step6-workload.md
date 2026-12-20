# Diary: Generated checks for ordering by aggregates and grouping by expressions

## Step 1: Check which keys a statement can produce

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-step6-workload/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Draw aggregate sort keys and computed grouping terms from the aggregates profile. Compare each query with SQLite in the engine's input and output order, require measured coverage in all four checks, and try nine temporary faults.

**Inferred intent:** A broken group boundary, representative, or sort must change an observed answer even in a short generated run.

### What I did

I traced the type of a grouping term from binding through evaluation to `aggregate.sameGroup` in /internal/engine/operator.go. I checked the two numeric cases against the existing engine tests.

### Why

The brief asks each check to reach a group containing both integer `1` and real `1.0` and asks a generated comparison to catch a fault that separates them.

### What worked

With build cache access, `go test -count=1 -run '^(TestGroupNumericKeys|TestEngine_groupExpressionOrder)$' ./internal/engine/` passed. The first test supplies different numeric types directly to the group boundary and checks both input orders against SQLite. The second runs SQL with both signs of zero.

### What didn't work

The same command in the sandbox failed with `open /Users/maragubot/Library/Caches/go-build/3c/3c8e934fa045c9eb415bc2b711a121459d0e7294474fbcf0ea0c97ea58336d08-d: operation not permitted`.

### What I learned

As /internal/expr/README.md describes, binding fixes the non-NULL type of a grouping term for all rows. A parameter can change type between runs only.

### What was tricky

A query grouping by an integer term beside a real term compares integers with integers and reals with reals. It never tests the mixed comparison. Multiplying a signed value by `0.0` does give two representations in one term.

### What warrants review

The requested mixed-type floor cannot be reached through supported SQL. I asked the lead whether to keep that case at the operator boundary and use signed zero for the generated fault.

### Future work

The generator, oracle, floors, fault trials, and full validation await that scope decision.

## Step 2: Give SQLite the same input and tie order

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** Lead here. Yes to all three: show fault (d) with TestGroupNumericKeys at the operator boundary, leave the mixed integer and real floor out of the four SQL checks, and require both signs of zero in one group in those checks, with a planted split between them failing a comparison. Record in docs/todo/aggregates.md that the mixed case is unreachable from SQL while a bound grouping term has one non-NULL type, so that whoever adds a form that breaks that (case, coalesce, a typeless column) knows to add the kind. Carry on with the rest of the brief.

**Interpretation:** Check each reachable case through SQL and retain the operator test for mixed types.

**Inferred intent:** The required kinds should measure cases a query actually exercises.

### What I did

In /internal/sql/stmt/stmttest/groups.go and /internal/sql/stmt/stmttest/spool.go I separated the physical access from the final order. The new path puts an ordered subquery under the original projection and grouping clauses. It adds omitted terms to SQLite's order by the draw. Both harnesses check the whole ordered result.

### Why

Computing one rank at a time loses the connection between SQLite's sort expressions and its choice of representative. The old path still checks streamed column groups where an error can follow rows.

### What worked

The two TestPair_groups suites passed after I added the new forms, including scalar ranking, first-row reads, and deliberately wrong answers.

### What didn't work

`go test -count=1 -run '^TestPair_groups$' ./internal/engine/` first gave `no matching group order: [backward false: got access a scan of the index ix, in order` for `order by n desc` with a count alias. The first compilation of the new oracle gave `"strings" imported and not used`. I removed the import.

### What I learned

A computed grouping term uses the access of WHERE alone. An aggregate sort with column keys can still get a descending tie-breaker from an index on a forward draw.

### What was tricky

A bare tie-breaker can change which result SQLite computes again. Unary plus on each added term keeps the result list intact.

### What warrants review

The spooled forms use literals. Their grouping errors must come before any output.

### Future work

Draw the queries and measure their coverage and fault detection.

## Step 3: Draw keys, rankings, and scalar writes

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** “Draw the new forms from the seed, in the profile `aggregates`, by the workload's own mechanisms (no fixed list of queries; a review found the first grouped workload to be one, and a planted fault passed all four checks)”

**Interpretation:** Compose grouping terms, aggregates, filters, aliases, orders, and limits independently. Require the data conditions as well as the forms.

**Inferred intent:** A successful query with the right spelling alone cannot show whether a fault would change the result.

### What I did

I appended a repeated setup and the new calls to the existing grouped opening in /internal/sql/stmt/stmttest/groups.go. The differential and transaction checks include the whole opening at their usual lengths. /internal/sql/stmt/check_test.go seeds FuzzCheck from the opening of seed 211. I added a check of the number of different two-key shapes after ignoring literal spelling and statement order.

### Why

An earlier delete can remove one of the six inputs needed for the sum. The repeated inserts restore missing rows and leave changes to surviving rows intact. SQLite probes the data still there for each comparison.

### What worked

A temporary `go test -count=1 -overlay .step6/sample.json -run '^TestSpoolSample$' ./internal/engine/` checked the grouped openings among the first 320 aggregate seeds. Both focused pair tests, TestGroupSequence, TestSpoolSequence, TestNewSequence, and the FuzzCheck seeds passed.

### What didn't work

`go test -count=1 -run 'TestGroupSequence|TestNewSequence|TestAggregates' ./internal/sql/stmt/stmttest` first gave `s4ql: not supported: comparison as an operand (at offset 119)`. I kept the extra NULL test off predicates. A projected expression with an alias in GROUP BY hit `s4ql: not supported: column outside GROUP BY (at offset 7)` before alias resolution. A literal alias reached the intended refusal. The aggregates digest changed from `e4f6bce1f0f3aa63` to `a1b1a25566d3d8b7`.

### What I learned

The draw and the access can disagree legally. On a backward draw a ranked query reads its access forward and reverses only the tie-breakers. The comparison needs the draw independently of the access.

### What was tricky

In the signed-zero query the two matching projections may read different inputs. The probes check both signs in the actual key, different representatives in the duplicate projection, and a change to the projected sum with the input reversed.

### What warrants review

The Codex reviewer found that a NULL plain column could qualify a mixed key for the computed NULL count, and an unlimited scalar could keep an ignored ORDER BY in its text. `go test -count=1 -run '^TestPair_groups$' ./internal/engine/` reproduced `Expected "0", but got "1" (type int)` and `1/1: near "order": syntax error`. I restricted the NULL probe to computed terms, cut the ignored order from the scalar span, and corrected the comments on the two paths and LIMIT 0.

### Future work

Set the required floors from the recount and verify the temporary faults.

## Step 4: Require the outcomes that differ under faults

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** “Required kinds per check for each new form and each data condition above, in `testdata/reached`, with floors by the existing rule, so that a generator that stops reaching one fails the check.”

**Interpretation:** Count a form after its answer matched. Derive each new minimum from the measured count.

**Inferred intent:** A changed seed stream should leave a visible gap when a case disappears.

### What I did

I ran the four checks with `S4QL_RECOUNT=1` and set 45 floors in each .kinds file to one third of the new count, rounded down. For simulation I used the combined counts of the environments. I kept every existing required minimum.

### Why

The grouped opening now runs longer in the differential and transaction checks. The driver already ran every opening to the end. In the simulation the new calls replace some later unstructured statements. The pinned counts of refusals and other exact outcomes move with those calls.

### What worked

The least frequent new kind in the differential, transaction, simulation, and driver checks occurred 44, 46, 19, and 37 times respectively. Both signs of zero reached one group 79, 100, 38, and 98 times. In each of those results the key from the maximum and the key retained from the first input differed.

### What didn't work

A run of `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/` started before the last counter was added and finished after the recount. It gave `default reaches "groups: extremum chooses representative" 0 times, and at least 5 were expected`. I restarted the nightly checks with the final counters.

### What I learned

The draw matters only if two surviving groups tie. A separate dense rank on just the explicit terms counts ties without changing the compared projection.

### What was tricky

In seed 7219 a new field at the front of the printed plan broke the existing diagnostic match for the transaction that creates the index falling. I kept the original fields first. In seed 20787 with countBackward, statement 281 gave division by zero after reading six rows. The clean replay overflowed in subtraction at the first row. Both used the same committed position. I added that specific pair of errors to the accepted symptoms and repeated the two 1,000-seed checks.

### What warrants review

The exact counts in the TSV files come from the full recount. The mixed integer and real case remains at the operator boundary.

### Future work

Finish the temporary fault runs and validation.

## Step 5: Check the fault comparisons and the cost

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** “Plant each of these temporarily in the engine, run the four checks at CI's sizes, show at least one failing a comparison for each, and remove it”

**Interpretation:** Give each fault its own Go overlay and keep a concrete wrong answer or error for it.

**Inferred intent:** A coverage count alone cannot show that the comparison sees the difference.

### What I did

I tried each reachable fault in all four checks and split integer and real keys in TestGroupNumericKeys. I ran the 400-sequence differential check, the 100-seed simulation, and 1,000 seeds for each of the 43 existing planted bugs that use the aggregates profile.

### Why

The new opening replaces later calls in simulation. Even the bugs of ungrouped aggregates can see a different transaction or lose a detection.

### What worked

All 36 SQL runs failed comparisons. The operator test rejected the split of integer 1 from real 1.0. Splitting signed zeros gave two groups with maxima 2 and 6. Taking the last key gave (+0,+0) and keeping the first representative gave (-0,-0). SQLite gave (+0,-0).

The build, vet, lint, browser build, package tests, crosscheck, focused race runs and both nightly sizes passed. The two planted bugs from step 4 passed their reruns. Across all 43 bugs, 13,266 detections passed the clean replay.

### What didn't work

My first overlay for a delayed error continued after its reader stopped, giving `runtime error: range function continued iteration after function for loop body returned false`. My first overlay for the extremum retained one representative across groups. I fixed both overlays and repeated all four checks for each. The old 400-sequence binary also failed the new extremum floor. The final run passed in 31m 10s.

`go test -asan -count=1 -run '^FuzzCheck$' ./internal/sql/stmt/` gave `-asan is not supported on darwin/arm64`. The seeds passed with AddressSanitizer in the C compiler and linker flags.

### What I learned

In paired runs with a0178cb1 under the same load and GOMAXPROCS=2, TestDifferential took 10.9% longer, TestConn_differential 14.3%, TestSimulation 0.3% and TestGenerated 4.5%. There was no Chromium here to time the browser.

### What was tricky

A LIMIT 1 reader can stop before it gets the delayed error. One query returned (-1,1) where the first result should have been division by zero. The checks have to compare the prefix as well as the error.

### What warrants review

The Codex findings and fixes are in step 3. The lead runs the other reviewers.

### Future work

Add permanent planted bugs for step 6. Add the mixed numeric SQL kind when one bound grouping term can produce both types.

## Step 6: Require HAVING to reject a group

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-step6-workload-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Make the four generated checks catch an ignored aggregate HAVING on computed groups. Check nearby filters, ordering, and limits the same way, and resolve the other review findings.

**Inferred intent:** A required count should fall when the data stops exercising the decision it measures.

### What I did

In `/internal/sql/stmt/stmttest/spool.go` I drew thresholds from the batch keys. The first six sum to 21, the next few have NULL for g, and the last keys each have their own g. The queries draw from count, maximum, sum, and a comparison with a nullable maximum. They include ranked column groups, computed keys, and scalar reads and writes. The text format appends `%%` to the row's text, so SQLite and the engine both format one percent without depending on the time.

I filtered inner aliases from names in ORDER BY expressions in `/internal/sql/stmt/stmttest/arithmetic.go`. Both pair tests now look for an omitted grouping term when flipping a direction. In `/internal/engine/simulation_test.go`, every symptom of countBackward must name an aggregate query.

### Why

An ignored `having count(*) > 0` gives the right answer on every nonempty group. A comparison of result lengths across a limit can also give credit to HAVING when the limit alone removes groups. SQLite now counts surviving groups without the limit and compares that count with the groups before aggregate HAVING, retaining the early predicates.

### What worked

With `a.having.group = nil` in the computed branch of `groupedRows`, all four checks failed comparisons. The differential check kept a sum of 30 under `sum(k) < 16`. The transaction check kept a group of eight under `sum(k) < 19`. In simulation seed 3200147 two extra groups had sums of 21 and 24. The driver returned key 11 where a scalar left the outer query empty.

The four checks reached 309, 384, 135, and 355 cases of aggregate HAVING rejecting at least one group and keeping another, respectively. NULL accounted for 73, 82, 30, and 77. I used the combined simulation count and set each new floor to a third rounded down.

The transaction check caught all 17 neighboring faults by comparison. Reversing the second key put PREFIX_A before A for equal counts. Reversing the first scalar sort term chose 10 in place of 11. Copying the format gave A%% in place of A%.

Build, vet, lint, the browser check, the full engine and SQL suites, crosscheck, and 50 race-enabled repeats of the focused tests passed. The 400-sequence differential run took 21m 51s and the 100-seed simulation took 11m 7s. Both started before I tightened the counts for a skipped key and a formatted value. The final recount and the runs at CI sizes included both changes. At CI sizes the four package times moved from 112.173, 68.745, 90.072, and 59.564 seconds to 129.333, 79.787, 105.728, and 74.963 seconds under different concurrent loads.

The previous diary entry gives one total across the bugs. The reference column below uses the individual counts in `/internal/engine/README.md`. Each bug ran on 1,000 seeds.

| Bug | Reference | Current | Own symptom | Wall seconds |
|---|---:|---:|---:|---:|
| aggSubqueryOutsideTx | 336 | 324 | 251 | 244.812 |
| avgCountsNull | 229 | 227 | 219 | 288.185 |
| countBackward | 953 | 940 | 940 | 277.554 |
| countBeforeFilter | 745 | 768 | 650 | 449.547 |
| groupHavingNull | 118 | 137 | 136 | 336.007 |
| groupNull | 142 | 181 | 180 | 146.315 |
| groupScalarFirst | 146 | 146 | 144 | 312.190 |
| minTakesNull | 214 | 206 | 127 | 141.980 |
| sumReverse | 349 | 392 | 345 | 325.981 |

3,321 detections in all. No count moved by more than a third, so no additional sample was needed.

### What didn't work

`go test -count=1 -run '^TestCorrelatedRefusal$' ./internal/sql/stmt/stmttest` first gave `s4ql: not supported: column outside GROUP BY (at offset 82)` for the alias beside a sum. Inside the sum it reproduced `s4ql: not supported: correlated subquery (at offset 77)`. The first run of `go test -count=1 -run '^TestPair_groups$' ./internal/engine/` gave `Not true` on `select g from t group by g` because the forced path still decided the direction. With the path cleared for the wrong answer, the new probe tests exposed `Expected "0", but got "1" (type int)` for a descending term over equal counts and for LIMIT 0 without a failing key. `go test -count=1 -run 'TestCorrelatedRefusal|TestGroupSequence|TestSpoolSequence|TestNewSequence' ./internal/sql/stmt/stmttest` reported `the digest of the profile aggregates is "43341745a0da8a0a", and the test pins "a1b1a25566d3d8b7"`. I updated the digest and recounted the profile.

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -v -timeout 60m -run '^TestSimulation_plantedBugs$/^groupHavingNull$' ./internal/engine/` gave `seed 8051 finds the bug by another violation`. With `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 8051 -workload hammer -bug groupHavingNull`, statement 163 gave `the engine computes 8 for subquery 1, and the rules [6]`. The run without the bug passed. I allowed that scalar comparison only on grouped queries with `having max(g) >= 1` before the order. The rerun caught 137 seeds, 136 by the original comparison.

### What I learned

Ranking each ORDER BY term separately shows which term first distinguishes a pair. The winning group under LIMIT 1 can differ from a group outside the limit. A tie on all explicit terms needs two visible groups to test the draw.

### What was tricky

A driver call can read one row even if the SQL limit admits every group. The new probe compares the SQL limit with the number of surviving groups. For LIMIT 0 it verifies the division would have failed on a row still present. A rollback can remove that row.

### What warrants review

The recount changed the exact numbers of refused calls in the aggregates profile. The revised opening changes the shuffled statements, the successful scalar writes, and the calls reached later in a transaction. The number of groups before HAVING comes from a separate projection so the probe cannot change the comparison's representative.

### Future work

Keep the step 6 faults temporary until the permanent planted bugs tracked in `/docs/todo/aggregates.md` are added.
