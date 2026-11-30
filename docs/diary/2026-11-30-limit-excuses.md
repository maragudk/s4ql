# Diary: delete the excuses for a LIMIT that the total order made unreachable

Two rules landed on 2026-11-30: a LIMIT is refused unless its ORDER BY holds the primary key, and a scalar subquery fails at its second row. The generated checks still carried excuses for ties under a LIMIT and for a LIMIT without ORDER BY. This task deletes those that cannot be reached any more, so that a regression fails instead of being excused.

## Step 1: show each excuse unreachable, delete it, and plant two faults

**Author:** builder limit-excuses

### Prompt Context

**Verbatim prompt:** delete the excuses of the generated checks that two rules landed today made unreachable
**Interpretation:** for `ordered.compare`'s rank cut, the `limited` skip of `pair.due`, `excusedTextLimit`/`excusedTextLimitFirst`, the driver check's `reopened`, and anything of the same kind in those functions: turn each into a failure, run the checks at default size, and delete it if they pass; keep and explain any that is still reached; then prove the stricter checks catch two planted faults.
**Inferred intent:** the checks should judge a select with LIMIT exactly against SQLite, as the spec's new sentence on order says, so that a fault in the engine's LIMIT or sort cannot hide behind an excuse written for ties.

### What I did

Interim commit-less pass: added a failure where `ordered.compare` (`/internal/engine/orderby_test.go`) and the driver check's `orderedDiffers` (`/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`) met a rank of more than one row under a LIMIT, a `t.Errorf` beside the count "LIMIT that cuts a group of rows that tie" in `reachOrder` and beside each return of `excusedTextLimit` and `excusedTextLimitFirst`, and made `reopened` fail every error. `TestDifferential`, `TestConn_differential`, `TestEngine_orderBy`, `TestEngine_orderBy_paths`, `TestPair_orderBy`, `TestSimulation` (87 s together) and the driver check (41 s) passed; only the hand-written subtest of the text excuses in `TestPair_text` failed, as expected.

Then the deletions, in commit 6fba3585: `ordered.compare` and `orderedDiffers` require SQLite's rows in SQLite's order under a LIMIT, and keep the ranks for ORDER BY without LIMIT; `reachOrder` lost the tie count and counts the rows by `select 1`; `excusedTextLimit`, `excusedTextLimitFirst`, `pair.limitedAfter`, `pair.limitedBefore` and their subtest are gone; `pair.bothWays` compares the two instances' rows as a multiset instead of by number; `reopened` is a plain failure and `partOf` is gone. Docs: `/internal/engine/README.md` (the three paragraphs that described the rank cut and the text excuses), `/docs/todo/limit-order.md` step 4, and pointers in `/docs/todo/text-functions.md`, `/docs/todo/arithmetic.md`, `/docs/todo/generated-workload.md`.

Planted, each alone and restored with `git checkout`: (a) `limit.rows` in `/internal/engine/operator.go` skips the first row of its source; (b) `orderBy.sort` in `/internal/engine/access.go` drops the last ORDER BY term when the query is limited. Both failed `TestDifferential` and `TestConn_differential` at default size (3.6 s and 26 s).

### Why

With the key in every ORDER BY under a LIMIT, dense ranks under that order are all distinct, so the old per-rank multiset comparison and the "any part of a cut rank" rule could only ever hide a fault. Exact comparison is both stricter and cheaper (no second ranked query for a LIMIT).

### What worked

Making each excuse an explicit failure first gave a clean signal: the generated checks never hit any of them at default size, and the nightly-size numbers from step 2 of limit-order.md (0 reaches) agreed. The exact comparison caught planted fault (b) by order alone: "the engine gives the rows [...57..., ...3..., ...1...], and SQLite [...1..., ...3..., ...57...]".

### What didn't work

My first final version of `orderedDiffers` also required, for ORDER BY without LIMIT, as many rows as the select has. The driver check failed at once:

`go test -count=1 -timeout 40m ./drivercheck/` gave `"select v1 from t4 order by v3 desc" with the arguments [][]interface {}{[]interface {}(nil)}: s4ql gives 1 rows, and the select has 6 in SQLite` in TestSequences, TestGenerated, and FuzzSequence. A QueryRow gives one row, the first of the first rank, so `len(got) > len(rows)` and `min(end, len(got))` had to stay there. The engine's `ordered.compare` has no QueryRow, so it keeps the strict `!=`.

The harness refused compound shell commands that mixed `git checkout` with other commands; restoring the planted files took separate calls.

### What I learned

The skip of `pair.due` for a select that filled its LIMIT is not about ties at all: the rule fixes which rows a select gives, not which it reads. A delivered order stops at the last row given; a sort reads the whole range first. Its tally is still 101 at 400 sequences.

### What was tricky

Telling which of the excuses were about ties and which about reading: `reopened` looks like the `pair.due` case (rows read), but a run again in the same state chooses the same access, and a delivered total order reads in its one direction, so the rows read are the same; `pair.due` instead compares the engine with SQLite, which may read differently.

### What warrants review

- `ordered.compare` and `orderedDiffers`: the early return under a LIMIT, and that QueryRow keeps its partial comparison in the driver check.
- `pair.bothWays`: the multiset comparison now holds for ORDER BY and LIMIT selects of the two instances; the nightly-size TestDifferential passed with it.
- `reopened` failing every error: the argument is in step 4 of `/docs/todo/limit-order.md`.

Self-review (code-review skill, medium) found six items. Taken: stale passages in three todo files, and a stale comment in `openRows`. Judged: the strict `reopened` is sound by the argument above, and the interim run with it passed; the first-row check of an ordered select is already exact through `closeRows`. Left as open in the todo: the text check has no excuse for a delivered LIMIT that stops before a row SQLite reads after sorting, which is older than this step, the text side of the `pair.due` skip, and never reached. Not taken: a negative hand test for `textDifference` on a LIMIT select, since no excuse for one exists any more.

Long runs with the final code: `go test -count=1 -p 3 -v -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` passed in 6m15s; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/` passed in 3m15s. `make lint` passes.

### Future work

An exact `pair.due` for a select that filled its LIMIT needs the model's access (`stmttest.ChosenAccess`, `Delivered`), and for a delivered order a guard of the rows of the range up to the last row given, in the delivering direction; for a sort, `pair.accessRange` as for `readEvery`. The same model would give the text check its missing case.

## Step 2: make the planted-bug tests agree with the tightened checks

**Author:** builder limit-excuses (second builder)

### Prompt Context

**Verbatim prompt:** make the planted-bug tests agree with the tightened checks, with proof, and push
**Interpretation:** CI's `asan-engine (1)` failed `TestDifferential_plantedBugs/limitFirst` on pull request #216, because the strict comparison under a LIMIT reports the bug in words that its list of own failures did not hold. Run both planted-bug tests at their default sizes, and for each bug that fails, add the new wording only where the bug is shown to cause it and the seed passes without the bug.
**Inferred intent:** the tighter check should still be shown to catch the planted bugs of order and LIMIT, without widening what any check accepts.

### What I did

Ran `go test -count=1 -run '^TestDifferential_plantedBugs$' ./internal/engine/` at the default size (30 sequences) and with `-short` (3 sequences, the size that `slow()` gives the sanitizer job), and `TestSimulation_plantedBugs` at its default size. The simulation passed. The differential failed for four bugs of slice 13: `turnMixed` (seed 938), `limitFirst` (seeds 10, 106, 202, 234, 266, 362), `ascendLast` (202, 266), and `skipGap` (202, 394); with `-short` only `limitFirst` seed 10, as in CI. Every one of those failures is the LIMIT branch of `ordered.compare`, "the engine gives the rows [\"...\"], and SQLite [...]", as the rules choose or by a path that `pair.everyPath` forces.

Replayed each seed without a bug with `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -seed=<s> -sequences=1`: all eight passed. The planted-bug test also ran each finding seed again without its bug and found nothing.

In `/internal/engine/differential_test.go`, `the engine gives the rows ["` is now the first entry, the own failure, of `limitFirst`, which breaks nothing but a LIMIT, and the last entry of `turnMixed`, `ascendLast`, and `skipGap`. The comment on `finds` says why and gives the counts. A line in `/docs/todo/limit-order.md` under step 4 records it.

### Why

Under a total order a LIMIT has one right answer, so `ordered.compare` now compares its rows whole instead of by rank, and the rank message "where SQLite has the rows" no longer appears for a select with LIMIT. The bugs are still found; only the words changed.

### What worked

Three runs after the change gave the same counts: `turnMixed` 12 of 30 (1 by its own failure, least 1), `limitFirst` 6 of 12 (6, least 2), `ascendLast` 4 of 9 (2, least 1), `skipGap` 13 of 30 (2, least 1). `-short` passes. The driver check (`go test -count=1 ./...` in `/internal/sqlite/crosscheck`) and `make lint` pass. No list of `TestSimulation_plantedBugs` changed, so no run at the nightly's size was due.

### What didn't work

`go test -count=1 -run '^TestDifferential$' -seed 10 -sequences 1 ./internal/engine/` failed with `flag provided but not defined: -seed` from a test binary of another package: `go test` cannot tell that an unknown flag takes a value, so `10` became a package argument. Flags of the test binary go after the package, written `-seed=10`.

A shell command that held `.github` in a path was refused by the harness as a git command it could not verify; splitting it worked.

### What I learned

The planted-bug test draws the directions of its scans at random each run (`-directions` replays them), yet these counts did not move across three runs.

### What was tricky

Whether the LIMIT wording should count as the own failure of the order bugs too. `own` takes only the first entry, and making it first for `turnMixed`, `ascendLast`, and `skipGap` would have changed which failure their `least` counts; for them it stays an accepted failure, and only `limitFirst`, whose old own failure under a LIMIT is gone, takes it as its own.

### What warrants review

- The narrowness of `the engine gives the rows ["`: it comes from the LIMIT branch of `ordered.compare` alone; the other messages that begin "the engine gives the rows" format with `%v` or a newline.
- `turnMixed` is found by its own failure in 1 of 30, at its least of 1.

Self-review (`code-review` at low effort) found nothing.

### Future work

None from this step.
