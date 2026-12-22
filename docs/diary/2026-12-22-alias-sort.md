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

## Step 2. Keep small sorts in Go

**Author:** alias-fix

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alias-fix/brief.md and carry it out.

**Interpretation:** Step 1 doubled the time of a small sort, because every sort opens a temporary database. Hold the rows in Go until they pass a number of bytes, then hand them to the spool, and keep every answer, refusal, and count the same on both sides. Fix three points of a review: the packed key's cap, the missing test of its order, and the planted bug `listBeforeLimit`, which no longer acted on alias sorts under a limit.

**Inferred intent:** Bound the memory of a large sort without making the common small one pay for it.

### What I did

`core.DB.NewBufferedReadSpool` in /internal/core/spoolbuffer.go gives the same `ReadSpool` as before, whose rows stay in Go up to a limit. The first row that passes the limit opens the database and moves the rows there in arrival order, with the keys that the engine computed. Under LIMIT N the buffer is a heap with the worst of the best N rows at its root, so `Candidate` works as it does in SQL. The engine passes `compareKey` and 1 MiB. The sorts that group rows still call `NewReadSpool`, and can adopt the buffer by calling the other constructor.

`spooledRows.put` fails with an internal error if a term gives values of two types, on every path. `wideRowKey` builds at most `ReadSpool.KeyLimit` bytes. `listBeforeLimit` stops the sort from cutting rows itself. Each test instance and each engine of the simulation draws a limit of 1 MiB, 0, or 150 bytes, because the tables of the generated tests are too small to pass 1 MiB and would have left the database path untested.

### Why

The buffer sits inside `ReadSpool`, so the budget, the counts, and the size check are one piece of code. A buffer in the engine would have needed its own copy of each.

### What worked

`TestBufferedReadSpool` gives the same rows to three spools with different limits and compares each decision, count, refusal, and row. `TestEngine_sortBuffer` does the same with statements, at the size of each sort, one byte under it, and one over.

A temporary test drew 3,600 alias sorts (3,595 distinct) with the limit drawn per statement among 0, 200 to 599 bytes, and unlimited. 3,259 agreed with SQLite in rows, order, names, and types, and 118 in the error. 103 failed in evaluation, where s4ql refuses what SQLite gives NULL or a real for. In five, a key was too long for a row that SQLite, sorted by a prefix, never reached under its LIMIT. 115 are the difference of the sorter record, below.

Ten planted faults each failed a test, listed in the report of the step. The five that the brief asked for: ties in reverse arrival, NULL last ascending, and an uncounted budget failed `TestBufferedReadSpool` and `TestEngine_sortBuffer`; keys computed again at the move failed `TestEngine_sortBufferRandom`; a dropped last row failed `TestBufferedReadSpool`.

### What didn't work

The first property test of the packed key counted how many zero signs and prefixes Hegel had drawn. The counts differed between runs of the same code, `Not true: 1 13 494` and then `55 5 457`, in spite of `WithDerandomize`. I replaced the counts with a test of every pair of edge values.

`go test` on the new engine test gave `the engine gives statement spool size limit exceeded (120 bytes)`: the helper `errAnswer` has no answer for a budget error, so the test drains its rows itself.

The first search failed with `Expected "18/18: string or blob too big", but got ""`. `main` gives the same. SQLite's sorter keeps the keys and the results of a row in one record, and refuses a record over the length limit. s4ql gives the rows. I left it, and noted it in /docs/todo/select-list.md.

### What I learned

The start of a packed key is enough to reject a row, if it is as long as the longest key in the spool: no key is a prefix of another. So a long key can lose under a LIMIT without being built, and one that wins is refused by `Put`, since its row cannot fit.

### What was tricky

My first cap refused every long key at once, also for a row that the LIMIT would have dropped, which the commit before did not do. Two reviewers found it. A test that asks for a whole key where one fits needed two keys that differ only at their ends.

### What warrants review

Two reviewers also found that the type check held the first value of each term, which can be a blob of any size, outside the budget. It holds the type alone now. All three pointed at the counts after a failed move, which now stay those of the rows that `Put` accepted. `ReadSpool.Put` in /internal/core/readspool.go is where both paths meet.

### Measurements

The table and query are those of step 1. Each figure is the median of 15 runs, five in each of three processes, with the versions taking turns on a shared machine under a load of 15 to 30. `main` sorts in Go without a bound, and step 1 is commit b1291eeb. Times are in milliseconds.

| Rows | `main` | Step 1 | 1 MiB in Go | 256 KiB in Go |
| --- | ---: | ---: | ---: | ---: |
| 1 | 0.058 | 0.130 | 0.062 | 0.061 |
| 1, limit 10 | 0.058 | 0.140 | 0.068 | 0.067 |
| 10 | 0.068 | 0.181 | 0.078 | 0.075 |
| 10, limit 10 | 0.071 | 0.174 | 0.080 | 0.075 |
| 100 | 0.194 | 0.565 | 0.256 | 0.244 |
| 100, limit 10 | 0.140 | 0.440 | 0.166 | 0.144 |
| 1,000 | 1.45 | 4.22 | 1.88 | 1.78 |
| 1,000, limit 10 | 0.89 | 2.77 | 0.87 | 0.78 |
| 10,000 | 13.7 | 39.9 | 18.6 | 40.0 |
| 10,000, limit 10 | 9.4 | 22.5 | 8.1 | 7.4 |
| 300,000 | 753 | 2,618 | 2,598 | 2,625 |
| 300,000, limit 10 | 623 | 733 | 192 | 184 |

Go's heap at 300,000 rows peaked 106 MB above its start on `main`, 14.5 MB in step 1, 28.5 MB with 1 MiB, and 14.6 MB with 256 KiB (median of three). With limit 10 it was 101, 14.3, 15.2, and 14.5 MB. The peak includes garbage not yet collected.

A row of this table counts 44 bytes, so 1 MiB holds about 24,000 of them and 256 KiB about 6,000. I took 1 MiB: it halves the time of a sort between the two, for about 14 MB more of heap while a sort that large runs.

My first final run compared the wrong thing. A test instance now draws its limit, so the version under test could run with 0 or 150 bytes, and looked as slow as step 1 at many sizes. The figures above set the limit.

### Validation

Build, vet, lint, and the browser's compilation passed, as did the suites of the engine, the core, and the binding. The driver's suite passed with `-short`; its test of a real bucket has no credentials here. The new tests passed 50 times under `-race`. `TestDifferential` with `-sequences 400` passed in 45m13s.

With `S4QL_ENGINE_SIM_SEEDS=1000`, `unsortedAlias` was found by 162 seeds, `descAscends` by 116, `tiesForward` by 37, `keyFailsLate` by 93, and `listBeforeLimit` by 151, 105 of them by its own violation. Those are the numbers in the README, and for `listBeforeLimit` those of `main` before the read spool. That run came before the fixes of the review, which touch long keys and failed moves.

### Future work

SQLite's sorter record, above. The two sorts of grouped queries still open a database for a handful of groups.
