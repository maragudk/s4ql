# Mutation testing within the runner's time limits

Run 51017475590 spent 101 runner-minutes on baselines. All six shards timed out before they could run any of the 6,269 selected mutants. The summary still claimed 61.9 mutants per runner-minute, and the empty table replaced the report in issue #179.

## Step 1. Measure the baseline and size a round

**Author:** mutation-limit

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation-limit/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Give the baseline room for the current engine tests, cap each mutant stage, and measure a selection without running mutants. Keep a failed round from publishing a score.

**Inferred intent:** The lead needs to judge a round's cost before spending the compute and to trust the results afterwards.

### What I did

I traced the stage order and the early return on the first failure in `/internal/sql/mutation/run.go`. I started the full engine suite at the runner's two processors.

### Why

The engine tests for a dependency ran in one stage with a ten-minute limit. In CI they take 11 to 19 minutes.

### What worked

The runner already builds each test binary once per mutant and stops at the first stage that fails.

### What didn't work

`time GOMAXPROCS=2 go test -count=1 -vet=off -timeout 35m -failfast -run '^(Test|Fuzz)' ./internal/engine/` failed in the sandbox with `open /Users/maragubot/Library/Caches/go-build/dd/dd796651f6d4a9c273d17b373c4bdaeac4085919dfb66ed3a26e112860d33a12-d: operation not permitted`. I repeated it with access to Go's build cache.

### What I learned

`TestSimulation_plantedBugs` in `/internal/engine/simulation_test.go` reruns detecting seeds without the planted fault and fails on a violation. An overlay mutating the core or evaluator still applies on that second run.

### What was tricky

Dropping that test could hide a kill. Putting it last keeps the check for every mutant that survives the cheaper stages.

### What warrants review

Check the stop before the workers start in a plan and before publishing the report of a failed round.

### Future work

Compare the estimates with the next round in CI.

## Step 2. Bound the work and protect the report

**Author:** mutation-limit

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation-limit/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Measure the cost, keep all useful tests, and prevent an empty merge from changing the issue.

**Inferred intent:** A long baseline should neither stop a healthy round nor let a hung mutant tie up a worker for hours.

### What I did

I gave each baseline stage 30 minutes by default. The unmodified engine suite ran in 832.618 seconds with two processors, excluding the build. The slowest CI figure in the brief was 19 minutes. A mutant gets 20 times the measured stage time, subject to the one-minute floor and a 45-minute ceiling. That leaves room for three workers sharing four cores and keeps a hung test from consuming the 300-minute step.

I split the engine's planted bugs into the last stage for dependencies and reused each identical baseline within a plan. The runner's `-plan` mode measures only the unchanged code in a temporary directory. It estimates the load per worker in the order that shards receive the mutants. In the workflow, `plan=true` skips the shard and report jobs.

### Why

The number of mutants alone says little about the cost. The plan shows two scenarios at the measured speed. Only listed equivalents reach all stages in the first. Every mutant reaches all stages in the second. Both charge every nonempty shard for planning the whole selection and exclude job setup and mutant builds.

### What worked

The merge now refuses a nonempty selection with no complete result. A failed merge prints the diagnostics from the merge and shard logs in the summary and leaves the issue and the last recorded round alone. A partial merge keeps the results it has.

Using seed 1 and three workers per shard, I ran `go run ./internal/sql/mutation -plan -pkgs internal/core -run '^internal/core/readspool\.go' -sample 0.05 -j 3 -memory 3221225472` and `go run ./internal/sql/mutation -plan -pkgs internal/sql/stmt -sample 0.05 -plan-shards 3 -j 3 -memory 3221225472`. Neither ran a mutant.

| Selection | Mutants | Shards | Planning | Engine without planted simulation | Planted simulation | First stage except equivalents | All stages |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `readspool.go` | 23 | 1 | 17m 36.783s | 9m 20.297s | 5m 5.044s | 41.0 runner-minutes | 156.9 runner-minutes |
| `stmt` | 351 | 3 | 12m 6.669s | 7m 23.379s | 2m 56.514s | 82.7 runner-minutes | 1,434.7 runner-minutes |

The runs overlapped on a shared machine. A survivor still runs the entire suite. The split saves the last stage for a mutant that fails a later package check or a fuzz seed before it. Identical stages shared by several packages save their full baseline time on each repeat.

`go test -count=1 -timeout 30m ./internal/sql/mutation/` passed in 39.386 seconds. `go test -race -count=50 -run '^Test(Plan|WritePlan|StageLimit|MergeShards|ValidateFlags)$' ./internal/sql/mutation/` passed in 41.761 seconds.

### What didn't work

The first `go test -run 'Test(StageLimit|WritePlan|MergeShards)' ./internal/sql/mutation/` failed as expected with `unknown field maxTime in struct literal of type runner`, `r.stageLimit undefined (type runner has no field or method stageLimit)`, and `r.writePlan undefined (type runner has no field or method writePlan)`. The focused tests passed after implementation.

The first `go test -count=1 -timeout 30m ./internal/sql/mutation/` reported `--- FAIL: TestPlan (0.92s)` and `main_test.go:316: Not true`. I expected four mutants of the fixture. The command printed `6 mutants, 1 shards, 12 workers per shard` because each return can also be removed. I fixed the expectation.

The first `go build ./...` reported `pattern ./...: open /Users/maragubot/Library/Caches/go-build/4c/4cf5b5afcf39b6fc9250f2b2da6d4f63c9e7c0286bf7ab077defa3b5071bd851-d: operation not permitted`. I reran with cache access. The first `make lint` reported ``Error return value of `fmt.Fprintf` is not checked (errcheck)``. Plan output now follows the other report writers in `/internal/sql/mutation/report.go`. The build, vet, and lint passed after the review edits.

### What I learned

The review found that an unchanged stage could outlast a user-supplied ceiling. Since timeouts count as kills, planning now fails before any worker starts if a measured baseline exceeds the ceiling.

### What was tricky

A shard that fails before it writes a fingerprint can still upload a log. The merge ignores a directory containing only that log and still requires a matching fingerprint for every results file. The summary falls back to the first diagnostic when the runner did not reach its own error handler.

### What warrants review

The native OpenAI reviewer also identified the cost of charging every shard for the full selection. The plan now names that conservative assumption. I checked the workflow with Ruby's YAML parser and `bash -n` because `actionlint` was unavailable. The first shell check tried to redirect the summary to `/dev/stdout` and failed with `bash: line 10: /dev/stdout: Operation not permitted`. Running the failure branch with output captured directly showed diagnostics and no rate, table, or issue output.

### Future work

A real round can compare the first and all-stage estimates with its build and stage timings.
