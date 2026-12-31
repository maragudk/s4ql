# Diary: small open points of the last rounds

The diaries and notes of 30 and 31 December left small points open. This settles those that are a fault, a needless refusal, or a missing check, and records the others.

## Step 1: The five points of the brief

**Author:** open-points

### Prompt Context

**Verbatim prompt:**

> # Brief: small open points of the last rounds
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/open-points`, on the branch `open-points`, new from `main` at 7672bc7a. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/open-points/` only; delete only that. Other builders work on this machine (one on what a prepared statement keeps between runs (`kept-plans`: the resolving of names and the check of types; leave those alone)): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them. The branch `group-cursor` (pull request #472: cursors for `group by` and `distinct`, in `cursor.go`, `operator.go`, `rows.go`) lands on `main` shortly; merge `origin/main` when the lead says so.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`), and, before every push, the tests of the root package and of `internal/sql/mutation` (they are outside the engine's shards, and two branches today failed CI on them). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Several branches of 30 and 31 December left small open points in their diaries and notes. Collect and settle them. Read the "open" parts of `docs/diary/2026-12-30-*.md` and `docs/diary/2026-12-31-*.md` and the "Open" sections of `docs/todo/returning.md` (or the file of that work), `access.md`, `statement-cost.md`, `snapshots.md`, `ci.md`. Known to the lead:
>
> 1. **A seed that fails on `main`:** the hammer's profile `crossed`, seed 4611686018436993138 (`docs/diary/2026-12-30-access-rules.md`): an error of `ESCAPE` under `limit 0` where SQLite gives no rows, or the reverse. Replay it; decide by the rules (an evaluation error comes only from rows the statement reads, `docs/todo/access.md`); fix the engine or the model, whichever is wrong; add it to the replay suite.
> 2. **Two needless refusals from the work on the order of `returning`:** a statement that calls `randomblob` only in its `where` is refused though the function is not in what is returned or ordered; and a `cast` of a real over `union all` is refused. Find them in that work's diary and notes; accept each where the reason for the refusal does not apply, with SQLite's answer checked by the generated checks; keep the refusal where in doubt, and say why.
> 3. **A `limit` over a computed real that can tie holds all rows** (the spool of the limit, `SpoolLimit`): say what it costs, and bound it if a clean bound exists (rows that tie on both zeros are the only reason to hold); otherwise record it.
> 4. **The core's statement cache with many column sets** (from `docs/diary/2026-12-31-column-reads.md`): a transaction that reads one table with many different sets of asked columns prepares one SQL text per set. Measure with a test that runs 1,000 different sets in one transaction (memory, statements held, time per statement); if the cache grows without bound or evicts what it needs, cap the number of sets per table as replay caps its sets of unchanged columns (16, then read whole rows), and show the same answers.
> 5. Whatever else the diaries name as open that is **a fault, a needless refusal, or a missing check**, and small. List what you found first, in the report's table, with one line each: fixed, recorded where, or left and why. Do not start anything that is a feature (a new form of SQL, a new rule of access, another cursor): record it and go on. Nothing for state no writer produces.
>
> Each fix: a test that fails first; where it changes what a statement gives, the generated checks must reach it, and a search of your own of a few hundred statements against SQLite around it.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-open-points/report.md`, under 350 words: a table of every open point found (source, what it is, fixed / recorded where / left and why); for each fix the cause and the test; what a caller sees differently; the review by family with model and commit; commits.

**Interpretation:** Fix the seed that fails on `main`, take away refusals whose reason does not hold, bound two things that grow with the data or with the statements, and go through the open sections for more of the same size. Record what is a feature.

**Inferred intent:** Small doubts should not pile up beside the large work.

### What I did

- **The seed 4611686018436993138.** s4ql merges a body into the `select` around it and checks the operands of a `like` before it reads a row, so it gives the error of a wrong `escape` also under `limit 0`. That is within the rules. The judge of a text did not know it. `stmttest.LikeConstants` and `stmttest.MergedLikeConstants` in /internal/sql/stmt/stmttest/likemodel.go say now where s4ql must give the error and where it can. The seed is in /internal/engine/testdata/replays.tsv.
- **`randomblob` in the `where` alone.** `build.draws` in /internal/engine/sequence.go counted every call in the statement. Two equal rows of a `union all` that pass a random condition are still equal, so only a call in the list, in the `order by`, or in the `on` of a left join counts now. The `cast` of a real over a `union all` runs since 79a0659fa already, and has its test in `TestEngine_insertSelectOnConflict`.
- **A `limit` over rows that can tie on both zeros.** The sort held every row, since a row that is left out can turn a zero that is given. A row that is left out counts only where it ties with the last row that the sort holds, and that last row only moves up. So one row beside the first ones is enough (`openTies.leave` in /internal/engine/openzero.go). `core.ReadSpool.Last` gives the last row.
- **The sets of columns.** 1,000 sets of one table in one transaction prepared 1,002 statements, about 4 KB each, and 8,192 sets took 34 MB. Nothing was evicted. `conn.readColumns` in /internal/core/cache.go takes 16 sets of a table in a transaction as they are, and then reads the key of the index or the whole row.
- **From the notes:** `not in` of a list, an `or` whose sides each leave out NULL, and a condition around a body now count for a `unique` column that takes NULL (/docs/todo/row-order.md).

### Why

Each of the refusals came from a test that was wider than its reason. The two bounds follow rules that the code has elsewhere: a `limit` holds its first rows, and replay caps its sets of unchanged columns.

### What worked

Writing the rule of a bound as a property of the sort. Once it was clear that the last row held only moves up, the summary of the rows left out needed no list. A search of 5,000 statements, whose expected failure a few lines of Go computed from the data, agreed in every one at the first run.

### What didn't work

- The first form of the judge said that s4ql always merges a body whose list has columns alone. `S4QL_ENGINE_SIM_SEEDS=1000 go test ./internal/engine -run 'TestSimulation_plantedBugs/limitZeroHeld$'` then failed in the control: `seed 4611686018427413106 fails without a planted bug: ... the engine gives columns "k INT, r REAL", rows [], without the error "1/1: ESCAPE expression must be a single character" of a LIKE for every row`. A subquery that names a column of the body keeps the body apart. Commit 0f65ac351 says so.
- A sort that kept no more than the first rows first failed as expected before the change: `statement spool size limit exceeded (2000 bytes)`.
- `make recount PROFILES=roworder,insertorder` refused the first draw of the new form in `insertorder`: `reach "insertorder: insert of a UNION and a UNION ALL: refused" 2 times together in their files, and a kind that is required needs three`. The new form had shifted the draws of all others. It now takes half of one case and leaves the others where they were.
- `askedOnly` let through a whole row for a read that asked for no column, since both lists had the length 0. The test with 1,000 sets had no empty set until I added one, and failed then with `Expected "false", but got "true" (type bool)`.

### What I learned

The generators consult the same model as the judge: an `order by` gets a key where the model says that rows tie. So a wider model moved two sequences of `params` and `nested`, which draw nothing new.

### What was tricky

`origin/main` turned `openTies` from a loop into a cursor while this branch changed it. The merge puts the rows left out into the first `flush` of a tie, and the spool beside the sort of groups is gone, with the field of the cursor that opened it.

### What warrants review

`openTies.bound`, `evicted`, and `leave`, and the order in which `spooledRows.put` and `spooledGroups.put` call them. The instances of the engine's tests take 0 to 3 sets of columns, by the seed of their buffers, so most transactions of the generated checks pass the cap.

### Future work

The items that stay open are in /docs/todo: `ci.md` (the tests that read documents do not run on a change of documents alone), `mutation.md` (four survivors and `shortened.columns`), and `row-order.md` (a condition inside a body, and `row_number` further out).

## Step 2: What the review found, and the memory of the tests

**Author:** open-points

### Prompt Context

**Verbatim prompt:**

> Lead here. group-cursor (#472) has landed on main, with lower-sizes (#474) before it. Merge origin/main at your next clean point; nothing else changes for you.

> Lead here. kept-plans (#475) has landed on main: statements with parts keep their resolved names, access, and checked programs between runs, and a run copies the operators that change (operator.go, results.go, subquery.go, expr.go). Merge origin/main at your next clean point.

> Lead here. A finding that belongs to your item 4 and comes first now. A mutation sample in CI (run 52999602783, on main at b5f7061c, job plan 164102211063) failed before it began: 'the tests of internal/sqlite/crosscheck/drivercheck fail on the code as it is: timeout over the memory limit of 3072 MiB'. The same planner passed this morning before #471 (a scan asks for only the columns its statement names) landed. On this machine a drivercheck.test process held 4.9 GB this morning and an engine.test 5.9 GB this evening. My guess, to be confirmed or corrected: memory that grows with the number of different SQL texts or column sets (the core's statement cache, or since #475 the kept forms of statements with parts: up to four type combinations per text, per connection), in tests that run tens of thousands of different statements on one connection. Do: measure which test holds the memory and what holds it (a heap profile of the drivercheck package's generated check at CI's size, at the commit before #471, at b5f7061c, and at main with #475); fix the cause in the engine or core if it is growth without bound (a cap with eviction, as you would for item 4; a caller with many different statements on one connection must not grow without bound either), or in the test if the test holds what it need not; show the peak memory before and after, and add a test that fails when the growth returns (by counting what is held, not by timing or by the process's memory). Say in the report what a long-lived connection of a caller held before and holds now.

> Lead here, one more observation for the memory question: the join-cursor builder reports that TestRows_Next under -race, ten runs in one process (-count=10), reaches 20 GB, and -count=50 did not finish in two hours. That is memory that grows across runs in one process, so something outlives a test's database or connection (a package-level cache, kept forms, a statement cache not released at Close). Include it in what you measure.

**Interpretation:** Merge twice, fix what the two reviewers find, and find out what holds the memory.

**Inferred intent:** A check that costs gigabytes stops other checks, and a caller must be able to run as many different statements as it likes.

### What I did

An Opus reviewer read the whole branch, and three runs of codex read a topic each: the sort, the rule of the order, and the sets of columns. Commit 99418536c has the fixes, each with a test that failed first:

- `level.describe` in /internal/engine/body.go took the nullable keys of a `distinct` body for keys that tell every row apart, two levels further out. `select n from (select n from (select n from (select distinct n from t))) order by n` then panicked with `index out of range [0] with length 0`. Both reviewers had it.
- The same function gave the `row_number()` of a body to the keys without NULL alone. Two rows that differ in their number and in nothing else then passed as one under `where n is not null order by g, n`.
- A sorted scan after 16 sets of columns sorted whole rows, and could give `statement spool size limit exceeded (4096 bytes)` where it had not before. It asks for its columns alone now.
- `readColumns` kept the slice of the caller, who could change it.
- A `limit` computed the values of each row that it left out. It computes those of rows that tie, now.

Then the memory. At the three commits the driver's check peaked at 7,405, 7,397, and 7,350 MiB with `GOMAXPROCS=4` on this machine, so neither #471 nor #475 made it. A heap profile in the middle of `TestGenerated` had 41 % under `Engine.checked`: the statements that an engine keeps, 4 MB at most for each. The engines were of databases that had been closed. `testing` truncates its list of cleanups as it runs them and leaves the functions in the array, and a parallel subtest stays in its parent's list until the parent ends. So each function that closed a database held it. `testshard.Cleanup` in /internal/testshard/cleanup.go lets go of the function first.

The guess about the texts was right in another place. One transaction of 20,000 different sorted selects held 74 MB in SQLite since #471, and 8 MB before it. `conn.trim` in /internal/core/cache.go now runs inside a transaction too.

`TestRows_Next` was a third thing. Under `-race` one run peaked at 2,269 MiB and three at 6,305, and without it six runs stayed at 92. The Go heap had 2 MB at the end, so nothing of s4ql outlived its test. In a program of its own, `iter.Pull` leaks 17 KB for each call under `-race` in Go 1.27.5 and a goroutine does not: a coroutine ends by `coroexit`, which does not call `racegoend`. The harness of the cursors made one or two coroutines for each trial. `pull` in /internal/engine/operator_internal_test.go does the same by a goroutine, and one, three, and ten runs peak at 367, 448, and 561 MiB. The driver reads the rows of a caller in a task and not by `iter.Pull`, so no caller has this leak.

### Why

The lead's limit of 3 GB stands for a machine of CI. Raising it would have hidden both.

### What worked

Measuring three commits before reading code. The equal peaks ended the search among the caches of the product within minutes. Opening and closing databases without `testing.T` then held nothing, which left the tests.

### What didn't work

- The first search for the generator's reach was too narrow: 1,000 seeds of `roworder` were clean while the branch had the panic and the wrong order. `rowOrderDraw.around` in /internal/sql/stmt/stmttest/roworders.go now draws both shapes. With the old code 44 of 1,000 seeds fail, and with the lost number alone 4.
- My first form of the sorted scan prepared its statement anew each time and marked it as one not to keep. The bound inside a transaction made that needless, and it went.
- A test that checked the released databases in a cleanup of the parent failed without a message, because the parent had been reported by then. It counts there and compares afterwards.
- `TestDifferential` failed after the fix of the unique indexes in the event: `limittext reaches "reached: limittext: an order of a select over a body that needs several unique indexes" 0 times, and at least 1 were expected`. Those selects need one index since, as `TestEngine_uniqueOrder` shows by dropping each. The kind is gone from the three files of `limittext`, with the seed 4611687117939016003 as the reason.

- The second round of the review found that dropping an index could still leave a join over bodies with a key that it had lost: the event named `v_w` where the statement also needs `v_code`. `bodyRead.joined` marks such rows. It also found that long texts had no bound inside a transaction, so at most eight stay, and that a scan by a key of more than 63 columns sorts without an `Order` and read whole rows after 16 sets.
- My first test of that last one passed on the old code: it compared lengths, and a whole row is written as `*`. It compares the texts now, and fails without the fix.
- Codex also found a statement that broke the rule of the order. A row that a `union all` gives twice draws twice in the `on` of a `left join`, so it can have a match once. Where the match is a row of a `distinct` body whose key is NULL, the `order by` does not tell the two apart, and the select ran. I first took it for a finding of the first round that was left, until /docs/todo/row-order.md said that this draw is refused. `tying.grow` refuses it now, and the model, which had the same hole, does too.
- The first form that the generator drew for it found nothing in 1,000 seeds: `left join without a lookup on y` refused it before the order was looked at. With an equality in the `on`, 10 of 1,000 seeds fail on the old code.
- A script of mine put new counts of planted bugs beside the old names of their violations in /internal/engine/README.md. Some counts by the own violation had fallen far, `pinPart` from 663 to 109. The same run on `main` gave 105, so the fall is older than this branch, and the names now come from the log.
- `TestOpen_realBucket` fails here: `AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set neither in the environment nor in` the worktree's `.env`. It did not run.

### What I learned

The event `statement.order.unique` is checked by dropping each index that it names. That test found, before a reviewer did, that a condition over a body had made one of the two names wrong.

### What was tricky

A `sql.DB` that is closed is still held by its goroutine for a moment. The test of the pairs repeats the collection until nothing is held.

### What warrants review

`level.describe` once more, and `conn.trim` in the middle of a transaction.

### Future work

`TestGenerated` still has 1.1 GB at its peak, most of it from the sequences that run at once. The leak of `iter.Pull` under `-race` is a fault of Go. I reported it nowhere.

## Step 3: The merge with the cursors of joins, and a third review

**Author:** open-points

### Prompt Context

**Verbatim prompt:**

> Lead here. Good work, and thank you for correcting my guess. Your pull request is #477: correct replays.tsv. Before premerge, three things: (1) join-cursor (pull request #476, head ca9512e6, in its full premerge now) lands before you and conflicts with your branch in two files: merge origin/join-cursor now and resolve; every query has a cursor there and the task in rows.go is gone, so check your cursor tests' stepping (d03d8515b) against it. (2) The code you changed after the panel's last review at 5b2e7489f (internal/core/cache.go, index.go, core.go, internal/engine/body.go, sequence.go, testshard/cleanup.go: the cap of statements at rest, the columns of a scan that sorts by a long key, the unique indexes of a join over bodies, the new refusal) has had no review: run both reviewers on that diff (Claude on Opus, codex on gpt-6.3-astra), fix what matters. (3) Then your usual checks on the merged tree (the profiles you touched at CI's size, your planted bugs and join-cursor's eight at 1,000 seeds, root and mutation packages, TestJobs, TestReachedFiles, replays, pins, lint), push, and wait with STATUS: question, ready for premerge. If join-cursor changes before it lands I will tell you.

**Interpretation:** Merge the branch that lands first, have the late fixes read by both families, and check all of it again.

**Inferred intent:** No code of this branch reaches `main` that only its author has read.

### What I did

I merged `origin/join-cursor`. The two conflicts were the number of planted bugs, 622 now, and an item of /docs/todo/statement-cost.md that both branches had closed. `TestRows_Next` still reads the loop of its forced form through `pull`, and with the new queries of that branch one run under `-race` peaks at 620 MiB and five at 783.

The third review gave these fixes, each with a test that failed first or that drops each index in turn:

- The event of a join over bodies named one unique index too many where a table of the join, or a body that shows its primary key, still tells the rows apart. It named one too few where the join does not show the column of the lost index. `bodyRead.relies` and `bodyRead.lost` replace `joined`.
- The refusal of a random `on` was wider than its reason. It now looks at the `on` of that `left join` alone and at the items before it (`tying.matchesAlike`), and the model does the same. The generator draws a select that the wide form refused.
- `conn.trim` built a slice of all texts at the end of every transaction. It returns first where nothing is over the limit.
- `TestReadTx_columnSets` runs a scan by a long key past the limit of its sorter. The test before read `ScanPlan` alone, and would have passed without the fix in the scan itself.
- `TestPair_released` fails if it had no time to look.

### Why

Both reviewers had the fault of the event and the slice. Only the Opus one had the wide refusal.

### What worked

The test of `TestEngine_uniqueOrder` that drops each index was the judge for both faults of the event.

### What didn't work

- My first form of `drawsOn` broke every update: `subqueries.draws` is called with nil for all subqueries, and gave `invalid memory address or nil pointer dereference`.
- The test of the scan by a long key passed twice on the old code. The index held all the columns that it asked for, and then ten rows of 64,000 bytes did not fill the sorter.

### What I learned

The check of the event accepts one that names more indexes than the model does. So a needless name is seen by a hand test alone.

### What was tricky

A body can keep its own unique set and still lose it one level further out, because a join gives up all its keys once one of its bodies has none.

### What warrants review

`level.describe` where it fills `relies` and `lost`, and `tying.tells` where it reads them.

### Future work

A connection can hold 129 statements after a rollback, since it settles before the `rollback` comes to rest. I left it.
