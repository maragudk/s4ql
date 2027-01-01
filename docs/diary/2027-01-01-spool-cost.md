# Diary: what sums and spools cost

A sum of reals with an order in its call held a clone of every value in a read spool, and a `distinct` opened a temporary SQLite database for each statement. This is the record of cutting both, without a change to any answer.

## Step 1: Read the code, and choose what to cut

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: what sums and spools cost
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/spool-cost`, on the branch `spool-cost`, new from `main` at c3549db3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/spool-cost/` only; delete only that. Other builders work on this machine (one on the core's `readRow`, the scan's buffers, and the per-row context check (leave those alone), one on the generated checks' shares of forms): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`), and, before every push, the tests of the root package and of `internal/sql/mutation`. You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Where things stand: `bench/results/2027-01-01-ca121517-*` (read `bench/README.md`), and `docs/todo/statement-cost.md` for what the earlier rounds cut and how each was proven (commit objects hashed before and after, counters, Linux profiles by `make bench-profile`). Times on this machine are for orientation only, since it is not idle: measure with the suite's counters (objects, bytes, calls into C per operation) and the profiles' shares, before and after.
>
> ## Build
>
> In the Linux profile of `main` at ca121517, **`engine.(*orderedSums).add` with its callees is 37 % of the CPU of `totals` and 21 % of `by-pier-and-weather`;** in `totals` that includes `ReadSpool.Put` at 20 %, of which `proto.Size` is 13 %, and `cloneValues` at 12 %. And from `docs/todo/statement-cost.md`, "Open": **a `distinct`, and the rows of a body in the order of their arrival, still open a temporary SQLite database for each statement,** about 60 µs, because `ReadSpool.Held` and `ReadSpool.Replace` find an equal row by that database's index, and the buffer in Go has no such index.
>
> 1. **Ordered real sums** (read why they exist first: `docs/todo/aggregates.md` and pull request #453: a sum of reals is computed in a fixed order so that it does not depend on the order of reading): measure what `add` does per row, then cut: no spool and no clone for a sum that needs none (integers only so far; a single real; a sum whose order of reading is already the fixed order), values kept in a compact form in memory up to the budget without encoding each row (`proto.Size` per row is the cost of an encoding that is only needed when the spool leaves memory), one clone at most. **The sum must stay bit for bit what it is today** for every order of reading: the checks of #453 and its planted bugs are the judge, and they must still run both below and above the memory budget (say the shares).
> 2. **`distinct` and a body's rows in memory without a temporary database,** up to the budget: an index in Go over the buffered rows (a map by the encoded key, or what fits) for `Held` and `Replace`, and the temporary database only when the buffer overflows its budget, with the same answers on both sides of the boundary (equality of values is the dialect's: text by its collation, reals and integers that compare equal, NULLs, blobs; `distinct` over rows that tie on both zeros: read `docs/todo/distinct.md` and `negative-zero.md`).
> 3. Planted bugs: a sum that takes the order of reading; a sum that loses a value at the boundary of memory and spool; a `distinct` that treats two equal values as different (1 and 1.0, two texts equal under their collation) or two different ones as equal; a row lost or given twice when the buffer overflows; each found at 1,000 seeds by more than one in twenty by its own violation, controls clean. Every generated profile that has these forms must run both sides of the budget (a small budget in a share of the runs, as the spools' checks do today).
> 4. No answer, error, or telemetry changes (`statement.spool_rows`, `statement.spool_bytes`: say what they count now for rows that never leave memory, and keep the documented meaning or correct the document in `docs/todo/aggregates.md`), and your own search of 300,000 statements with sums, `distinct`, and bodies against SQLite.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-spool-cost/report.md`, under 350 words: what `orderedSums.add` cost per row before and what it does now; which sums need no spool; how `distinct` and bodies find an equal row in memory and when the temporary database opens; objects, bytes, calls into C per operation and the shares before and after for `totals`, `by-pier-and-weather`, `fullest-days`, and the operations with `distinct` or a body; the shares of generated runs on each side of the budget; the search's numbers; the planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Cut what a sum with an order, a `distinct`, and the rows of a body cost while their rows fit in memory. The answers, the errors, and the counts stay, and the checks run on both sides of the budget.
**Inferred intent:** Bring the aggregates of the benchmark suite nearer to SQLite without giving up that a sum of reals is the same in the last bit under every plan.

### What I did

I read `/internal/engine/callorder.go`, `/internal/core/readspool.go`, `/internal/core/spoolbuffer.go`, pull request #453 in `/docs/todo/aggregates.md`, and the profiles of ca121517. For each row, `orderedSums.add` cloned the key and the value, built a row of protobuf values, computed the encoded size of that row with `proto.Size`, and put it in a read spool, which sorted the clones by a comparison of protobuf values.

I chose three cuts. A sum whose rows come in the order of its call holds nothing. Any other sum holds plain Go numbers and keys. A spool in Go finds an equal row by a map.

### Why

In the two operations of the suite that the brief names, the rows already come in the order of the call: `avg(late order by day, number)` reads the primary key `(day, number)`. The sort was pure cost there.

### What worked

The access of a scan already says which key it reads in and which columns it holds to one value, and `delivers` already decides whether such a key gives an ORDER BY. The test for a sum is the same one, with the terms of the GROUP BY held to one value too.

### What didn't work

Nothing was built in this step.

### What I learned

The size that a row counts against `SpoolLimit` is the size of its encoding, so the encoding can go only if the size is computed without it. `encodedSize` in `/internal/core/readspool.go` does so, and a test compares it with `proto.Size`.

### What was tricky

A zero of a real whose sign is open carries a mark in an unknown field of its protobuf value, so the size of a real is not always the same.

### What warrants review

`build.comesInOrder` in `/internal/engine/callorder.go`: a wrong yes there gives another last bit, and no error.

### Future work

None from this step.

## Step 2: Build the three cuts

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Items 1 and 2 of the brief, each with hand tests against SQLite.
**Inferred intent:** The same answers from less work.

### What I did

In `/internal/core` I added `NumberSpool` (`numberspool.go`), a read spool of numbers whose rows in Go are plain values, and an index to the buffer of `ReadSpool` (`spoolbuffer.go`), so that `Held` and `Replace` work in Go. `encodedSize` computes the size of a row without its message.

In `/internal/engine`, `build.comesInOrder` decides whether the rows of a group come in the order of a call, and `orderedSums` then adds them as they come. Otherwise it puts numbers into a `NumberSpool`. `distinct.go` uses the buffered spool for both of its orders.

### Why

With the order already there, a spool only gives back what it was given. Where the order is not there, a row needs a number and its key, and no protobuf message.

### What worked

For a statement over 391 rows, `totals` went from 7,978 objects to 2,491, and a `distinct` with 391 different rows from 9,839 calls into C to 808.

### What didn't work

The first run of the engine's tests failed in `TestSeedReplays` with `panic: runtime error: index out of range [6] with length 5` in `callOrder.short`. The function looked the position of a term up in the columns of one table, and the rows of a join have those of every table. My hand tests had no order by a column of the second table that leaves rows tied. `select sum(w.t order by w.f) from t join w on w.t = t.k` showed it, and is in `TestEngine_callOrder` now.

### What I learned

A replay of an old seed is a cheap first test. It found in seconds what the hand tests had missed.

### What was tricky

The heap of a `distinct` under a limit swaps its rows, so the index must follow every swap, and must name the first row of a key where a key is there twice.

### What warrants review

`spoolBuffer.Swap`, `push`, and `Pop` in `/internal/core/spoolbuffer.go`, and `build.comesInOrder`.

### Future work

`build.comesInOrder` does not count a column that only a filter holds to one value, so such a sum still sorts.

## Step 3: Planted bugs, the two sides of the budget, and a search

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Items 3 and 4 of the brief.
**Inferred intent:** Show that the checks would see a fault in the new code on either side of the budget.

### What I did

I planted six bugs and registered them in `/internal/engine/simulation_test.go`: `callOrderTurned`, `numbersSpillLoses`, `spoolHeldBits`, `spoolHeldHash`, `spoolSpillLoses`, and `spoolSpillTwice`. Their rates are in `/internal/engine/README.md`.

I counted the sides with counters in a copy of the tree. In 60 sequences of each profile, 13,319 of 32,009 groups with a held sum and 14,502 of 29,825 spools that looked for an equal row were in a database.

A search ran 300,000 generated statements at seeds 1000 to 1999 with sums, `distinct`, `union`, bodies, and writes, under random indexes, forced paths, and six sizes of the buffer. I ran it on `main` as well and compared the files of all answers with `cmp`.

### Why

The brief asks for both sides, and a sum that is wrong in its last bit gives no error.

### What worked

The two files of 300,000 answers were identical, and no answer differed from SQLite's.

### What didn't work

- A seventh bug, which took the rows of any index for rows in the order of the primary key, showed in only 3 of 1,000 seeds, so I removed it. The hand tests and the search cover that rule.
- `spoolHeldBits` showed in 70 of 1,000 seeds of `distinct`, and none by the event, which I had named as its own violation. Two zeros that are taken for different come side by side and only one is given. It runs on `forward` now, whose own violation is the sign of a zero.
- My first count of the sides said that no sum of `aggregates` went to a database. The counter looked at the connection, which the spool closes after its last row.

### What I learned

The engine refuses an integer overflow in `+` where SQLite goes on with a real, so a search with integers near the limits needs small ones in its expressions, or an excuse that reads the message.

### What was tricky

A run of `spoolReverseTies` showed a new symptom in the replay of seed 595: the rows of a group tie in the sort that groups them, and a sum now adds them as they come. Its list of finds has that symptom, for a sum with an order alone.

### What warrants review

The finds of the six bugs, and the `causes` of `spoolHeldBits` and `spoolReverseTies`.

### Future work

None.

## Step 4: The review

**Author:** builder

### Prompt Context

**Verbatim prompt:** the brief of step 1, "Review and report".
**Interpretation:** One reviewer on Opus over the whole diff, and codex on gpt-6.3-astra over two topics, the order of a sum and the index of a spool.
**Inferred intent:** A read by another model family before the lead sees the branch.

### What I did

I fixed what codex found and what both found about the comments, and moved a constant into the one function that uses it. Then I ran the 48 planted bugs that share these checks at 1,000 seeds each. Each is found by its own violation, and no seed failed without a bug.

### Why

One finding was an error that `main` does not give.

### What worked

Codex gave the statement and the limit that showed its finding, so the test was a copy of it.

### What didn't work

A finished sum kept the bytes of its values until the next group, so a `having` after it had less of the budget. With a limit of 60 bytes, `select sum(k order by k desc) from t having count(*) = 0 or count(*) in (select k from t)` failed with `statement spool size limit exceeded (60 bytes)`. The old spool gave its bytes back after its last row. `NumberSpool.Next` does so now, and so does a sum of integers that nothing sorts.

In Go, `ReadSpool.Replace` gave its callback the row itself. A callback that changed it and then declined had changed the spool. The engine has none, and the callback gets a copy now.

### What I learned

The budget is part of the behaviour: when something is let go counts as much as how much it takes.

### What was tricky

The search of step 3 could not see the first fault, since it ran without a limit.

### What warrants review

`orderedSums.finish` in `/internal/engine/callorder.go`.

### Future work

None.

## Step 5: Merge the lent rows of the scan

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Merge origin/main at your next clean point; spool-cost: check that every value your sums, distinct, and bodies keep in memory is owned and not borrowed, with PoisonRows on."
**Interpretation:** Since #480 a grouping borrows the rows of its scan. Show that nothing that this branch keeps is such a row.
**Inferred intent:** Two branches that are each right can be wrong together.

### What I did

I merged `origin/main` with one conflict, in `build.groupedRows` of `/internal/engine/spool.go`, and added `TestEngine_reusedRows_kept` to `/internal/engine/used_test.go`. It runs sums with an order, `distinct`, `union`, and bodies with every lent row overwritten, in Go and in a database. For a `distinct` it has the scan lend its rows as well, although nothing asks it to, since the spool copies what it keeps.

### Why

A lent value that is kept gives a wrong answer and no error.

### What worked

The search of step 3 gave the same 300,000 answers on the merged tree, byte for byte. Every value was owned. `NumberSpool` keeps numbers and the bits of keys, and `distinctRows.put` clones the row before the spool gets it.

### What didn't work

Without the clone in `distinctRows.put` the test fails with rows of `"poison"`, so it sees such a fault.

`TestEngine_scanColumns_cursors/groups_with_a_sum_in_an_order` and `TestEngine_scanColumns_plantedBugs/aggregate_order` failed, with `should fail without the column r` and `0 of 50 seeds found the bug`. Both order a sum of integers by a column that leaves rows tied. Such a sum takes its rows as they come, and no longer computes the key. Their orders end in the primary key now, so that the sum needs them.

### What I learned

The scan still reads a column that only such an order names.

### What was tricky

Nothing beyond the conflict.

### What warrants review

`build.groupedRows`, where a lent row meets a sum that adds it as it comes.

### Future work

None.

## Step 6: A row given twice, in CI

**Author:** builder

### Prompt Context

**Verbatim prompt:** "CI failed one job: asan-engine (14) 164392668070: TestSimulation_plantedBugs/spoolSpillTwice: '11 of 63 seeds of the profile windows find the bug, 2 of them by "the event of the window function has statement.spool_rows ..."'. [...] Do not lower a floor: strengthen the check so that a row given twice at the overflow of a spool is seen by its own violation much more often [...] until spoolSpillTwice is found by its own violation by more than one in ten of 1,000 seeds and holds at CI's size in every shard it can land in (run it at 63 seeds with ten different base seeds)."
**Interpretation:** Find the cause of the failure, and give the bug a violation of its own that most of its seeds show.
**Inferred intent:** A planted bug that is hard to see says that a real one would be too.

### What I did

`WindowModel.difference` in `/internal/sql/stmt/stmttest/windowmodel.go` now names `a row given twice`: a row that comes more often than the statement without its LIMIT gives it, whatever its numbers. That is the bug's own violation now. I also let the bug show `with other rows` where the statement has a LIMIT.

### Why

The rows were compared before, and 303 of the 321 seeds showed `with rows too many`. I had named the rarest symptom, the count in the event, as the bug's own.

### What worked

305 of 1,000 seeds find it by its own violation, where 62 did. Without crashes 252 do. Of any 63 seeds in a row at least 12 do, and 10 without crashes, and none needs more than 29 to reach two.

### What didn't work

The floor had held: the bug had its two seeds after 63. The job failed on `seed 4611686018427388035 finds the bug by another violation: [...] window function over a table with other rows`, since a rule for the bugs of numbers left that symptom out for a statement that is not in the order of a number. Under LIMIT 2 the engine gave `1,1,6` twice in the place of two rows.

My 1,000 seeds had not shown it. The simulation crashes no instance under the address sanitizer, so a seed is another run there. In mine the same seed also had a listed symptom.

### What I learned

With `asanEnabled` set to true for a run, `/internal/engine/noasan_test.go` gives the runs of the sanitizer's job on a Mac, which has no `-asan`. New planted bugs are worth 1,000 seeds that way too.

### What was tricky

Two rows can look the same. With `limit 2`, two rows of one value are wrong but not given twice if the table has both, so the model asks the statement without its LIMIT.

### What warrants review

`WindowModel.twice`, and the scope of `spoolSpillTwice` in `/internal/engine/simulation_test.go`.

### Future work

None.

## Step 7: A sum added from the last row to the first

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Your open point is mine to decide, and it is not left: at 42 of 1,000 by its own violation, callOrderTurned misses a floor of two in 100 seeds about one run in fourteen in the asan build, which is a flaky CI job, and it is under the bar of one in twenty. Strengthen its check as you did for spoolSpillTwice [...] until it is found by its own violation by more than one in ten of 1,000 seeds with crashes and without, and give the fewest finds in any 100 seeds in a row for both builds."
**Interpretation:** Make the profile `orderedsums` draw sums that show the order in which they are added.
**Inferred intent:** A profile about the order of a sum should see a wrong order most of the time.

### What I did

In `/internal/sql/stmt/stmttest/orderedsums.go` the six reals of a table stand in an order whose sum is another one from the last key to the first (`turningReals`), and are one group. One insert fills each table, where 15 did, and brings the rows back when it comes again. One insert of sums in four runs twice.

The judge of a text in `/internal/engine/oracle_test.go` takes an error of the `select` of an insert where SQLite gives the constraint error of an earlier row, if SQLite gives that error too once the insert has a `returning`. The difference is `select-before-write` in `/internal/sql/stmt/stmttest/differences.go`.

### Why

SQLite's sum carries the error of each step along. Two thirds of the orders of the six reals gave the same sum both ways, and a group rarely had five of them. The setup took half of the calls of a seed.

### What worked

`callOrderTurned` has 398 finds of its own in 1,000 seeds, where it had 79, and 335 without crashes, where it had 42. Any 100 seeds in a row have at least 29, and 26 without crashes. `callOrderIgnored` went from 273 to 610, and `sumReverse` from 211 to 646.

### What didn't work

Without crashes the control failed: `seed 4611687117939032645 fails without a planted bug: [...] the engine gives 1/1: integer overflow () and SQLite 19/1555: UNIQUE constraint failed: sums.k`. `/docs/todo/insert-select.md` has had the difference, and the differential check counts it, but the judge of the simulation did not know it. I first widened `sum-any-order` for it, which changed nothing, since no check asks that entry.

`make recount` refused the first version: `reach "orderedsums: insert, groups: 19/1555: UNIQUE constraint failed: sums.k" 2 times together in their files, and a kind that is required needs three`. Only the insert of another caller could meet a key. The insert that runs twice makes it certain.

Two bugs showed in one seed each by a symptom that was not listed: `callOrderFreeInJoin` by a select in a random order, and `callOrderTied` by the log, since the caller of its insert lost the lease and never learned the outcome. Both are listed now, with the seeds in `/internal/engine/testdata/replays.tsv`. Two older records there became `miss`.

### What I learned

The counts had said it all along: of 116 sums of reals in `TestDifferential`, 5 had other bits in reverse. It is 49 now.

### What was tricky

Values that overflow to infinity would show the order with three rows, but s4ql refuses an infinite sum, so they would hide more than they show.

### What warrants review

The last condition of `judgeText`, and `Holds` of `select-before-write`.

### Future work

None.
