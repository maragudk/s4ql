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
