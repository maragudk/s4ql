# Diary: fail a scalar subquery that finds more than one row

Markus decided on 2026-11-30 that a subquery used as one value fails when it finds more than one row. SQLite takes the first row, which is arbitrary without an order; the SQL standard, PostgreSQL, and MySQL give an error, and it fits the spec's "SQLite's answer or an error". This diary follows a chain of small builders on the branch `subquery-rows`: the first does the engine and its hand-written tests, and later ones adapt the generated checks, one check each.

## Step 1: the error in the engine and the driver, the forward scan, and the hand-written tests

**Author:** subquery-rows (builder)

### Prompt Context

**Verbatim prompt:** You are a builder on s4ql (`maragu.dev/s4ql`, repo `maragudk/s4ql`): a Go SQL database with its own SQL engine, whose results are judged against SQLite as an oracle. You are the **first of a chain of small builders on one branch**. Your part is the engine's code and its hand-written tests only; later builders adapt the generated checks, one check each. [...] **A subquery used as one value fails when it finds more than one row.** [...] **The error is one of s4ql's own**, of the kind that s4ql gives where it refuses to copy SQLite's answer for an expression (such as arithmetic on text or integer overflow) [...] **It is an error of evaluation, decided from the rows** [...] **The subquery stops at its second row.** [...] **A scalar subquery's scan no longer draws a direction.** [...] its scan runs forward by its access, always. [...] Remove from the scalar subquery's path the draw and any tie-break that only served "which row is first", if it is cleanly separable; note what you leave. [...] **The generated checks are not your part.** [...] run each once at its default size, and list in `docs/todo/subquery-rows.md` which tests fail, with one example failure line each and the function that judges the case [...] (The full brief is in the lead's session; the parts above are the ones that decide the design.)

**Interpretation:** Add an evaluation error of s4ql's own for a scalar subquery's second row, mapped through the driver like the arithmetic errors; make the subquery read forward without a draw and stop at its second row; adapt and add hand-written tests in the engine and through `database/sql`; record the rule in the roadmap and a new todo file; list, without fixing, the generated checks that now fail.

**Inferred intent:** Make the value of a subquery never depend on an order that nothing fixes, and make which error a failing subquery gives deterministic, so that the generated checks can later compare it exactly and lose their tie excuses.

### What I did

Read `docs/spec.md`, `docs/todo/operators.md`, `docs/todo/limit-order.md`, and `internal/engine/subquery.go` whole, and the rest by `grep`. The subquery is computed once per run, in `build.compute`, before the statement reads a row, by `build.value`. Correlated subqueries are refused, so "evaluated per outer row" cannot happen; `exists` and `in (select ...)` are not supported; a scalar subquery stands only in the `where` of a select, an update, or a delete.

- `/internal/engine/errors.go`: `ErrSubqueryRows` and `subqueryRowsError{offset}`, whose `Is` matches `ErrSubqueryRows` and `expr.ErrEvaluation`. Message: `s4ql: subquery used as a value gave more than one row (at offset N)`, N the opening parenthesis.
- `/internal/engine/subquery.go`: `build.value(ctx, in, offset)` reads up to two rows (one with `limit 1`) and fails at the second. Without a LIMIT, the subquery's ORDER BY is not built into its access (`inside.order` stays empty, `limited` false), so nothing is sorted and its rows come by the access of its conditions.
- `/internal/engine/access.go`: `reading.inner` gives `e.reading(false)` with `backward` false, so no draw, also not from the seeded sequence, and forward under any forced direction.
- `/errors.go`, `/s4ql.go`: `s4ql.ErrSubqueryRows`, mapped in `publicError` before the branch of `*expr.Error`; the docs of `ErrEvaluation` and of the errors list it.
- `/internal/engine/bugs.go` and the engine's README: the meanings of `lastRow`, `firstNotNull`, and `orderIgnored` under the rule, and the README's sections on subqueries and on the order under a LIMIT.
- Tests: in `/internal/engine/subquery_test.go`, the 20 calls of `subqueryReads`/`subqueryWrites` whose subquery finds several rows moved to `subqueryRowsCalls`, checked directly; the tie rounds of the first subtest removed; new subtests for none/one/two rows, a third row not read, an earlier evaluation error, the unused ORDER BY, LIMIT 0/1/2/?, every statement kind through Exec and Query, transactions, and 50 runs. `TestEngine_report`, `TestReport_span`, `TestFilter`, `TestSubqueries` adapted or extended; `TestSubquery` in `/conn_test.go` got a subtest through `database/sql`.
- Docs: `/docs/todo/subquery-rows.md` (new, indexed in `/docs/todo.md`), the item removed from `/docs/todo/operators.md`, the rule in `/docs/roadmap.md` under slice 15.

### Why

Making the error match `expr.ErrEvaluation` gives it every effect of an evaluation error (outcome, count of changes, transaction, the excuses' `ofRow`) without a branch in the engine. Building no ORDER BY without a LIMIT is what makes "forward by its access" true and the subquery stream to its second row; with a LIMIT the order is total and must be kept, and it may be delivered backward by an index.

### What worked

A throwaway test that ran every call of the old lists on an instance and printed those that gave `ErrSubqueryRows` (in and outside a transaction) found the 20 calls to move without reasoning about each. The expected events in `TestEngine_report` were all right on the first run after predicting them by hand. Reverting `reading.inner` to a draw made the 50-run subtest and `TestFilter` fail, so the tests do see the draw.

### What didn't work

- A shell command with a here-doc python script that held `!=` in its text was refused by the worktree guard: "this command is too complex to verify that it stays inside the worktree". Writing the script to the scratchpad and running it separately worked.
- `go test -count=1 ./internal/engine/ -run TestZZClassify | grep ROWS` printed nothing: `fmt.Println` output of a passing test shows only with `-v`.
- In `TestReport_span`, `update t set w = w / 0` gave `not_supported`, not an evaluation error, on the fake table; `delete from t where 10 / (w - 10) > 0` gives the division by zero.
- My first expected offsets for `10 / y` were wrong (46, actually 49), and `select * from t` without `order by` comes in a drawn order, so the state helper needed `order by k`.

### What I learned

- `TestEngine_subquery` is hand-written, but it judges through the pair of the generated checks (`pair.step`), which does not know the new error; the calls with several rows had to leave the pair and be checked directly.
- The seeded draws of an engine (`Options.Directions`) were consumed by every subquery; now they are not, so the directions of later queries of a seeded engine shift.

### What was tricky

Deciding what "forward by its access, always" means with a LIMIT whose total order an index delivers backward: the order must be kept there, so the scan reads backward. And whether the forced paths of the tests should still apply to a subquery: they do (the access code is shared and worth exercising), so which error comes can differ between paths, as it already can for a query.

### What warrants review

`build.value` in `/internal/engine/subquery.go` (the loop, `stop`, and the planted bugs in it), `reading.inner`, and the claim that not building an ORDER BY without LIMIT is safe: its names are still looked up in `subqueries.names`, before the build. The list of failing generated checks in `/docs/todo/subquery-rows.md`.

The self-review (the `code-review` skill, at medium, over `origin/main...HEAD`) found six things. Two are the known state of the branch: CI goes red until the generated checks are adapted, so the branch must not be merged before; and `orderIgnored` now changes a value only with `limit 1` and an ORDER BY its access does not deliver, so its pinned counts need a new shape of the bug or of the generated subqueries (recorded under "Open" in the todo). A subquery that the statement does not compute (a condition that is never true, LIMIT 0, a read-only write) does not fail; that is slice 15's existing rule, kept and now recorded. Stale text fixed: the doc of `ErrEvaluation` (which promised an operator in every message), the comments of `outcomeOf` and `ran`, and a paragraph of the engine's README on the planted bugs. The shift of the seeded draws is recorded in the todo and in the last commit message.

### Future work

The generated checks, one builder each; a planted bug of the new rule; removing the tie excuses of subqueries; a sentence for the spec, proposed in the report.

## Step 2: the engine's differential checks judge the rule exactly

**Author:** subquery-rows-2 (builder)

### Prompt Context

**Verbatim prompt:** make the engine's differential checks judge the new subquery rule exactly (the lead's prompt context for this step; the full brief is in the lead's session: `stmttest` knows the error; the pair predicts NULL, one row's value, or `ErrSubqueryRows` from the model; delete the candidates of several rows, `subqueryErrorOfOne` and its text twin, and unreachable tie kinds; change no generator; add floors; plant three faults in `build.value`; run `TestDifferential` once at 400 sequences).

**Interpretation:** Teach the tests' reader of evaluation errors the new message, replace "any candidate row" with an exact prediction from SQLite's rows after the subquery's LIMIT, judge the error's offset, remove the excuses that only existed because a subquery drew a direction, and move the counts and floors that the rule moves.

**Inferred intent:** Make `TestDifferential` and `TestConn_differential` a real oracle for the new rule, so that the next builders can adapt the generators, the simulation, and the driver check against checks that bite.

### What I did

- `/internal/sql/stmt/stmttest/arithmetic.go`: `ErrSubqueryRows` and a second branch of `evaluationPattern`, read by `EvaluationOf` as an `*expr.Error` with no operator; a subtest in `/internal/sql/stmt/stmttest/arithmetic_test.go`.
- `/internal/engine/subquery_test.go`: `subqueryFound` (was `subqueryCandidates`) with `subqueryRows`, `newSubqueryCall`, an exact `subqueryCall.check`, `subqueryCall.rowsError`, `subqueryRowsOf`, `excusedSubqueryRows`, `subqueryRuleOf`; `TestSubqueryFound` (was `TestSubqueryCandidates`); the calls of `subqueryRowsCalls` folded into `subqueryReads` and `subqueryWrites`, plus two of two subqueries.
- `/internal/engine/expression_test.go`: `pair.justify` judges the kind `stmttest.ErrSubqueryRows` by `rowsError`; `checkArithmetic` gives it its own excuse; `pair.textOneDirection` and its test deleted.
- `/internal/engine/differential_test.go`: `errAnswer` reads the error; `pair.force` gone; a judgement after the check of types in `pair.step` for statements without arithmetic; `subqueryErrorOfOne` and the text twin in `pair.bothWays` deleted; `pair.checkType` leaves the rule of SET out where a subquery fails first; the symptom of six planted bugs.
- `/internal/engine/simulation_test.go`: `run.flattened` uses `newSubqueryCall`.
- `/internal/engine/testdata/reached/`: tie kinds removed, a kind renamed, floors added, both `.tsv` recounted with `S4QL_RECOUNT=1`.
- Docs: `/internal/engine/README.md`, `/docs/todo/ci.md`, `/docs/todo/subquery-rows.md`.

### Why

Under the rule a subquery's outcome is a function of the rows that its WHERE finds after its LIMIT, which SQLite can list exactly, so there is nothing left to accept loosely; the old candidates, the forced values of the other instance, and the excuses by direction all served "which row is first".

### What worked

The first run of the three target tests after the rewrite passed, and the first recount showed only the tie kinds and a handful of small per-profile drops. The planted faults (a) first row's value in place of the error and (b) the error at one row each failed 11 sequences at default size by the new messages. Replaying the five failing seeds of the 400 run with a prebuilt test binary (`engine.test -test.run '^TestDifferential$' -seed N -sequences 1`) took seconds each.

### What didn't work

- A Python here-doc to edit `arithmetic.go` was refused by the worktree guard: "this command is too complex to verify that it stays inside the worktree". Edit did it.
- The first recount wrote no row for "reached: subquery that gave ErrSubqueryRows": `stmttest.Reached.recount` writes a kind that is not exact only if the `.kinds` file requires it. I added provisional floors of 1, recounted, and then set them to a third of the totals.
- Planted fault (c), `inside.how.backward = true` in `build.value`, passed both tests: that reading only reaches an access that does not deliver an order, where the direction decides nothing but the rows before the second match. Reversing `in.s.access.backward` for every subquery scan failed 11 sequences by a wrong value under `limit 1`.
- The run at 400 sequences (`go test -count=1 -p 3 -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400`, 713 s) failed five sequences with "the engine gives evaluation error ("s4ql: subquery used as a value gave more than one row (at offset 76)"), and the rule "s4ql: not supported: an integer literal for the column outer.x.y of type REAL"": the engine checks SET after computing the subqueries. Fixed in the judgement (`subqueryRuleOf`), not excused; the same command then passed in 442 s.
- A first try at the plant for the item of `ci.md` did not build: `undefined: errors`, `undefined: expr` in `/internal/engine/subquery.go`.
- `TestDifferential -scanall` fails at default size on writes with arithmetic and no subquery (seeds 653, 1869, 206, 2510, 2511), so an excuse that I wrote for `-scanall` after the review was removed again as untestable.

### What I learned

The floors of a `.kinds` file also decide which kinds a recount writes to the `.tsv`. A subquery that fails changes the state of the rest of the sequence (a write no longer happens), so small per-profile counts move for reasons unrelated to subqueries. `update.check` must come after the source because NOT NULL depends on whether the update finds a row, which fixes the order "subqueries, then SET".

### What was tricky

Deciding where the subquery error is judged so that refusals still come first: inside `pair.justify` for statements with arithmetic (whose refusals `checkArithmetic` handles), after `pair.checkType` for those without, and with the SET rule left out only where a subquery fails before it. And deciding that the item of `ci.md` is narrowed, not closed: the excuse is gone, but `pair.due` still models no row of a subquery.

### What warrants review

`subqueryCall.rowsError` (order of conditions as the engine's order of computing, the offset of the term's parenthesis), the judgement added to `pair.step` after the check, and the SET exception in `pair.checkType`, which accepts the refusal of SET where a subquery would fail, as a statement that can change no row computes none. The self-review (`code-review` at medium over the two commits) found `TestSimulation` failing (known, the next builder's), the `-scanall` gap, a doc claim that the two instances read every subquery alike (true only for writes with an expression), and stale "candidates" wording in the README; the last two are fixed.

### Future work

The generators (more subqueries that find two rows), the simulation's acceptance of the error, the driver check, a planted bug of the new rule, and a check of the due errors of a subquery's rows in forward order of its access, which would also catch a backward subquery scan.

## Step 3: the merges, the generators, and the recount

**Author:** subquery-rows-generators (builder)

### Prompt Context

**Verbatim prompt:** merge the branches, then tune what the generators generate so that kinds of statements that fell to zero are reached again, and recount
**Interpretation:** merge `subquery-rows-sim` and `subquery-rows-driver` into `subquery-rows`, fold their records into `/docs/todo/subquery-rows.md`, then change only the odds of `stmttest.Sequence` (and remove the driver check's `q.Decide()` if it is needless) so that the kinds the three earlier builders and finding 2 of `/docs/todo/limit-order.md` listed are reached again, within three rounds, and recount the pinned counts of all checks.
**Inferred intent:** the feature should leave the generated checks as strong as before the rule, with the new error reached in more than one profile, before the branch is merged.

### What I did

Reset to `origin/subquery-rows`, merged the two branches (one conflict in `/internal/engine/README.md`: the simulation's new paragraph from one side, the driver's from the other), and checked that build, vet, and the default-size checks passed before any change. Folded the two records into `/docs/todo/subquery-rows.md` as steps 3 and 4 and deleted them.

Added `Sequence.rows` in `/internal/sql/stmt/stmttest/sequence.go`, called at the end of `innerSelect`, drawing from `entity(areaSubquery, "rows <step> <slot>")`. Removed `Sequence.Decide` with its field, uses, test, README paragraph, and call in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`. Measured each round with `S4QL_RECOUNT=1` on the three engine tests and the driver check, and a small script in the scratch directory that compares the listed kinds on `origin/main`, the merged base, and the working tree; kinds not pinned in a `.kinds` file were read from the tallies that `-v` logs.

### Why

The rule turns subqueries that used to give their first row into errors, so statements that changed rows now fail, and sequences go another way after them. A subquery that finds exactly one row gives a value again; a WHERE of the key equal to a stored value is the cheapest way to that. A stream of its own keeps the area's other draws, so the rest of each statement stays as it was.

### What worked

The driver check passed without `Decide` on the first try: the only failures were pinned counts, and the subquery LIMITs that can now tie are taken by the existing `excusedOrder`. Only the four profiles with subqueries changed their digests in each round. No judgement failed in any round, at default size or at the nightly's sizes (TestDifferential at 400 sequences, 6 min 29 s; TestSimulation at 100 seeds, 3 min 27 s).

### What didn't work

Round 1 (two in eight of every non-aimed subquery the key, one or two in eight no WHERE) barely moved the values of one row, 752 to 767, because many of the replaced WHERE clauses were empty already and the NULLs come from subqueries whose WHERE finds nothing. Its recount failed with `no run reaches "reached: arithmetic without a column in a subquery of a update, no such column", which is required, three times: the runs reach it arithmetic 2 times` and `the runs reach "statements with a subquery of another type than its column, refused" 77 times in all, and testdata/reached/TestSimulation.kinds requires 82`.

Round 2 (half of the subqueries with conditions the key, half the rest no WHERE outside `subquery`) broke five required kinds, among them `reached: arithmetic with a column in a subquery of a delete, ok` and `reached: text with a column in a subquery of a select, no such table`, because a WHERE of one comparison gives arithmetic and text fewer places. The driver recount failed on `no run reaches "reached: insert with RETURNING through prepare, exec several times ok", which is required, three times: the runs reach it mixed 2, returning 2, subquery 2, ...`.

Round 3 (three in eight the key, one in eight no WHERE outside `subquery`) is what is committed. Most per-profile rows that the earlier builders listed are near three and stay below it; the finding-2 kinds stay at one to four.

The worktree guard refused a compound shell command with a `while read` loop and `sed -i` on a file ("this command is too complex to verify that it stays inside the worktree"); plain separate commands worked.

### What I learned

A recount writes nothing when any floor fails, so measuring a round needs the failing floors dropped from the `.kinds` file for the measurement and restored afterwards. `.tsv` rows exist only for kinds in `.kinds`, so a kind removed from `.kinds` can be read only from the tallies of a verbose run. The listed "for the generators" rows were mostly per-profile rows at three, which any change of the sequences moves up or down.

### What was tricky

The aims pull against each other: more errors outside the profile `subquery` means fewer statements that succeed in `arithmetic` and `textfunctions`, whose rows near three are what fell; and replacing a WHERE to get one row takes away the comparisons that arithmetic and text are drawn onto.

### What warrants review

`Sequence.rows` and where `innerSelect` calls it; the reasons beside the removed floors in `/internal/engine/testdata/reached/TestDifferential.kinds` and `/internal/sqlite/crosscheck/drivercheck/testdata/reached/TestGenerated.kinds`; the step-5 record in `/docs/todo/subquery-rows.md` with the shares and the kinds still at zero.

### Future work

The planted bugs' numbers at 1000 seeds (next builder). The finding-2 kinds need `Sequence.giving`'s idea for deletes and read-only transactions, which is a generator feature. The driver's tie count may count a subquery whose key is not last. The engine README's numbers of kinds of slice 15 are stale.

## Step 4: aim subqueries at the one row that the statement compares

**Author:** subquery-rows-matching (builder)

### Prompt Context

**Verbatim prompt:** make the generators reach six kinds of statements again that the last two changes starved
**Interpretation:** extend the aiming of `Sequence.giving` so that a share of the subqueries of deletes, of selects (also those in a read-only transaction), and of comparisons by `!=` find exactly one row whose value the outer statement's rows meet, from streams of their own, keeping NULL and `ErrSubqueryRows` at two thirds of their counts or more; at most three rounds of tuning; recount and floor what comes back; change no judgement.
**Inferred intent:** after the LIMIT-order rule and the subquery-rows error, the checks should again exercise subqueries that make statements find, change, and return rows, in particular what a read-only transaction sees after a commit.

### What I did

Added `Sequence.matching`, `plain`, and the field `Sequence.kept` in `/internal/sql/stmt/stmttest/sequence.go`; `innerSelect` takes `match` (true for selects and deletes) and, after `Sequence.rows`, matches one subquery in two whose WHERE is not empty, aimed, NULL-first, index-drawn, or faulty; `Sequence.giving` matches three in four of its subqueries unless `kept` holds them. Both draw from `entity(areaSubquery, "matching|giving <step> <slot>")`. Updated the README's stream table and `SubqueryLimit` row, the four digests in `/internal/sql/stmt/stmttest/profile_internal_test.go`, and recounted the four checks with `S4QL_RECOUNT=1`. New floors in `/internal/engine/testdata/reached/TestSimulation.kinds`; one floor lowered there and one removed in `TestDifferential.kinds`, each with its reason. A self-review with the code-review skill found that `giving` matched subqueries whose WHERE `innerSelect` had left alone for a fault or an index (important), that `plain` missed NULL and contradictions, that a subquery moved to another table kept the key direction drawn for the old one, and that the README overstated what a match gives; all four were fixed (`Sequence.kept`, a fuller `plain`, `keyTurned` reset, README) and the checks recounted. At the nightly's sizes, with the final code, `TestDifferential -sequences 400` passed in 351 s and `TestSimulation` at 100 seeds in 169 s. Measured every round with a scratch parser of the `-v` tallies (`/Volumes/990/s4ql/subquery-rows/aim/tally.py`, `summary.py`, `run.sh`) that prints the three outcomes per check and the six kinds.

### Why

A one-row subquery from `Sequence.rows` gives the value of some row of some table, mostly not one the statement's column holds, so the statement still finds nothing; and `giving`, built before the error rule, kept WHEREs that now find two rows and fail. Making the subquery read the statement's own table and column at a stored key ties its value to a row the statement can meet.

### What worked

Running `rows` first and matching only a non-empty WHERE kept the subqueries without WHERE, which are where `ErrSubqueryRows` comes from, untouched; the error stayed at 77 of 82 in `TestDifferential` and 20 of 24 of their own in the simulation. The two simulation kinds came back to 5 and 6 at CI size. The digests moved only for the four profiles with the area on, and the recount rows only for those runs.

### What didn't work

The first version replaced `rows` and dropped the subquery's ORDER BY and LIMIT; `TestSimulation` then failed two floors: `default/subquery reaches "statements read by the index that their engine forces" 0 times, and at least 2 were expected, a third of 6` and `the runs reach "selects with LIMIT and without ORDER BY with SQLite's error" 60 times in all, and testdata/reached/TestSimulation.kinds requires 64 of them`. One-row values barely rose (810 to 808) while NULL rose, because the matched WHERE replaced WHEREs that `rows` had already made one-row.

Pinning the matched row to the statement's own `key = v` (round 5 and 6) looked right on paper but dropped "selects with subqueries that gave rows" from 52 to 45 and the read-only kind from 7 to 1 at CI size; it was taken out. The first recount then failed: `no run reaches "reached: text with a column in WHERE of a delete, no such column", which is required, three times: the runs reach it mixed 2, textfunctions 2 times` — matching had erased WHEREs with a missing column. `plain` fixed that one; "text with a column in a subquery of a delete, ok" (3 to 2) stayed down and its floor went.

The worktree guard refused several compound shell commands with `this command is too complex to verify that it stays inside the worktree`, among them a heredoc writing a test file and a `for` loop over `git diff`; separate plain commands and `Write` worked.

### What I learned

The simulation's counts in the hammer environment move with any change of statement text, by a few counts per kind, and a kind reached by about 20 statements a run can swing from 7 to 1. A floor set at exactly a recount's total, as "selects with LIMIT and without ORDER BY with SQLite's error" was, fails on such drift. The previous builder's measure of the outcome shares is the sum of "reached: subquery whose value was NULL", "... that of its one row", and "reached: subquery that gave ErrSubqueryRows" over the profiles of the `-v` tallies.

### What was tricky

Aiming a subquery erases whatever its WHERE was drawn to test: faults (a missing column, NULL, another type, a contradiction), index paths, and arithmetic or text sites. Every eligibility guard came from a floor or a review finding that showed one of them thinning. `giving` runs after `innerSelect`, so it needed the record of which slots to leave (`kept`), which the review caught.

### What warrants review

`innerSelect`'s block after `rows`, `plain`, `matching`, and the call in `giving` in `/internal/sql/stmt/stmttest/sequence.go`; the reasons in `/internal/engine/testdata/reached/TestSimulation.kinds` and `TestDifferential.kinds`. Validate with the default-size commands of the brief, which pass.

### Future work

"subquery on the left of != in a select" needs different odds for the operator of a subquery on the left, not aim. The arithmetic kinds of a delete's subquery are held by the rule of exact types. The planted bugs at 1000 seeds are the next builder's.

## Step 5: the planted bugs, and the pull request

**Author:** subquery-rows-bugs (builder)

### Prompt Context

**Verbatim prompt:** the planted bugs, and the pull request
**Interpretation:** add a planted bug of the rule itself (a subquery that finds a second row gives the first row's value), bring the comments and symptoms of `lastRow` and `orderIgnored` in line with the rule and judge them at 1000 seeds, re-measure every planted bug of `TestSimulation_plantedBugs` whose profile's generator changed (`mixed`, `subquery`, `arithmetic`, `textfunctions`) and `TestDifferential_plantedBugs`, run the final suites, record, and open the pull request without merging it.
**Inferred intent:** the branch should leave with its checks shown to catch a regression of the new rule, and with no pinned number of a planted bug left from before the generators changed.

### What I did

Merged `origin/main` into `subquery-rows` (the Bombadil work; no conflict). Added `firstOfSeveral` to `/internal/engine/bugs.go` and `/internal/engine/export_test.go`; in `build.value` (`/internal/engine/subquery.go`) it sets `stop` to 1, so the loop breaks at the first row. Added it to `TestSimulation_plantedBugs` (`subqueryFinds("gives the subquery")`) and `TestDifferential_plantedBugs` (all 30 sequences, least 4). Ran the 17 bugs on the four profiles at 1000 seeds with `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^<name>$' -timeout 60m ./internal/engine/`, three at a time through `xargs -P 3` over a script in `/Volumes/990/s4ql/subquery-rows/runbug.sh`, 890 s in all. Ran `TestDifferential_plantedBugs` at its default size twice. Updated the counts in the comments of both tests, the least numbers of the differential, and the engine's README (the slice 15 paragraph, the arithmetic paragraph, the table of bugs, the results table and its dating sentence, "forty-eight bugs"). Recorded step 7 in `/docs/todo/subquery-rows.md`.

### Why

Without a bug of the rule, nothing shows that the checks would notice the engine going back to SQLite's first row. The generators' digests of four profiles changed in steps 5 and 6, so every count pinned for a bug on those profiles described other workloads.

### What worked

The new bug is found at once: at default size the simulation stops at seeds 12 and the next, by "the statement 163 gives the subquery 1 the value x'61', and SQLite finds the rows [x'61' x'61'] for it, so that it fails with ...". At 1000 seeds it is found in 792, each by its own violation; the differential finds it in 13 of 30. No seed of any of the 17 runs found a bug by a violation outside its list, and none found anything without its bug, so no symptom list changed. `TestDifferential_plantedBugs` gave the same counts on two runs, so its least numbers are deterministic.

### What didn't work

One shell command was refused by the worktree guard: a `python3` heredoc that edited two test files and then ran `which go cc` failed with "This agent is isolated in the worktree ..., but this command is too complex to verify that it stays inside the worktree." The Edit tool did the same edits. Nothing else failed.

### What I learned

Under the rule, `lastRow` and `orderIgnored` stayed strong without a new symptom: `lastRow` is found in 970 of 1000 seeds (a value where the error is due, and the last row under LIMIT 1), `orderIgnored` in 898 (it needs LIMIT 1 under an order that its access does not deliver, which the generators' subqueries with `limit 1` and an ORDER BY ended by the key still give often). In the differential's profile `arithmetic`, `evalStops` and `copyAcross` fell to 1 of 30 sequences each (5 and 4 on 2026-11-25), while the simulation's counts of both barely moved (184 and 171 of 1000).

### What was tricky

The README's arithmetic paragraph listed the bugs' names in another order than the test's table, so its numbers had been paired with the wrong names (`copySelf` and `constantsServeNothing` swapped) before this step; the review caught it. `TestDifferential_plantedBugs` is not run by the nightly, only by CI at its default size, so "as the nightly runs it" meant the default size.

### What warrants review

`firstOfSeveral` in `/internal/engine/subquery.go` (one condition of `stop`), the comments of the subquery and arithmetic bugs in `/internal/engine/simulation_test.go` and `/internal/engine/differential_test.go` with their least numbers, and the README's tables. Validate with `go test -count=1 -run '^TestDifferential_plantedBugs$|^TestSimulation_plantedBugs$' ./internal/engine/`, and one bug at the nightly's size with the command above.

### Future work

`evalStops` and `copyAcross` at a least of 1 in `TestDifferential_plantedBugs` have no margin; more sequences for them, or aim in the profile `arithmetic`, would make them sturdier. The review's two notes left open (`Sequence.rows` leaving `indexed` set, and no read of a failing subquery in the event) are in the to-do file.

## Step 6: the four findings of the independent review

**Author:** subquery-rows-review (builder)

### Prompt Context

**Verbatim prompt:** close four small findings of an independent review on a finished branch
**Interpretation:** pin the order of two failing subqueries in the roadmap and in hand cases of the engine and the driver check; check that a statement that computes none of its subqueries gives no error, by hand cases and, if small, in the engine's judgement; lower three floors of `TestSimulation.kinds` that stood at their totals; correct a wrong example in `/docs/todo/subquery-rows.md`.
**Inferred intent:** the branch of pull request #215 should leave with no rule of its outcome unwritten and no fault that a plant shows the checks miss.

### What I did

Read `build.compute` in `/internal/engine/subquery.go`: subqueries stand only in the `where` (one in `set` is refused), `conditionsOf` in `/internal/engine/plan.go` keeps the conditions in the order of the text, and the loop computes them in that order after `b.hoist` and `b.constants`, failing at the first error. Wrote that rule as a bullet of slice 15 in `/docs/roadmap.md`, with the statements that compute none. Added two subtests to `TestEngine_subquery` in `/internal/engine/subquery_test.go` (order of failing subqueries; statements that compute none) and seven calls to `subqueryReads`, which go through the pair. Added `computesNone` and the field `subqueryCall.none`, ported from the driver check's `pair.computesNone`, and made `rowsError` fail `ErrSubqueryRows` where it is set, which also covers `run.subqueryRows`. Added four cases to `TestPair` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`, with a field `evaluation` for the case whose error is a division by zero. Lowered three floors in `/internal/engine/testdata/reached/TestSimulation.kinds` to a third of their recounted totals, with a comment each, and corrected the example in the todo, with the rule of `never`. Recorded the step and the review's "acceptable for now" items in `/docs/todo/subquery-rows.md`.

### Why

The spec requires the order rule to be written down where an outcome depends on order, and the review showed that a plant that computes the subqueries last to first passed every test; the second plant ("`none` is ignored") failed only one subtest of the driver check.

### What worked

Both plants are caught now. "Last to first", as a pre-pass in `build.compute` that runs `b.value` for each subquery from the last condition back and returns its error: the new subtest failed with `Expected "s4ql: subquery used as a value gave more than one row (at offset 26)", but got "... (at offset 64)"`, the pair failed the new calls in three subtests by `rowsError` ("is not at subquery 1"), and `TestPair` by `subqueryRowsWrong` ("is not at subquery 1, at offset 29"). "`none` is ignored" (`none ||` dropped at the `never` line): the new subtest failed, and the pair failed `select k from t where k = (select k from u) order by k limit 0` by the new judgement ("which computes none") in three subtests. The default runs of `TestEngine_subquery`, `TestDifferential`, `TestConn_differential`, and `TestSimulation` (70 s), the root's `Subquery` tests, the driver check, the new cases under `-race -count=20`, and `make lint` passed. At the nightly sizes, with the final code, `TestDifferential -sequences 400` passed in 372 s and `TestSimulation` at 100 seeds in 192 s. The code-review skill, at low effort over `029bbdec..HEAD`, reported no finding.

### What didn't work

My first plant of "last to first" was `range slices.Backward(f.Conditions)` in the loop itself; it also reversed the order of the recorded reads and of the values given to the test hook, so three unrelated subtests failed and the plant showed nothing about the order of errors. I replaced it with a pre-pass, as the review had planted it. My first expected offsets for the division by zero pointed at the operator (`strings.Index(src, "/ y")`), and the test failed with `select k from t where k = (select k from u where 10 / y > 0 and k != 2) and v = (select v from t): s4ql: division by zero in / (at offset 49)`: the offset of an evaluation error is the left operand's, `10`. The plant of "`none` is ignored" was not caught by the default sizes of `TestDifferential` and `TestConn_differential`: no generated select of `limit 0` with a failing subquery came up.

### What I learned

The engine's `never` is narrow by design: it knows comparisons with NULL and `is null` of a key column, not contradictions such as `k > 5 and k < 3`. A judgement of "computes none" may be narrower than the engine but never broader, since it only fails an `ErrSubqueryRows`; porting the driver check's rule kept that.

### What was tricky

The kinds file's convention: its header says floors start from a third of a total, but the three floors had been lowered "to the total of the recount", which is what left them at the edge. A third (20, 13, 27) is a large drop for the LIMIT kind, but most of its count is of the hammer environment, whose counts swing.

### What warrants review

`computesNone` and `rowsError` in `/internal/engine/subquery_test.go`; the roadmap bullet after "The rule for the order of a subquery's rows" in `/docs/roadmap.md`; the three floors. Validate with `go test -count=1 -run '^TestEngine_subquery$' ./internal/engine/` and, in `/internal/sqlite/crosscheck`, `go test -count=1 -run '^TestPair$' ./drivercheck/`; re-plant either fault in `build.compute` to see the new cases fail.

### Future work

The review's "acceptable for now" items are listed as open in `/docs/todo/subquery-rows.md`. A generated select of `limit 0` with a subquery that would fail would let the generated checks catch "`none` is ignored" too.
