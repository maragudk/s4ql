# Diary: every query gives its rows by a cursor

Since #463 and #472 the rows of most queries come from a cursor on the goroutine of the caller. Those of a join, a body, a `union all`, and a window function still had a loop in a goroutine of its own where they came as they were read. This is the rest of that list, and what followed from it: the driver starts no goroutine for a query.

## Step 1: The last four forms, and the driver without a task

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> # Brief: joins, bodies, `union all`, and windows give their rows by a cursor
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/join-cursor`, on the branch `join-cursor`, new from `main` at b5f7061c. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/join-cursor/` only; delete only that. Two other builders work on this machine (`kept-plans`: what a prepared statement with parts keeps between runs, the resolving of names and the check of types; `open-points`: small fixes in refusals, a limit's spool, the core's statement cache): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them. You own `cursor.go`, the operators' hand-over of rows, and `rows.go`.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, `make lint`, `TestJobs`, `TestReachedFiles`, the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`), and, before every push, the tests of the root package and of `internal/sql/mutation` (outside the engine's shards; `TestRows_task` and `TestEquivalent` failed CI for the last cursor branch). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit.
>
> Read also: `internal/engine/README.md`, "Cursors"; `docs/todo/statement-cost.md`, "What is still read by a loop" (your list: items 3 to 6, and what happens "after the last"); pull requests #463 and #472 (`gh pr view`), and `docs/diary/2026-12-31-group-cursor.md`, whose builder stopped before joins because **a join's work must close before its source, which needs a change of the mechanism and planted bugs of its own**: read why first. Since #471 a scan reads only the columns its statement names (`TestEngine_scanColumns_cursors` shows it for 22 forms by cursor and by loop: extend it).
>
> ## Build
>
> In the notes' order: **joins** whose rows come in the order of the outer table (two tables and more; inner closes first, as the stack of the core's budgets requires), **bodies** whose rows run through, **`union all`**, **windows**. Stop at a clean boundary if your context runs short, and say exactly which forms have a cursor and which still have a goroutine; do not start a form you cannot finish with its checks. If all are done, do "after the last" too: `rows.go` loses its task, `Rows.All` stays as the loop over `Rows.Next`, and `Options.loops` and `checkForms` go with the loops; but only if the generated checks then still have something to compare the cursor against (say what replaces the comparison of cursor and loop: if nothing does, keep the loop as the checks' second path and say so).
>
> What #463 and #472 established holds for every new form: one deciding function (`cursorOf`) and one implementation per form that drives both paths; a caller sees no difference (rows, order, the error at the same call, cancellation, `Close`, a panic, commit or rollback under open rows, telemetry); `TestRows_Next` compares cursor and loop call by call, under `-race -count=50`; the generated checks run both paths for each new form, and no profile takes one only (say the shares); planted bugs of the cursor's path per new form (a join that keeps the inner scan open across outer rows it should not, an inner scan closed after its source, a row of the outer table lost or given twice at a boundary of two reads, a body's error given at the wrong level, an arm of `union all` skipped or read twice, a window's partition cut at a boundary of two reads, state kept across `Close`), found at 1,000 seeds by more than one in twenty by their own violation, controls clean.
>
> Measure with the suite's counters and the Linux profiles (`make bench-profile`), before and after, for the operations with joins, bodies, and windows (`bench/README.md` names them; `bench/results/2026-12-31-e1e4bf7a-*` is where things stand): the hand-over's share, wakes, objects. Times on this machine are for orientation only.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-join-cursor/report.md`, under 350 words: which forms have a cursor now and which still have a goroutine; how a join closes; the hand-over's share and objects before and after; the shares of generated queries by path; the planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Give the last four forms a cursor with one implementation each, find a way for the work of a join to close before its source, and take the task out of the driver if nothing needs it afterwards. Keep the generated checks with two paths to compare.

**Inferred intent:** No query pays for a second goroutine, and nobody has to trust two versions of a join.

### What I did

**The close of a join.** The work of an operator (`passing` in `/internal/engine/cursor.go`) closed after its source, which is right for a spool and wrong for a scan that started after it. An `opener` is a `passing` with one more method, `leave`, which ends the work on the last row of the source. `passCursor.close` calls it first, then closes the source, then the work. `passRows` calls it before the loop over the source goes on or ends. The work of a join, `joining` in `join.go`, holds the cursor over the inner rows from one row to the next, and a chain of joins is a chain of such cursors, so the innermost ends first.

**The other forms.** A `lazy` body is a `passer` whose source is there only once its run has started, so `passCursor` asks for it at the first `next`. The arms of a compound are a cursor over cursors (`armsCursor`). The window functions over a spool are three passers over it, and over groups a cursor of their own (`windowGroups`). A body that a join holds gives its rows by a cursor of the storage core, `core.RowCursor`, over which `RowReader.Rows` is now the loop.

**After the last.** `cursorOf` gives a cursor for every operator. In `/rows.go` the task, its semaphores, and the panic that crossed two goroutines are gone, and `Rows.Next` asks the engine on the goroutine that calls it. The push form stays in the engine: a sort, an aggregate of all rows, a subquery, and a write read what is below them by a loop inside one call. So the generated checks keep it as their second path, by the hook `Options.loops`, and count from which operator the rows of each query came (`Forms.Streams`).

**The checks.** `TestRows_Next` reads some 60 more queries by both forms. Eight more bugs are planted in the cursors alone. `TestCursorOf_oneImplementation` also fails for an operator that `cursorOf` does not know. `TestEngine_scanColumns_cursors` has 12 more forms.

### Why

A join that closes its inner scan after the outer one gives the same rows, and leaves the connection with the budget of another call. The storage core keeps what the calls on a connection have set as a stack. So the order belongs in the mechanism, not in each operator.

### What worked

The first version of the new `TestRows_Next` queries ran against `main`, copied to the scratch directory, before and after the change: 16,146 readings, call by call, without a difference. That compared the new loops with the old ones too, which the test in the tree cannot do, since both of its forms now share the work.

### What didn't work

- Many of the first queries that I wrote for the test were refused (`SELECT with an ORDER BY that can tie`, `LIMIT without ORDER BY on every GROUP BY column`) or ran below a sort, so they said nothing about the new cursors. The rows of a statement come in one sequence, and only an ORDER BY on the keys of every table lets a join give its rows as it reads. A table with an index on the column of the join, and one that prints from which operator the rows of each query come, sorted that out.
- For the operators of the planted bugs, which have a push form alone, I had used `iter.Pull2`. `make lint` refused it: `internal/engine/bugs.go:2835:25: iter.Pull2 starts a goroutine; use the iterator with a range`. They now run to their end in the first call.
- `TestEquivalent` failed, as the brief said it would: `internal/engine/join.go nestedLoop.rows remove statement: return => #13` names a mutant that no longer exists. The entry is gone.
- The first planted bug of a `union all` left out the arm after one that gave rows, and 5 of 100 seeds found it. The rows of a `union all` come as they are read only where they are all alike, since any others need an ORDER BY, which sorts. A bug that reads the first arm twice shows in more of them: 55 of 1,000.
- No answer shows a scan that ends in the wrong order (`cursorInnerLate`), and the first run of the simulation could not find it. The tests now give the scans of a join a reader that counts such ends, in the loops and in the cursors.

### What I learned

The rows of a body or of the arms of a compound seldom reach the caller as they are read. With an ORDER BY they are sorted, and without one the statement gives one row, or several that are alike.

### What was tricky

The planted bugs of the cursors are put around a cursor from the outside (`cursorBugs.in`), before its first call. A body has no source then, so `passCursor` and `armsCursor` hold the bugs and plant them when the source is there.

### What warrants review

`passCursor.close` and `passRows` in `/internal/engine/cursor.go`: the order of `leave`, the close of the source, and the close of the work, also when one of them panics. `joining.row` in `/internal/engine/join.go`: an error of a pair leaves the inner cursor open until the close, as the loop did. In `/rows.go`, a panic of the engine now goes on where it came, and is no longer raised again on another goroutine.

### Future work

None of the four forms is left. The push form is still there, and a sort could read its source by the cursor too. That would leave one form, and the generated checks nothing to compare it with.

## Step 2: Review, profiles, and the merge with the kept plans

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** "Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first." And from the lead, during the step: "kept-plans (#475) has landed on main: statements with parts keep their resolved names, access, and checked programs between runs, and a run copies the operators that change (operator.go, results.go, subquery.go, expr.go). Merge origin/main at your next clean point."

**Interpretation:** Two families read the first commit, codex in two prompts, one on the work of a join and one on the life of a cursor. Then the profiles, the documents, and the merge.

**Inferred intent:** Find what the checks cannot see, before CI pays for it.

### What I did

I fixed what the reviewers found and what held against the code:

- `passCursor.close` closed the source as after an ordinary end when `leave` panicked, where the loop closes it as after a panic. Both families found it. `TestPassCursor` now compares what the source is told, and failed first.
- `TestCursorOf_oneImplementation` looked only at operators that declare `columns`, and most embed their source. It now looks at both, and failed at once for `windowUncharged`, a planted bug that stood in `window.go` and is in `bugs.go` now.
- `TestRows_task` counted the tasks with a name that nothing has any more, so it could not fail. It counts every task but the three kinds that the storage core starts by its own clock.
- The driver's tests of a join read one that holds one scan, since its inner table was read by its key. They read one with two open scans now.

I left one finding: an aggregate without GROUP BY below a body has ended its scan when it gives an error, so a context that ends between that call and the close changes `statement.rows_read`. The section "Cursors" of the engine's README has recorded that difference since the first cursors.

### Why

The three tests that could not fail were worth more than the fault. The fault needs a panic in the close of a scan.

### What worked

The merge had one conflict, of two sections in `/docs/todo/statement-cost.md`. The profiles in Linux, at the scale medium: `rabbits/birth` went from 10.3 wakes for each run to 1.3 and from 1,401 objects to 1,290. All profiles of the generated checks passed with no count moved, and each form ran by both paths: 72 % of the joins, 72 % of the bodies, 77 % of the `union all`, and 72 % of the windows by the cursor.

On the merged tree the hand tests, `TestJobs`, `TestReachedFiles`, `TestSeedReplays`, `TestPinnedExamples`, `make lint`, all profiles of the three generated tests at CI's size, and the planted bugs of eleven profiles passed.

### What didn't work

My first join for the driver's tests, `order by a.v1, b.n` over a key of `(v1, n)`, was sorted, so it held no scan at all, and `rows_test.go:452: Not true` showed it: the error of the third row came before the first. With `b.v1` in the order the loops give the rows. I had committed before I read that failure, and amended the commit.

`go test -race ./internal/engine -run '^TestRows_Next$' -count=50 -timeout 120m` ended with `panic: test timed out after 2h0m0s`, with no failure before it. One run takes 41 s, and four in a row take the same, but the process of ten had 20 GB resident, and the machine swapped. The engine does not leak: six runs without `-race` kept 2 MB of heap and 138 MB resident at the most. The memory is the race detector's own, and grows with the runs of one process. So I ran it 50 times in processes of their own.

### What I learned

An assertion that a counter is 0 needs its counterpart. The old `TestRows_task` had one, a join that started a task, and this change took it away.

### What was tricky

The machine was loaded, with a load of 8, so the profiles say nothing about times. Wakes, goroutines, and objects are counted and hold.

### What warrants review

`cursorArmTwice` is found by 55 of 1,000 seeds, 30 by the rows and 25 by the event, since a `union all` whose rows come as they are read is rare in the generated statements (52 by a loop and 172 by a cursor in one run of all profiles).

### Future work

None that this step adds.
