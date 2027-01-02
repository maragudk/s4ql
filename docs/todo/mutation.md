# Mutation testing

What is open in the rounds of mutation testing, and the survivors that no one has worked through. How a round runs is in [the README of the runner](../../internal/sql/mutation/README.md).

## The cost of a round, 2026-12-31

In [the sample of 2026-12-27](https://github.com/maragudk/s4ql/actions/runs/52035479588), builds took 7,476 of 248,850 worker-seconds. Survivors took 216,468 seconds including builds. The runner now uses coverage on the unchanged code to skip tests that missed the edit. That can save the build too. If no test remains, the report lists a coverage gap separately and excludes it from the score.

The runner orders quick stages and longer stages separately by first kills per worker-second, highest first. The six [sample reports](../../internal/sql/mutation/round.txt) gave 2,076 results and 1,486 first kills. They identify the test package and layer only, so [the rates](../../internal/sql/mutation/baseline.go) group stages that way. The corpus, mutants, LALR automaton, and shape check made no first kills in those samples. All four did in [the earlier parser round](../../internal/sql/mutation/README.md#results). We kept every layer. New reports record stage names too.

Each package now has its own base. A full round of one package can advance that package alone once every mutant has a result and someone has resolved every finding. Samples leave all bases in place.

### The same 45 mutants before and after

[Run 52935437159](https://github.com/maragudk/s4ql/actions/runs/52935437159) compared the same 45 keys drawn from 98,415 with seed 31. The plans had the same code fingerprint. [Planning before](https://github.com/maragudk/s4ql/actions/runs/52911628350) took 102.02 minutes on `fa60bb2c` with stage names added and the external bucket subtest excluded. [Planning after](https://github.com/maragudk/s4ql/actions/runs/52911184760) took 76.38 on `d955a889`. The shards took 280.80 and 242.32 runner-minutes in total, bringing the cost with planning **from 382.82 to 318.70 runner-minutes**. We measured the changes together, and runner speeds vary.

The table divides worker-minutes by three to show runner-minutes with all three workers busy. It excludes planning, setup, and idle time.

| Work | Before | After |
| --- | ---: | ---: |
| Builds | 8.38 | 7.12 |
| Simulation | 109.66 | 88.26 |
| Of which, engine planted bugs | 63.48 | 37.71 |
| Hand-written | 52.89 | 51.85 |
| Generator | 28.21 | 32.64 |
| Fuzz seeds | 7.56 | 4.75 |
| Other packages | 2.32 | 0.40 |
| Corpus | 0.04 | 0 |
| Mutants | 0.06 | 0 |
| LALR automaton | 0.01 | 0 |
| Shape check | 0.03 | 0 |
| **Total** | **209.16** | **185.02** |

Both runs killed the same 36 mutants. The new runner needed fewer stages for 10 and the same number for 26. The same parser mutant timed out, four engine mutants survived, and three mutants failed to compile in both runs. Only one result changed. Removing a required return in `shortened.columns` in `internal/engine/body.go` failed to compile before. No test covered it in the new plan, so the runner reported `not covered` without building it.

After merging `main` at `c79147d32`, the selection held 96,626 mutants. At 185.024 runner-minutes per 45 mutants plus one plan, a full run would take **about 397,000 runner-minutes** with three busy workers per runner. The estimate depends heavily on just four survivors.

## The round over the snapshots, 2027-01-01: `snap-format`

[Run 53119684910](https://github.com/maragudk/s4ql/actions/runs/53119684910) took the declarations of `internal/core/snapshot*.go` that had changed since 1821c3a5. This is what it showed in `snapshot.go` and `snapshot_open.go`, the write and the load of a snapshot and the open from one. Of their 552 mutants, 63 survived, no test covered 24, 10 have no result, and 18 timed out. None of the 97 open ones showed a fault.

- **47 are killed by a test now.** The tests were thin where the cache fails during a load: a read of it, an error in the middle of a part, a rollback that fails, and a cache that cannot be read again after the rows pushed the schema out of memory. They did not look at what the error of a load names, and lost the lease at one point of the load only.
- **20 stood in code that is gone.** The load checked the kind of its error before a function that checks it, forgot the schema twice where the next transaction reads it anew, and asked whether a transaction had ended that the rollback after it finds ended. The write refused an empty log that the format refuses too, and read its header and its tables in two steps with a check each.
- **30 are equivalent** and listed: 9 are code of planted bugs, 10 are errors of SQLite that come only for want of memory, 6 are an order of the attributes of an event, and 5 are work or orders that change nothing. 2 of the 30 had an entry before, and the code that changed has 1 more, the order of two joined errors.
- **Of the 18 that timed out, 6 can only hang:** they make a loop without an end of the reader of a part, or leave a mutex locked. 10 tried a load again for ever in the time of the bubble, where no clock of the machine bounds it, until the memory limit ended them: of a snapshot that cannot be used, of a cache that another instance had filled, or with a transaction left open. The hand tests of the core now wait for an hour of that time at most until an instance serves, so such a load fails them within seconds. 2 skipped the load and called it done, which fails at once now too.
- **428 mutants of `snapshot.go` were not in the round,** because `-since` leaves out declarations that did not change after 1821c3a5. The merge of `snapshotHeader` and `snapshotTables` into `beginSnapshot` took 10 of them away, and [the next round](#the-round-over-every-declaration-of-the-snapshots-2027-01-02-snap-rows) took up the other 418, but for one that `equivalent.txt` listed.

## The round over every declaration of the snapshots, 2027-01-02: `snap-rows`

[Run 53213368321](https://github.com/maragudk/s4ql/actions/runs/53213368321) took every declaration of `internal/core/snapshot*.go` at 72f46163, without the 61 mutants that `equivalent.txt` lists and the 68 whose key names a field of the planted bugs, among them the write and the load of the rows, which no round had run. Of 1,436 mutants, 1,068 were killed, 51 timed out, 267 did not compile, 44 survived, no test covered 4, and 2 have no result. None of the 50 open ones showed a fault.

| What they would break | Mutants | A test | Gone | Equivalent |
| --- | ---: | ---: | ---: | ---: |
| A part that cannot be written: a refusal of its writer, a spool file that fails or cannot be created | 12 | 8 | | 4 |
| The number of rows in the head, for a table without rows | 2 | | 2 | |
| A table that is gone in the middle of the load that created it | 6 | | 6 | |
| A load into a cache that something else has changed | 2 | 2 | | |
| A second snapshot while one is being written | 1 | 1 | | |
| Code of planted bugs | 27 | 1 | 2 | 24 |
| Together | 50 | 12 | 10 | 28 |

- **Two checks were dead and are gone.** The load asked whether a table that it had created was still there, within one transaction. `considerSnapshot` asked twice whether a snapshot runs. It asks once now, after it has read what the log holds, and asks there too whether any is still tried, which it did only before. So a commit that is made while a snapshot is written, or after the store has refused one as too large, reads one more row of the cache.
- **The head of a snapshot now always says how many rows a table has.** It left the field out for a table without rows, which a reader takes for 0 too. Such a snapshot gets another name from this build than from one before it.
- **An entry of the list was wrong.** It called the swap of `snapshotNoIndex` and `snapshotNoUnique` in `PlantSnapshot` equivalent, and `internal/snapshotcheck` tells the two apart. It now tells `snapshotNoDefault` and `snapshotNoForeignKey` apart too.
- **The round says nothing about the 61 entries of these files,** because it left the listed mutants out (`listed` was false). A run would with `run` at `^internal/core/snapshot`, `listed` on, `since` at `all`, and `sample` at 1.
- **Of the 51 that timed out, 8 are in the declarations that are new, and a hang is right for them.** 5 write the same row of `writeSnapshotRows` again for ever. 3 leave a planted bug out, so that its test runs every seed in vain until the limit. 5 others, of `snapshotLoad.run`, should have failed after #485 and did not: one test of `TestSpans` still waited without the limit of an hour for an instance that tries a load for ever, and it has the limit now.
- **A new test compares an instance that opened from a snapshot with one that applied the log,** at the limits of every type, with rows that fill a batch or a part up to a byte under its size, to the byte, and to a byte over, with a table without rows, and with a hundred tables. No survivor needed it.

## Open in the runner

- **Four engine survivors from the paired run need review.** In `spool.go`, `groupResultRecord.check` changed `>` to `>=`. In `upsert.go`, a condition in `upsert.upsert` became `false`. In `correlated.go` and `telemetry.go`, conditions in `sharedName` and `report.readsBodies` (`#2`) became `true`. The spool mutant ran 9 of the 32 groups of planted bugs. Each of the others ran all 32.
- **Most mutants have yet to run.** On 2026-12-27 the default filters left 89,220 mutants of changes since 8c53a53f. The seven samples covered different commits and selections. Their survivors are worked through, and every package still counts from 8c53a53f. One older change also needs a run. Commit b94fbe2a added `core.DB.CloseCache` before that base, and no round has tried removing its one call.
  - **The sample of 2026-12-27,** [run 52035479588](https://github.com/maragudk/s4ql/actions/runs/52035479588), drew 300 mutants of every package: 206 were killed, 1 timed out, 56 did not compile, 34 survived, and 3 have no result. Of the 34, 21 are killed by a test now, 3 stood in code that is gone, and 10 are equivalent and listed. None was a fault of s4ql. The score of the sample was 86%.
  - **It cost 1,756 runner-minutes,** 66 of them for measuring the tests. The survivors took 87% of the time of the mutants: one takes 100 minutes of a worker at the median, and a killed one 26 s. A sample that runs out of time can miss the slowest survivors and understate the cost of a full round.
  - **The review resolved all 34 survivors of that sample.** The review ran the listed mutants against statements and found five entries of `equivalent.txt` with a wrong reason, so an entry is worth such a try before it is written: a call that stops in the middle, the event of the statement, and the limit of a spool can show what the rows do not.
  - **The sample of 2026-12-31,** [run 53056376653](https://github.com/maragudk/s4ql/actions/runs/53056376653), drew 300 of the 34,073 mutants of the declarations that had changed since 1821c3a5: 196 were killed, 5 timed out, 53 did not compile, 29 survived, no test covered 4, and 13 have no result. Of the 33 survivors and uncovered mutants, a test now kills 11, 4 stood in code that is gone or changed, and 18 are equivalent and listed. One of the 4 showed a fault: a body with a window function refused a row of a length that the same select alone answers. The review of its fix found a worse one in the same check, which left out the value of a subquery. The score of the sample was 87%.
  - **The survivors stood in new code.** `core/snapshot_task.go`, `engine/ranges.go`, and `engine/window.go` had 3 each, and `core/snapshot.go`, `engine/body.go`, `engine/insertselect.go`, `engine/join.go`, `engine/operator.go`, and `engine/spool.go` 2 each. `operator.go` had 34 with a verdict and the others 4 to 7, so its 2 say little. A full round would do best with `snapshot_task.go` and `snapshot.go` of the core (878 mutants of the selection), then `ranges.go` and `window.go` of the engine (1,398), and then `spool.go` and `join.go` (1,134).
  - **The 13 without a result ran out of their shards' 4 hours.** They belong to 5 of the 10 shards. 8 were running when the time ended and 5 had not started. A survivor ran for 141 minutes at the median and for up to 203. All stages of a mutant of the core or the engine take 208 to 224 minutes on the unchanged code, and the longest single stage 42, so each stage would finish, and a mutant that starts with its shard too, but not one that starts half an hour later. Three mutants of shard 8 kept its workers for 3 to 4 hours, and 5 waited behind them. More shards of fewer mutants would finish them, or a longer budget, which stays below 5 hours.
- **Timeouts count as kills.** They raise the score and count toward the sample size in the summary’s bound on unexplained survivors. The summary lists them separately. The sample of 2026-12-27 had one, an endless loop.
- **Builds still run per mutant.** The runner builds a test binary once per test package that the mutant reaches. Sharing a build across mutants would require each edit to type-check alongside the others and a comparison of verdicts on the same tree. The saving depends on the package. On 2026-11-26 the 15 mutants of the root's `filelimit_unix.go` spent 26 of 41 s on builds for kills and 44 of 98 s for survivors. Compiling the changed package separately before building its tests cost 17% more overall (164.7 s against 140.5 s).
- **Coverage can vary between runs.** Timing and map iteration order can lead a test down another path after planning. A single profile can then rule out a test that would have killed the mutant. The runner keeps known tests that call the code in child processes, which the parent's counters miss. Check new tests that launch child processes for the same gap.
- **Weaker tests can still escape a round.** With `-since`, the optional `-changed-tests` selects whole packages whose own `*_test.go` files changed, before sampling. It misses changes in dependent packages and test data. To check unchanged code after such a change, select the affected package with `since=all` in CI. A full round with the default `changed_tests=false` can also advance the base past a test change.

## `snap-task`: the task that writes a snapshot, 2027-01-01

[Run 53119684910](https://github.com/maragudk/s4ql/actions/runs/53119684910) ran over `internal/core/snapshot*.go` at 0b22137e. This is what it showed for `snapshot_task.go`, whose every declaration it took: of 573 mutants, 327 were killed, 28 timed out, 98 did not compile, 82 survived, no test covered 18, and 20 have no result: 8 of the 16 that the round names, and 12 in code of planted bugs, which it leaves out. All 120 that were left are worked through: 80 have a test now, 7 stood in code that is gone, 4 do not compile, and 29 are equivalent and listed. One of each group of mutants that a test kills was planted, and not every one. None was a fault of s4ql.

- **Two pieces of code were dead and are gone.** `readHead` handled a manifest that names no snapshot after one that did, which nobody writes. `renew` asked for the lease beside asking whether the instance serves, which needs it.
- **Two checks look dead and are not.** `considerSnapshot` asks early whether a snapshot runs or none is tried any more, and `begin` whether the instance serves, and both are asked again later. The first saves a read of the cache after each commit, and the second a request for the head of the last snapshot. The second has a test. The first has one for the half that says that none is tried any more, and the other half is listed as equivalent.
- **The last dead check went with the merge of `snap-format`.** `lastSnapshotOf` passed on an error for a commit that is no name. Every head that it gets comes from `format.ReadSnapshot` or `format.WriteSnapshot`, which both refuse such a commit, as `internal/format/snapshot_test.go` checks. It has no error now.
- **The thinnest part was the naming.** A snapshot said it was named when an earlier renewal without an answer had landed in place of its own, and no test saw it. Nor did one see when the renewal is sent again, that the loss of the lease drops the snapshot also when the lease comes back, or that nothing is sent while a commit's outcome is unknown, while a commit holds the manifest, or after a close. `TestDB_Snapshot_publish` holds these now.
- **Of the 28 that timed out, a hang is right for most.** 11 leave a mutex locked, 2 panic while they hold it, and 10 wait for nothing in a loop, in which the fake clock of a test stands still. The other 5 went over the memory limit: they send renewals to the store in a loop without a pause. A test of `TestDB_Snapshot_lease` now gets no answer after 100 requests, so that 2 of these 5, and 3 without a result that do the same, fail it in less than a second. The other 23 took 8.5 minutes of a worker each, 3.3 hours together.
- **The list of symptoms of the planted bug `snapshotUnpinned` may be too short.** With one more yield in the task, which was tried and left out, 1 of 200 seeds (162) found the bug as `names a snapshot that is not whole: the table "T0": row 1 is not after the one before it in the order of the key`. On the code as it is, 200 of 200 seeds find it by the two symptoms that are listed.
