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

## Step 2: The pilot, the review, and a slow runner

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief of step 1, of which this step does: "measure a few mutants' cost first in one small dispatched run, and say what a full sample costs in runner-minutes before starting it", and the review by one Claude sub-agent on Opus and one codex reviewer on `gpt-6.3-astra`.
**Interpretation:** Run the repaired workflow on a few mutants, size the sample from their cost, and have the change reviewed.
**Inferred intent:** Spend the compute of a sample once, on counts that are true.

### What I did

Run 52013431701 drew 40 mutants in 2 shards. Both shards ended with success and 38 mutants had a result. 36 of them took 58 worker-minutes together. The other 2 used up the rest of the budget, more than an hour, without a result, because a mutant that survives runs every stage. From that I took 300 mutants, 30 to a shard, and a budget of 4 h.

The review found that a test with parallel subtests was measured as 0 s, which both reviewers saw independently. I gave such a test the sum of its subtests' times, at most the time of its process. The other fixes: a shard whose budget ends before any result no longer fails the merge, the summary estimates nothing from a sample with mutants pending, the estimate of `-plan` uses the seed of the run, and a negative `-budget` is refused.

I went through the four mutants of the pilot that had no result or a wrong timeout. `ReadSpool.setup` is killed by the planted bug `spoolFirstTerm`. `conn.create` and `written.leftJoins` are equivalent and listed. `buildInsertSelect` passed parameters that nothing reads to a check that a check of every argument comes before, so that code is gone.

### Why

A wrong timeout counts as a kill, so it hides a survivor.

### What worked

Two reviewers of different families found the same serious fault, and the pilot's own data showed it: the recorded times of the core's tests summed to 117 s where their process took 526 s.

### What didn't work

The first start of the full sample, run 52028359222, failed after 63 minutes in the job `plan`:

```text
mutation: the tests of internal/engine fail on the code as it is: timeout over the time limit of 1h0m0s
```

Its runner was about 1.7 times slower than the pilot's: `TestSimulation` took 1,791 s where it had taken 1,109 s. The limits are 2 h for measuring and 4 h for a stage now, and the summary of the run says why the measuring failed. codex had reported that such a run ends without a report, and I had put it aside as unlikely.

### What I learned

Go prints `--- PASS: TestX (0.00s)` for a test whose work is in parallel subtests, because it leaves their time out of the parent's.

### What was tricky

A limit must hold on a runner that is slower than the one that measured it. The factor is 20, and the ceiling must be three times the baseline.

### What warrants review

`timesWriter.times` in `/internal/sql/mutation/baseline.go`, and the removal in `/internal/engine/insertselect.go`.

### Future work

Measuring takes 40 to 70 minutes of a round. `TestSimulation_plantedBugs` alone is 33 to 60 of them.

## Step 3: The sample and its survivors

**Author:** builder

### Prompt Context

**Verbatim prompt:** The prompt of step 1, whose brief says of the survivors: "Kill the 4 survivors of the broken run and up to 20 of the new sample's with tests, each shown to fail on the mutant; list the rest in `docs/todo/mutation.md`."

**Interpretation:** Wait for the sample, decide for each survivor whether it is a gap in the tests, equivalent, or code that should go, and prove each new test on its mutant.

**Inferred intent:** Tests that notice when the code is wrong, and a list of equivalent mutants that can be trusted.

### What I did

Run 52035479588 ended with success after 5 h 8 min and 1,756 runner-minutes. Of 300 mutants, 206 were killed, 1 timed out, 56 did not compile, 34 survived, and 3 have no result, because two shards reached their budget of 4 h. The issue #179 has the survivors by file and line.

21 of the 34 are killed by new tests, each shown to fail on its mutant. 3 stood in code that nothing needs, which is gone: `item` in `newDistinct`, the primary key in `combinedTable`, and a condition in `joinedReads.within`. 10 are equivalent and listed with their reasons.

A second round of review read the changes since the first one, by a Claude sub-agent on Opus and by codex on `gpt-6.3-astra`. Both found that my reasons for `inSet.holds`, `written.leftJoins`, `build.distinctRows`, and `distinctRows.put` were wrong, and codex that the one for `columnHolders` was. All five have a test now. `selectedOf` in `/internal/engine/insertselect.go` set a field that nothing reads since step 2, which is gone too. The job `plan` has 5 h, so that its message on a failed measuring comes before the job's own limit.

### Why

An entry in the list of equivalent mutants turns a check off for good, so a wrong one costs more than a survivor.

### What worked

The Opus reviewer ran the listed mutants on statements of its own. A nest of twelve bodies refuted one reason, and an instance that is closed after the first row another.

### What didn't work

I had tested the reason for `inSet.holds` with a stop by a local failure alone, for which it holds. An instance that is closed gives no error at the end of the statement, so the mutant gave a row that the `not in` excludes.

A test of mine for the error of a CTE that two arms read failed on the code as it is, where SQLite gives `integer overflow` and s4ql no row. `docs/todo/cte.md` has this difference already.

`go test -count=1 -run '^TestSimulation$|^TestDifferential$' ./internal/engine` ended at Go's limit of 10 minutes on the loaded machine (`FAIL maragu.dev/s4ql/internal/engine 600.512s`). With `-timeout 60m` both passed, in 696 s.

### What I learned

The rows are not all that a caller sees. The event of the statement and the limit of a spool told two mutants from the code whose rows are the same.

### What was tricky

The limit of 1,000 parts in `level.written` shows only through two aggregates of `randomblob`, since a tighter limit comes first for every other statement.

### What warrants review

The ten entries under "The survivors of the sample of 2026-12-27" in `/internal/sql/mutation/equivalent.txt`.

### Future work

87% of the time of the mutants went to the survivors, which run every stage. Skipping the stages that never execute the mutated line would cut that, as `/docs/todo/mutation.md` says.
