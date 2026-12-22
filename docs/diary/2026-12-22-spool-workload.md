# Diary: eviction and the statement budget in the generated workload

## Step 1. Exercise both directions of eviction and shared space

**Author** spool-workload

### Prompt Context

**Verbatim prompt** from the brief

> Make eviction frequent in the grouped workload: ranked queries with a `limit` well below the number of groups, over enough groups that the best-N retention evicts many times and in both directions of the sort.
>
> A budget the simulation can reach: let the simulation's environments open the engine with a small `SpoolLimit` on a share of seeds (drawn from the seed), with a model in the oracle of when a statement must fail with `ErrSpoolLimit` and when it must not.

**Interpretation** Check displacement from the actual groups in SQLite and test the shared limit with data whose size puts the expected outcome well away from the boundary.

**Inferred intent** Keep the planted faults detectable within the ordinary CI sample and confirm that all aggregate faults still fail for their own reasons.

### What I did

In /internal/sql/stmt/stmttest/spool.go I used the 10 to 14 primary keys already in the grouped opening. Ranking their singleton groups against the direction of their grouping key makes every later arrival displace an earlier one under LIMIT 2 or 3. SQLite's dense rank on that key shows when a winner arrived after the first N. The query draws its key, score, alias use, and limit.

In /internal/engine/simulation_test.go the aggregate seed draws the budget independently of the scheduler. Four draws in sixteen use small rows, one uses wide rows to spill a sort, and the rest keep the default. After the store calms a fresh engine on the same core probes the limit inside a write transaction. It keeps the core faults and isolates the probes from faults of aggregate evaluation. The transaction rolls back after a further write and a read of every key. /internal/core/bugs.go and /internal/core/readspool.go plant the three faults.

### Why

One set of text values fits with a quarter to spare for headers, sequence numbers, and narrow keys. Two copies cannot fit. A computed grouping key puts one copy in the input for max(g) and a second in the rank key. LIMIT 1 keeps only the current winner. For the sorter, grouping on g keeps the cache sort alive while the rank spool grows. Adding an index removes the sort. SQLite must answer every query. A required refusal must match core.ErrSpoolLimit before any row.

### What worked

With S4QL_RECOUNT=1 the differential, transaction, simulation, and driver checks observed 176, 218, 85, and 204 displacements. Their new floors are 58, 72, 28, and 68. The simulation also saw 77 pairs of read spools and 16 sorts sharing space with a spool. All 93 transactions accepted the next insert. The 15,334 data rows outside the aggregate profile and the affected simulation subtotals matched the base byte for byte.

All 67 aggregate faults passed at 1,000 seeds each. I selected every third name in table order into three processes, sharing clean runs within each. The commands were `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run "^TestSimulation_plantedBugs$/^($bugs)$" -timeout 150m -v ./internal/engine/`. They took 7,466, 6,989, and 7,024 seconds under shared load. No accepted symptom needed widening.

The first two detections of spoolEvictBest took 10 seeds in place of 151. It reached 163 of 1,000, up from 26. The new faults spoolSeparate, spoolKeepCharge, and spoolSeparateSorter reached 276, 276, and 65, all by their own symptoms. In a separate race run they took 7, 7, and 30 seeds and 2.95, 3.08, and 12.29 seconds. They add one bug each to CI shards 2, 3, and 1 and nightly shards 9, 10, and 1 respectively. At 1,000 seeds the new subtests took 386, 396, and 436 seconds in the three processes. Clean cache sharing and load differ on the actual shards.

### What didn't work

The first `go test -count=1 -run '^TestPair_groups$/should_credit_displacement' ./internal/engine/` gave `Expected "1", but got "0" (type int)`. With one spill draw in 32, `go test -count=1 -run '^TestSimulation_plantedBugs$/^spool(Separate.*|KeepCharge)$' -v ./internal/engine/` gave `the bug is found by "sorter and spool exceeded" too rarely` with just one detection in 100. One draw in 16 found two by seed number 30. The command `go test -count=1 -run '^(TestNewSequence|TestAggregates)$' ./internal/sql/stmt/stmttest` gave `the digest of the profile aggregates is "8cc97cbc75add925", and the test pins "43341745a0da8a0a"`. I updated just that digest.

The first `make test-engine-race RACESHARD=1/3` failed in TestCleanRuns/17555 with `simulation_test.go:5116: Not true`. I ran `go test -count=1 -race -run '^TestSimulation$' -v ./internal/engine/ -replay 17555 -workload hammer` with and without `-bug countOutsideTx`. Both passed. With seed 19 the clean run passed and the planted run reported `1/1: no such table: release` in statement 35. I used 19 for the cache test and reran the shard successfully.

### What I learned

A shifted workload can retire one seed in a direct test even when the fault has hundreds of detections in the full run. Each of the four targeted replays failed with the bug and passed without it. With `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay SEED -workload hammer -bug BUG`, seed 211 reported `rows evicted best candidate` in both directions. Seed 51 reported `two read spools exceeded 20002 bytes but returned SQLite's rows` and `retained winner fits but was refused: statement spool size limit exceeded (20002 bytes)`. Seed 435 reported `sorter and spool exceeded 3473325 bytes but returned SQLite's rows`.

### What was tricky

Inserting two queries shifts the calls that fit in a fixed sequence and which transactions see them. That changed exact counts for refusals and arguments in the aggregate profile. The four recounts kept all existing floors. The new fault names come at the end of the list to preserve every old shard assignment.

### What warrants review

The Codex reviewer found that the sorter controls would accept a primary-key scan because the text keys increased with k. I rotated those keys by half the row count. The two processes that started before the fix still used the original prefixes. I reran the affected sorter fault at 1,000 seeds with rotated keys and got the same 65 detections. The CI and nightly-size simulations passed with the rotation. Build, vet, lint, browser compilation, the three race shards, the SQLite crosscheck, the 400-sequence differential run, and 50 race-enabled repetitions of the displacement check passed.

### Future work

The lead runs the other two review families. Compare the nightly shard costs with the local measurements once CI runs on the branch.
