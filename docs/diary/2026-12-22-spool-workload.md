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

Inserting two queries shifts the calls that fit in a fixed sequence and which transactions see them. That changed exact counts for refusals and arguments in the aggregate profile. The four recounts kept all existing floors in the `.kinds` files, which are written by hand. They did lower the least number of many rows in the `.tsv` files, which is a third of the row's count: 456 rows of `TestSimulation`, 17 of `TestDifferential`, 26 of `TestConn_differential`, and 72 of `TestGenerated` fell, each to a third of its new count. The new fault names come at the end of the list to preserve every old shard assignment.

### What warrants review

The Codex reviewer found that the sorter controls would accept a primary-key scan because the text keys increased with k. I rotated those keys by half the row count. The two processes that started before the fix still used the original prefixes. I reran the affected sorter fault at 1,000 seeds with rotated keys and got the same 65 detections. The CI and nightly-size simulations passed with the rotation. Build, vet, lint, browser compilation, the three race shards, the SQLite crosscheck, the 400-sequence differential run, and 50 race-enabled repetitions of the displacement check passed.

### Future work

The lead runs the other two review families. Compare the nightly shard costs with the local measurements once CI runs on the branch.

## Step 2. Merge `main` and probe the spools that start in Go

**Author** spool-workload

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-workload-fix/brief.md and carry it out.

The brief's title is "bring the spool's workload up to `main`, close two gaps, and probe the new spools", and it asks for "no change to what the engine does, beyond hooks for planted bugs that are inert when off".

**Interpretation** Since step 1, `main` keeps the rows of a sort by an alias in Go up to 1 MiB (#363) and those of a RETURNING up to 64 KiB (#364). The three planted bugs must act on those paths, the simulation must probe their limits, and two faults that a study planted by hand and nothing found must become permanent bugs.

**Inferred intent** Trust that the limit of a statement holds wherever its rows are, and that a check which passes has compared something.

### What I did

I merged `main` at 81de9fb3 and, when the comparisons between values (#369) had landed, once more at 29b2d25a, where the digest of `aggregates` had to be computed again. The first merge's conflicts were in /internal/core/readspool.go: `spoolSeparate` moved to `newReadSpool`, which every kind of spool passes, `spoolSeparateSorter` to `enterBudget`, and `spoolKeepCharge` to the new `release`, which evictions in Go and in the database share.

Four planted bugs are new, all in /internal/core/bugs.go. `spoolDoubleRelease` frees an evicted row twice, `spoolFirstTerm` compares candidates by the first sort term alone, and `sortUncharged` and `returningUncharged` charge nothing for rows while they are in Go. In /internal/engine/simulation_test.go a last row with more text than the limit must be refused after every narrow winner was evicted. `checkSmallSpools` probes a sort by `g || g as n` and an update with RETURNING with every row in Go, with a move to a database halfway, and with every row in a database.

In /internal/sql/stmt/stmttest/spool.go two ranked queries in three put `count(*)` or `count(g)` before their score. `GroupResult.displacements` replays the top N and counts a group that displaced another after a tie on the first term. All four checks require it.

### Why

The result of a refused probe has two copies of the text against a limit of one and a quarter, so no way of holding it fits. A sort of `g || g` holds at most five copies for each row, so two rows fit in any spool. The probes assert nothing between these.

### What worked

All 71 bugs of the `aggregates` profile, `keyFailsLate`, `listBeforeLimit`, and three bugs of `returning` (`dropLast`, `rowsOfFailed`, and `oldValues`) are found at 1,000 seeds. I ran them on the first merge and again on the second, with the same counts, in three processes of 25 or 26 bugs with `S4QL_ENGINE_SIM_SEEDS=1000 engine.test -test.run '^TestSimulation_plantedBugs$/^(…)$' -test.timeout 300m`, which took 5,220, 5,049, and 5,398 seconds the second time under shared load. `spoolDoubleRelease`, `sortUncharged`, and `returningUncharged` are each found by 276 seeds and `spoolFirstTerm` by 115, all by their own symptoms. `spoolEvictBest` went from 163 to 395 and `spoolReverseTies` from 158 to 334, since the new probes show them too. `groupRankSecond` went from 84 to 127 with the third sort term. The other counts moved by at most 26. No symptom of a grouping or aggregate bug needed widening.

The four checks find `later term displaces a group` 40, 98, 126, and 114 times (simulation, differential, transactions, and driver). The simulation runs each small probe on 77 seeds. Against `main`, only cells of `aggregates`, and the subtotals that hold them, moved in the four `.tsv` files, and only that profile's digest.

I planted faults in the oracle and in the engine and removed them again. An engine that refuses nothing, one that refuses everything, an oracle whose SQLite fails, an oracle that keeps the changes of a refused update, and an engine that keeps them are each reported.

To see whether the falls in the `.tsv` files are losses, I counted what 1,000 seeds of `aggregates` reach in the default and in the hammer environment, on `main` and here. The kind that fell most at the sample's size, `ranked expression scalar in UPDATE` in default (8 to 3), went from 59 to 53. The median ratio of the kinds with 60 or more is 1.0 and the lowest 0.84.

### What didn't work

That count found a fault of the probes. `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 3206963 -workload default` gave `alias sort in a database got [] before [], error no valid lease: lease_expired_monotonic`. A request sent before the store calmed kept the renewal waiting for five seconds, and the lease ended while the longer probe ran. The planted bugs at 1,000 seeds then all stopped at `seed 14035 finds something without the bug`, for the same reason, and I had to start them again. `checkSpoolBudget` now reports that it did not finish, and the caller probes again a second later on whichever instance writes. A run that never finishes fails after ten minutes.

The first `spoolFirstTerm` only took the later terms' direction away, which changed nothing. It now gives 0 for them. The first savepoint in the oracle failed because one `Exec` took two statements.

A sequence that no check runs fails in the test itself, also on `main`: `-replay 3214003 -workload default` gives `simulation_test.go:3376: Not true` at a select with `where (select max(…) …) <> "oid"`.

### What I learned

Groups reach the result spool in the order of their grouping key, whatever its direction, because the cache or the input spool sorts them so. The key can therefore never decide a displacement among groups that tie before it, and the brief's "ranked by `count(*)`, where the key decides" cannot evict. A score after the tied term can.

`TestGenerated` counts the directions that s4ql draws from its host, so a recount of the same code moves those rows. Two rows of `selectlist` in `TestDifferential` and in `TestGenerated`, the failures at the first and at a later row, also move by one or two between recounts of the same code. I took them for stale at first. Three recounts gave 45, 44, and 44, so I left `main`'s numbers.

### What was tricky

A backward update gives its RETURNING rows backward, which the oracle has to follow. SQLite runs a statement that s4ql refuses, so it needs a savepoint around it, or the next probe compares different tables. `memories` moves half the limit into Go: the sort's first rows fit there and never the whole refused result.

### What warrants review

The Claude reviewer (Fable) and the OpenAI one (codex) both found that the two sorts with `limit 2` did not always evict, since each draws its own direction, and that the uncharged bugs also exempted the row that moves the spool to a database. The scans now have a fixed direction, and the move charges its rows. Codex also found that the wide winner never reaches the move with half the limit in Go, so that probe is gone, and that two accepted symptoms matched any failure of a probe. They now need the reversed rows, or the rows that competing with the best winner gives. Gemini (agy) ran three hours later, when its quota was back, on the merged result. It found that the diagnosis of `spoolFirstTerm` could not rank by an alias of a grouping column, and that the engine's README had the size of the wide row wrong. Both are fixed, the first with a failing case in `TestGroupDiagnostics`.

Look at the five copies in `checkSmallSpools`: a spool that comes to hold more per row has to change that number.

### Future work

The replay of seed 3214003 needs a fix in the test's reading of the access. The probes run only on a seed whose last write is the drop of a missing table: a transaction that an idler kept open ends the run without them. No cell of `aggregates` has an idler today.
