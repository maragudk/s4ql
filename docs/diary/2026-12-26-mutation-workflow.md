# Diary: repair the mutation workflow

The last sample of mutation testing ran 299 of its 14,714 mutants, and all 12 of its shards failed. This piece of work finds out why, repairs the workflow so that a sample ends, runs one, and works through its survivors.

## Step 1: Find why the shards failed

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation/brief.md and carry it out.

**Interpretation:** The brief asks to find why run 51752221361 failed and why so few mutants ran; to repair `/.github/workflows/mutation.yml` so that a sample over what changed since the last recorded round ends, with a summary that counts the mutants drawn, run, killed, survived, and timed out, and with the survivors by file and line in the issue; to size the sample by what a mutant costs, measured in a small run first; to run one sample from this branch; and to kill the 4 survivors of the broken run and up to 20 of the new one with tests, each shown to fail on its mutant, with the rest listed in `/docs/todo/mutation.md`.

**Inferred intent:** Mutation testing is to be of use again at a cost that its findings warrant.

### What I did

I read the logs and the results of all 12 shards of run 51752221361. Eleven were cut off by the step's limit of 300 minutes, and one failed because the engine's tests passed the limit of 30 minutes on the code as it is. The time before that went to these causes:

- **Every shard measured every stage itself.** Planning took 69 to 106 minutes in each, one stage after another, and ran the engine's tests twice, once as its own stages and once as `other packages`. That is about 17 of the 56 runner-hours.
- **The listed equivalent mutants ran first.** `shardOf` dealt them first so that the longest start first. Each survives, so each ran every stage, about 65 minutes of a worker. 61 of the 299 results are such mutants, and most workers never got past them.
- **The sample was a fraction.** 0.2 of the selection was 631 mutants on 2026-11-26 and 14,714 on 2026-12-25, because the declarations that changed since 8c53a53f had become nearly all of the engine. Today the selection is 99,470.
- **A shard had no way to stop.** The step's limit killed it, so it failed and wrote no report.

The results were wrong too. Of the 24 timeouts, 21 were stopped at the ceiling of 45 minutes in a stage whose baseline was 17 to 26 minutes with the machine to itself. With three mutants at once a stage takes twice as long, so a mutant that no test kills was counted as killed. 19 of the 26 entries that the report calls stale are listed mutants that were stopped like this. Six others were killed by a test.

The repair, in `/internal/sql/mutation` and `/.github/workflows/mutation.yml`:

- The job `plan` measures the tests once, three test binaries at a time, as loaded as a run of mutants, and hands the times to the shards (`-plan -baselines FILE`, `-baselines FILE`).
- The stages run by the time of their tests (`runner.stagesOf` in `/internal/sql/mutation/baseline.go`): those up to 1 s together first, then the planted bugs that the mutant's declaration names, then the rest, each test over 10 s alone, and all the planted bugs last.
- A stage's limit must be three times its baseline at the least, or planning fails, and the ceiling is 2 h. A listed mutant that times out is not stale.
- `-sample` takes a number of mutants. `-listed=false` leaves out the listed ones, and `-skip` those whose key matches it, by default the code of the planted bugs, before the draw.
- `-budget` ends a shard after 2 h with success. What has no result is counted.
- The issue is opened or updated from any branch, so that a run from a builder's branch reaches it.

I also worked on the four survivors of the old run. Three are gaps, closed by tests in `/conn_test.go`, `/errors_test.go`, and `/internal/core/tx_test.go`. The fourth was a branch of the planted bug `addedRecomputed` that nothing needs, and is gone.

### Why

A round is worth its compute only if it ends and if its counts are true.

### What worked

The per-test times of one verbose run showed where the engine's time goes: 425 of its 505 tests take under a second and 53 s in all, while four tests take 77 minutes on a loaded runner.

### What didn't work

`go run ./internal/sql/mutation -plan` in a small module gave `mutation: the baselines are of other code or another Go`, because the tests had written a file under `internal` before the fingerprint was taken. It is taken before the measuring now.

### What I learned

`exec.CommandContext` with a parent context that ends looks like the stage's own time limit, so a stopped run would have written false timeouts. `statusStopped` tells the two apart.

### What was tricky

`TestDifferential` counts totals over its profiles, so it cannot be split to end sooner.

### What warrants review

`stagesOf`, `stageLimit`, and the handling of a stopped run in `runStage`, `runIn`, and `runMutants`.

### Future work

`/docs/todo/mutation.md` holds what is open in the runner.

