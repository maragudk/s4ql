# Diary: Planted bugs for grouped queries

## Step 1: Keep the generated checks sensitive to grouping errors

**Author:** group-by-bugs

### Prompt Context

**Verbatim prompt:** “Each is a small, realistic slip in production code behind the `bugs` struct, off by default, with no cost when off.”

**Interpretation:** Plant the faults of grouping, HAVING, grouped scans, and scalar subqueries at the layer that makes each decision. Count detections by symptom in CI and at 1,000 seeds, rerunning every detecting seed clean.

**Inferred intent:** A later change to the workload or the comparison with SQLite must fail if it stops detecting one of these faults.

### What I did

I traced the engine's grouped scans, the simulation's comparison of rows and errors, and the core's separate index scan model.

### Why

The core owns the distinct prefix loop. Its tests can plant faults there without giving the engine access to the core's switches.

### What worked

`go test -count=1 -run '^TestPair_groups$' ./internal/engine/` passed with access to Go's build cache.

### What didn't work

The same command in the sandbox gave `open /Users/maragubot/Library/Caches/go-build/22/226da8c0e45b952df2b1b90ceec5377f7f40290f4e9cf35a0040c0ac4e7c171c-d: operation not permitted`.

### What I learned

The differential test plants no aggregate bugs. The simulation tests them on the aggregates profile under hammer.

### What was tricky

A scalar can give the same value or cardinality error in both directions. Its order becomes visible when an aggregate fails before the second passing group in one direction only.

### What warrants review

Check the scope of each accepted symptom, the clean reruns, and the zero values of the fault switches.

### Future work

Measure the shard costs and confirm each detection with the fault switched off.

### Key comparisons and boundaries

Before planting the comparisons, `S4QL_ENGINE_SIM_SEEDS=2 go test -count=1 -timeout 150m -v -run '^TestSimulation_plantedBugs$/^(groupNull)$' ./internal/engine/` gave `the bug is found by "and the rules, in their order," too rarely`. With the switches in place the seven cases passed at CI size in 9.61 seconds. Seed 211 split a group of four NULL keys into four rows. The comparison requires the SQL to name GROUP BY, including when a query returns a key alone. The clean replay runs even before classifying a symptom.

### Direction

The six new scan faults passed at CI size in 7.22 seconds. The check compares a backward draw with the actual access even for a result whose projected columns hide the reversal. The pinned case needed 19 seeds. The cases distinguish a sorted scan, a varying explicit prefix, and a prefix already fixed by equality.

### Prefix scans in the core

The core simulation drew only whole-key reversals. I gave the two new cases a workload of their own and taught the independent sort in `/internal/core/model_test.go` to reverse an interval. An unbounded scan exercises a skipped prefix. A closed range on the first column exercises the bounds that must be cleared before seeking the next column. Numbering from zero, indices 37 and 38 run in browser shards 2 and 3. Neither needs the page-cache pragma.

`S4QL_SIM_SEEDS=1000 go test -count=1 -timeout 150m -v -run '^TestSimulation_plantedBugs$/^should_find_a_grouped_scan' ./internal/core/` passed in 81.651 seconds. The bounded scan failed in 718 seeds, the skipped prefix in 756, and neither control in any of 1,000 seeds.

### HAVING and grouped scalars

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 150m -v -run '^TestSimulation_plantedBugs$/^(groupLimitRejected|groupScalarDraw)$' ./internal/engine/` found the premature limit once and the scalar draw zero times. Both failed the two-seed requirement. On the old workload, the scalar reading committed state showed the wrong value just 7 times out of 1,000. The other detections included an uncommitted table (seed 787) and an uncommitted index (7891). Both were absent from the fresh reader. Seed 339 lost an earlier result when division in HAVING failed in the next group.

I added a positive limit after a rejecting HAVING, scalar sums that meet overflow before their second result only in forward order, and inserts into detail followed by grouped scalars in reads and deletes. The first attempt shuffled one scalar with the existing queries and detected the draw once in 100 seeds. Putting three variants first detected it twice in 25, but displaced coverage. In `S4QL_RECOUNT=1 go test -count=1 -run '^(TestDifferential|TestConn_differential|TestSimulation)$' -timeout 40m ./internal/engine/` the simulation gave `no run reaches "groups: scalar in DELETE ErrSubqueryRows after own writes", which is required, three times`. In `/internal/sqlite/crosscheck`, `S4QL_RECOUNT=1 go test -count=1 -run '^TestGenerated$' -timeout 20m ./drivercheck/` gave the same failure for `reached: groups: scalar in DELETE one group after own writes`. Keeping the existing shuffle and adding the calls at the end reached two own detections in 59, 51, and 25 seeds respectively. `go test -count=1 -run '^(TestNewSequence|TestGroupSequence)$' ./internal/sql/stmt/stmttest/` gave `the digest of the profile aggregates is "39e5a56a8bab9cde", and the test pins "cfb73d707306a0d7"`. I updated just that digest.

### Review and recount

The Codex reviewer found that a division error expected after earlier rows could also earn credit for the LIMIT 0 fault. That fault now requires the LIMIT 0 diagnostic as well. The premature limit requires a statement with both HAVING and LIMIT. For a wrong direction, `/internal/engine/groups_test.go` compares the access against the forward order, the fully reversed key, and the scan that also reverses aggregate inputs. This gives each direction fault a specific diagnostic. The reviewer found no leak or skipped clean replay.

The two differential checks take only 48 and 60 calls, so the new tail runs in the simulation and driver. The engine recount passed in 336.589 seconds and the driver recount in 92.967. I discarded a recount change in the unrelated selectlist profile. No required kind or minimum in a .kinds file changed.

`make lint` gave `internal/engine/results.go:730:62: QF1001: could apply De Morgan's law (staticcheck)`. I simplified the late predicate condition. The first run of the six shards used an invalid awk filter and stopped with `awk: bailing out at source line 1`. I corrected the filter before collecting counts.

The first nightly sample of countOutsideTx gave `seed 7219 finds the bug by another violation`. I ran `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 7219 -workload hammer` with and without `-bug countOutsideTx`. Transaction 10 created falling on h, then statement 68 restricted h to 1e10 and k to at most 3. The committed reader could only bound k, missing the index that allowed the transaction to pin h. I added that specific access mismatch to the write transaction symptoms. The clean replay passed.

### Scalar symptoms and shard placement

I replayed each seed with `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay SEED -workload hammer` with and without `-bug NAME`. All clean runs passed. With `countOutsideTx`, 27411 read a sorted table because transaction 4 had created rising. The clean reader visited 13 rows of rising. The three sum faults let the scalar reach a second group where the sum of MaxInt64, 1, and -1 should fail at the intermediate addition. This gave `s4ql: subquery used as a value gave more than one row (at offset 46)` instead of `1/1: integer overflow` in 2259, 20307, and 25299.

In 1939 the scalar lost its only group (3) when either endpoint disappeared. In 21203 the split NULL group reduced the maximum from 11 to 10. Trimming a blob raised the maximum from 10 to 11 in 9139. The case fold in 18483 left just one group where the second should fail the scalar. In 5491 skipping the first group hid its overflowing sum. Each is a secondary symptom and the two own detections still have to name the grouping.

`go test -count=1 -race -v -timeout 20m -run '^TestSimulation_plantedBugs$/^group' ./internal/engine/` passed. The 21 subtest times under load added 152.23, 165.49, and 144.54 seconds by index. The first would pass 15 minutes by 2.23 seconds against the 750 seconds in the brief. I swapped groupScalarDraw (47.98 seconds) with groupScalarFirst (15.80) in the list. That leaves 120.05, 197.67, and 144.54 seconds on the three shards. No workflow needs to change.

### Keeping a row's values when it changes group

The first version of groupCarry changed both the key and the argument when the scalar took max(d) and grouped by d. In seed 4371 it computed 3 where the maximum was 4. I kept the original input alongside the row supplying its key. The fault then had no effect on that statement. In 9779 the corrected fault moved a singleton into the next group. The scalar gave 4 where a second row should fail it. In 1875 groupScalarOutside saw no groups where the writer saw two. Both now accept this specific missed cardinality error as a secondary symptom.

Three other replays explained secondary symptoms. In 26803 folding the text changed the maximum from 12 to 13. In 7827 groupScalarFirst gave 8 before the next sum could overflow. With sumFinalOverflow, the two-digit statement ID in 19187 moved the error at the second group from offset 46 to 45. Each clean replay passed. These cases leave the first symptom of every bug in place.

### Results and final shard balance

The 21 grouping bugs gave 2,548 detections naming GROUP BY. Every detecting seed passed clean. The premature limit rose from 1 to 62 own detections per 1,000 seeds, the scalar draw from 0 to 46, and the scalar outside its transaction from 7 to 116 (50 to 140 overall). All 22 earlier aggregate bugs also passed at 1,000 seeds. The counts and the first symptom of each are in the [engine results](../../internal/engine/README.md#results).

The full race shard passed under load in 15 minutes 49.29 seconds, including the two Go test runs of 498.386 and 400.175 seconds. The command started before the first swap. I moved groupTrimBlob and groupPinForward off shard 1 as well, exchanging them with groupCarry and groupIgnoreDraw. This assigns 100.94, 205.42 and 155.90 seconds of the probe to the three shards. The same load would give the first shard about 14 minutes 58 seconds. The estimate against the brief's baseline is 14 minutes 11 seconds. For the six nightly shards, adding each new bug's measured local time to the last run on main gives a maximum of 6,072 seconds on the first shard. These are projections. The GitHub jobs have yet to run on this branch.

The engine, core and SQL suites passed in 29 minutes 14 seconds. The SQLite cross-checks passed in 3 minutes 33 seconds. The clean engine ran 400 differential sequences per profile in 45 minutes 38 seconds and the simulation with 100 seeds in 1,024.771 seconds. Build, vet, lint, browser checks, 50 race repetitions of the focused tests and a final CI-size run of all 21 cases passed. No clean difference from SQLite came up. The lead runs the other two reviewers.

## Step 2: Match the fault across statement IDs and combine the reader faults

**Author:** group-by-bugs

### Prompt Context

**Verbatim prompt:** “Lead here. Yes: use your measured counts and your proposed wording in the diary, they are more exact than the brief. Then collect the simulation results, commit, and write the report over the question.”

**Interpretation:** Fix the four diagnostics that depend on the width of the statement ID, let the two reader faults work together, and guard the draw for a reading without an engine. Check the coverage figures against the files.

**Inferred intent:** A seed should get credit for the same failure regardless of the statement number. The faults should leave a clean engine alone.

### What I did

In `/internal/engine/simulation_test.go`, the aggregate checks replace decimal offsets with `(at offset N)` when matching a violation. This keeps both sides of each diagnostic for addition, multiplication, division in HAVING, and a second group reached instead of an overflow. In `/internal/engine/subquery.go`, `aggSubqueryOutsideTx` covers every aggregate scalar even with `groupScalarOutside` planted. The latter alone covers only grouped scalars. A grouped scalar keeps its forward reading when there is no engine for the planted draw.

### Why

`withID` inserts a comment after the first token. The same opening parenthesis can be at offset 45 or 46 depending on the statement number. The two reader switches share a reader, so testing whether the narrower fault was off suppressed the broader fault on ungrouped scalars.

### What worked

`go test -race -count=50 -run '^TestSubqueries$/should_read_both_kinds' ./internal/engine/` passed. The test uses a committed reader with one row and a transaction with two. Build, vet, lint, and the focused grouping and aggregate tests passed.

### What didn't work

`go test -count=1 -run '^TestSubqueries$/should_read_both_kinds' ./internal/engine/` first gave `Expected "1", but got "0" (type int64)` for the committed reader. After the reader fix the grouped case reached `(*Engine).reading` and gave `panic: runtime error: invalid memory address or nil pointer dereference`. The same command passed after the nil guard.

### What I learned

No minimum in a `.kinds` file changed. Among rows present in both versions of `/internal/engine/testdata/reached/TestSimulation.tsv`, 97 floors fell and 61 rose in `default/aggregates`. In `hammer/aggregates`, 91 fell and 105 rose. A drop of one was the most common, accounting for 56 and 34 rows respectively. The default cell lost three rows, including `aggregates: max(x) with NULL left out`. Hammer still reached that kind 24 times against a required total of 3.

### What was tricky

In `/internal/sqlite/crosscheck/drivercheck/testdata/reached/TestGenerated.tsv`, 16 observed counts fell. Fifteen were grouping rows and one was a division-by-zero check. Fourteen grouping floors fell. For example, `sort backward` fell from 33 to 27, `partial ORDER BY sort backward` from 32 to 26, and `ascending index backward` from 27 to 23. The `composite index backward` count fell from 65 to 63 with its floor unchanged at 21. The division-by-zero count fell from 23 to 22 with its floor unchanged at 7.

### What warrants review

Compare the second and third columns of each TSV separately, joining on run and kind. The second counts what the run reached and the third gives its floor. The `.kinds` files set the requirements across runs.

### Results at 1,000 seeds

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 150m -v -run '^TestSimulation_plantedBugs$/^(aggSubqueryOutsideTx|aggSubqueryOwnChanges|sumReverse|sumWrap|sumFinalOverflow|groupScalarDraw|groupScalarOutside)$' ./internal/engine/` passed in 760.678 seconds. All seven totals and all seven counts by the bug's own violation matched `/internal/engine/README.md` at `a7025d3e`. All 1,886 detecting runs passed on replay with the fault switched off.

### Future work

No follow-up emerged from the replays. The next recount should compare the per-run floors as well as the minima across runs.
