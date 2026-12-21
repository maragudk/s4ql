# Two live engines writing in turns

## Step 1. Make live handovers routine

**Author** turns-environment

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-turns-environment/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation** Keep two engines alive across repeated transfers, count commits and schema use in the new environment, and show that the simulation detects stale state. Check the existing seeds and the cost of the new ones.

**Inferred intent** Make bugs that depend on the other instance's writes reproducible. Only six of 200 default runs let a live writer commit again after another writer.

### What I did

I added `turns` to /internal/engine/simulation_test.go. The first instance takes the lease before its peer opens. Each turn ends by cutting off the writer from the simulated store. Its peer watches the unchanged manifest, takes the lease, catches up, and reads before writing. Both keep one connection through the run. I added six floors in /internal/engine/testdata/reached/TestSimulation.kinds.

### Why

Two instances let the scheduler decide when the other takes over while keeping the next writer unambiguous. The script changes a table's shape and default, creates an index, and drops it. One to three statements from the seed's computed profile run between the insert and the schema change. A spare must refuse reads even before it learns of the takeover.

### What worked

`go test -count=1 -run '^TestSimulation$/^turns$' -v ./internal/engine/` passed. The first 20 seeds gave 208 changes of writer, 65 inserts across a recreation, and 75 and 68 reads after an index appeared and disappeared.

### What didn't work

`go test -count=1 -run '^TestSimulation$' ./internal/engine/ -replay 18 -workload turns` first gave `no workload is named turns`. The filtered test above then gave `seed 12800018: scheduler: task main sets a timeout on the host of instance a, which is not its own`. I put the initial Wait on the instance. Its next failure was `a did not take the lease on turn 10: context deadline exceeded`. With `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 12800018 -workload turns` I saw that the partitions overlapped. The holder could renew before the other client had observed it stand still long enough. I let the previous partition end before starting the next one.

The first `make test-engine-race RACESHARD=i/3` runs in the sandbox gave `test-engine-race: cannot list the tests of ./internal/engine` because the Go cache returned `operation not permitted`. I reran them with escalation.

### What I learned

The ordinary simulation sometimes drops the index while a query has open rows. Here the caller reads every row and leaves the index for the other engine to drop.

### What was tricky

A planned turn alone says nothing about a commit. The count of changes of writer comes from the annotations of successive commits, independently of the waits for leases.

### What warrants review

Compare the existing rows in TestSimulation.tsv before and after the recount. Check that the lease and store draws of the other environments are unchanged.

### Future work

Plant a default that survives another engine's DDL and check the two states the storage core carries across a handover.

## Step 2. Check three kinds of stale state

**Author** turns-environment

### Prompt Context

**Verbatim prompt** from the brief

> **Bring back `defaultKept` as the proof**, behind the `bugs` struct, with a symptom of its own, found in the new environment in a healthy share of 1,000 seeds (and say how many find it in default and hammer).

**Interpretation** Check for stale defaults and for other state a live instance carries between turns.

**Inferred intent** Show which faults this environment can find that the existing two rarely exercise.

### What I did

I appended three entries to the bug table so the existing indices stay fixed. In /internal/engine/default.go, `defaultKept` keeps the first computed tree by table and column in the engine's test map. A local CREATE or DROP clears it in /internal/engine/operator.go. In /internal/core/read.go, `leaseKept` makes the reader trust the holder flag after expiry and `positionKept` skips refreshing the known position after the first catch-up. Only the internal test key enables those switches from the simulation.

### Why

The core tracks its lease even when a partition prevents a renewal. It also checks the position of a reader's file against the position the writer last recorded. Both decisions must reflect another instance taking over.

### What worked

`go test -count=1 -run '^TestSimulation_plantedBugs$/^(defaultKept|leaseKept|positionKept)$' -timeout 150m -v ./internal/engine/` found each in the first two seeds. Seed 18 put 87 into the log in place of SQLite's 286. The other plants served a spare read and stopped a reader for a file that appeared to be at the wrong position.

### What didn't work

The same command before adding the switches gave `panic: engine: no planted bug is named defaultKept`. No clean seed failed in that run after adding the switches.

### What I learned

The unmodified engine plans anew. The retained reader has a connection, but the core clears its tables and statements at transaction end. A spool owns a private temporary connection and closes with the statement. A cached default requires the explicit plant from the brief. I found no independent plan, schema, prepared statement, or spool state to keep across transactions.

### What was tricky

A local write after takeover refreshes the position, hiding the stale one. The new holder has to read first. The spare reads while its client is still cut off, so the reader has to consult the clocks.

### What warrants review

The Codex reviewer found that a scripted write could fail before a probe of the spare and still pass the aggregate floors. Each such failure now violates the run. I also corrected the comment on the local invalidation of the default.

### Future work

Compare detection rates, check the nightly sizes, and measure CI's three race shards.

## Step 3. Count detections and measure the cost

**Author** turns-environment

### Prompt Context

**Verbatim prompt** from the brief

> Existing seeds of the default and hammer environments must draw exactly what they drew before: show it with the profile digests or the planted bugs' unchanged counts on a sample, so that no existing planted bug's symptom moves.

**Interpretation** Check existing results, the new bugs on the three workloads, and the time added to the shards.

**Inferred intent** Preserve the usefulness of the nightly, including the scope of each symptom.

### What I did

I recounted /internal/engine/testdata/reached/TestSimulation.tsv and compared the first 20 seeds of `skipUnique` and `operandsReversed` before and after the change. I ran the three new bugs at 1,000 seeds and used a temporary counter in /internal/engine/turns_control_test.go to try each on the first 1,000 computed seeds of default and hammer, rerunning each detection without its bug. I removed the counter. The writer updated /internal/engine/README.md and /docs/todo/generated-workload.md and I checked both against the code and results.

### Why

The nightly of December 21 showed how changing a draw could produce an unfamiliar symptom of a known bug. Appending a separate environment and three bugs keeps every prior cell and shard assignment intact.

### What worked

The recount added only the two runs of turns. Both 20-seed samples matched, including primary symptoms. Default found `skipUnique` 16 times, all by uniqueness, and hammer found `operandsReversed` 11 times, ten by a row in the log. Each of the new bugs was found by its own symptom on all 1,000 seeds. The default and hammer runs found neither stale defaults nor stale lease reads. They found the position bug on 186 and 403 seeds. Every detecting control passed.

The build, vet, lint, browser check, engine, core, simulation, and store packages passed, with S3 under `-short`. The filtered new simulation and bug subtests passed `-race -count=20`. The 100-seed nightly simulation took 413.63 seconds in the test, including 12.87 in turns. The new bug subtests ran in 215.15, 103.20, and 51.98 seconds together with the shared cache. A separate 1,000 clean seeds of turns passed in 102.72 seconds after the review.

### What didn't work

No further failures. The reviewer asked for a stricter check of the scripted writes after the nightly run started. The isolated 1,000 clean seeds, race repeats, full engine run, and final shards included that check.

### What I learned

One engine can catch up after an unknown outcome. That explains why hammer also exposes stale positions.

### What was tricky

Each nightly shard needs its own clean runs. Adding the measured cost of 1,000 clean runs to the last two bug times gives estimates of 215, 206, and 155 seconds on shards 2, 3, and 4. The other seven get no new tests.

### What warrants review

`make test-engine-race RACESHARD=i/3` took 273.31, 327.55, and 354.61 seconds before and 281.32, 339.03, and 356.46 after on the shared machine. Load differs. Running only the added tests under the race detector took 1.24, 2.11, and 0.97 seconds in those shards.

### Future work

Check actual runner times when the branch reaches CI. The lead runs the Claude and Gemini reviews.
