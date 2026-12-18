# Diary: Generating sums and averages

## Step 1: Inputs that distinguish scan orders

**Author:** sum-avg-workload

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sum-avg-workload/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Extend the aggregates profile, its four SQLite comparisons, required kinds, and planted faults. Measure the effect on the nightly shards. Stop on a production discrepancy and report a minimal example.

**Inferred intent:** Check exact results, including the bits of reals and errors, for the order the engine chose, even inside a transaction or subquery.

### What I did

I extended the random expressions, misuse cases, and subqueries of /internal/sql/stmt/stmttest/aggregates.go. One in three sequences starts with six rows in a separate table. A secondary index puts them in reverse order. Inserts rotate and the queries run in shuffled order.

### Why

An integer total can cross the limit and come back. The real inputs of TestEngine_sumOrder cancel with different low bits in opposite orders. Independent draws seldom keep these six rows together.

### What worked

`go test -count=1 -run '^(TestNewSequence|TestAggregates|TestProfiles)$' ./internal/sql/stmt/stmttest` passed. Only the aggregates digest moved, to 2278823a040af468.

### What didn't work

`go test -run '^TestAggregates$' .` in the package first failed opening the Go build cache with `operation not permitted`. With cache access it gave `sumAgg = 0`. The first run with the new forms failed at `select sum('abc') from t1`. I moved that case to binding. A repeated refused sum used as text then gave `s4ql: not supported: number in a concatenation (at offset 121)`. Its outer uses now expect a number.

### What I learned

The statement pass recognizes a sum as numeric even when binding will refuse its argument.

### What was tricky

A transaction may undo a setup call, so the checks have to measure actual values and order.

### What warrants review

Check the ordered inputs, including the sign of zero after multiplication, and the digest of each profile.

### Future work

Order SQLite's scans and check each finalization before outer expressions.

## Step 2: Ordered comparisons

**Author:** sum-avg-workload

### Prompt Context

**Verbatim prompt:** “No new excuse and no tolerance.”

**Interpretation:** Give SQLite the exact input order of every aggregate. Check errors in evaluation order and replay writes with checked values.

**Inferred intent:** A difference in plans must never hide a different answer.

### What I did

I put an ordered subquery with LIMIT -1 under SQLite's aggregate expressions. After checking every argument, I ask SQLite to finish each sum and average separately. This identifies the first overflow or non-finite result before checking the surrounding expressions. I added exact bind refusals and retained the access of a query that returned a SQLite error in the simulation.

### Why

SQLite may choose a different index or skip a subquery entirely. Replaying a write must preserve the value that the ordered walk already checked.

### What worked

The temporary aggregate-only probes passed 400 differential sequences, 360 driver sequences, and 1,000 clean hammer seeds. The focused tests passed, including negative cases for a wrong failure and a truncated span.

### What didn't work

`go test -count=1 -run '^TestDifferential$' ./internal/engine/ -seed 5171 -sequences 1` gave `the engine gives 1/1: integer overflow (integer overflow), and SQLite columns "", rows []`. The ordered walk found the same overflow as the engine, but SQLite skipped the subquery during a second, unordered DELETE. A clean hammer probe on seed 435 gave `the engine reports no access of a query that failed on no subquery`. The simulator had discarded the access when it classified the error. The first recount also missed floors, including `aggregates: min/max winner last` in the driver check.

### What I learned

The simulation replays logged writes both on their own and while reconstructing the starting state of transactions.

### What was tricky

Subquery observations exclude EXISTS. The SQL replacement must still account for every parameter, including those outside the replaced subquery.

### What warrants review

Read /internal/engine/selectlist_test.go beside /internal/sqlite/crosscheck/drivercheck/selectlist_test.go. Check that the aggregate error or value has been compared before the outer write runs.

### Future work

Count the new kinds and increase the aggregate sample to retain the old floors.

## Step 3: Count outcomes after comparison

**Author:** sum-avg-workload

### Prompt Context

**Verbatim prompt:** “Required kinds, chosen from the code's branches and counted only where an answer was read and compared”

**Interpretation:** Measure the arguments and results of completed comparisons in each generated check.

**Inferred intent:** Make the test fail if order-sensitive inputs stop reaching a branch.

### What I did

I added 37 kinds in TestDifferential and four more for transactions in the other checks. NumericKinds asks SQLite for the sum in the opposite order and checks integer running totals with math/big. The aggregate samples now take 200 differential sequences, 400 transaction sequences, 360 driver sequences, and 24 default and 100 hammer seeds. I kept the old floors and the rows of the other profiles.

### Why

The larger sample keeps the previous functions covered alongside the new ones. The old sample reached several extrema too rarely.

### What worked

The four recounts passed. The driver found 42 real sums whose bits changed in reverse. The simulation found three. The new focused tests passed 50 runs under the race detector.

After review, all four recounts passed again. Requiring a direct result for the sign of a winning zero removed one max tie in TestConn_differential and one in TestSimulation. The focused tests of both review fixes passed 50 runs under the race detector. The build, vet, lint, browser check, SQLite crosscheck and 100-seed simulation passed.

The 400-sequence TestDifferential passed in 1,281.407s. All 14 existing aggregate bugs passed 1,000 seeds, including their controls, after replaying three of them with the extra symptoms below. The failed engine package passed on rerun in 404.287s. The final focused CI run of those three bugs passed in 5.169s. No production disagreement appeared.

### What didn't work

`S4QL_RECOUNT=1 go test -count=1 -timeout 30m -run '^(TestDifferential|TestConn_differential|TestSimulation)$' ./internal/engine/` gave `no run reaches "aggregates: sum fits but reverse overflows", which is required, three times`. Raising the hammer sample from 65 to 100 reached it four times. The ordered access assertion initially also applied to EXISTS with a failing constant in its WHERE. I restored the EXISTS walk and ran 1,000 differential sequences of aggregates.

### What I learned

A successful run of the driver can move a selectlist failure from the first row to a later row. I kept both of its old rows.

### What was tricky

A tie between opposite signs of zero only counts when zero wins.

Two reviewers pointed out that an outer expression may erase a winning sign or the low bits of a sum. `go test -count=1 -run '^TestAggregates/should_only_count_bits' ./internal/sql/stmt/stmttest` failed with `unexpected comparison of hidden bits`. NumericKinds now checks that the call appears directly in a result column before crediting those bits.

They also asked whether an outer SELECT could have LIMIT when one of its subqueries aggregates. It can. In /internal/sqlite/crosscheck, `go test -count=1 -run '^TestPair_selectList/should_read_metadata' ./drivercheck` gave `SQLite gives query: query failed with 1/1: integer overflow`. The driver now replaces the outer limit with zero while reading metadata, including a limit given by a parameter.

The package run failed with `seed 851 finds the bug by another violation`. The 1,000-seed checks also failed on 6259 and 23987. I replayed each new symptom with `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay SEED -workload hammer -bug NAME` and again without the bug. I checked the inputs in the simulation's SQLite replay before adding these symptoms to the three existing bugs.

- `aggSubqueryOwnChanges` recomputed `max(x) - min(x)` after writing MinInt64 in seed 851, and `sum(x) + 2` after writing MaxInt64 in 10003. Both expressions overflowed only on the second evaluation.
- `countOutsideTx` missed the inserted key -9223372036854775807 in 6259, so subtracting MaxInt64 in EXISTS succeeded. In 22867 it saw one row where the transaction had two, hiding overflow of `sum(9223372036854775807)`.
- `maxDropLast` hid overflow of `max(x) - min(x)` in 23987 and 29683. Removing 327 left only -9223372036854775807 in the first. Removing MaxInt64 left a maximum of 9007199254740994 and minimum of -10 in the second.

### What warrants review

Compare each .kinds floor with the .tsv rows of the aggregate profile, and the simulation environment totals with their cells.

### Future work

The brief hands off after part 3 when context runs short. Plant the numeric faults and measure their effect on the nightly. The three native reviewers had access only to excerpts after their tool hosts failed. Automatic approval review refused the external Claude review and the Gemini command produced no review. The lead needs the two missing model families.

## Step 4: Plant faults in the numeric aggregates

**Author:** sum-avg-workload, second builder

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sum-avg-workload-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Finish the simulation faults, measure the added work, and review the whole branch.

**Inferred intent:** Prove that the checks can distinguish incorrect numeric results, even where an error depends on input order.

### What I did

I planted eight faults in /internal/engine/operator.go and /internal/engine/sum.go. Only sumReverse saves a copy of each numeric argument. It adds them last to first without changing the reported scan. For sumFinalOverflow I count signed wraps in the term's unused count slot. A wrap in each direction leaves a fitting final sum. sumWrap ignores the count entirely.

In /internal/engine/simulation_test.go I required a named detection to match an accepted symptom and spell an aggregate call in the same violation. I included escaped whitespace and quotes from the printed SQL.

### Why

An error in the reported direction would give away the reversed sum before the checks compared a single bit. Counting a generic mention of an aggregate could give credit for a failure that never identified a call.

### What worked

All eight faults met both thresholds at CI size. The second named detection of sumFinalOverflow took 158 seeds. Its ceiling is 200, like tiesForward. The generator and the other profiles stayed unchanged.

### What didn't work

`go test -count=1 -run '^TestSimulation_plantedBugs$/^(sumPlain|sumReverse|sumWrap|sumFinalOverflow|avgInteger|avgCountsNull|sumEmptyZero|maxLastReal)$' -timeout 150m -v ./internal/engine/` first gave `panic: engine: no planted bug is named sumPlain`. After registration it gave `seed 339 finds the bug by another violation`. Reversing the inputs produced `1/1: integer overflow` where the forward sum fit. Seeds 435 and 627 gave `aggregate finalization requires 1/1: integer overflow` for the two faults that hide overflow. With 100 seeds sumFinalOverflow gave `the bug is found by "aggregate finalization requires 1/1: integer overflow" too rarely`.

### What I learned

Returning integer zero for all empty sums could trigger `a value of type integer in a column of type null` for sum(NULL). I restricted the fault to column sums and used the declared type for the zero.

### What was tricky

I ran the new faults at 1,000 seeds with Errorf temporarily in place of Fatalf for unexpected symptoms. A wrong numeric value can appear first in a scalar subquery. Seed 14643 computed 41 instead of 41.8. In 2163 the empty sum made division by zero fail. In 1779 and 12499 reversing a sum raised SQLite's integer overflow before the outer addition or subtraction could fail. I restored Fatalf for validation.

### What warrants review

Read the symptom lists beside the ordered comparison in /internal/engine/selectlist_test.go. I replayed 6259, 22867, 23987, 29683, 851, and 10003 from step 3 with and without their faults. All six reproduced and the controls passed.

### Future work

Check the 1,000-seed results and measure the cost of the new samples and faults.

## Step 5: Measure the larger checks

**Author:** sum-avg-workload, second builder

### Prompt Context

**Verbatim prompt:** “Measure what the new bugs add, and say whether the shards still hold”

**Interpretation:** Measure the extra seeds and sequences separately from the work CI already runs.

**Inferred intent:** Keep the existing shards if the tests fit their timeouts.

### What I did

I compared the added work to the test steps of Actions runs 50209231797 (nightly) and 50259603827 (CI on the branch's merge base). I used temporary TestAggregateCost probes in the engine and driver packages, then removed them. They ran just the added sequences under the race detector. The engine's slow path adds 12 differential and 12 transaction sequences, one default simulation and eight hammer simulations. The driver adds 240 sequences.

### Why

The engine reduces its samples under the race detector and the address sanitizer. The driver runs its full sample. A shard of asan-engine runs the planted bugs in a separate invocation of go test.

### What worked

The 1,000-seed diagnostic runs took 1,761.92 subtest seconds in all on a busy machine. The eight additions at indices 91 to 98 add 237, 511, 403, 202, 171, and 238 seconds to shards 1 through 6, rounded. In the nightly the six test steps took 73:18, 49:44, 42:13, 45:23, 66:13, and 66:55. Even charging each new bug the slowest earlier aggregate time on any runner (351.30 seconds) leaves every shard below 80 minutes against 150. I kept all six.

The added engine samples took 13.45 seconds with `go test -count=1 -race -timeout 20m -v -run '^TestAggregateCost$' ./internal/engine/`. They took 3.89 seconds with -short in place of -race. In /internal/sqlite/crosscheck the driver additions took 68.23 seconds with `go test -count=1 -race -v -run '^TestAggregateCost$' ./drivercheck`. The base driver took 329.648 seconds on Linux, with 370 seconds for the whole job against 600.

### What didn't work

`go test -count=1 -asan -timeout 20m -v -run '^TestAggregateCost$' ./internal/engine/` gave `-asan is not supported on darwin/arm64`. On Linux CI the unsharded engine tests took 292.466 seconds and the two planted bug runs 459.965 and 301.428 seconds, each against 900. The short probe measures the same sample size locally without instrumentation.

### What I learned

The slowest nightly shard takes just one new fault. The two shards taking two faults each had the shortest running times.

### What was tricky

Local elapsed times include contention and come from different hardware. Adding them to runner times is an estimate. The workflow's test timeout applies to each invocation separately.

### What warrants review

Check the indices in /internal/engine/simulation_test.go against the modulo rule in /internal/testshard and the two test invocations in /Makefile.

### Future work

Check the CI run of the branch for the actual Linux timings.

## Step 6: Check the whole branch and close replay gaps

**Author:** sum-avg-workload, second builder

### Prompt Context

**Verbatim prompt:** “Fix what matters, with a test that fails before the fix.”

**Interpretation:** Give all reviewers the same branch diff and the six replay pairs. Check whether each reported gap can affect a comparison.

**Inferred intent:** A successful comparison should establish the same answer even for open rows and failed writes.

### What I did

I supplied the diff of the whole branch against main and the six replay pairs. Automatic approval review refused the command to send the diff to Claude Opus and Gemini. Both CLIs passed preflight, but neither review started. Three OpenAI reviewers, including the two substitutes, read the diff. All three confirmed the six replay symptoms.

I checked the scalar values of an aggregate write even if the caller did not finish reading its rows. I rejected rows before a scalar aggregate failure. In /internal/sqlite/crosscheck/drivercheck I used the ordered comparison for the presence of a row when reopening a query. An open write now binds the same checked scalars as an ordinary write. For an overflowing write the driver check sets SQLite's change count to zero with a delete that matches no rows.

### Why

An unchecked engine value substituted into a replay could make SQLite change the same wrong rows. Asking SQLite for the first row again in its own order could make a valid sum fail. A later Exec of a select can expose an incorrect change count on a pinned connection.

### What worked

The focused regressions passed 50 runs under the race detector. The three open-row tests use a covering index that puts 1 before -1 after MaxInt64. The primary key order puts -1 first, so the sum fits.

The complete package run passed with the three bucket-dependent packages run under -short. After the fixes the SQLite crosscheck, the 400-sequence differential run (1,502.717 seconds), the 100-seed clean simulation (940.822 seconds), and 1,000 seeds per aggregate bug all passed. All controls passed. Checking unread writes caught 12 more cases across six faults. The final eight new subtests took 1,689.36 seconds in total, with at most 437.19 extra seconds on any one shard. The six shards still fit.

### What didn't work

- `go test -count=1 -run '^TestRun_listed$' ./internal/engine/` gave `Not true`. The simulation accepted a sum of 2 over one row of 1 after RETURNING closed unread.
- `go test -count=1 -run '^TestPair_selectList$/should_check_the_first_aggregate_failure' ./internal/engine/` gave `Not true` for `select k from t where k = (select sum(i) from t)`. It accepted an answer with a row before the subquery failed.
- In /internal/sqlite/crosscheck, `go test -count=1 -run '^TestPair_selectList$/should_keep_the_aggregate_order' ./drivercheck` gave `Expected nil error, but got "integer overflow"` for both reads and `query failed with 1/1: integer overflow` for the delete. `go test -count=1 -run '^TestPair_selectList$/should_compare_changes' ./drivercheck` gave `SQLite counts 1 changes and the last insert id 0` after the failed delete.
- `go test -count=1 -run '^TestAggregateName$' ./internal/engine/` gave `Not true` for `select\nsum(i)`. A printed newline can precede the function name, too.
- `make lint` gave `internal/engine/sum.go:90:6: QF1001: could apply De Morgan's law (staticcheck)`. I named the condition for a plain sum and lint passed.
- The 1,000-seed run of avgInteger stopped at `seed 26867 finds the bug by another violation`. I had missed the division error among the diagnostic results. `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 26867 -workload hammer -bug avgInteger` gave `s4ql: division by zero in / (at offset 22)` for 1.0 divided by the truncated average. The clean replay passed.

### What I learned

Two independent comparisons can still share a wrong input. Each checked scalar has to come from a completed ordered walk before it can stand in for the subquery in a write.

### What was tricky

The driver used a missing SQLite cursor as a marker for RETURNING. A select judged in a specified order now has no second SQLite cursor either. The saved RETURNING rows distinguish the write.

### What warrants review

The eight new faults took 392.34 seconds locally under the race detector with other tests running. Adding that time and the 13.45-second sample increase to CI's previous 767.746 seconds gives about 19 minutes 34 seconds against 20 minutes. The estimate mixes machines and loads and leaves little margin. The sanitizer splits the extra faults across two invocations. Their local race times were 305 and 88 seconds respectively.

### Future work

The lead still needs the two external reviews and the actual Linux timings.

## Step 7: Split the engine race tests

**Author:** sum-avg-workload, third builder

### Prompt Context

**Verbatim prompt:** “Shard `test-engine` in `.github/workflows/ci.yml` as `asan-engine` is sharded: the planted bugs given out by their index, the number of shards from the size of the matrix so that none can go missing, and the first shard with every other test of the package.”

**Interpretation:** Measure the work on both branches under the race detector. Choose the smallest matrix that puts the longest job near or below ten minutes.

**Inferred intent:** Retain the workload and the diagnostic timeout of each test run.

### What I did

I read the log with `gh run view --job 155076416470 --log`. I ran `go test -count=1 -race -shuffle on -timeout 40m -v ./internal/engine` on a local archive of main at 926cffb1 and on da6797bd. I summed the subtest times by their index modulo each candidate shard count and added the rest of the package to shard one.

In /.github/workflows/ci.yml the matrix gives `make test-engine-race` its index and size. In /Makefile only the planted bugs get the shard through `S4QL_TEST_SHARD`. The first job runs everything else with the variable cleared. Only that job saves the build cache.

### Why

Some fuzz tests also use /internal/testshard. Passing the shard to the entire first job would lose seeds. Each invocation has 20 minutes to print its own stack on timeout. The job allows 50 minutes for both invocations and setup.

### What worked

Main took 538.961 seconds locally, including 308.36 for 91 bugs. The branch took 669.679 seconds, including 438.12 for 99 bugs. Three groups of 33 took 128.51, 178.53, and 131.13 seconds by the rounded subtest times. The other tests took 231.559 seconds. Multiplying by 770 / 538.961 gives about 514, 255, and 187 seconds per job. Two shards would put the first at 690 seconds.

All three runs of `make test-engine-race` passed. With `RACESHARD=1/3`, the two invocations took 132.228 and 219.164 seconds. The other two shards took 181.588 and 138.096 seconds.

### What didn't work

CI's `go test -race -shuffle on -timeout 20m "$ENGINE"` stopped at 1,200.058 seconds with `panic: test timed out after 20m0s`. A local shell wrapper to collect the three timings gave `zsh:wait:8: job not found: $!`. I checked that no shard process remained and ran each command directly.

The negative checks failed as intended. `make test-engine-race RACESHARD=100/100` gave `S4QL_TEST_SHARD is 100/100, and the shard held no subtest: there are more shards than subtests`. With `RACESHARD=3/2` the test refused the index. With `ENGINE=./internal/testshard RACESHARD=2/2` the target failed with `test-engine-race: no test matches ^TestSimulation_plantedBugs$`.

### What I learned

The ratio from main predicts just 957 seconds for the whole branch, below the observed timeout. The 514 seconds are an estimate. They include two invocations, the longer of which accounts for about 331 seconds.

### What was tricky

Go succeeds when no test matches a filter. The recipe checks both the exit status and the report of an empty run.

### What warrants review

Check the filters against `TestSimulation_plantedBugs` in /internal/engine/simulation_test.go and the fuzz seeds in /internal/engine/differential_test.go. The matrix has three consecutive indices beginning at one. Ruby parsed the workflow and checked the matrix and command. `actionlint` was unavailable.

### Future work

Compare the estimates with the Linux jobs on the next run of #347.

## Step 8: Count only evaluation errors in aggregate subqueries

**Author:** sum-avg-workload, third builder

### Prompt Context

**Verbatim prompt:** “That is an error of SQLite, not an evaluation error; `listedSelect` in the same file checks `EvaluationOf(r.err)` before it counts the kind. Do the same there, see whether the engine's checks have the same slip, recount the `.kinds` and `.tsv` that move, and say which moved.”

**Interpretation:** Test both kinds of overflow and check the coverage totals.

**Inferred intent:** Every count should represent a case the comparison actually exercised.

### What I did

In /internal/sqlite/crosscheck/drivercheck/selectlist_test.go I checked `stmttest.EvaluationOf` before recording the evaluation kinds. The regression sums two copies of the largest integer, then adds a positive key to the same integer in the argument. Both subqueries fail.

### Why

Adding the second copy during the sum gives SQLite's `1/1: integer overflow`. Adding the key while computing the argument gives an evaluation error from s4ql. The engine already checks for a non-nil evaluation error in /internal/engine/aggregate_test.go, /internal/engine/selectlist_test.go, and /internal/engine/simulation_test.go.

### What worked

In /internal/sqlite/crosscheck the regression passed 50 runs under the race detector. `S4QL_RECOUNT=1 go test -count=1 -run '^TestGenerated$' ./drivercheck` lowered the aggregates row for `count(*): evaluation error` from 154 to 153 in /internal/sqlite/crosscheck/drivercheck/testdata/reached/TestGenerated.tsv. Its minimum stayed at 51 and the hand-set total in TestGenerated.kinds stayed at 5. The full driver check passed.

### What didn't work

In /internal/sqlite/crosscheck, `go test -count=1 -run '^TestPair_selectList$/should_count_an_evaluation_error' ./drivercheck` initially gave `listen tcp6 [::1]:0: bind: operation not permitted`. With loopback enabled the regression gave `Expected "0", but got "1" (type int)` before the fix. In the sandbox Go could not write its cache and `make lint` gave `context loading failed: no go files to analyze`. With cache access, `go build ./...`, `go vet ./...`, and `make lint` all passed.

### What I learned

The same operand types and overflow can exercise different error contracts. The returned message distinguishes them.

### What was tricky

The recount also shifted two failures of the selectlist profile from the first row to a later row. Those counts can vary with scan direction. I kept the original two rows.

### What warrants review

The regression requires the failed subquery to have been counted before it checks that the evaluation count is zero. It also checks the positive case.

### Future work

No further change to the counts is needed for this correction.
