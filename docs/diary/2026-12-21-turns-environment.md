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

## Step 4. Exercise both sides of a change of schema

**Author** turns-environment

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-turns-environment-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation** Let the seed decide which state the two callers take into a handover. Check that the generated workload exposes each kind of stale schema that escaped the original script.

**Inferred intent** A future cache can go stale in more ways than a stored default. Keep the tests sensitive to changes in the workload that hide those bugs.

### What I did

I planted three caches in /internal/engine/engine.go and /internal/engine/operator.go. An insert remembers the table definition, a read remembers the index list, or a star projection remembers its column descriptions. Each forgets on any local DDL. In /internal/engine/simulation_test.go I changed the timing and choice of DDL, the primary key, column names and count, and the default. I left rowid tables out because /docs/roadmap.md rejects them. A table can stay gone until the peer tries to read it. Each caller uses the peer's last row when it exists and runs four to eight generated calls. The last insert and read fill both sides of the cache after any local DDL. The second engine draws a full scan or the path of relay_v. The oracle already compared every complete query. This adds comparisons under paths that neither engine could take through reopening here.

### Why

With the original cadence, creating or dropping an index emptied all three caches. Recreating the table filled the writer's cache, but the peer changed only the index on its next turn, so the definition still matched when the writer came back. Neither read cache saw a read after the last DDL.

### What worked

The first 20 seeds of the revised turns gave 1,241 commits and 208 changes of writer. They gave 174 comparisons of a select with WHERE on the engine that reads every row and 149 on the one that forces an index path. The recount changed only the two runs of turns. The digest checks of /internal/sql/stmt/stmttest/profile_internal_test.go passed.

### What didn't work

With the plants and the original script, `S4QL_ENGINE_SIM_SEEDS=10 go test -count=1 -run '^TestRun_countTurns$|^TestSimulation_plantedBugs$/^(tableKept|indexesKept|columnsKept)$' -v ./internal/engine/` gave `0 of 10 seeds of the profile computed find the bug` for all three. Before the guard on annotations, `go test -count=1 -run '^TestRun_countTurns$' ./internal/engine/` gave `panic: runtime error: index out of range [0] with length 0`. Before adding the filtered check, `go test -count=1 -run '^TestReached_LeastFor$' ./internal/sql/stmt/stmttest/` gave `r.LeastFor undefined (type stmttest.Reached has no field or method LeastFor)`.

### What I learned

The filtered run now checks the rows of its environment and its cells, plus the handwritten totals named for that environment. It caught the drop of an index happening too rarely. With `go test -count=1 -run '^TestReached|^TestRun_countTurns$|^TestSimulation$/^turns$' -v ./internal/sql/stmt/stmttest/ ./internal/engine/` I got `turns reaches "turns: read after the other instance dropped an index" 17 times, and at least 22 were expected`. I gave an explicit drop more weight when an index exists. The count rose to 31. The handwritten floors now match a third of each count, rounded down, including 21 of 64 inserts after recreation.

### What was tricky

A first-time user can insert twice on the same turn. Only the first peer insert can show that a caller used a table before its recreation. Clearing the pending recreation on that first insert removed two false counts. A drop clears the pending index changes too.

### What warrants review

The Codex reviewer also found that double count. I followed its two other suggestions and narrowed the symptoms. An insert must report the missing column, the wrong row width, or a row in the log that disagrees with SQLite. A difference of column descriptions now has a message of its own.

### Future work

Check that the orders of events around the cut occur often enough in the ordinary run, and measure detections on the first 1,000 seeds.

## Step 5. Let renewal race takeover and check the discarded write

**Author** turns-environment

### Prompt Context

**Verbatim prompt** from the brief

> Add, drawn from the seed, as far as the simulation's scheduler allows without real time:
>    - a cut close to the lease's length, so that the old holder returns around its lease's expiry, during the peer's watch, or during its catch-up;
>    - the old holder asked to write, which it must refuse or fail as the spec says, and its open write transaction across a handover (the spec: it is rolled back, and its state is discarded);
>    - a spare's read after the partition has healed;
>    - a store fault during the incoming holder's catch-up, if the environment's store can inject one as the default environment does.

**Interpretation** Give each order of events a count and a floor. Demand the same lease refusals as the spec.

**Inferred intent** Put strain on the live instances when the lease changes hands, especially while one still has a writer.

### What I did

In /internal/engine/simulation_test.go the watch runs every half second. A short cut can let the holder renew. I count the write of the manifest in the store history and give the peer another chance with a long cut. I record the first fetch of a commit and compare its time and the return of Wait with the end of the cut. A short cut of the incoming client can make the fetch itself fail. The spare now gets read and write probes, sometimes after healing. When a write transaction spans the handover, a second connection probes the spare. The caller waits for the event that the instance ended its transaction and checks the next statement and the commit. The usual checks of transactions exclude its insert from the log.

### Why

An instance that has only run out of time can renew and keep its transaction. The spec requires rollback once it finds out it lost the lease. A write by the incoming holder and the old holder learning of its loss are different events.

### What worked

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$/^turns$' -timeout 40m -v ./internal/engine/` passed in 213.74 seconds with 10,530 changes of writer, 3,169 discarded transactions, 3,542 failed fetches, and 335 cuts that ended during catch-up. The six bugs exposed 935 stale defaults, 1,000 stale leases, 1,000 stale positions, 938 stale table definitions, 920 stale index lists, and 934 stale column descriptions in 1,000 seeds each. Every detecting control passed. The environment and its plants passed 20 runs under the race detector. The three race shards took 276.63, 336.76, and 355.00 seconds. The build, vet, lint, and browser check passed. The full engine and core suites took 502.28 and 101.67 seconds. Both new counter tests passed 50 runs under the race detector.

### What didn't work

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^(tableKept|columnsKept|indexesKept|defaultKept|leaseKept|positionKept)$' -timeout 150m -v ./internal/engine/` gave `seed 15890 finds the bug by another violation` for defaultKept and `seed 5010 finds the bug by another violation` for tableKept. The run of defaultKept, tableKept, and columnsKept with the default and column matchers corrected still had the second failure. After I checked 5010, the same command with `-run '^TestSimulation_plantedBugs$/^tableKept$'` gave `seed 14706 finds the bug by another violation`.

### What I learned

The generated calls had exposed stale state on tables outside the script. In seed 15890 the old default produced 32 bytes where SQLite produced four. The extra match requires a row that disagrees with SQLite on a single insert computing a default. In seed 5010 an old blob default reached a text column. In seed 14706 the old definition allowed NULL where the new one refused it. I ran `go test -count=1 -run '^TestTurnsEvidence$' -v ./internal/engine/` with temporary diagnostics to check the DDL, the clean controls, and the rest of the table seeds. I removed the diagnostics. /docs/todo/generated-workload.md records each additional case.

### What was tricky

Some old definitions give the right values and the wrong spelling of a column in RETURNING or a uniqueness error. I kept those matches specific to the differences the seeds showed. With the new matches, tableKept passed in 301.07 seconds. A missing key column in the old definition exposed it on 582 seeds.

### What warrants review

The Codex reviewer reported no further issues. The least frequent new kind occurred four times in the ordinary run, enough for a floor of one. Run the filtered check in /internal/engine/README.md to see if a change loses it.

### Future work

The lead runs the Claude and Gemini reviews. Keep checking new failures against the same seed without the plant.

## Step 6. Check the holder through renewal, catch-up, and a commit in flight

**Author** turns-environment

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-turns-environment-3/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation** Exercise the lease transitions and stale read plan that survived the second review. Replay each failure and count how often the ordinary and nightly samples reach the checks.

**Inferred intent** A change that lets a stale holder serve or loses an open transaction should fail in the generated workload even when the new holder's Wait still works.

### What I did

In /internal/engine/simulation_test.go a timeout of the peer's Wait now requires a renewal in the store history and no peer write. After renewal the holder must read and commit its open insert or complete a read and a write on their own. The insert uses a distinct negative key because the next turn can commit one too. The existing log and SQLite checks cover these writes. A spare probe after reconnection waits on the simulated clock for the core's loss event. Another connection tries both a read and a delete while the incoming holder fetches a commit. A separate delay holds a commit swap for 12 simulated seconds and checks the refusal and the caller's error.

I planted `accessKept` in /internal/engine/operator.go, moved the primary key and `v` into each other's positions, and selected by the default of `v` on takeover. I changed the four schema plants to keep entries across failed and ineffective local DDL. In /internal/sql/stmt/stmttest/reached.go the names that appear in a failure of LeastFor are now sorted.

### Why

A renewal can win even after a clock expires. The spec leaves the transaction open in that case. Once the instance observes another holder it must retire an idle transaction. A commit already under way has a different rule. The core simulation's `lateWrites` counts delayed manifest swaps together, so its floor can be met by renewals alone.

### What worked

I used `go test -overlay <overlay.json> -count=1 -run '^TestSimulation$/^turns$' -timeout 2m ./internal/engine/` with five separate temporary faults. Seed 12800018 exposed all five. Rolling back before adopting a renewal gave `b lost its open write after renewal`. Allowing a read after loss gave `a spare read after another instance committed: succeeded`. Letting Read past the gate during catch-up gave `a admitted or blocked "select * from relay" during catch-up: succeeded`. Letting Begin queue on the writer gave `a admitted or blocked "delete from relay" during catch-up: failed (timeout)`. Acknowledging a refused swap gave `b commit across takeover: swap refused true, commit <nil>`. I removed the overlays.

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation$/^turns$' -timeout 40m -v ./internal/engine/` passed with 1,047 open writes committed after renewal, 1,577 discarded after observed loss, 554 swaps refused after takeover, and 3,518 pairs of refusals during catch-up. The stale read plan missed a row in 628 of 1,000 seeds. The review found it once in 200 seeds with the old turns.

### What didn't work

The first renewal overlay passed a background context to the transaction end and gave `panic: sim: the context does not belong to a task of this scheduler`. I moved the plant to the successful send with the task's context. `go test -run '^TestSchemaSpelling$' ./internal/engine/` first gave `undefined: returningSpelling` and `undefined: uniqueSpelling`. The joint run with `TestReached_LeastFor` got `operation not permitted` opening a Go build cache entry. It passed outside the sandbox.

`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^(tableKept|accessKept|indexesKept|columnsKept)$' -timeout 150m -v ./internal/engine/` gave `seed 9490 finds the bug by another violation`. The same command with `-run '^TestSimulation_plantedBugs$/^(defaultKept|leaseKept|positionKept)$'` gave `seed 27314 finds the bug by another violation`. I replayed both with and without the bugs using a temporary `TestTurnsEvidence`. The spelling test failed at `Not true` for `INT` and `INTEGER` before I included both spellings. The rerun with `-run '^TestSimulation_plantedBugs$/^(tableKept)$'` then gave `seed 23154 finds the bug by another violation`. `go test -run '^TestSimulation$' -v ./internal/engine/ -replay 23154 -workload turns -bug tableKept` showed the right overflow for `pRagMA.WIndOW` after the table and column had become `pragma.window`. The clean replay gave the current spelling. /internal/engine/defaults_test.go now marks a difference in case only when the two error messages match apart from case.

### What I learned

In seed 9490 the holder recreated the table with `release INT` where its peer had seen `release INTEGER`. The peer's RETURNING gave the right rows and the old names and type spelling. In 27314 the peer kept the default `1 - 7` for a column now declared REAL. Both controls passed. The final 1,000-seed runs found 933 stale defaults, 995 stale leases, 1,000 stale cache positions, 934 stale insert definitions, 628 stale read plans, 905 stale index lists, and 931 stale result descriptions. Every detecting control passed. The six cases from the previous review also passed their controls and reproduced their symptoms with the old workload and the new diagnostics. The checks of spelling compare the actual answers before printing the violation, so a change of row values cannot pass as a change of spelling.

### What was tricky

I counted probes following delayed commit swaps as healed because the connection was live. Those swaps never cut the connection. Excluding them changed the ordinary count of healed reads from 166 to 157 and the count in 1,000 seeds from 8,496 to 7,942. All 8,496 were still refusals for `not_holder`.

### What warrants review

`S4QL_RECOUNT=1 go test -count=1 -run '^TestSimulation$' -timeout 30m ./internal/engine/` changed only the two runs of turns. I compared the other 5,031 lines of /internal/engine/testdata/reached/TestSimulation.tsv including its header byte for byte with 318b3739. All 22 handwritten floors agree with the minima of both runs. The drop in discarded writes reflects the two new outcomes of an open transaction. The engine, core, and statement generator suites passed, as did 20 runs of turns and the seven plants under the race detector. The build, vet, lint, and browser check passed. I reviewed the diff without a panel as requested.

### Future work

Keep the detecting controls when the generated schema changes. The counts and replay examples are in /docs/todo/generated-workload.md.
