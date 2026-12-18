# Diary: Make the aggregate workload reach order-sensitive sums

## Step 1: Measure and improve the four rare detections

**Author:** sum-workload-reach

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sum-workload-reach/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Change only the aggregates profile. Aim for 100 own detections per 1,000 hammer seeds for sumPlain, maxLastReal, sumFinalOverflow, and sumReverse. Measure all 22 faults, the four coverage checks, and costs on CI and the nightly.

**Inferred intent:** The checks should expose the first wrong bit or missed error often enough to catch a real fault. Keep the existing SQLite comparisons and report any production difference.

### What I did

I measured 100 clean hammer seeds of the aggregates cell with a temporary TestReachProbe. In /internal/sql/stmt/stmttest/aggregates.go I kept the original one-in-three draw, table, rotated values, and index. I made the setup safe to run again, repeated it twice in two calls of eight statements, and queried both scan orders again before the writes. The digest became fd771a4144a756fe.

### Why

An individual insert can run too late or roll back. Each repeat gives one caller all the statements needed to fill in missing values. Both calls together displace only two calls of the random workload.

### What worked

In the same 100 hammer seeds the number of real sums that changed in reverse rose from 3 to 59, over 20 seeds. The number of sums that fit but overflowed in reverse rose from 4 to 21, over 16 seeds. The driver recount found 300 and 120 respectively.

### What didn't work

The controls for all six shards failed on seed 10131. The command `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 10131 -workload hammer` reproduced statement 211, which `gives not supported ("s4ql: not supported: competing subquery errors in WHERE (at offset 250)"), and the rules ["s4ql: not supported: correlated subquery (at offset 344)"]`.

### What I learned

Two empty tables suffice. With `create table t(x int primary key) strict, without rowid` and `create table u(y int primary key) strict, without rowid`, run `delete from t where x=(select count(*) from t where count(*)>0) and x=(select count(*) from u where avg(x)>0)`. SQLite gives `1/1: misuse of aggregate: count()`. The engine refuses competing errors at 70. The check expects correlation at 104.

### What was tricky

Both UPDATE and DELETE disagree with the check. SELECT agrees. The second subquery's filter uses a column of the outer query. Both filters misuse an aggregate, so two refusal rules apply.

### What warrants review

Compare /internal/engine/subquery.go at aggregateMisuse with /internal/engine/selectlist_test.go at prepareRefusals. The latter checks named refusals before competing errors. A test in /internal/engine/aggregate_test.go already expects competing errors for a wide star beside a correlated filter that misuses an aggregate.

### Future work

I stopped the runs and reported the disagreement. The engine and the checks are unchanged. Recount all four checks after the precedence is settled. The raised floors, full runs, cost estimates, package documentation, and review remain open.

## Step 2: Predict the refusal on writes

**Author:** sum-workload-reach

### Prompt Context

**Verbatim prompt:** “Lead here. My answer is in /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sum-workload-reach/answer-1.md. Read it and carry on.”

**Interpretation:** Keep the engine's precedence and require exactly that refusal in the two checks. Commit the oracle correction on its own.

**Inferred intent:** A clean seed should fail if a write reports the wrong refusal, including the offset.

### What I did

In /internal/sql/stmt/stmttest/aggregates.go I shared CompetingWriteRefusal between /internal/engine/selectlist_test.go and /internal/sqlite/crosscheck/drivercheck/selectlist_test.go. The simulation already uses prepareRefusals. I paired both orders of the subqueries with SELECT, UPDATE, and DELETE, using count, sum, and avg. Other cases leave out the competing subquery or put the correlated reference in a result. Commit 35c96dc8 holds this correction.

### Why

In /internal/engine/operator.go a SELECT checks names before aggregate misuse. A write checks for competing errors as soon as it has resolved its conditions. A correlated name in an aggregate result can stop resolution while processing the inner WHERE, before a write reaches this check.

### What worked

The clean replay of seed 10131 passed. The two suites passed 50 runs each under the race detector. Each case checks a single reason and offset.

### What didn't work

Before the correction, `go test -count=1 -run '^TestPair_selectList$/should_check_competing' ./internal/engine/` and the same command with `./drivercheck` in /internal/sqlite/crosscheck each failed on 12 writes. The first update gave `s4ql: not supported: competing subquery errors in WHERE (at offset 73)` where both checks required `s4ql: not supported: correlated subquery (at offset 109)`.

### What I learned

The two rules apply at different stages. The error SQLite reports tells the checks which stages to consider.

### What was tricky

A name in the subquery result and the same name in its filter can lead to different refusal order. The extra cases distinguish those paths.

### What warrants review

Read the checks beside build.change and subqueries.names. The statement below the first filter can fail during the name walk.

### Future work

Run the full sample on the same candidate and seed set.

## Step 3: Keep the two batches and the late reads

**Author:** sum-workload-reach

### Prompt Context

**Verbatim prompt:** “Then finish the brief as written, with the candidate of your choice from the table (say why), and write the report anew.”

**Interpretation:** Measure each alternative against the same sample, verify all 22 faults, and set floors from the cases that reach an exact comparison.

**Inferred intent:** Improve the rare detections while preserving the other profiles, the existing controls, and the time margin of the test jobs.

### What I did

I kept two batches after the individual setup calls, followed by three additional reads after the shuffled ones. The first eight calls still give each write its own chance of a rollback. I checked each batch with stmt.Split and verified its statement count, its support flags, and each text against the individual setup calls.

I recounted all four checks and raised the two floors in each .kinds file to a third of the new total, rounded down. Only the aggregates rows and the simulation environment totals changed. I kept the original selectlist rows where the recount also moved unrelated counts. The two changed .tsv rows that git flags for trailing spaces carry the exact key ending in `values for ` from the .kinds files.

### Why

In the same 100 hammer seeds the original workload exposed a change of real bits in one seed. Two passes of separate statements reached five seeds, and three reached ten. Late reads after three passes raised the count of comparisons from 18 to 29 in the same ten seeds. Using five real values reached seven. One batch after the original calls reached 14 seeds, and one before reached five. Two batches after reached 20. They take two slots where two more passes of separate statements take 16.

### What worked

All 22 planted faults passed at 1,000 seeds, including controls on every detection. In sumPlain, sumReverse, sumFinalOverflow, and maxLastReal the counts of own detections rose from 18, 4, 24, and 20 to 203, 175, 166, and 186. Each reached two by the 18th seed in CI. I removed the higher ceiling for sumFinalOverflow. The biggest decline in overall detections was 400 to 376 for aggSubqueryNullZero, and in own detections 347 to 318 for aggNoCopyWinner.

The nightly differential run passed in 1,546.246 seconds and the 100-seed simulation in 902.754. The full package run passed with only the three bucket packages under -short. The driver crosscheck, build, vet, lint, and browser check all passed. The wide-subquery follow-up had its own focused race runs and a second full driver run.

### What didn't work

With the original generator in a Go overlay, `go test -count=1 -overlay=.scratch-sum/base.json -run '^TestAggregates$/should_repeat_the_setup' ./internal/sql/stmt/stmttest` failed with `Not true`. The two-batch version passed 50 runs under the race detector.

Shard 3 of the aggregate faults at 1,000 seeds gave `seed 20371 finds the bug by another violation` for countOutsideTx and the same for 18771 with sumReverse. I ran `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 20371 -workload hammer -bug countOutsideTx`, then with 18771 and sumReverse, and both without the fault. Only the planted runs failed.

In 20371 commit 1 held the empty table and transaction 3 had inserted all six rows. A fresh reader gave NULL for both sum(1e308) and avg(1e308), hiding `s4ql: real result that is not finite` at each call. In 18771 the reversed sum in subquery 1 gave -1.9999999998600002e+10 instead of -1.99999999986e+10 in SELECT and DELETE. I recognized those symptoms for the respective faults without counting them as own detections. Both 1,000-seed reruns passed. Seed 12499 no longer detects sumReverse, so I removed it from the comment.

### What I learned

The number of simulations in the CI sample fell from 649 to 339, counting each clean control. The nightly always runs 22,000 planted samples here and now adds 1,177 more controls. A pair of timing probes on the same first 100 hammer seeds ran for 30.84 seconds before and 30.51 after. Charging 0.3051 seconds per extra control adds 32, 83, 122, 44, 51, and 27 seconds to the six shards. Even the largest addition is small beside 75 minutes of a 150-minute timeout.

### What was tricky

The first race run took 165.062 seconds before the change. With nine other checks active the new run took 220.534 seconds. The final run took 112.214 seconds at lower load and reached the same counts. For a rough estimate I allocated the old time by each shard's share of the 649 runs and measured the new subtests by index. The aggregate samples outside the faults took 14.26 and 15.85 seconds locally in a separate race probe. With the earlier diary's Linux factor of 770 / 538.961, the three race jobs change by about +9, -69, and -15 seconds. The two sanitizer groups run 190 and 149 simulations instead of 437 and 212. Using race timing as a proxy gives about -70 and -8 seconds, plus 2 seconds in the separate first invocation. Linux CI gives the actual sanitizer timing.

### What warrants review

The Codex reviewer suggested testing a result with both outer and inner columns. Removing the guard for correlated results in an overlay then failed six cases. The reviewer also found that SQLite can report the width of a different subquery when the result's correlation already stops name resolution. The tests in /internal/engine/selectlist_test.go and /internal/sqlite/crosscheck/drivercheck/selectlist_test.go reproduced four failures each, including `correlated subquery (at offset 61)` where the check required `competing subquery errors in WHERE (at offset 49)`. Commit 5b0cf7b0 corrects that prediction. The cases passed 50 runs under the race detector. I tightened the batch test to require both repeats per nonempty sequence, revised its comment, and updated the seed limit in the engine README.

### Future work

The lead runs the Claude and Gemini reviews. Compare the estimates with the shard times from Linux CI.
