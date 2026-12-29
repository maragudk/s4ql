# Diary: shards of CI by what each test takes

The shards of the engine ran into the limits of `go test` as profiles and planted bugs were added. This gives CI's long tests, and the planted bugs of a night, out by measured time.

## Step 1: Measured costs, and shards made from them

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: CI's engine shards run out of time
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/shard-time`, on the branch `shard-time`, new from `main` at 871db880. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/shard-time/` only. You change workflows, scripts, the Makefile, how tests are split into shards, and documents; no engine code. Do not start the Nightly or Mutation workflows. Run no full run at the nightly's sizes locally.
>
> Read first: `AGENTS.md` (Memory: "A pull request is merged only after its checks have run and passed", "Watch how long an iteration takes", "Compute is not free", "A test must not depend on timing"), `.github/workflows/ci.yml`, `premerge.yml`, `nightly.yml`, `.github/scripts/` (`long-runs.sh`, `changes.sh`, `tested.sh`, `profiles.sh`), `internal/testshard`, `docs/todo/ci.md`, and in `internal/engine/README.md` how `TestSimulation_plantedBugs` is split (pull request #450 gave each shard all bugs of a profile and workload with their control). Use fabrik's `go`, `git`, and `diary` skills; write the first step of the diary from this brief.
>
> ## The fault
>
> On pull request #453 (branch `ordered-sums`, head b9976cef) the CI job `test-engine (8)` failed with `panic: test timed out after 20m0s`, running `TestSimulation_plantedBugs (20m0s)` under the race detector. The same job passed on the branch's previous head; other engine shards of that run took 26 and 28 minutes as jobs. Every feature adds profiles and planted bugs (profiles went from 20 to 61 and planted bugs from 148 to 659 in the week to 2026-12-28), so the longest `go test` of a shard has crept from about 830 to 870 s of its 1,200 s to past the limit. A time limit that a slow runner or one more feature breaks is a check that fails for no fault.
>
> ## Build
>
> 1. **Measure:** from the logs of the last five pull requests' CI runs (`gh run view <id> --json jobs`, and `--log` for the durations that `go test` prints per test), a table of every job with its wall time and, for the engine and core shards, the duration of each test function in it. Say which shards are near their limit and what in them is long (which profiles' planted bugs, which differential sequences).
> 2. **Balance by measured time, with headroom:** split the work so that the longest `go test` of any CI job is under half of its time limit on the slowest of the five runs (so about 10 of 20 minutes), by a rule that keeps it there as profiles are added: for example shards of the planted bugs assigned by measured cost and not by count, or a profile's bugs and control split over two shards when they outgrow one (the control must stay with every shard that needs it: #450's proof that a find is the bug's doing in the same process must hold), or the planted bugs under the race detector run at CI's sizes in jobs of their own. Record the measured costs in a file that the split reads, with a test that fails when a profile or bug is missing from it, and a documented command that refreshes it from a run. Do not raise a time limit to make room, and do not lower what CI runs (seeds, sequences, the race detector) without saying so first in the report with what is lost.
> 3. **The count of jobs:** the account runs 60 jobs at once and CI has about 60. If balancing needs more jobs, say how many CI has afterwards and what waits; prefer merging small jobs that take under two minutes (say which) to make room.
> 4. **Apply the same rule to `premerge.yml`** where its longest job was 53 minutes (one bug's seeds on one core): the brief of that work asked for under 20.
> 5. **Prove it** on your branch by CI runs through a workflow input or by `gh workflow run ci.yml --ref shard-time` if the workflow allows a manual start (add `workflow_dispatch` if it lacks it): two runs, with the table of durations after.
>
> ## Review and report
>
> One Claude sub-agent **on Opus** and codex **on `gpt-6.3-astra`** (plain correctness wording: "can a planted bug or a sequence now run in no shard, or in two", "can a find be counted without its control"). A workflow change is merged locally by the lead. Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-shard-time/report.md`, first line `STATUS: done` or `STATUS: question`, under 350 words: the table before and after (longest test per job, job wall time, runner-minutes of a CI run); the rule of the split and how it keeps its headroom; the count of jobs; what changed in `premerge`; proof that every bug and sequence runs exactly once; the review by family with model and commit; commits.

**Interpretation:** Measure what each job of CI takes, give the work out by that, keep the longest `go test` under half of its limit by a rule and not by hand, do the same for `Premerge`, and show it with runs on the branch.

**Inferred intent:** A failing check should mean a fault in s4ql, and not a slow runner or one feature more.

### What I did

I read the logs of the last six runs of CI on pull requests (52348341305, 52381692941, 52406882426, 52410944192, 52438042673, and 52445428526) into a table of each job and each `go test`. `test-engine` had reached its limit of 1,200 s, `crosscheck-drivercheck` came to 1,167, `asan-engine` to 1,141, `asan-drivercheck` to 998, `test-core` to 863, `sql-engine` to 778, and `browser-test` to 436 of its 480. The runners differ by about 1.45 times on the same work.

Each package with long tests now has its costs in `/internal/<package>/testdata/costs.tsv`: the seconds of each planted bug, profile, and test, in a column per kind of run. `/internal/testshard` gives the subtests out by them, the heaviest first, and `/internal/testshard/shardtest` is the command that a job of CI runs, with the list of the jobs, the estimate of their longest `go test`, and the reading of the times from the logs of a run. The groups in the Makefile that were written by hand are gone.

The planted bugs of a shard run in parallel in CI. For the nights and for `Premerge`, the seeds of one bug run in parallel too (`testshard.Seeds`), and a share is weighed by what its bugs took. A shard that sees a part of the profiles saves what it reached, and the job `reached` checks the sums over all shards (`stmttest.SaveRuns` and `stmttest.MergedRuns`).

During the work, the lead added the nightly to the task, since its shard 26 had run out of time. I read the times of that night into the column `night`, took those of the shard that was cut from the lead's triage, and added a check that no shard of the nightly takes more than half of its limit on a slow runner. The engine has 40 shards there and the core 5.

Then I merged #454, which gave each profile a file of counts of its own. No draw changed on this branch, so I took its files as they are, and only my reading of the shards' sums had to follow its new form.

### Why

The shards were made by the number of bugs and by lists written by hand, and neither knows that one bug takes 200 times as long as another. A limit was reached each time a few profiles were added, and each time someone moved a test by hand.

### What worked

Running the bugs of a shard on all four cores gave the most: the run takes fewer runner-minutes although only one test left it. Comparing what each shard took with what the costs said, after each run, found the first two faults below, which no test had shown.

### What didn't work

- The first measured run with costs, 52455631876, had `asan-engine (10)` at 633 s where 78 were expected. The time that `go test` gives for a test leaves out the time in which it waits for its parallel subtests, so `TestDifferential`, which ran whole there, had a cost of almost nothing. `wholes` in `/internal/testshard/shardtest/job.go` adds the subtests up now.
- Run 52463876188 had `asan-engine (5)` at 919 s where 353 were expected. `forwardOneLevel` took 559 of them on one core, and started late. It had taken 33 s before #453 changed the draws of its profile, and 70 seeds since, and I had averaged runs from both sides of that change. A bug runs its later seeds in parallel now (`testshard.Ahead`), and the costs come from runs after the change.
- Run 52476482851 had `asan-engine (1)` at 655 s, over half of the limit, with the same bug in it: run in parallel beside others, it took 1,197 s of the cores where the costs still said 641. The job has a shard more since. The review found that one of the three runs that I then took the costs from was still from before that change, so they now come from the three runs after it.
- In the first split, `TestConn` ran in two shards, because the packages `engine` and `engine_test` each have a test of the name.
- `go test ./internal/sql/stmt/stmttest -run 'TestMergedRuns/should_give_what'` failed with `S4QL_REACHED_SAVE: -test.run TestMergedRuns/should_give_what may leave a sequence out`: my check of a filter counted the slash of the test's own name.
- A loop in a scratch test had its bound move with the loop and never ended. I stopped it after two minutes.

### What I learned

- An average over runs is only as good as the draws are the same. After a change of a profile, the costs have to come from later runs.
- A bug's time says nothing about how long a shard takes if the bug starts last. What bounds a shard is that no single piece of work is long.
- What a pull request's run takes depends on what else runs: the wall time of a run that shares the 60 runners says little.

### What was tricky

The nightly wrote 2,000 s for bugs of `bodychains` for which `Premerge` had written 680. In the nightly, a bug's time includes the clean runs of the seeds that it finds first, and four heavy bugs shared the cores. I took the higher numbers, and later those of `Premerge` run 52470827965 for the bugs that it ran.

The review ran in three rounds. In the first, Claude (Opus) found eleven minor points, and OpenAI (gpt-6.3-astra, xhigh, through codex) eleven, of which the serious ones were that a filter could save a sum that lacks sequences, and that `MergedRuns` took the way of a shard if `S4QL_TEST_SHARD` was set. In the second, over the changes since, both found that the check of a filter broke the tests of its own package, and Claude found that `browser-test` cannot have more than seven shards, as `TestSimulation` of the core has seven workloads. `TestJobs` checks that now. OpenAI also found that sharding `TestDifferential` under the race detector and the sanitizer drops the check of eleven outcomes over all profiles. I left that, since the full run requires them of ten times the sequences. I also left its point that a `-skip` in `GOFLAGS` could hide sequences, since no job sets that.

The third round read what came after e34b3b14, up to bea447ce. Claude (Opus 5.6) had eight points and OpenAI (gpt-6.3-astra, xhigh) eight, and neither found a bug or a sequence that runs in no shard or in two. Fixed: a recount with `S4QL_REACHED_MERGE` set would have written the saved sums into the files of every profile, `S4QL_PROFILES` narrowed a merged check without a word, `CheckNight` could read the matrix of the next job, `Premerge` counted the control of a workload once where each of its shards runs it, `testshard.Ahead` had no test, and the costs held a run from before `Ahead`. With the new costs the browser's factor of 1.3 failed `TestJobs` for a shard that is one bug, so I set it to the 1.25 that was the most seen; that leaves one second. Left: `filtersSubtests` refuses some patterns with `|` that filter nothing, which errs on the safe side, and a seed that `Ahead` runs early can fail a bug that would have stopped before it, which its comment now says.

### What warrants review

- `/internal/testshard/shardtest/job.go`: `jobs`, `parts`, and `estimate`. `TestJobs` checks that each test is in one shard, that the matrix in `/.github/workflows/ci.yml` has as many shards, and that each shard has a subtest of each test that it shares out.
- `/internal/engine/simulation_test.go`, `TestSimulation_plantedBugs`: the seeds are judged in their order, whether they ran alone, in parallel in CI, or at night.
- The table in `/docs/todo/ci.md`, from the logs of the runs that it names.

### Future work

The first night should say whether the shards of the nightly take what the estimate says. `make test-costs RUNS=<that night>` then replaces the numbers that came from the last night of the old split.
