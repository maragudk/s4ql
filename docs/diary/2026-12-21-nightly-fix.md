# The nightly of 2026-12-21

## Step 1. Replay the three failures and share clean runs

**Author** nightly-fix

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-nightly-fix/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation** Repair the two planted bugs' checks from #360, reuse each detecting seed's clean run, split the nightly into ten shards, and recount the whole aggregates profile.

**Inferred intent** Keep the nightly within its timeout while preserving its ability to distinguish an engine fault from an effect of a planted bug.

### What I did

I built the baseline with `go test -c -o ~/scratch/s4ql/nightly-fix/engine.test ./internal/engine/`. From `/internal/engine` I ran `~/scratch/s4ql/nightly-fix/engine.test -test.run '^TestSimulation$' -test.v -replay "$seed" -workload hammer -bug "$bug"` for each pair below, and repeated it without `-bug "$bug"`.

### Why

The nightly stopped at the first unrecognized violation of each bug. The investigation in `/docs/research/nightly-2026-12-21.md` found a third seed behind the second one.

### What worked

All three clean replays passed. The baseline race shards ran with `make test-engine-race RACESHARD=i/3` for i from 1 through 3.

### What didn't work

Each planted replay failed as expected.

- `countNoEmptyRow`, 7795, statement 212. The missing row hid the division by count zero. The message included `the engine computes null for subquery 1, and by the rules it fails, s4ql: division by zero in / (at offset 367)`.
- `countOutsideTx`, 7027, statement 56. The committed state lacked the table created in transaction 4. The message included `gives 1/1: no such table: batches (""), and grouped query reported no access`.
- `countOutsideTx`, 17555, statement 183. The committed state let the query return a row where the transaction's own rows required an error. The message included `rows ["null,null"] (""), and by the rules of order subquery 2 fails first, s4ql: division by zero in / (at offset 468)`.

### What I learned

The bug table in `/internal/engine/simulation_test.go` has 64 entries for `stmttest.Aggregates`. The investigation estimated 62.

### What was tricky

In `/internal/engine/plan.go`, the planner builds an aggregate node for a select with an aggregate function, GROUP BY, or HAVING. The transaction checker looked only for a function, missing the key-only grouping of 7027.

### What warrants review

Check the transaction label, the exact symptoms, and the isolation of the clean workload from a planted one.

### Future work

Check the slowest shard against the projection after the next nightly.

## Step 2. Check each clean workload and seed once

**Author** nightly-fix

### Prompt Context

**Verbatim prompt** from the brief

> The simulation is deterministic, so keep the clean result per (workload, profile, seed, and whatever else decides the run) for the life of the test process and reuse it.

**Interpretation** Share only the clean verdict among the planted bug subtests in one run.

**Inferred intent** Remove repeated work without weakening the control for a detecting seed.

### What I did

In `/internal/engine/simulation_test.go`, the bug table identifies each fixed workload by pointer. Each subtest plants a bug on its own copy. A clean run copies the workload, clears the bugs, and keeps only the violations, including any scheduler error. A `sync.Map` and a `sync.Once` per key let callers share a result while independent seeds can run in parallel. Each invocation starts empty so `-count` repeats the work. Neither replays nor the repeated traces in `TestSimulation` use the cache.

I matched the transaction label to the planner, retained the required scope for `countOutsideTx`, and added the exact two division failures and the grouped access failure from step 1. In `/.github/workflows/nightly.yml` I changed only the engine simulation matrix and its comment. The denominator comes from the matrix and the report checks the job result.

### Why

`stmttest.ProfileOf` takes the profile from the seed. Different workloads can run that same seed. The workload and seed together identify the simulation within the binary.

### What worked

`go test -count=1 -run '^TestCleanRuns$' ./internal/engine/` passed. The two parallel lookups per seed agreed with the fresh clean result even when the input still had the bug set. `go build ./...`, `go vet ./...`, and `make lint` passed outside the sandbox.

### What didn't work

The first `go test -run '^TestCleanRuns$' ./internal/engine/` failed to compile with `internal/engine/simulation_test.go:4303:12: undefined: cleanRuns` before the cache existed. In the sandbox `make lint` gave ``level=error msg="Running error: context loading failed: no go files to analyze: running `go mod tidy` may solve the problem"`` and `make: *** [lint] Error 5`. The same command succeeded with escalation and no module changes.

### What I learned

The ordinary bug subtests currently run serially. Parallel requests for the same key need a separate test.

### What was tricky

A successful clean run has no violations, so comparing successful runs cannot distinguish a cache hit from an unconditional empty answer.

### What warrants review

The Codex reviewer raised that test gap. I added `TestCleanRuns_distinctFailures` with three distinct scheduler errors, two parallel requests for each, and a count of the actual simulations. Two keys share a seed and two share a workload.

### Future work

Remeasure as more bugs share a workload on the same shard.

## Step 3. Rerun the whole profile and measure one shard

**Author** nightly-fix

### Prompt Context

**Verbatim prompt** from the brief

> Measure what it saves on one shard's worth of bugs.

**Interpretation** Compare the same set of bugs before and after the cache change and check the counts across the full aggregates profile.

**Inferred intent** Confirm that the saved work leaves the detection counts intact.

### What I did

I built the cached binary with `go test -c -o ~/scratch/s4ql/nightly-fix/cached.test ./internal/engine/`. From `/internal/engine` I ran `S4QL_TEST_SHARD=8/10 S4QL_ENGINE_SIM_SEEDS=1000 "$scratch/$binary" -test.run '^TestSimulation_plantedBugs$' -test.count=1 -test.timeout=150m -test.v` for `engine.test` and `cached.test` in the branch's scratch directory. The other 57 aggregate entries ran in three groups of 19 by taking every third remaining name in table order, with `S4QL_ENGINE_SIM_SEEDS=1000 "$scratch/cached.test" -test.run "^TestSimulation_plantedBugs$/^($bugs)$" -test.count=1 -test.timeout=150m -test.v`, where `bugs` joins each group's names with `|`. I kept at most four test processes running.

### Why

Shard 8 was the longest projected shard. Its 14 bugs include seven from the aggregates profile and neither of the two repaired cases, so both versions can finish it.

### What worked

All 14 detection counts, their primary symptom counts, and all seven aggregate or grouping counts agreed. Wall time fell from 3,124.34 to 2,568.00 seconds. The 2,372 aggregate detections needed at most 1,000 clean aggregate runs. The other groups passed in 3,194.38, 3,201.78, and 2,076.75 seconds. The corrected label appeared on statement 56 when I replayed 7027 with `countOutsideTx` in the cached binary.

`go test -count=50 -shuffle on -run '^TestCleanRuns' ./internal/engine/` passed in 99.77 seconds and the same command with `-race` passed in 282.01 seconds. `go test -count=1 -timeout 30m ./internal/engine/` passed in 605.50 seconds. All three `make test-engine-race RACESHARD=i/3` runs passed both before and after the change. Wall times were 291.64, 357.18, and 391.24 seconds before and 280.57, 337.42, and 362.56 seconds after.

### What didn't work

No additional seed failed. The only bug with fewer than 30 detections was `spoolEvictBest`, unchanged at 26.

### What I learned

Three totals grew by more than a third. `groupFoldText` rose from 73 to 129, `groupHavingLate` from 58 to 116, and `groupLimitRejected` from 62 to 134. The primary symptom of `aggNoCopyWinner` also rose from 282 to 403, while the total rose from 614 to 639.

### What was tricky

The machine was shared. Timings include differences in load. The reduced number of simulations follows from the count of distinct possible seed keys even when wall time varies.

### What warrants review

The nightly-size runs used the binary built before the review added an injectable simulation function for the distinct failures test. The planted bug test passes `simulate` unchanged. The full engine run, the repeated cache checks, and the second race run used the final code.

### Future work

Check the next nightly for issue #360 and the observed time of its longest shard.
