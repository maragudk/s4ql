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

@@REST@@
