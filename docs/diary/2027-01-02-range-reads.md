# Diary: what a short range and a read through an index cost beside SQLite

Short ranges, and joins that look rows up through an index, took 3.5 to 5.9 times as long as on SQLite. This work cuts what s4ql itself spends on them, and changes no answer.

## Step 1: One statement for all lookups of a join, and rows that are read ahead and lent

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: what a short range and a read through an index cost
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/range-reads`, on the branch `range-reads`, new from `main` at d610793a. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (SQLite's code and documents may be read). Scratch: `~/scratch/s4ql/range-reads/` only; delete only that. Other builders may work on this machine (on generated checks in `internal/sql/stmt/stmttest`; you own the engine, the core, and the binding): run one test process at a time, with `GOMAXPROCS=4`, and hold your runs when the lead asks for a window to measure in. No full run at the nightly's sizes locally, and no mutation round: CI does both.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; JSON only with `encoding/json/v2`; nothing for state that no writer produces; formats and the public API break freely; compute is not free), then `docs/spec.md`, `docs/todo/statement-cost.md` (seven rounds of this work; the last, "reads by key", merged as #486, is the model for yours: what it kept between runs, its planted bugs, its search), `docs/todo/access.md`, and `bench/README.md`.
>
> ## Where it stands
>
> The idle benchmark of 2027-01-02 at c44cfc74 (`bench/results/2027-01-02-c44cfc74-*`, with the Linux profile's shares): reads by key fell by a quarter. What is left over 3.5 times SQLite, small / medium: `open-faults` 5.88 / under 3.5 (86.9 / 104.2 µs), `stretch` 4.96 (26.3 / 31.7 µs), `trails-at-post` 4.70 / 3.52 (13.8 / 15.5 µs), `fullest-days` 4.59 / 4.21, `last-night` 4.41 / 3.53 (8.9 / 8.7 µs), `faint` 4.20 / 3.68 (39.1 / 42.1 µs). The profile at medium, share of CPU with callees:
> - `open-faults`: allocation 18.5, SQLite's C 18.0, engine 17.9, kernel file calls 16.2, core 14.3; `core.(*indexSteps).first` 34.0, `sqlite.(*Stmt).StepRow` 12.9, the loop in `engine.(*spoolCursor).fill` 9.7.
> - `stretch`: files 25.1, C 18.7, engine 15.8, allocation 12.8, core 11.6; `core.(*conn).getColumns` 35.2, `core.(*Cursor).Next` 17.9, `engine.buildQuery` 8.2.
> - `fullest-days` (few samples): `StepRow` 33.7, `engine.(*grouping).row` 24.7, `core.rowOf` 13.5.
>
> ## The task
>
> Cut what s4ql itself spends on a short range, on a read through an index (the index's entries, then the rows by key), and on a range with a filter, without changing any answer. Profile first (`make bench-profile PROFILEOUT=<dir>` runs in a Linux container, Docker is in `~/.docker/bin`; or Go's profiler on the packages' benchmarks), rank what you find by share, and take the costs in that order. Candidates to check, not to assume:
> - **A read through an index** (`indexSteps.first`, then a read by key for each entry): how many calls into C and how many statements each row takes, and whether one statement of SQLite can give the rows of the entries, as #486's `Stmt.Run` did for a read by key. The rows, their order, and the errors must stay exactly those of the two steps; say how you know (the order of an index's entries with equal keys, a row deleted between, collations, types).
> - **Allocation for each row** of a range (`spoolCursor.fill`, `Cursor.Next`, `rowOf`): values borrowed for a row that is folded or filtered away at once, as #480 did for aggregates, with the test switch `PoisonRows` to show that nothing keeps a borrowed value.
> - **`engine.buildQuery` for a range:** what #486 keeps for a simple select and a range does not.
>
> **Not yours, and not to be built** (they are open questions of architecture with the lead): which connection a read uses, a reader's position from SQLite's data version, memory mapping, and any pragma of durability. The kernel's file reads (`pread64`) belong to the first. If your profile shows another cut that needs one of them, write it up in `statement-cost.md` under "Open" and go on.
>
> ## Checks
>
> - The hand tests of the packages you touch; the shards of the profiles that run ranges, index reads, and filters and their neighbours at CI's size, in the engine and the driver check; **planted bugs for everything you keep between runs or borrow** (stale after a change of the schema or of an index, kept for another argument type, a borrowed value kept past its row, an entry of the index read and its row changed or deleted by the same statement), each found by its own violation by more than one in ten of 1,000 seeds in the normal and the no-crash build; say the fewest finds in any 100 seeds in a row.
> - A search of your own against SQLite: a few hundred thousand ranges and index reads, forward and backward, with `limit`, with equal keys, with NULLs, with writes and changes of schema and of indexes between them; none may give other rows or another order.
> - Measure with profiles, allocation counts (`-benchmem`), and instruction counts, not wall time on a shared machine; the lead measures wall time on an idle machine after the merge.
> - Record the round in `docs/todo/statement-cost.md` under a heading of its own: what was cut, by how much, what is left and why.
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording), and have fixes after the review looked at again by one of the two. Write the first step of the diary with the diary skill. Before every push: the root package, `internal/sql/mutation`, `TestJobs`, `TestReachedFiles`, the replay suite (`TestSeedReplays`, `TestPinnedExamples`), lint. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-range-reads/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 350 words: a table of each cost (function, share before, what you did, share or instructions after), the planted bugs with their finds, the search's numbers, what you wrote up as open, the review by family with model, commits. Then wait in your tab: the lead runs CI and `premerge` and sends failed jobs back to you. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** Profile short ranges, filters, and joins, take the costs in the order of their shares, and show by planted bugs and a search that no row, order, or error changes.
**Inferred intent:** Bring the reads that applications make most closer to SQLite's own cost without giving up trust in the answers.

### What I did

I profiled `trails`, `ranges`, and `aggregates` on Linux with `make bench-profile`, and counted instructions and objects on macOS with a small program in `bench/` that is not committed. For `open-faults` and `stretch`, a third of the time went to starting the lookup of each outer row.

In `/internal/sqlite`, `Stmt.StartRows` and `Stmt.StepRows` read up to 32 rows in one call into C, into a `Batch`. In `/internal/core/index.go`, a `Cursor` of a transaction that only reads can read ahead, and can hold its table and its statement and start over for the next scan. In `/internal/engine`, `lend` lets scans, joins, and lists overwrite the row that they gave last, where the operator above folds it, filters it away, or copies it, and a join has one held cursor for all its lookups. In `/internal/engine/direct.go`, a join of stored columns with simple conditions is now kept whole, as #486 did for one table. The driver borrows rows too, since it copies each value.

`open-faults` and `faint` take half the instructions that they took, `rest-of-night`, `stretch`, and `dusk-and-dawn` a quarter less. The table is in `/docs/todo/statement-cost.md`.

`TestEngine_lentRows` and `TestCursor_Again` are new: generated reads against SQLite with the lent rows poisoned, and scans on held cursors against the same scans on their own. Five planted bugs are new, and joins are now among the reads of `TestEngine_direct`. After the review I ran the 15 profiles of ranges, joins, and groupings in the simulation and the driver check.

### Why

The brief asks for the costs in the order of their shares. A lookup for one row did everything that a scan of a million rows does to begin with, and a row that is folded at once was allocated anew.

### What worked

The generated test with poisoned rows found a fault within half a second of the change that made it: a batch that was given back still said that its statement stood at a row, so the first row of a sorted scan came twice. Counting instructions showed cuts of a few percent on a machine that was busy with other builders.

### What didn't work

- I let a join deliver an ORDER BY that leaves out pinned key columns, which saves the sort of `stretch` and `open-faults`. The engine's hand tests and three profiles passed, and then `TestSeedReplays`, `TestPinnedExamples`, and `TestConn_differential` failed with `the event of the join has statement.order "delivered", and the model "sorted"`. The model is in `/internal/sql/stmt/stmttest`, where another builder works, so I took the cut back. It is an open item, with its gain.
- The first form of the planted bug `resolvedLent` could not be found, because the kept scan is a clone already. The copy that it left out was needless and is gone, and the bug sits elsewhere.
- The review found that the rows that a batch had read before a failure of the cache were lost. I made them come first, and the second review found that worse: SQLite can have rolled the read transaction back at the failure, so a lookup made while those rows are given would read a newer state. The error comes at once again, and a test holds it to the call that meets the failure.
- The tests read the scans of a streaming join through `orderedReader`, which hid the held lookups, so the generated checks ran them only below a sort. The codex reviewer saw it. The reader passes them on now.
- Two of my tests in `/internal/sqlite/shared_test.go` would have failed in a browser, where a batch holds one row. They are rewritten to hold for both.
- My first run of the simulation failed with `S4QL_PROFILES: no profile has the name "accesses"`. The names are `access` and `inlookup`.
- `make fmt` fails here because `goimports` is not on the path, and `make test-browser` because there is no Chromium. I used `gofmt`, and `go vet` with the tag `s4ql_browser`.

### What I learned

Within one scan, SQLite already gives the rows of an index's entries in one statement, since the scan names its index. The two steps of the brief were those of a join. Keeping them as two statements kept the order of the loops and every error.

A third of a grouping's work on a row was copying the struct of a condition, about 450 bytes, twice for each test.

### What was tricky

What may keep a lent row is a question for each operator. `lend` walks from the top down and stops at the first operator that it does not know to copy. The planted bugs plant exactly that: a sort that keeps what it was lent, and a kept plan that lends to a reader who keeps rows.

A held statement may be used again only for the same text. `scanShape` has what the text depends on: the index, the columns, the direction, the number of pinned values and which are NULL, and the kinds of the bounds.

### What warrants review

- `/internal/engine/operator.go`, `lend`, and who calls it.
- `/internal/core/index.go`: `scanShape`, `indexSteps.again`, and `Cursor.waits`.
- `/internal/engine/direct.go`: `joinConditions` and `joinedAgain`.
- `/internal/engine/README.md`: cursors of one statement may now close out of order, where one is the held cursor of a join.

To validate, run `S4QL_ENGINE_SIM_SEEDS=1000 go test ./internal/engine -run 'TestEngine_lentRows|TestEngine_direct' -v` and `S4QL_SIM_SEEDS=1000 go test ./internal/core -run TestCursor_Again -v`, which print what the runs reached and the finds of each planted bug.

### Future work

The order cut needs the same rule in the model of joins. Aggregates of one row are still built at each run. Both are under "Open" in `/docs/todo/statement-cost.md`. A comparison in wall time needs an idle machine.

## Step 2: The data version merged, and a test that fails the first call too

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> Lead here. Strong result. Before premerge: the branch data-version (head 85d6f105, in CI and its full premerge now) lands before you: a read connection asks pragma data_version after begin, in the same call into C, and keeps its position and schema version while the number stands (Reader.Read, conn.snapshot, four planted bugs of the core and one of the engine). Merge origin/data-version into your branch now, so that your head holds both and one full run covers it. On the merged tree: the hand tests of internal/core, internal/sqlite, and internal/engine in full (you had not rerun the engine package since b0983f19a), your five planted bugs and the kept-plan ones at 1,000 seeds, the core's planted bugs of data-version at CI's size, make test-asan for internal/sqlite and internal/core, TestJobs, TestReachedFiles, replays, pins, lint. Have the last test change looked at by one reviewer. Push, add a line to the report, and wait.

**Interpretation:** Merge the other branch, and show on the merged tree that neither change breaks the other.
**Inferred intent:** One full run in CI for both branches.

### What I did

I merged `origin/data-version` and ran the checks that the lead names on the merged tree. Two files conflicted: `/docs/todo/statement-cost.md`, where both sections stay, and `/bench/testdata/counts.json`, which I wrote anew. A codex reviewer read the last test change, and I changed the test in `/internal/core/index_test.go` after its two findings.

### Why

Both branches change what a read connection does at its start and in its scans, so the checks of either alone do not cover the two together.

### What worked

The counts of the merged tree are exactly the sum of the changes of both branches, for each operation. To see whether the test finds the faults that the reviewer named, I built two wrong versions of `/internal/core/index.go` with `go test -overlay`, which leaves the sources alone while other tests build from them. It finds both.

### What didn't work

The test of a failure during a read-ahead did not reach a failure in the first call after rows that it had read. Rows of 900 bytes fill a batch with four, which is a page, and SQLite gives the fifth from a page that it has read already, since an inner page of a table without rowid holds rows too. The test now starts at five keys, so that a page ends within the first batch.

### What I learned

A scan that fails at a page boundary depends on where the scan starts, so a test of it has to vary the start.

### What was tricky

`make test-asan` runs every package and every fuzz test that links C. For two packages it is `make asan-test` with `ASANPKGS`, in the same container.

### What warrants review

The subtest of `TestCursor` on a scan that reads ahead and meets a read that fails, in `/internal/core/index_test.go`.

### Future work

None beyond step 1.

## Step 3: The rare bugs merged

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> Lead here. One more branch lands before you, and it meets yours in the counts: rare-bugs (#488, head cadb0a3e), which changes what 25 profiles of stmttest draw (recounted, 115 more pinned rows, new symptoms in the lists of planted bugs, TestCleanRuns takes the first seed that finds its bug) and touches no code of the engine outside its tests. Merge origin/rare-bugs into your branch as well, resolve the count and pin files by recounting the profiles both of you changed (make recount PROFILES=<name>), and rerun on the merged tree: your five planted bugs and the kept-plan ones at 1,000 seeds, the 15 profiles in simulation and driver check at CI's size, TestCleanRuns, TestJobs, TestReachedFiles, replays, pins, lint. If a planted bug of either branch now misses or is found by another violation, show the cause by a replayed seed before you change a list. Push, add a line to the report, and wait: one full premerge on your head then covers all three branches.

**Interpretation:** Merge the third branch, and show that its counts, pins, and lists of planted bugs hold on the engine of this one.
**Inferred intent:** One full run in CI for all three branches.

### What I did

I merged `origin/rare-bugs`, recounted the 25 profiles that it changed, and ran what the lead names, with the whole of `TestSimulation_plantedBugs` beside it. I changed no list, pin, or count.

### Why

The counts and the symptoms of that branch were taken on an engine without held lookups, lent rows, and kept joins.

### What worked

The merge had no conflict, since this branch changed no file of counts. The recount wrote every file as it was. Every planted bug was found as before: the twelve of this branch's tests by as many seeds as before the merge.

### What didn't work

Nothing failed.

### What I learned

A file of counts says what the generators draw, so a change of how the engine reads leaves it alone.

### What was tricky

Nothing.

### What warrants review

Nothing new: the merge has no edit by hand.

### Future work

None.
