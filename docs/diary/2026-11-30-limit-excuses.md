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
