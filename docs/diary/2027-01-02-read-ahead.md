# Diary: a batch of rows reads no further than the statement needs

The batches of `/docs/diary/2027-01-02-range-reads.md` made one operation of the benchmark slower, a `limit 8` over an index. This work bounds what a batch reads by what the statement takes, and changes no answer.

## Step 1: The LIMIT says how many rows a batch may read

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: a batch of rows reads no further than the statement needs
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/read-ahead`, on the branch `read-ahead`, new from `main` at ba42f644. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (SQLite's code and documents may be read). Scratch: `~/scratch/s4ql/read-ahead/` only; delete only that. One other builder works on this machine (`rare-bugs-2`: it strengthens generated checks in `internal/sql/stmt/stmttest` and the lists of planted bugs; you own the engine, the core, and the binding): run one test process at a time, with `GOMAXPROCS=4`, and hold your runs when the lead asks for a window to measure in. No full run at the nightly's sizes locally, and no mutation round: CI does both.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; JSON only with `encoding/json/v2`; nothing for state that no writer produces; formats and the public API break freely; compute is not free), then `docs/spec.md`.
> Then read `docs/todo/statement-cost.md` (the last round, "ranges and reads through an index", merged as #490, is what you correct: rows come from SQLite in batches of up to 32 for each call, `Stmt.StepRows`, `Batch`, `indexSteps.readMore`) and `bench/README.md`.
>
> ## What was measured
>
> The idle benchmark of 2027-01-02 at 513d6352 (`bench/results/2027-01-02-513d6352-*`) against the one before at c44cfc74: every range and group operation got faster, and one got slower: **`latest-of-microphone` at medium, 13.3 → 14.6 µs (+9.4 %)**, its ratio to SQLite 1.60 → 1.75. Its calls into C halved (12 → 6), and its `pread` calls for each operation rose from 6.51 to 9.62, against SQLite's 6.50. The statement has a `limit 8`. The likely cause, not confirmed in the code: the batch reads ahead past what the `limit` lets out, and the rows read ahead cost pages. `indexSteps.readMore` (`internal/core/index.go`, about line 1271), which doubles the batch, is where to look first.
>
> ## The task
>
> 1. **Find the cause** by counting page reads (the suite's traces, or SQLite's status counters in a test) for that operation before and after #490, and say exactly which rows are read that the statement never gives.
> 2. **Fix it so that a statement reads no row that the statement before #490 would not have read,** wherever the engine knows a bound: a `limit` (with its `offset`), a read by key or by a unique index, `exists`, `in` lookups that stop at the first match, the inner side of a join that needs one row, a cursor that the caller closes early after its first rows. Where nothing bounds the read, the batch may grow as now. Decide how the first batch is sized where the bound is not known (a caller who reads two rows of a large range and closes): say what you chose and what it costs each way, with page reads and instructions.
> 3. **Look for the same fault in time, not only pages:** rows read ahead and then dropped also cost their decoding and allocation. Count rows read against rows given for every operation of the benchmark suite (a test switch or a counter; `statement.rows_read` in the telemetry may already say it: check that what telemetry reports as rows read is still right and says what a caller would expect, and tell the lead if batches changed its meaning).
> 4. Nothing else of #490 changes, and no answer changes. An error that a row read ahead raises must not reach a caller who would never have read that row: check what happens today when row 9 of a batch fails (a value over a limit, an overflow in a computed column, an I/O error) and the statement has `limit 8`; the rule is SQLite's answer or an error, and **an error for a row that the statement does not need is a fault here**, since before #490 it did not come. Show it with a test either way.
>
> ## Checks
>
> - A test that counts rows read for each bounded form above and fails when one reads past its bound; a planted bug that reads a batch past the `limit`, found by its own violation by more than one in ten of 1,000 seeds in the normal and the no-crash build (fewest finds in any 100 in a row); the planted bugs of #490 (`aliasSorted`, `resolvedLent`, `joinLookupKept`, `heldShape`, `heldValues`) at 1,000 seeds again.
> - The hand tests of the engine, the core, and the binding; the shards of the profiles with `limit`, ranges, joins, and `exists` at CI's size in the engine and the driver check; `make test-asan` for the packages of the binding and the core you touched.
> - A search of your own against SQLite: a few hundred thousand statements with `limit` and `offset` over ranges, index reads, and joins, with rows that fail just past the bound; none may give other rows, another order, or an error SQLite does not give for a row within the bound.
> - Instruction counts and page reads before and after for `latest-of-microphone`, `last-night`, `trails-at-post`, `stretch`, `open-faults`, `find`; no operation may get worse by more than noise.
> - Record it in `docs/todo/statement-cost.md` under the round of #490.
>
> The report: the cause with the rows read against given; what you bounded and how the first batch is sized; the error case of row 9 before and after; page reads and instructions before and after; the planted bug's finds; the search's numbers; the review by family with model; commits.
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording), and have fixes after the review looked at again by one of the two. Write the first step of the diary with the diary skill. Before every push: the root package, `internal/sql/mutation`, `TestJobs`, `TestReachedFiles`, the replay suite (`TestSeedReplays`, `TestPinnedExamples`), `TestCleanRuns`, lint. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-read-ahead/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 350 words. Then wait in your tab: the lead runs CI and `premerge` and sends failed jobs back to you. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** Find which rows are read for nothing, stop that wherever the engine knows where the reading ends, and show by counts, a planted bug, and a search that nothing else changes.
**Inferred intent:** Keep what the batches gained, without a cost or an error for a row that nobody asked for.

### What I did

I built the code before the batches, with them, and with each form of the fix in clones under scratch, patched to count the rows and the page-cache misses of SQLite, and ran each operation of the benchmark alone. `latest-of-microphone` read 12 rows for the 8 that it gives: the LIMIT bounded the first batch of 4, and the second of 8 went past it.

In `/internal/core/index.go`, `Cursor.ReadAhead` takes a pointer to the number of rows that the caller takes yet, and no call into SQLite reads more. In `/internal/engine/operator.go`, `lend` carries an `ahead` down the operators, and each changes it for its source. `limit` counts down what it takes yet, a join passes that to its outer rows only where each pair needs one, and groups under a LIMIT are read one row at a time. For the driver without a LIMIT, a scan starts with one row, and then reads as many as it has given and one more. `Cursor.Dropped` counts what was read for nothing, for the tests.

`/docs/todo/statement-cost.md` has the counts, the costs of each size of a batch, and what happens to a row that fails.

### Why

A row that is read for nothing costs its pages and its decoding. Worse, a failure to read it stopped the instance, for a statement that did not need the row.

### What worked

Counting rows and misses for each operation gave the cause in one run, and showed that three more operations read a row or more for nothing. Rows that the cache fails to read right after the last one that is needed make a test that cannot pass by accident. With the batches as they were, 21 of its 36 forms fail.

### What didn't work

- The first form doubled the batch at each call. Both reviewers found a fault in its bound. Codex: long rows end a batch early, so a scan could drop 31 rows after 6 given. Opus: the lookups of a join began at one row for each outer row. Counting the rows given, over all lookups, settles both.
- The first form also read one row at a time for every grouping that gives its groups as it goes, also in a body that a sort or an aggregate reads whole. The Opus reviewer saw that. `readAhead` now tells such a grouping that every row is read, and the second look found two sorts that did not say so yet.
- A test hung for 10 minutes, because it opened an instance on a cache whose lease the first one still held. `instance.restart` closes it first.
- The same test then failed for some seeds with `sqlite: string or blob too big (code 18)` for `select k from t order by k`, which does not read the long column. The tests draw how many sets of columns a transaction asks the cache for, and with few sets a read takes columns that the statement does not name. The statements that need the long rows now run without the limit. I found it only by running the test many times.
- The brief names `offset`, which s4ql does not support, so there is nothing to bound.

### What I learned

The bound has to be read at every call and not once, because a filter between the scan and the LIMIT makes the scan give more rows than the LIMIT takes. Each row that the LIMIT takes needs one of the scan at least, so what it takes yet is always a safe number.

### What was tricky

Giving the rows of a batch before its failure would hide the failure from a caller who stops. It is not safe: SQLite can have rolled the read transaction back. So without a LIMIT a failure of the cache can still come up to a batch early, and a test holds it to that.

### What warrants review

- `/internal/engine/operator.go`: `lend`, `readAhead`, and `ahead.below`.
- `/internal/core/index.go`: `indexSteps.most`.
- `/internal/engine/used_test.go`: `TestEngine_readAhead`, and the new violation in `runLent`.

To validate, run `go test ./internal/engine -run TestEngine_readAhead` and `S4QL_ENGINE_SIM_SEEDS=1000 go test ./internal/engine -run TestEngine_lentRows -v`, which prints the finds of each planted bug.

### Future work

None beyond a measurement in wall time on an idle machine, which is the lead's.
