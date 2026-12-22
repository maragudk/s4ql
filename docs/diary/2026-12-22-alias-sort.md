# Sorting by an expression alias through the read spool

## Step 1. Bound the rows held for a non-aggregate sort

**Author:** alias-sort

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alias-sort/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Give expression sorts the same budget, counters, and eviction under a limit as aggregate sorts. Check order, errors, subqueries, writes, and transaction visibility against SQLite.

**Inferred intent:** Keep the Go heap bounded even on a large result. Compare 300,000 rows before and after the change, search at least 2,000 statements, and demonstrate that five planted faults fail tests.

### What I did

I removed `sortRows` from /internal/engine/results.go. In /internal/engine/spool.go, `spooledRows` computes keys after filtering, saves the expression values beside the input columns, and drains the shared read spool into `resultRows`. A positive limit uses `Candidate` before insertion. The existing limit operator still avoids opening the spool for zero. The test engine with tables in memory opens a core lazily for read spools.

### Why

The sort needs every key before it can return a row. The projection still needs to evaluate expressions outside the order only when it gives that row. Saving the computed keys lets the projection reuse even a random value.

### What worked

The temporary test `go test -count=1 -v -overlay=.scratch-alias-sort/search.json -run '^TestSearchAlias$' ./internal/engine/` compared 2,640 distinct queries on four paths in both directions. All 21,120 comparisons agreed with SQLite, including 1,600 length errors. For an order that could tie I appended the primary key in the drawn direction on the SQLite side. The run compared ordered values including the sign of real zero, column names and types, errors, and the absence of rows before errors.

Each temporary overlay failed `go test -count=1 -overlay=.scratch-alias-sort/NAME.json -run '^TestEngine_aliasSpool(Errors)?$' ./internal/engine/`. Reversing arrival on ties gave key 4 instead of 1. Ignoring DESC gave 1 instead of 4. Limiting the input gave 1 instead of 2 and missed a length error. Moving NULL last gave 5 instead of 2. Draining a partial spool before the error gave two rows. The first four failed TestEngine_aliasSpool. The last and the early limit failed TestEngine_aliasSpoolErrors.

### What didn't work

`go test -count=1 -run '^TestEngine_aliasSpool' ./internal/engine/` first gave `Expected "", but got "not supported"` for a composite primary key. I used the supported single-column key. A comparison nested in arithmetic was also refused, so I put the integer that overflows in the fixture. The assertion on a missing evaluation error and the use of the RETURNING direction for a SELECT each gave `panic: runtime error: invalid memory address or nil pointer dereference`. The assertions now check for an error and read the scan direction. With the fixtures fixed, the test showed the missing telemetry before implementation, `Expected "2", but got ""`.

`go test -count=1 -v -overlay=.scratch-alias-sort/measure.json -run '^TestMeasureAlias$' ./internal/engine/` initially gave `too many arguments in call to integers`. I passed the fixture's values as a slice.

### What I learned

The old comparator rejected a pair of different non-NULL kinds. Each bound expression has one type plus NULL, so such a pair cannot arise within a term today. TestReadSpool in /internal/core/readspool_test.go checks the broader SQLite ordering of mixed storage classes. The row payload preserves negative zero even when the key treats it as equal to positive zero.

### What was tricky

Arrival breaks ties correctly on a primary scan. A secondary index can visit tied rows in a different order. Adding the primary key to the spool there keeps the scan's order for expression errors and random draws. With LIMIT the explicit order already includes the primary key.

The spool has 999 pairs of presence flags and values. The SQL limit is 2,000 terms. Beyond 999 terms including the tie-breaker, the sort packs one blob in byte order. The encoding relies on one bound type per term. TestEngine_aliasSpoolWide makes SQLite compare beyond 999 equal expressions.

### What warrants review

The Codex reviewer found that an oversized packed blob could fail during candidate binding before the normal record check and stop the instance. I checked the path through `ReadSpool.Candidate` and `DB.spoolError`. The encoder now checks the length including escapes before allocating or binding. `go test -count=1 -run '^Test(WideRowKey|Engine_aliasSpoolWide)$' ./internal/engine/` failed first with `assignment mismatch: 2 variables but wideRowKey returns 1 value` and passed after the change. The reviewer also spotted that both access paths reached the same bad row first. The secondary index now reaches the other error first in each direction. I corrected the comments and package guides.

### Measurements

I sorted 300,000 rows of `t(k int primary key,v int)` in a write transaction. The keys started at zero and `v` was `(k*7919)%300000`. The query was `select k, v + 1 as n from t order by n, k`, also with `limit 10`. I checked every returned `n` while draining the query. A temporary Go test overlay selected the original implementation at 358a1037 or the new one. Each run forced a forward scan, collected garbage, then sampled Go HeapAlloc every 5 ms. The table shows medians of three runs of each query, including the first. SQLite's C heap is outside these samples.

| Query | Sort | Time | Peak Go heap, bytes | Retained spool bytes |
| --- | --- | ---: | ---: | ---: |
| All rows | In Go | 1.163 s | 100,806,768 | 0 |
| All rows | Read spool | 3.470 s | 4,271,024 | 13,175,234 |
| Limit 10 | In Go | 0.890 s | 96,454,328 | 0 |
| Limit 10 | Read spool | 1.000 s | 4,238,944 | 398 |

The machine was shared. The full spool sort took 2.337 to 3.471 s. Encoding and decoding the rows raised cumulative Go allocations for the full result from about 130 MB to 254 MB, even as the peak live allocation fell.

The generated check already counts `listed: a select sorted by an alias of an expression`. I instrumented the operator in a temporary overlay. The first 20 SelectList sequences opened 44 alias spools, 22 under LIMIT, and inserted 52 rows. The comparison counted 32 completed sorts. A sort can open before an error.

### Validation

Build, vet, lint, browser compilation, the engine, core, and SQL suites, the separate driver crosscheck, and 50 race-enabled repetitions of the new tests passed. The differential run with `-sequences 400` passed in 43m07s. These long package and differential runs began before the review fixes. After the fixes I repeated all 21,120 comparisons and used a temporary overlay to extend the wide-key test to 2,000 ORDER BY terms. Both passed.

With `S4QL_ENGINE_SIM_SEEDS=1000`, the hammer simulation detected unsortedAlias on 162 seeds, descAscends on 116, tiesForward on 37, and keyFailsLate on 93. The delayed error now follows the partial spool. The bug gives no rows when the first row fails, which explains the lower count.

### Future work

Keep the wide-key encoding in step with the evaluator if a single term can ever produce more than one non-NULL type. The lead runs the other review families and CI runs Chromium.
