# Diary of reading the columns of a statement

## Step 1. Find the columns a scan needs

**Author:** column-reads

### Prompt Context

**Verbatim prompt:**

> # Brief: a scan reads only the columns its statement uses
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/column-reads`, on the branch `column-reads`, new from `main` at c79147d3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/column-reads/` only; delete only that. Three other builders work on this machine (one in the engine's cursors for `group by` and `distinct` (`cursor.go`, how operators hand rows on), one in the sizes of the generated checks, one in the mutation runner: you own what a scan asks the core for and how the core reads a row; leave the cursors' hand-over and the profiles' sizes alone): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `docs/todo/statement-cost.md`, "Open" (the item "Only the columns that a statement uses need to be read", and item 5 of the profiles' ranking: the allocation of `readRow`, 18 to 55 % of a scan's CPU); `docs/research/profiles-2026-12-29.md`; `internal/engine/used.go` (`textNames`: the place that knows the columns a statement names) and how #465 used it for a scan of an index that holds every column; the core's `readRow` and its callers; `bench/README.md` and `bench/results/2026-12-31-3f1fd901-*`.
>
> ## Build
>
> 1. **Every scan asks for the columns its statement uses,** not only the scan of a covering index: the core reads those columns of a row and no others, each read column costing about 12 ns in SQLite and as much in Go. What "uses" means must be complete: the select list, conditions, `order by`, group terms, window terms, `returning`, the set of an update and what its checks need (unique sets, foreign keys, the old row for the commit object), a join's other side, a body's outer references. **A column that is read but was not asked for must be an internal error, never a NULL or a zero value** (as #465 does for its covering scan), and where the set of columns is not known for certain, read all: say where.
> 2. **`readRow` allocates less:** measure first where its allocation goes (the slice of values, the copies of text and blobs, boxing), then cut what is safe. A value handed to a caller or kept in a spool or a group must not alias a buffer that the next row overwrites: that is the fault to plant.
> 3. A write's commit object must not change by a byte (hashes of the commit objects of the savepoint, differential, and simulation tests before and after, as #463 and #468 showed it), and no answer may change: the generated checks are the judge, plus your own search of 300,000 statements against SQLite over tables with many columns of every type, with and without each index.
>
> Planted bugs: a used column left out of the asked set for each kind of use above (found by the internal error or a wrong answer), and the aliasing fault; each found at 1,000 seeds by more than one in twenty by its own violation, controls clean.
>
> Measure with the suite's counters and the Linux profiles (`make bench-profile`), before and after: objects and bytes per operation, calls into C, and `readRow`'s share, for the scans of the suite (`stretch`, `rest-of-night`, `around`, the `ranges` and `aggregates` workloads). Times on this machine are for orientation only.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-column-reads/report.md`, under 350 words: what counts as used and where all columns are still read; where `readRow`'s allocation went and what was cut; objects, bytes, and calls into C per operation before and after; the proof that no commit object changed; the search's numbers; the planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Ask the cache for the columns a statement uses and reduce allocations per row. Keep access choices, answers, and commit bytes unchanged.

**Inferred intent:** A scan should pay for the values it needs, and a missed dependency should fail loudly.

### What I did

I traced the reads from the engine to the cache and started the Linux profiles for trails, ladders, ranges, and aggregates at medium.

### Why

The measurements in /bench/results put most of the objects of rest-of-night in the reading of a row.

### What worked

The core already accepts a list of positions on an index scan, including a scan by the primary key.

### What didn't work

The machine load exceeded the threshold for comparing wall times. The profiler said “It is above 1.50, so the shares of CPU time and the allocations of this run can be used, and its times cannot.”

### What I learned

An update collects keys first. It reads a full old row again only for each key it changes.

### What was tricky

A write can collect the entire key of a secondary index, including columns absent from the SQL. Also, the access rules use coverage to break ties, which can decide the order in which the engine encounters errors.

### What warrants review

Check both the planned columns and the retained values after later rows, especially for joins, subqueries, and writes.

### Future work

Compare both the values and the stored bytes with the original tree.
