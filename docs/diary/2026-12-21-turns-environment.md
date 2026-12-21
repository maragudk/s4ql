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
