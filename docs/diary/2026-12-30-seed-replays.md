# Diary: Replay failed seeds and pin rare kinds

## Step 1: Requirements

**Author:** seed-replays

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-seed-replays/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Recover failing runs from the diary, pull requests, and logs. Replay them in CI, pin the 49 kinds of /docs/todo/ci.md through the checks that count them, and report when each check last found a fault.

**Inferred intent:** Catch a regression before the next night and measure what the larger samples buy.

### What I did

Read the spec, the project's rules, and the brief. Located the failed nights and premerge runs and read pull requests #446 through #458.

### Why

The brief leaves the sizes, draws, rules, and models untouched while other branches change them.

### What worked

The pull requests distinguish a control that exposed an engine fault from one that exposed a faulty expectation.

### What didn't work

`gh repo set-default --view` gave `X No default remote repository has been set.` With `-R maragudk/s4ql`, `gh run list` gave `error connecting to api.github.com` until run with network access.

### What I learned

#458 changed which statements a seed draws. Old runs need a way to say when their example is gone.

### What was tricky

A seed of a planted bug can fail without its bug. That is a control failure.

### What warrants review

Check each pinned kind against the original tally and each replay against the original test.

### Future work

Measure the examples before proposing any changes in size.

## Step 2: Replays, pinned examples and the last failure of a check

**Author:** seed-replays

### Prompt Context

**Verbatim prompt:** Same request as step 1.

**Interpretation:** Recover the seeds of earlier failures, preserve coverage of the rare kinds through the existing comparisons, and measure what the checks find.

**Inferred intent:** A full nightly run should have a lasting benefit when it finds something.

### What I did

Added 537 records from the failed nights (279), premerge (239) and the diary (19), keeping a single entry per test, profile, workload, bug, mode and seed. The 523 engine cases include 57 differential sequences, 31 simulations and 435 planted-bug cases, of which 52 were controls. The 14 core cases include seven controls. The replay uses the same checks for a listed symptom as the original test. The first shard of sql-engine runs both packages.

To add a failure from the engine or core, run `go run ./internal/testshard/replay add 458 52579988261 'A missed overflow' < failure.log` with the fixing PR, run number (or local), and reason. For a log without a timestamp, give the failure date as YYYY-MM-DD after the reason. Give it the failing test's output. It refuses a duplicate. The findings command reads the concatenated output of `gh run view <run> --log` on standard input and reports the last day each named check failed. A dash means no failure in that input. A failed comparison can expose a mistake in the check itself. Expected detections, timeouts and failed builds alone do not count.

### Why

A seed identifies the draws only for a given generator. Each replay with a digest checks whether any statement still has that text, ignoring the simulation's attempt number. The file marks a changed draw with !. It keeps the old digest for later checks.

### What worked

With four workers and the race run on the same machine, `go test -count=1 -parallel 4 -p 1 -run '^TestSeedReplays$' -json ./internal/engine ./internal/core` took 107.617s and 1.846s in the tests. Of 459 recorded statements 352 were still drawn and 107 were absent. The other 78 records had no usable SQL.

### What didn't work

`gh run view 49701093177` gave `log not found: 153098352131`. Run 51491269048 named only TestDifferential. For some older runs the fixing PR follows from the integration history. The first `make lint` found `time.Now reads the real clock; use host.Host.Wall or host.Host.Monotonic`. Using the production host then gave `host.New makes the production host; run on the host.Host that the code is given`. The command now takes the date of a local failure as an argument.

### What I learned

The ordinary run needs to include each pinned example outside its sample, once. A separate hand test checks the tally of the individual seed. I collected the tallies of all seeds of the twelve samples and checked the smaller sets plus those examples against the shared floors. Of the original 49 kinds, 48 still exist. The last, `groups: partial ORDER BY pin backward`, went away with the directions in #458.

| Check and sample | Raised to former | Extra seeds | Estimated saving per CI run, core-seconds |
| --- | --- | ---: | ---: |
| Differential limittext | 120 to 80 | 3 | 16.5 |
| Simulation hammer/limittext | 90 to 40 | 4 | 38.7 |
| Differential forward | 160 to 120 | 9 | 49.3 |
| Transactions forward | 200 to 160 | 2 | 37.7 |
| Simulation hammer/forward | 80 to 40 | 9 | 56.0 |
| Driver forward | 250 to 150 | 15 | 239.6 |
| Transactions uniqueorder | 120 to 80 | 1 | 13.5 |
| Simulation default/bodyanswers | 70 to 40 | 1 | 33.1 |
| Simulation hammer/keys | 100 to 40 | 1 | 46.1 |
| Simulation hammer/windows | 90 to 40 | 2 | 48.1 |
| Simulation hammer/addcolumn | 90 to 40 | 0 | 75.3 |
| Simulation hammer/aggregates | 100 to 25 | 0 | 197.5 |

I prorated each profile's race, sanitizer and plain costs in testdata/costs.tsv by its drop in seeds. The estimate includes other workloads of the profile in the denominator, the smaller samples under race and the sanitizer, the doubled aggregates sample, and the extra pinned seeds on full runs. It compares sizes with the same hand tests on both sides. The 65 hand tests themselves cost an estimated 46.5 core-seconds per CI run. A nightly uses 400 as the differential base and 100 per simulation cell, so changing multipliers would save about 87 and 259 core-seconds on differential limittext and forward. Changing the default cell sizes does not shorten that nightly simulation.

### What was tricky

A statement can recur after the data, schedule or earlier statements have changed. In 63 records the bug no longer showed. They still run clean and with the bug, and a panic or an unlisted detection fails. Six other records lost the combination of bug and profile. They run clean. New records require detections by default.

### What warrants review

Check the reduced tallies again after the other branches change the draws. Run TestPinnedExamples to see which examples no longer witness the kinds.

### Future work

The lead decides the sizes after integration and measures the time of the replay step in CI.

## Step 3: Review the replays

**Author:** seed-replays

### Prompt Context

**Verbatim prompt:** Same request as step 1. "From now on run one test process at a time, with GOMAXPROCS=3 in its environment (for go test and for a test binary alike; also go test -p 1), and no -count above 20 for a whole package."

**Interpretation:** Apply the new process limit to all remaining tests.

**Inferred intent:** Leave room for the other builders.

### What I did

Claude Opus 5.6 and OpenAI gpt-6.3-astra independently read 1d99c639. Both checked that the pinned seeds reach the original comparison code. Both found that a seed that gave two traces could pass if it ran just once, and that defaults would always report changed SQL. A replay now repeats a trace failure as often as its original check did. The defaults check offers each statement it runs to the digest comparison.

### Why

A clean result cannot by itself reproduce a failure of determinism. A digest must be of the statement that failed.

### What worked

A failure with no quoted statement no longer borrows the last digest of its seed. A quoted name followed by a quoted argument in the trace no longer takes the place of the failing statement. Cases of a workload in the same mode share one address for the cache of clean runs.

### What didn't work

`GOMAXPROCS=3 go test -p 1 -run '^(TestReplayDefaults|TestSimulationFailures|TestFailures)$' ./internal/testshard/replay ./internal/engine` first gave `Expected "trace", but got "both"`, `Expected "-", but got "3cf988cc782b44bc24ceb17e"`, and `undefined: differentialDefaultsSeen`. These tests now pass. I interrupted the earlier race run after the change of process limit (`signal: interrupt`) and started it again with three cores.

### What I learned

The ordinary CI replay cannot faithfully reproduce an instrumented build. The importer refuses a replay command with -asan or -race.

### What was tricky

In a verbose run the failed subtest follows its diagnostic. Without -v it can precede the diagnostic.

### What warrants review

The results of the race runs and the measured cost of CI's new step.

### Future work

After a few integrations, compare findings to the cost files over the same runs.

## Step 4: Final checks

**Author:** seed-replays

### Prompt Context

**Verbatim prompt:** Same request and process limit as step 3.

**Interpretation:** Verify the final cases serially under GOMAXPROCS=3.

**Inferred intent:** Check repeatability without crowding the other work on the machine.

### What I did

Ran the new tests under `go test -p 1 -race -count=20`. Ran `go test -p 1 -count=1 ./internal/testshard/...`, TestJobs, both TestReachedFiles, the engine tests of clean runs and night shares, `make test-changes` and `make lint`.

### Why

The control cache and the pinned comparisons share code with the full checks. Each replay should give the same result under load.

### What worked

All passed. The twenty engine passes took 4,912.425s, with 7,040 instances of the original SQL and 2,140 changed, the same split each time. The final plain run of `go test -p 1 -count=1 -run '^TestSeedReplays$' ./internal/engine ./internal/core` took 59.954s and 1.397s on this machine.

### What didn't work

After the lint failure in step 2, `go test -p 1 -run '^TestAddLocal$' ./internal/testshard/replay` gave `Not true` before the importer required the date of a local log. It now passes without a clock.

### What I learned

Record the failure date when importing a saved log, even if it is imported much later.

### What was tricky

The driver checks run in the separate module at /internal/sqlite/crosscheck. From the repository root Go reported `main module (maragu.dev/s4ql) does not contain package maragu.dev/s4ql/internal/sqlite/crosscheck/drivercheck`.

### What warrants review

CI will supply the measurement on a runner. No workflow was started here.

### Future work

Recheck pins when a profile's draws change.

## Step 5: Merge #463

**Author:** seed-replays

### Prompt Context

**Verbatim prompt:** "Merge origin/main, run your replay suite and the pinned examples on the merged tree (one process, GOMAXPROCS=3), and for each record that changed say why (a bug removed, a symptom renamed, a seed that draws another statement) and mark or retire it by your own rules; no record is edited to pass without its cause."

**Interpretation:** Compare every record before and after the cursor and write changes.

**Inferred intent:** The next integration should inherit only verified replays.

### What I did

Merged 4d97fea4c as ce6d337a5. Ran TestSeedReplays, TestPinnedExamples and TestReplayDefaults serially with `GOMAXPROCS=3 go test -p 1 -count=1 -json`. Compared each named replay with the earlier run, including its SQL digest match and whether the planted bug was detected.

### Why

A changed schedule can affect which statements run even if a generator stays the same.

### What worked

All 537 replays and 65 pins passed. No record changed. The 352 original, 107 changed and 78 unknown statements belonged to exactly the same seeds, as did the 63 misses. TestJobs and both TestReachedFiles passed.

### What didn't work

As expected, `go test -p 1 -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 4611686018427413112 -workload default -bug renamedEntryKept -once=true` failed with `changes 0 rows in SQLite, and its caller was told 4`. Its clean control passed.

### What I learned

#463 added a width error to the list for renamedEntryKept. The recorded seed still gives the earlier row-count violation on statement 93. No core record uses keysLeft, the other bug whose symptoms changed.

### What was tricky

Comparing totals alone could have hidden two records changing in opposite directions.

### What warrants review

No fixture, floor, or symptom changed on this branch for #463.

### Future work

Compare each record again after the next integration.
