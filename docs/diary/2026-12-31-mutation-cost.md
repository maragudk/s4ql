# Diary: the cost of a mutation round

## Step 1: Find the largest cost and start a paired sample

**Author:** mutation-cost

### Prompt Context

**Verbatim prompt:**

> # Brief: make a round of mutation testing cost less
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/mutation-cost`, on the branch `mutation-cost`, new from `main` at fa60bb2c. Work only there. Commit; push; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/mutation-cost/` only; delete only that. Two other builders work on this machine (the SQL engine's rules for reals; the core's opening from a snapshot): change no code of the engine or the core, only the mutation runner (`internal/sql/mutation`), its workflow (`.github/workflows/mutation.yml`) and scripts, and their notes. One test process at a time, with `GOMAXPROCS=4`; when the lead asks you to hold your runs for a benchmark, hold them.
>
> Read `AGENTS.md` first; its Memory section binds you, in particular "Mutation testing runs in CI on demand", "Compute is not free", "A test never skips itself", "A test must not depend on timing", and "Each agent deletes only scratch files of its own". Use fabrik's `go`, `git`, and `diary` skills; write the first step of the diary from this brief. Read `internal/sql/mutation/README.md`, `docs/todo/mutation.md` in full (it is your list), `.github/workflows/mutation.yml`, and issue #179 and its successors for what the last rounds cost and found (`gh issue list --label mutation --state all`).
>
> ## Why
>
> A round is too dear to run where it should: 89,220 mutants of what changed since the last recorded round were there on 2026-12-27, about 2,100 have run, and the last sample cost 1,756 runner-minutes, of which survivors took 87 %: a survivor takes 100 minutes of a worker at the median, a killed mutant 26 s. Since then eight more features have landed. The notes name what makes it dear.
>
> ## Build, each item as `docs/todo/mutation.md` describes it under "Open"
>
> 1. **A stage runs even where its tests cannot reach the mutated code.** Record coverage per stage once in the planning (`-coverpkg` of the mutated package), and skip a stage for a mutant whose line no test of that stage reaches. A mutant that no stage reaches is reported as **not covered**, which is a finding of its own (a line no test runs), not as a survivor and not as killed. Show on a sample that no verdict changes for covered mutants: every mutant killed without the skip is killed with it, by the same or an earlier stage.
> 2. **A round builds every mutant on its own.** Cut what is built per mutant: one build of each stage's test binary per mutated package where the mutation can be chosen at run time (a build with all mutants of a file behind a switch, as mutation tools in Go do), or whatever the measurement shows to be the largest share. Measure first what a mutant's minutes are spent on (build, test run, waiting for a time limit), and aim at the largest.
> 3. **A survivor costs 100 worker-minutes** because every stage runs to its end. Order the stages by what kills most per second, from the results of the rounds that exist, and say what the later stages add: if a stage has never killed a mutant that an earlier one let through, it is a candidate to leave out, listed for the lead, not removed.
> 4. **`round.txt` records one commit for every package,** so a round on one package does not move it: record the round per package.
> 5. **A round by `-since` does not see tests that got weaker.** Say what would (the notes have a proposal), and build it only if it is small; otherwise leave it open with a design.
>
> ## How it is shown
>
> - Unit tests of the runner for each change; the runner's own tests under `-race`.
> - **Measurements in CI, not on this machine.** You may start `mutation.yml` on your branch (`gh workflow run mutation.yml --ref mutation-cost -f sample=<n> -f seed=<s> ...`) at most four times, each with a sample of at most 150 mutants, and with `plan=true` as often as you need. Use the same sample and seed before and after, so that the two runs compare mutant by mutant: verdicts equal, runner-minutes before and after, by stage. Do not start a round on this machine beyond a handful of mutants to debug the runner.
> - A change to a workflow file means the lead merges locally; say so in the report.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. When the branch is complete, reviewed, merged with `origin/main`, and pushed, write the report and wait in your tab; if the lead sends you failures of CI, they are part of this task.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation-cost/report.md`, first line `STATUS: question`, second line `ready for CI`, under 350 words: where a mutant's minutes went before; what each change saves, measured on the same sample (runner-minutes and verdicts, before and after); how many mutants of the sample are not covered by any stage; which stages never killed alone; what a full round of what changed since the last recorded round would cost now, estimated from the measurement and said to be an estimate; what is left open; the review by family with model and commit; commits.

**Interpretation:** Measure the same draw before and after the cuts, account for every mutant, and keep every layer of tests.

**Inferred intent:** Spend the runners on finding gaps in the tests and make a completed round of one package count for that package.

### What I did

I read issue #179 and the six merged reports named in `/internal/sql/mutation/round.txt`. I started [the baseline](https://github.com/maragudk/s4ql/actions/runs/52903482252) on `fa60bb2c` with 45 mutants, seed 31, and issue updates disabled.

### Why

In run 52035479588, builds took 7,476 of 248,850 worker-seconds, the stage that timed out took 394, and survivors took 216,468 including builds. Cutting a stage can save both its tests and the build of a dependent package.

### What worked

The six reports give the package, layer, and duration of each stage that ran, and the last of those stages made the kill. The samples have 2,076 results between them.

### What didn't work

`gh issue list --label mutation --state all` gave `error connecting to api.github.com`. With network access it found just #179. The local list needed permission to use Go's build cache.

### What I learned

The tests of a dependent package can take most of the time. In the last sample, such stages took 122,984 worker-seconds.

### What was tricky

A package-level constant can act wherever it is used. A switch may evaluate an expression of a case even when its body never runs. A missed counter alone cannot rule either out.

### What warrants review

Compare verdicts by key, and check that a profile of one package or one test cannot rule out another.

### Future work

Measure the change on the same draw and record which later stages have added kills.

## Step 2: Plan by coverage and record each package separately

**Author:** mutation-cost

### Prompt Context

**Verbatim prompt:** See the brief in step 1.

**Interpretation:** Measure each test once, select the tests that reach each edit, and advance only complete packages.

**Inferred intent:** Keep the benefit of later stages where they can catch a mutant, and avoid repeating a package's completed work.

### What I did

The runner builds with counters in the selected packages during planning. It keeps the counters per test, so even the tests sharing a stage can be filtered. CI splits the engine's planted bugs into 32 groups through the same sharding as their tests. The baseline records each group separately. The six reports give the first kills per second by test package and layer. The runner uses that order within the quick tests and within the longer tests. It records stage names for later rounds.

I changed `/internal/sql/mutation/round.txt` and the workflow to name a base per package. A complete run records its selected packages. The planning job resolves their commits once for the draw, the shards, and the merge. The optional `-changed-tests` selects whole packages for changes to their own test files.

### Why

Running a test that cannot reach the edit can cost both a build and minutes of testing. A test of another package can be the only test that calls a function. Its counters must come from that binary.

### What worked

`GOMAXPROCS=4 go test -p 1 -shuffle on ./internal/sql/mutation` passed after the coverage changes. The tiny driver module kills a mutant in the driver check after skipping the root binary. The round tests exercise new, deleted, and unchanged files. The selection before drawing on this checkout grew from 98,415 to 107,196 with changed tests included.

### What didn't work

The first `go test ./internal/sql/mutation -run TestCoverage` gave `undefined: readCoverage`. Before the separate tally, `TestUncovered` reported a score of `50.00%` and marked the listed mutant stale. The first `sh .github/scripts/mutation_test.sh` after adding the resolver gave `syntax error near unexpected token ';;'` in the shell's parsing of a case inside command substitution. Moving the loop into a function fixed it.

### What I learned

The tests of a package occupy different layers for different mutations. A baseline can be shared across them by test name. The old reports lack the names of individual stages within the same package and layer.

### What was tricky

A missing counter is inconclusive. The runner skips a test only if all the lines of the edit have counters and none fired. A switch or select label keeps all tests. The measured times of the planned stages still bound the filtered tests.

### What warrants review

Check the coverage of the sharded planted bugs, the distinction between an uncovered mutant and a survivor, and the choice of bases in `/.github/scripts/mutation-bases.sh`.

### Future work

Compare [the second draw](https://github.com/maragudk/s4ql/actions/runs/52904571808) with the first. A change to a dependent package's tests can still weaken the tests of unchanged code.

## Step 3: Check missed counters and the packages saved by the workflow

**Author:** mutation-cost

### Prompt Context

**Verbatim prompt:** See the brief in step 1.

**Interpretation:** Ask two reviewers to check the decisions to skip work, reproduce their findings, and check the fixes.

**Inferred intent:** A stage that could have killed a mutant must keep its chance.

### What I did

OpenAI gpt-6.3-astra and Claude Opus 5.6 reviewed `fa60bb2c..c16adec2`. Both found the child processes of the shape and SQLite tests and the raw spelling of the package list in an artifact. I kept those tests and made the runner print the expanded, cleaned package list. Both reviewers also spotted the single use of the table of rates. I moved it into the function that orders the stages and fixed the comment on the round parser.

### Why

A parent profile cannot rule out a hit in a child. A package list should refer to the packages of the run that produced it even when a later version adds another package.

### What worked

The test module now checks the two shares of the planted bugs and both dependencies in the saved coverage. The race run passed, as did `GOMAXPROCS=4 golangci-lint run ./internal/sql/mutation`.

### What didn't work

`GOMAXPROCS=4 go test -p 1 -shuffle on ./internal/sql/mutation -run 'TestRunner_run/should_keep_an_evaluated' -v` reproduced Opus's other finding with `Expected "killed", but got "not covered" (type string)`. The first fixture used a panic in the callback and passed. With a normal call instead, the closing line had only a missed counter.

### What I learned

A condition after a function literal can run without entering the callback or the body of the condition. I kept tests for edits from the closing brace through the rest of the statement.

### What was tricky

A listed equivalent on a missed line still raises a coverage finding. I kept that behaviour. An explanation of equivalence alone does not establish that the tests cover the line. A builder can record a package manually after reviewing a genuine unreachable path.

### What warrants review

Verify that the current sample compares the same keys and that no earlier kill disappeared.

### Future work

A new test that re-executes its own binary needs the same treatment as the shape tests unless its children contribute profiles.

## Step 4: Compare all 45 keys in CI

**Author:** mutation-cost

### Prompt Context

**Verbatim prompt:** See the brief in step 1.

**Interpretation:** Measure each version on the same input and check the first kill of every mutant.

**Inferred intent:** Establish what the change saves and whether it misses any previous kill.

### What I did

I excluded the single real-bucket subtest in snapshotcheck and checked that a failing local sibling still kills the mutant. I used the remaining dispatch for [a paired run](https://github.com/maragudk/s4ql/actions/runs/52935437159) of four shards per version, with the two successful plans from runs 52911628350 and 52911184760. The control added only the same subtest exclusion and the stage name in each result to fa60bb2c. The optimized runner was d955a889. I restored the production workflow after dispatch.

### Why

One side needs a new baseline for coverage. Both baselines had the same fingerprint. Drawing 45 keys with seed 31 from the same commit of the engine, core and tests isolated the runner changes from later work on main.

### What worked

All 44 covered edits agreed. Of the 36 kills, 10 came earlier and 26 at the same stage number. Four survived, three failed to compile and one timed out in the same parser test. The uncovered edit removed a required return. The old runner rejected it at compile time. The new one reported the untested line. The [costs by layer](../todo/mutation.md#the-same-45-mutants-before-and-after) include all results. The plans and shards together took 382.82 and 318.70 runner-minutes.

The snapshot fixture passed 50 times under the race detector. After merging c79147d32, `GOMAXPROCS=4 go test -p 1 -race -shuffle on -count=1 ./internal/sql/mutation`, `sh .github/scripts/mutation_test.sh` and `GOMAXPROCS=4 golangci-lint run ./internal/sql/mutation` passed. The selection with changed tests was 105,388 against 96,626 without them.

### What didn't work

The original run 52903482252 stopped at `mutation: the tests of internal/snapshotcheck fail on the code as it is: killed TestRun/should_check_a_database_in_a_real_bucket`. I cancelled the queued repeats 52904571808 and 52905518964 before either ran mutants. The new fixture first gave `Expected "survived", but got "killed"` from the external subtest.

### What I learned

Survivors took 588.6 of 627.5 worker-minutes before, 531.8 of 555.1 after. The tests of planted bugs took 190.4 and 113.1 worker-minutes. The spool mutant reached only nine groups of the 32. The other three survivors reached all of them.

### What was tricky

The fourth dispatch had to cover both versions. Planning separately let me check both before spending it. Runner speeds differ and the last worker can keep a shard busy alone, so the sum of job times and the worker time divided by three answer different questions.

### What warrants review

The self-review fixes in step 3 kept the same kills on the sample. Coverage can still vary, and the sample measured the cuts together. The old reports did not distinguish individual test names within a layer and package.

### Future work

Review the four survivors and the gap in shortened.columns. The engine generator made no first kills in the six samples or this comparison. It is worth measuring on a broader selection before dropping anything.
