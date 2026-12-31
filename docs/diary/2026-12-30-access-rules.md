# Diary: the rules of a statement's access, as one ordered list, and three new ones

The access of a statement follows from the statement and the schema alone, by one ordered list of rules in one place, as a trial that Markus agreed to on 2026-12-30. Three rules come with it: a `min` or a `max` by the end of a key, an `or` by the ranges of one key, and an index that answers alone.

## Step 1: The list, the three rules, and what checks them

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** "Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-access-rules/brief.md and carry it out."
**Interpretation:** The brief asks for the choice of an access as one ordered list in code and in the roadmap, with every statement reading as before unless a new rule applies; for the three rules, each with a proof, tests against SQLite, and exact counts; for an attribute that shows the access; and for models, a profile, planted bugs, and a search of 300,000 statements.
**Inferred intent:** Rules that were added case by case start to conflict. A list with a place for each rule keeps the next ones cheap and predictable, and the three rules remove the largest reads that the profiles of 2026-12-29 showed.

### What I did

I wrote down where the engine chooses an access, and moved the order of precedence into `accessRules` in `/internal/engine/rules.go`. The three rules are entries of it, built in `/internal/engine/ends.go`, `/internal/engine/ranges.go`, and `/internal/engine/used.go`. The core got `core.IndexScan.Ranges` and `core.IndexScan.Columns`. The span and the event of a statement got `statement.reads`. The models in `/internal/sql/stmt/stmttest/` know the rules, the profile `access` draws the forms, and six planted bugs aim at them.

### Why

The choice already came from one function, but its order stood in the control flow. A new rule would have been another `if` whose place nobody had to state.

### What worked

A copy of the old choice, run beside the new one in every test, showed each statement that reads in another way, with no need to record accesses and compare files. It is not committed.

A scan that asks for some columns alone leaves the others without a value, not with NULL. The planted bug `columnsLacking` fails with "internal error: a comparison of a value of kind text with one of kind not set", so a mistake in this rule cannot give a wrong answer.

The profile found faults that my hand tests had not, below.

### What didn't work

The planted bugs first found almost nothing, because an engine with a planted bug never read an index alone. The cause was a real fault: a statement in a text of several had no names, so the rule of the columns did not hold for it, and the same statement read in two ways depending on how it was sent. `TestEngine_reads` pins it, and also a write that a read-only transaction refuses, which had the same gap in `/internal/engine/tx.go`. I found the second by printing a stack wherever the names were missing, over the hand tests.

I ran a test binary without the limit on its cores that the lead had asked for: `export GOMAXPROCS=3` in one shell call does not hold in the next. A process at 467 % showed it. The scripts set it in the command now.

### What I learned

SQLite may read the whole index for an OR of ranges in one statement. A `union all` of one select for each range seeks each, and its ORDER BY has to name the terms by their places.

### What was tricky

NULL at the start of a key. A `min` needs the rows with a value first and those without last, which is two scans, since a select whose rows are all NULL must still see that a row passed when it has a HAVING.

Which rows are read decides which error comes. The models had to learn that the rows after the first of a `max`, and those in no range of an OR, are not tested.

### What warrants review

The order of the list, whether a range of an OR can give a row twice or lose one (`keyOrdered` in `/internal/engine/ranges.go`), and whether a name can be used that the text does not have (`textNames` in `/internal/engine/used.go`).

### Future work

The open items are in `/docs/todo/access.md`.

## Step 2: The review, and what it and the checks found

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** The same brief as in step 1.
**Interpretation:** A review by a Claude reviewer on Opus and by codex on `gpt-6.3-astra`, each finding that matters fixed with a test that fails first, and then the checks again.
**Inferred intent:** The choice of an access touches every read, so faults in it should be found before the merge.

### What I did

Both reviewers read the first commit. I fixed eleven of their findings in `a12337a4d`, and ran the checks of the profile `access` and of the others again.

### Why

Both found the same main fault, independently: beside an OR with one side of `=`, a range outside the bounds around the OR was still read, so a condition could be tested on a row that no plan of SQLite reads.

### What worked

Three narrow questions to codex, on ranges, on reading an index alone, and on whether a value or the data can choose, gave concrete findings. No reviewer found a choice that depends on the data or on a value.

The planted bugs of other features, which I ran although they are not mine, showed what the new rules hid. `maxByLength` was found by 3 of 100 seeds, one by its own violation, since a `max` that reads the end of a key compares nothing. The bug now also reads on from the end, and 100 of 1,000 find it again.

The search ran again after the fixes: 310,000 random statements with five new seeds, on databases with and without each index, gave no difference from SQLite. The engine refused 28,591 of them.

### What didn't work

A reviewer called the map in `lowestValues` needless, and without it the accesses of two runs of one statement were no longer equal, which `TestEngine_ranges` compares. I took the change back.

A run of the profile `aggregates` over 1,000 seeds failed without a planted bug, at seed 15219: "the run reads the rows by a scan of the index REGEXP [...] that covers the statement, and the model chooses a scan of the index REGEXP". A generated table had a column called `1`, and the model took the number 1 of the text for its name. `stmttest.Unnamed` now leaves out numbers, parameters, and blobs.

The driver check failed on writes with an OR on a table with a primary key of several columns: "the model of joins does not hold it: a write to a table whose primary key does not have one column". SQLite judges those of this profile now.

The judge that reads the text of a statement, `/internal/sql/stmt/stmttest/raised.go`, demanded an error for a row that the engine no longer reads: seed 4611686018430588594 of the profile `crossed`, "the engine gives [...] rows [\"0,null\"], and a value of the text has the error \"18/18: string or blob too big\"". It knows the ranges of an OR and the end of a key now.

A simulation of the profile `crossed` with 250 seeds failed at seed 4611686018436993138, with "ESCAPE expression must be a single character () for a LIMIT of 0". The same seed fails on `main`, so it is not of this work.

### What I learned

SQLite's plan for an OR of ranges, "MULTI-INDEX OR", has an order of rows that depends on how the text writes the sides, so the tests take its rows and not its order.

### What was tricky

An update that changes the column by which it finds its rows. By an OR of `=` of one indexed column it can go through the index in one pass, as SQLite does, but by an OR of ranges a changed row could come again, so it keeps the primary key's order.

### What warrants review

`changeOrder` in `/internal/engine/operator.go`, and `inRanges` in `/internal/engine/ranges.go`, which leaves out the rows between ranges that are read as one.

### Future work

None beyond the open items in `/docs/todo/access.md`.

## Step 3: The merge with the cursors and the cheaper writes

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** "main is at 4d97fea4 now: #463 landed [...] Merge origin/main now and resolve: your rules decide the access, the cursor only changes how its rows are handed on, so the three new rules must hold on both paths; check that a read by the end of the key, by the ranges of an or, and by an index alone runs as a cursor where it qualifies, and that statement.reads is set on both paths."
**Interpretation:** Put the three rules into the one place that now reads a table, `scanCursor`, and test both forms of the rows.
**Inferred intent:** No read should lose a rule, or its place in the telemetry, because of how the driver takes the rows.

### What I did

I resolved the five conflicts. `access.scanCount` in `/internal/engine/access.go` gives the scans of points, ranges, and the end of a key by their number, as the cursor asks for them, in place of a sequence. `scanCursor.next` in `/internal/engine/cursor.go` leaves out the rows between ranges that are read as one, `project` tests that a column was asked for, and `indexSteps.next` in `/internal/core/index.go` reads the columns that the scan asks for.

### Why

`scan.rows` is only a loop over `scanCursor` for a table, so one place holds for both forms.

### What worked

`checkReads`, by which the tests of the three rules compare the rows read and `statement.reads`, now runs each query by a cursor and by a loop, so every case of those tests covers both. `TestRows_Next` reads seven more queries, of the three rules, call by call in both forms.

### What didn't work

`go test .` in `/bench` failed with "Expected \"rows_read\": 41895, but got \"rows_read\": 37365": `/bench/testdata/counts.json` came from `main`, whose reads do not know the rules. Written again, it differs from that of `main` only in the operations `last-night` and `dusk-and-dawn` and their sum.

My first form of the test of both forms gave the engine a counter of its own, which `newInstance` replaces by that of the instance, so it counted no cursor: "Expected "7", but got "0"". It reads the counter of the instance now.

No other check failed. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver check passed over all profiles without a new count, and so did 1,500 sequences from fresh seeds. My planted bugs and those of the cursors are found at 1,000 seeds, mine at the rates of step 2. `cursorKeepsSpool` is no bug of the simulation, and `TestRows_Next` finds it.

### What I learned

A `max` by the end of a key is an aggregate without GROUP BY, so it has a cursor of the one row, whose first call runs the loop below it. What the end of the key saves is the same.

### What was tricky

`keyEnd.scans` needs to know every part of the key before it can put the rows with NULL last, so it gives a list where the other scans are made one at a time. A list has at most two scans for each point or range of the statement.

### What warrants review

`scanCount`, `parts`, and `keyEnd.scans`, which were written anew for this merge.

### Future work

None beyond the open items in `/docs/todo/access.md`.

## Step 4: What the run at the nightly's sizes found

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** "Premerge run 52817879206 (the nightly's sizes, all profiles): 179 jobs passed, 17 failed. [...] Read each [...] group them by cause before fixing [...]. For each cause: reproduce locally (one process, GOMAXPROCS=3), show it by a replayed seed, and fix it; where a bug is found less often because rows are no longer read, strengthen the check or the workload rather than lower a floor, and where a floor does move, give the replayed reason beside it."
**Interpretation:** Find out for each of the 17 whether the engine, a model, or an expectation of a test is wrong, with a seed for each.
**Inferred intent:** Nothing is widened to make a run pass before it is shown what causes the failure.

### What I did

The 17 jobs had ten causes, and all of them came from this branch.

- Four jobs recount the files of `/internal/engine/testdata/reached` and of the driver check in full, and 13 profiles had moved.
- One sequence: the judge of errors, `RaisedForm` in `/internal/sql/stmt/stmttest/raised.go`, demanded the error of a row that stands in no range of an `or` around a merged body. It knew the ranges only for an `or` beside the failing condition. `guards` now adds those of the conditions around the body.
- Four jobs, three seeds without a planted bug: `BodyModel.access` in `/internal/sql/stmt/stmttest/bodymodel.go` dropped the forced index for a `max` over a body without a condition whose column is at no end of a key.
- Eight jobs with one planted bug each. Six of the bugs change the access, which the event now says in `statement.reads`, or in `statement.access` because an `or` chooses it, so a seed sees them by an event that was not among the known violations. `countDropLast` and `aggExprFromFirst` change the length of a `randomblob(count(*) + 1)`, and so its bytes.
- `nameTableColumns` stopped its instance. It sorts by a column that the text does not name, a covering scan left that column out, and the spool file refused the missing value. The keys of a sort, of a DISTINCT, and of sorted groups now ask by `asked`, so the statement fails with an internal error and the instance goes on.

### Why

An index that is read alone gives no value for a column that the engine did not ask for. That is a fault of the engine if it ever happens, and it should cost one statement and not the instance.

### What worked

A copy of `main` at 4d97fea4c in my scratch directory, recounted for the 13 profiles, changed no file. So `main` was right, and each count that moved was mine. Replaying a seed with `-bug`, on both trees, told a wrong model from a known violation that was missing.

### What didn't work

I had written in step 3 that the checks passed "without a new count". They pass at the size of CI, which compares with a third of each number, and the numbers themselves had moved. Only a recount shows it.

The test of the columns that a scan did not ask for accepted any error, so a stopped instance passed: "the instance has stopped: local I/O failure: spool file: invalid: a value of kind not set cannot be stored". It now names the error, and runs another statement on the same instance.

`go test -short ./internal/engine/` with `GOMAXPROCS=3` ended by "panic: test timed out after 10m0s", with no test failed. I ran the package in parts, which pass.

### What I learned

A query whose caller takes one row and leaves gives its error to nobody in the simulation, so seed 8852 passes with `nameTableColumns` although the event says `outcome=internal_error`. Other seeds find the bug.

Where a run of `TestSimulation` moved in nearly every count, one to five seeds of 40 to 90 took another course. The simulation drops the index that an open query reads by, and a query that read the table before and reads by an index now has its index dropped too. Seed 4611686018430588330 of `bodyjoins` is one: "the index "teams_g" is dropped while the rows of a query that reads by it are open", where `main` goes on to the next statement. In the others a query gives control between its rows less often, because it reads fewer.

### What was tricky

`raised.go`, `bodymodel.go`, and the engine each know the ranges of an `or`, and each has its own way to say that a condition stands around a body.

The planted bugs of `cte`, `bodyjoins`, `or`, `joins`, `keys`, `aggregates`, and `access` at 1,000 seeds left one failure, `orEager` in seed 7928: `h >= 1 and (s = ? || ? or s > 'a') order by g` reads by `posts_s`, whose ranges the bug has before the first row, and not by `posts_g`, which has the order. That is the same cause as its other new violations, by another attribute, so I added it and ran that bug again.

### What warrants review

The violations that are added in `/internal/engine/simulation_test.go`, each beside its reason, and the calls of `asked` in `/internal/engine/spool.go` and `/internal/engine/distinct.go`. No floor was lowered. The counts of `/internal/engine/testdata/reached` move from full scans to ranges and indexes, and by a few errors of rows that are not read any more; no kind is gone, and one is new.

I recorded two decisions in `/docs/todo/access.md` in the same step, at the lead's request: s4ql runs statements that read a whole table, and an error of evaluation comes only from a row that is read.

### Future work

Record these seeds in the replay suite that `main` has since 9843f892, at the next merge.

## Step 5: The merge with the replay suite

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** "Now merge origin/main (7aa38316, with #466 and #464), run the replay suite and add your seeds, follow TestJobs and TestReachedFiles, push, add two lines to the report, and wait again: I start CI and the full premerge on that head at once."
**Interpretation:** Merge, and record what failed in the premerge so that it is replayed from now on.
**Inferred intent:** None of the 17 failures should come back unseen.

### What I did

I resolved two conflicts. `main` had moved the scope of a planted bug's violations into `simulationBugs` in `/internal/engine/simulation_test.go`, so the scope of the profile `access` moved there too. In `/internal/sql/stmt/stmttest/profile_internal_test.go` the digest of `keys` is that of `main`, and that of `access` is mine. I added 45 records of run 52817879206 to `/internal/engine/testdata/replays.tsv` with `go run ./internal/testshard/replay add 465 52817879206 <reason>`.

### Why

The logs of the failed jobs give the seeds, so the command and not I decided what to record.

### What worked

The suite passed on the merged tree before I added a record, so no record of `main` had to be retired or marked, and each mark of a statement that is absent still holds.

### What didn't work

Two of the four logs of the `cte` control name the same seeds, and the command refused them: "replay: duplicate replay TestSimulation_plantedBugs/cte/default/-/once/5596".

### What I learned

The command records every failure as active. Seed 8852 of `nameTableColumns` finds nothing since its instance no longer stops, so I set it to `miss`, with the cause in its reason.

### What was tricky

The moved scope: git marks the conflict at the old place, and taking the side of `main` there drops the scope of `access` without a word.

### What warrants review

The record of seed 8852, the only one that is not active.

### Future work

None.
