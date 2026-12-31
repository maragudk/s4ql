# Diary of reading the columns of a statement

## Step 1. Find the columns a scan needs

**Author:** column-reads

### Prompt Context

**Verbatim prompt:**

> # Brief: a scan reads only the columns its statement uses
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/column-reads`, on the branch `column-reads`, new from `main` at c79147d3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/column-reads/` only; delete only that. Three other builders work on this machine (one in the engine's cursors for `group by` and `distinct` (`cursor.go`, how operators hand rows on), one in the sizes of the generated checks, one in the mutation runner: you own what a scan asks the core for and how the core reads a row; leave the cursors' hand-over and the profiles' sizes alone): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `docs/todo/statement-cost.md`, "Open" (the item "Only the columns that a statement uses need to be read", and item 5 of the profiles' ranking: the allocation of `readRow`, 18 to 55 % of a scan's CPU); `docs/research/profiles-2026-12-29.md`; `internal/engine/used.go` (`textNames`: the place that knows the columns a statement names) and how #465 used it for a scan of an index that holds every column; the core's `readRow` and its callers; `bench/README.md` and `bench/results/2026-12-31-3f1fd901-*`.
>
> ## Build
>
> 1. **Every scan asks for the columns its statement uses,** not only the scan of a covering index: the core reads those columns of a row and no others, each read column costing about 12 ns in SQLite and as much in Go. What "uses" means must be complete: the select list, conditions, `order by`, group terms, window terms, `returning`, the set of an update and what its checks need (unique sets, foreign keys, the old row for the commit object), a join's other side, a body's outer references. **A column that is read but was not asked for must be an internal error, never a NULL or a zero value** (as #465 does for its covering scan), and where the set of columns is not known for certain, read all: say where.
> 2. **`readRow` allocates less:** measure first where its allocation goes (the slice of values, the copies of text and blobs, boxing), then cut what is safe. A value handed to a caller or kept in a spool or a group must not alias a buffer that the next row overwrites: that is the fault to plant.
> 3. A write's commit object must not change by a byte (hashes of the commit objects of the savepoint, differential, and simulation tests before and after, as #463 and #468 showed it), and no answer may change: the generated checks are the judge, plus your own search of 300,000 statements against SQLite over tables with many columns of every type, with and without each index.
>
> Planted bugs: a used column left out of the asked set for each kind of use above (found by the internal error or a wrong answer), and the aliasing fault; each found at 1,000 seeds by more than one in twenty by its own violation, controls clean.
>
> Measure with the suite's counters and the Linux profiles (`make bench-profile`), before and after: objects and bytes per operation, calls into C, and `readRow`'s share, for the scans of the suite (`stretch`, `rest-of-night`, `around`, the `ranges` and `aggregates` workloads). Times on this machine are for orientation only.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-column-reads/report.md`, under 350 words: what counts as used and where all columns are still read; where `readRow`'s allocation went and what was cut; objects, bytes, and calls into C per operation before and after; the proof that no commit object changed; the search's numbers; the planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Ask the cache for the columns a statement uses and reduce allocations per row. Keep access choices, answers, and commit bytes unchanged.

**Inferred intent:** A scan should pay for the values it needs, and a missed dependency should fail loudly.

### What I did

I traced the reads from the engine to the cache and started the Linux profiles for trails, ladders, ranges, and aggregates at medium.

### Why

The measurements in /bench/results put most of the objects of rest-of-night in the reading of a row.

### What worked

The core already accepts a list of positions on an index scan, including a scan by the primary key.

### What didn't work

The machine load exceeded the threshold for comparing wall times. The profiler said “It is above 1.50, so the shares of CPU time and the allocations of this run can be used, and its times cannot.”

### What I learned

An update collects keys first. It reads a full old row again only for each key it changes.

### What was tricky

A write can collect the entire key of a secondary index, including columns absent from the SQL. Also, the access rules use coverage to break ties, which can decide the order in which the engine encounters errors.

### What warrants review

Check both the planned columns and the retained values after later rows, especially for joins, subqueries, and writes.

### Future work

Compare both the values and the stored bytes with the original tree.

## Step 2. Carry the columns through point reads and scans

**Author:** column-reads

### Prompt Context

**Verbatim prompt:**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-column-reads/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Measure the same work before and after the change and check its answers and commit objects.

**Inferred intent:** A caller can keep a value across rows, and a write should replay exactly as before.

### What I did

I used /internal/engine/used.go for the names in the whole text, including subqueries, joins, conditions, result lists, groups, windows, ordering, SET and RETURNING. A shared name can add a column to more than one table. Every scan asks for the primary key and a write that collects keys in index order asks for that key too. The choice of an index and the event still count the whole changed row for writes. A star asks for every column, as does a plan without the names. Updating a row, including by an upsert, reads it in full for its unchanged columns, checks and commit. Foreign key actions can follow references absent from the SQL and keep their full rows.

In /internal/core/cache.go the selected values go directly into their positions in the final slice. At most eight numbers and NULLs share an allocation in a row. A text or blob has its own message and its own bytes. On rest-of-night, the old row slices and messages accounted for 265.5 objects and 16,384 bytes per operation. Copies of text cost another 76.8 objects and 2,491 bytes, and the boxes for texts, integers and reals cost 75.8, 56.9 and 18.9 objects. The slices and messages now cost 75.8 objects and 10,316 bytes. The two unused texts per row cost nothing.

### Why

Reading fewer columns saves the copy and the box of each unused value. A number kept by a group can keep a few other numbers alive, with no text or blob among them. Neither a later row nor a later point lookup can overwrite a previous one.

### What worked

I ran `make bench-profile PROFILEWORKLOADS=trails,ladders,ranges,aggregates PROFILEOUT="$d/before" PROFILEFLAGS='-kinds cpu,allocs'` at c79147d3 and again with output in after on the tree of d02c8198c. The Linux profiles used scale medium, seed 1 and four cores. The work digests matched. Each pair below gives before and after per operation. CPU is the sampled share of `core.readRow` and its calls. A dot means no sample, including on dusk-and-dawn with only eight samples in all after the change. The binding already reads a row in one call into C.

| Operation | Objects | Bytes | Calls into C | CPU % |
| --- | ---: | ---: | ---: | ---: |
| trails/stretch | 519.2 → 432.6 | 43401 → 40779 | 99.64 → 99.64 | 8.4 → 6.1 |
| ladders/around | 160.4 → 126.0 | 14603 → 13734 | 38.56 → 38.56 | 5.2 → 2.6 |
| ranges/rest-of-night | 642.7 → 301.3 | 33546 → 23835 | 99.24 → 99.24 | 34.4 → 19.3 |
| ranges/loudest-of-night | 265.5 → 184.0 | 17801 → 15473 | 55.01 → 55.01 | 7.2 → 6.5 |
| ranges/loudest-of-nights | 262.2 → 144.7 | 18230 → 14364 | 57.01 → 57.01 | 3.8 → 1.8 |
| ranges/faint | 2188.4 → 1161.5 | 100056 → 65926 | 323.66 → 323.66 | 57.3 → 46.1 |
| ranges/dusk-and-dawn | 750.3 → 342.9 | 46837 → 33456 | 112.59 → 112.59 | 38.5 → . |
| ranges/latest-of-microphone | 193.0 → 121.0 | 15224 → 13176 | 40.00 → 40.00 | 10.9 → 4.5 |
| ranges/last-night | 107.5 → 103.5 | 13976 → 13912 | 26.00 → 26.00 | . → . |
| ranges/by-song | 104.8 → 98.8 | 11719 → 11653 | 29.00 → 29.00 | 5.6 → 6.1 |
| aggregates/totals | 7433.6 → 4521.1 | 360187 → 270092 | 623.75 → 623.75 | 35.1 → 22.5 |
| aggregates/by-pier | 4443.5 → 1620.2 | 208280 → 137712 | 627.76 → 627.76 | 37.6 → 24.3 |
| aggregates/by-pier-and-weather | 8773.6 → 7359.5 | 404116 → 394322 | 623.78 → 623.78 | 19.3 → 18.7 |
| aggregates/fullest-days | 4556.5 → 2098.8 | 213941 → 136076 | 625.22 → 625.23 | 46.6 → 39.0 |

I compared 37,500 statements on each subset of three indexes against SQLite. All 300,000 matched, without a refusal. Each table under test had an integer key and eight groups of an integer, a real, a text and a blob, with NULLs, empty strings and empty blobs. The fifteen forms included joins, windows, grouping, correlated subqueries, DISTINCT, a CTE and writes with RETURNING. Each write ran in a transaction rolled back on both sides.

A Go overlay recorded the hash at each successful close of a commit writer on the original and changed trees. I fixed the writer's timestamp and random header for savepoints and the differential test. Simulations already control both. I compared the sorted lists with repeats. All 60,098 hashes matched. The engine profiles were changes, keys, indexes, returning, uniqueorder and transactions. The SHA-256 digests of the concatenated sorted hex hashes were the following on both trees.

| Test | Commits | Digest |
| --- | ---: | --- |
| Core savepoints | 1,202 | `fe8a33bac04b74b9c2697cbef8dd7effbe767ba5978b083708eea4dc79b145e9` |
| Core simulation | 17,690 | `2dca3acdbebc5fbaba2213ab9326e0401fc221a1c17802b75adcc072756a55df` |
| Engine differential | 31,392 | `85f53608c09dcd605ef665e318711e6795bb68e2f2dd5c013333d48303b53f55` |
| Engine simulation | 9,814 | `08bd9a2aafc060ab9d6bdef5594253eed08a53d6355494e684597d88524db5cd` |

### What didn't work

Before the change, `go test ./internal/engine -run '^TestEngine_scanColumns$'` gave `used_test.go:149: Expected slice of length 2, but got 0` for the first scan. With `go test ./internal/core -run '^TestReadTx_GetColumns$'`, I got `r.GetColumns undefined (type *core.ReadTx has no field or method GetColumns)`. I also had to rename a field of the test wrapper after `brokenColumn does not implement writeTx (brokenColumn.position is a field, not a method)`.

In `go test ./internal/engine -run '^TestEngine_scanColumns_plantedBugs$' -count=1 -v`, I first got `used_test.go:238: seed 0: s4ql: internal error: the storage core refused a call that the engine had checked: invalid: a value of kind not set in the column "g" of the table "t", whose type is TYPE_INT`. Five omissions reached a storage check. I made the engine check the row before changing it and the key before collecting it.

### What I learned

At d02c8198c, the gpt-6.3-astra reviewer found a missing check of the ORDER BY of an integer sum where ties are possible. Even when the sum needs no sort, the engine measures the key. With the omission planted, `go test -count=1 -run '^TestEngine_scanColumns_plantedBugs$/^aggregate_order$' -v ./internal/engine` gave `used_test.go:254: 0 of 50 seeds found the bug`. I added a check in /internal/engine/callorder.go. Claude Opus 5.6 found that a seed that gave a wrong answer without an error could go uncounted. Both runs now hold the rows to the end and compare results. I clarified the coverage of writes in /internal/engine/telemetry.go and the error for invalid column positions in /internal/core/index.go.

### What was tricky

A missing value can arrive as nil or as a message with no kind. Both must fail at the read. Some seeds read no row at all and some join probes find no match. On 1,000 seeds per bug all controls agreed with SQLite. The omitted column caused the expected internal error 791 times for each of the select list, point read, condition, sort, aggregate order, group, window, join probe, outer reference, RETURNING and SET. It did so 616 times for the join result, 626 times for the index order and 599 times each for uniqueness, a foreign key and an unchanged column. Overwriting the preceding row's blob changed the retained answer 408 times.

### What warrants review

The number of prepared texts of point reads can grow with the number of column sets used within one transaction. The core trims its resting statements at the end of the transaction. I left that policy in place.

The hand tests, TestJobs, both TestReachedFiles checks, seed replays, pinned examples, make lint and 50 runs of the new tests under the race detector passed. The differential, connection, simulation and driver checks passed on access, indexes, keys, inlookup, joins, joins3, correlated, aggregates, windows, returning, uniqueorder, foreignkeys, changes, bodyjoins, distinct and orderedsums. All differential planted bugs passed. The six existing access bugs passed at 1,000 seeds each with a clean control. Of the 499 seeds that caught columnsLacking, 401 reported the column the scan did not ask for. No limit, floor or excuse changed.

### Future work

The lead runs CI and premerge on the branch. After the merge the description of scans in /internal/engine/README.md and the open item in /docs/todo/statement-cost.md can follow the new behaviour.

## Step 3. Replay the failed jobs of #471

**Author:** column-reads

### Prompt Context

**Verbatim prompt:**

> Lead here. Pull request #471 on your head b78080bc. CI failed six jobs: test-engine (1) 163893454327, test-engine (7) 163893454426, asan-engine (3) 163893455352, asan-engine (5) 163893455346, asan-engine (7) 163893455524, simulation 163893454162. The full premerge run 52936896171 passed 195 jobs and failed three: bugs-engine (35) 163893490234, (66) 163893496928, (149) 163893504203. Read each with gh api --allow-escape-sequences repos/maragudk/s4ql/actions/jobs/<id>/logs, filtered with grep (never a whole log); write a table of causes first (several jobs will share one); reproduce each by its seed (one process, GOMAXPROCS=4); fix with the cause shown, and add each seed to the replay suite. Where a planted bug of another feature is now found by your internal error for an unasked column, or less often, decide by the cause: if the bug makes the engine read a column the statement does not name, your error is a fair symptom for that bug and is listed for it with the seed; if your set of asked columns is too small for a correct statement, that is a fault of yours and gets a test that fails first. No floor is lowered without the replayed reason. Then run locally, once, the planted bugs of the profiles that failed at 1,000 seeds and the failed engine shards at CI's size, merge origin/main, push, add the table to the report (cause, jobs, fix, whose), and wait with STATUS: question, ready for premerge.
>
> Lead here. Your last turn stopped. Please continue the work on the test failures of pull request #471 from where you were: finish the edit in internal/engine/simulation_test.go, rerun the affected tests, and carry on through the table of causes in your report. This is ordinary test maintenance of a database engine's regression suite: the tests switch on a deliberate defect in the engine's own code and expect the suite to report it, and your change added one more way such a defect is reported.

**Interpretation:** Find the cause of each failure and preserve each seed and its clean control.

**Inferred intent:** The bug must account for the difference before a new symptom counts. Leave the primary checks intact.

### What I did

I grouped the nine jobs in the report, replayed their seeds with the flags from the logs, and added 63 distinct seeds to /internal/engine/testdata/replays.tsv. All 63 failed before the fixes and passed after them. All 42 reported SQL digests were present. The other 21 failures logged a panic without a statement.

### Why

In the turns workload, accessKept retained the old width of relay. Seed 18 asked for a fourth column after a peer recreated the table without it. Seed 210 omitted the new fourth column. I listed both errors for that bug alone. In joins3, chainProbeShifted followed the wrong table for a key. In seed 377 it read the column of the preceding table at the position of x.g. In returning, returnedByIndex sorted deleted rows by a key outside the SQL. Seed 1067 showed the comparison of missing values. Now the planted sort checks its own columns first. I listed the unasked-column error for those two bugs. I left the first symptom and the floor of each check alone.

### What worked

With GOMAXPROCS=4, `S4QL_BUG_PROFILES=joins3,returning,computed S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v ./internal/engine` ran once. All 31 bugs passed, and none of the seven controls failed. Of 1,000 seeds each, accessKept was found by 844, 226 by the missed equality. The counts for chainProbeShifted were 611 and 234 by missing rows in sorted order. For returnedByIndex they were 149 and 73 by the order of writes. A missing column can end a run before it gives a wrong row.

### What didn't work

`go test -c -asan -o "$d/repro/asan.test" ./internal/engine` gave `-asan is not supported on darwin/arm64`. I used the Linux container of the Makefile. In /bench, `go test -count=1 -run '^TestRun$/^should_get_the_answers' .` gave `run_test.go:72: Expected "        "prepared": 31,", but got "        "prepared": 33," (type string)`. The recount with `-update` gave extra prepares and as many extra C calls for distinct projected SQL texts. The differences were two on cloakroom/move, one each on trails/post and trails/inspect, four on ladders/challenge, two on rabbits/birth and one on aggregates/fullest-days. No other counter changed.

### What I learned

The address sanitizer leaves the crasher out of the default workload. In a plain replay with a crash, seed 363 missed the panic and 185 reached another violation. The new once-no-crash mode sets the crash count to zero on both the replay and its control. Before that change `go test -count=1 ./internal/testshard/replay` reported `instrumented simulation in a plain replay: replay it with: go test -asan -run '^TestSimulation$' -v ./internal/engine/ -replay 363 -workload default -bug returnedByIndex -once=true`.

### What was tricky

Reading the full deleted row for the planted sort avoided the panic but lost the detection on twelve of the 21 seeds. Returning the missing-column error at the first access kept all 21 detections and required no change to the columns of a delete.

### What warrants review

OpenAI gpt-6.3-astra and Claude Opus 5.6 checked the changes since b78080bc. Both confirmed that the replay and the control omit the same task as the sanitizer. I added tests of the limits of the new replay mode following Opus's review. It applies only to a planted engine bug with `-once=true`. The replay tool still refuses other instrumented runs.

The two race shards (1 and 7 of 7) and the three Linux address sanitizer shards (3, 5 and 7 of 14) each passed at CI size. The benchmark TestRun, the full engine replay suite, TestJobs, TestReachedFiles, TestPinnedExamples, the replay tool tests and make lint passed. All ran sequentially with GOMAXPROCS=4.

### Future work

The lead reruns CI and premerge on the push. The postmerge documentation can include the three updated detection rates and the crash-free replay mode.
