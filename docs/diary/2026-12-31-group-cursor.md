# Diary: `group by` and `distinct` give their rows by a cursor

Since #463 the rows of most queries come from a cursor on the goroutine of the caller. A `group by` and a `distinct` still had a loop in a goroutine of its own, and paid a hand-over between two goroutines for each group.

## Step 1: One implementation of the work, driven by a loop or a cursor

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> # Brief: `group by` and `distinct` give their rows by a cursor
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/group-cursor`, on the branch `group-cursor`, new from `main` at c79147d3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/group-cursor/` only; delete only that. Three other builders work on this machine (one in the engine's scans (which columns a scan reads), one in the sizes of the generated checks, one in the mutation runner: you own `cursor.go` and the operators' row hand-over; leave which columns a scan reads and the profiles' sizes alone): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `internal/engine/README.md`, "Cursors" (the rule, `cursorOf`, how both paths are checked, the six planted bugs); `docs/todo/statement-cost.md`, "What is still read by a loop" (it is your list, in order) and "Open"; pull request #463 (`gh pr view 463`) for how the first cursors were built and reviewed; `bench/README.md`; `bench/results/2026-12-31-3f1fd901-*` for where things stand: the short reads lost the hand-over between goroutines entirely, and the two `group by` operations still spend 14 % and 26 % of their CPU in it, and `aggregates` is the one workload that did not move (5.1 and 4.4 times SQLite).
>
> ## Build
>
> Items 1 and 2 of "What is still read by a loop", as the notes describe them: **`group by` whose groups come as the access gives them**, and **`distinct`** (with the arms of a `union` that go through it). If these land cleanly and your context allows, go on in the notes' order (joins, bodies, `union all`, windows) and stop at a clean boundary: say exactly which forms have a cursor and which still have a goroutine. Do not start a form you cannot finish with its checks.
>
> What #463 established holds for every new form:
> - **One deciding function** (`cursorOf`); the per-row work is shared between the loop and the cursor, not written twice.
> - **A caller sees no difference:** the same rows in the same order, the same error at the same row, the same behaviour on cancellation, `Close`, a panic, a commit or rollback under open rows, and the same telemetry (`rows_read`, `statement.reads`). `TestRows_Next` compares cursor and loop call by call: extend it to the new forms, under `-race -count=50`.
> - Since #467 a group or a `distinct` over rows that tie can meet both zeros of a real and fail with `ErrOpenZero` (`openTies` has no cursor yet): the cursor must give that error at the same row as the loop, or such queries keep the loop; say which.
> - **The generated checks run both paths** for every new form, and no profile takes one form only: say the shares.
> - **Planted bugs of the cursor's path for each new form** (a group given before its last row, the row that begins the next group lost, a `distinct` that gives a row twice across the boundary of two reads, state kept across `Close`), found at 1,000 seeds by more than one in twenty by their own violation, controls clean.
>
> Measure with the suite's counters and the Linux profiles (`make bench-profile`), before and after, for `by-pier`, `by-pier-and-weather`, and the `aggregates` workload; times on this machine are for orientation only (it is not idle).
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-cursor/report.md`, under 350 words: which forms have a cursor now and which still have a goroutine; the hand-over share and objects before and after for the group operations; the shares of generated queries by path; the planted bugs with rates; what holds for open zeros; the review by family with model and commit; open points; commits.

**Interpretation:** Take the first two items of the list, and the ties on both zeros with them if the same mechanism carries them, with one implementation of the work on a row and the generated checks on both paths.

**Inferred intent:** No query of the benchmark suite pays for a second goroutine, and nobody has to trust two versions of the grouping.

### What I did

In `/internal/engine/cursor.go`, `passing`, the work of an operator on the rows of its source, had one answer: a row or nothing for each row that comes, and whether that was the last. It now has `row`, `end`, and `close`, and says what it needs next: another row, the same call again, or no more. `passRows` and `passCursor` drive it.

On that stand the work of a `group by` (`grouping` in `operator.go`), of a `distinct` over an order (`firstRows` in `distinct.go`), and of the rows that tie on both zeros (`tie` in `openzero.go`). A group is given at the row that begins the next one, and the work takes that row again at the next call. The spools of `groupInputs`, of a sorted `distinct`, and of `spooledGroups` with a LIMIT and ties are cursors with `rows` as the loop over them.

`TestRows_Next` reads some 50 more queries by both forms. Four more bugs are planted in the cursors alone, and `TestCursorOf_oneImplementation` no longer lets an aggregate through because one of its forms runs whole.

### Why

A cursor written beside each loop would have been a second grouping. The rows that tie were the last item of the list, not the next, but a tie is a group that is held, and with a cursor for it `ErrOpenZero` comes at the same call in both forms by construction.

### What worked

The generated checks of all profiles passed on the first run that compiled, with no count moved. `TestRows_Next` counts what is open after each call, which checks the order of the closes without a test of its own.

The hand-over is gone from `aggregates`. It and the new stack were 16 % of the CPU of `by-pier` and 26 % of `by-pier-and-weather`. A run of 10,000 rows through an aggregate alone takes as long as before (0.49 ms without groups, 0.62 ms with groups of 30), and one through a `limit` 2 ns more for each row.

### What didn't work

`cursorKeepsGroup` first kept a group only for the next one over the same terms, and 37 of 1,000 seeds found it. It now keeps the key for the next one over a key of the same types, and 235 do.

At 1,000 seeds `cursorKeepsGroup` failed with `seed 26323 finds the bug by another violation`, "aggregate finalization requires 1/1: integer overflow after [x'0000',3], got  after []": the kept group takes a place of the LIMIT, so the group that overflows is never reached. The bug causes that, so the violation is in its list, with the seed.

The first run of `TestRows_Next` with `-race -count=50` did not end in 40 minutes. One run took 50 s, of which 26 s were planted bugs that read every query before the first one that shows them. Each bug now starts at that query, one run takes 18 s, and 50 passed.

One run of the planted bugs at 1,000 seeds had no `GOMAXPROCS`: an `export` does not last from one command of the shell to the next.

### What I learned

Most of the objects of a grouped read are those of its rows. The goroutine was 34 of 4,444.

### What was tricky

The order of the closes. The source closes before what the work holds, since the work opened first, after the last row but not at an error, and before the first call after the row at which the work has enough.

### What warrants review

`passRows` and `passCursor.step` side by side, and `grouping.row`, which runs twice for a row that ends a group.

### Future work

Joins, bodies, `union all`, and windows still have a goroutine. `/docs/todo/statement-cost.md` has them in order. I stopped before the joins: a join opens the inner scan while the outer one is open and must close it first, so a `passing` needs a close before its source for it, and planted bugs of its own.

## Step 2: Review

**Author:** fabrik:builder

### What I did

Two reviewers read the diff: Claude on Opus 5.6, and codex on `gpt-6.3-astra`, with two prompts of one topic each.

- A lookup by a whole key can give a row and an error at once, when its statement fails after the row. The loop took the error, and my cursor took the row and lost the error at its next read (codex). `TestPassCursor` failed first.
- A closed cursor kept the row that begins the next group, and the connection keeps its last rows (codex, twice). `TestPassCursor` failed first.
- `TestRows_Next` could not see whether the spool of a sorted `distinct` was closed, and opened a database for each `count(distinct)` that it did not close (codex).
- `firstRows` compared the row that begins a group twice (codex).
- The to-do file and the comment of `cursorOf` still had the old rule, and the planted `cursorKeepsGroup` shared its key between two cursors (Claude).

### What I learned

The storage's `get` gives its row beside an error. The old `passCursor` looked at the error first, and I lost that when I rewrote it. No generated check stops a lookup between its row and its end.

## Step 3: What CI found outside the engine

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt (excerpt):** "Pull request #472 on your head b7830528. The full premerge passed, 199 of 199 jobs. CI failed three jobs, two causes by my first look"

### What I did

`looped` in `/rows_test.go` is the query that needs a task, and it was a `group by`. It is a join of `t1` with itself now. `TestRows_task` failed, and `TestRows` did not, though it had stopped testing the rows that a task reads.

`/internal/sql/mutation/equivalent.txt` named eight mutants of `aggregate.rows`, whose code is in `grouping.row` and `grouping.finish` now. Six are the same under their new names. I planted each, and `TestSimulation_plantedBugs` still finds its bug. Two entries are gone: the `return` after a `yield`, which is one statement now, and `sums[i].count > 0 => sums[i].count >= 0` in `avgCountsNull`. That one is not equivalent, on `main` either: seed 19 finds the bug by another violation, so the test fails.

### What didn't work

I had run the tests of the engine, the driver check, and the bench, and neither the package at the root nor `/internal/sql/mutation`.

`TestOpen_realBucket` fails here for want of credentials, and I left it out.

### Future work

`grouping`, `firstRows`, and `tie` give an error beside a verdict that nothing reads. The generator makes a mutant of each, `goOn` to `again`, which the next round of mutation testing will find equivalent.

## Step 4: Merge the scans that read only the columns of a statement

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt (excerpt):** "a scan now reads only the columns its statement names, so check that every column your cursor's forms use (group terms, distinct, the arms of a union, what openTies compares) is in the asked set, by a hand test per form over a table with more columns than the query names"

### What I did

The conflict was in `/internal/engine/operator.go`: `main` had added a check to the loop of `aggregate.rows`, which is `grouping.row` here. The check, that the scan read the columns of a group's key, is there now.

`TestEngine_scanColumns_cursors` runs 22 forms over a table of ten columns, by a cursor and by a loop. Each gives SQLite's rows, fails without each column that it uses, and is the same without each other one. Without the check in `grouping.row`, nine forms of groups failed by a comparison of values without a kind, and not by the column.

`openTies` needed no check. It compares its keys with `compareKey`, which fails for a value that was not read, and the select list checks what it shows.

### What didn't work

The test first failed at random at `rows.Pulls()`: an instance of the tests reads one query in four by a loop. `Forms.Force` chooses the form.

`make test-costs RUNS='52956838325 52956838544'` made six jobs of `TestJobs` pass half their limit, `test-engine` with 19m15s of 20m0s on a slow runner, and the night's shards too. This is not from the cursors: the CI run of `column-reads` (52965491233), without them, has the same times under the race detector, 1.01 by the median. The files are older than the tests' growth. I kept the measured rows of the four new planted bugs, and left the others.

### What warrants review

The time limits of the jobs hold by old numbers. A full `make test-costs` needs more shards, or the smaller sizes that another branch works on.

## Step 5: Merge the smaller samples

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt (excerpt):** "merge origin/lower-sizes into your branch now (git fetch; git merge origin/lower-sizes), keeping its sizes, pins, and costs and adding your four bugs' rows"

### What I did

The conflict was in `/internal/engine/testdata/costs.tsv`. I took the file of `lower-sizes` and added the rows of the four planted bugs of step 4. At 1,000 seeds the four are found as often as before (287, 289, 235, and 664 by their own violation), and no control fails. The planted bugs take their seeds apart from the sizes of the samples, so the smaller ones do not touch them.

### What I learned

With the new costs the tightest job of `TestJobs` is `asan-engine`: 9m00s on a slow runner, where half of its limit is 10m00s.

### What warrants review

The rows of the four bugs come from slower runs than the others of the file, so they are high if anything. The next `make test-costs` evens them out.
