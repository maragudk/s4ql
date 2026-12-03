# Diary: finishing the workload of the select list

A first builder left the branch `select-list-workload` at a clean commit: the generators of `internal/sql/stmt/stmttest` write the forms of the select list and EXISTS in the profile `SelectList`, and `engine.TestDifferential` judges them by rules through `pair.checkListed`. Its diary is `/docs/diary/2026-12-03-select-list-workload.md`, and its open items are in step 4 of `/docs/todo/select-list.md`. This task finishes those items and lands the branch.

## Step 1: rates, two slips of the judgement, and a slip of the generator

**Author:** builder (select-list-workload-finish)

### Prompt Context

**Verbatim prompt:** (the lead's brief, condensed) "You finish a piece of work that another builder left at a clean commit, and then land it. [...] 1. Proofs that the kinds hold. [...] 2. Proofs that the judgement catches engine faults. [...] 3. Later-row failures are rare (6 at the default size, floor 2) and sort-key failures rarer (4, floor 1). Raise their rate in the generator if that is a small change, so the floors can be higher than 2 and 1, and recount the kinds and `.tsv` files; otherwise leave it and keep it recorded as open. 4. The dead paths [...] 5. The long runs [...] 6. A fault in the engine [...] 7. Self-review [...] 8. Docs [...]"
**Interpretation:** Change the generator first, since the proofs of the kinds and the planted faults must run against the workload that lands.
**Inferred intent:** Higher floors for the two rare outcomes, so that the test notices when they stop happening.

### What I did

- Measured with a temporary log in `pair.listedRows` (since removed) what the selects with a division at a row met: 46 such selects in a whole run, most reading no row, because the WHERE pinned a key that held none, or because the stored value came from another table with a column of that name.
- `/internal/sql/stmt/stmttest/selectlist.go`: `Sequence.divisionAtRow` takes the stored values of the select's own table, not of every table; the division comes in two selects in three instead of one in three, and gets an alias one time in two, kept in the new field `Sequence.atRow`, which `Sequence.aliasOrder` puts first in the ORDER BY one time in two; and a select with the division (`Sequence.divided`) drops its WHERE but its EXISTS one time in two.
- Totals at the default size: a failure at a later row from 6 to 31, a key of a sort that failed from 4 to 20. Floors in `/internal/engine/testdata/reached/TestDifferential.kinds` set to a third of the new totals (10 and 6); both `.tsv` files recounted; the digest of `selectlist` in `TestNewSequence` pinned again.
- Raising the inserts of the profile (12 to 24) and lowering the deletes (3 to 2) was tried and dropped: it doubled the later-row failures only from 8 to 17 and pushed "EXISTS alone in the WHERE of a delete" in `TestSequence_selectList` below its 10.

### Why

The rare outcomes had floors of 2 and 1, which say little: a change that made them half as frequent would pass.

### What worked

The measurement before the change: it showed that the rate of the division was not the problem, but which rows it met.

### What didn't work

The recounts found three slips, none in the engine:

- `S4QL_RECOUNT=1 go test -count=1 -run '^TestDifferential$' ./internal/engine/` failed on seed 2161: `the engine gives not supported (s4ql: not supported: alias in WHERE (at offset 1360)), and SQLite 18/18: string or blob too big`. A select with an alias longer than the length limit and an alias in its WHERE: SQLite refuses the long name as it prepares, and s4ql refuses the alias in WHERE first, as the order of the checks of step 1 says. `pair.checkListed` required SQLite's error wherever SQLite does not prepare. It now accepts one of s4ql's refusals of a name (`namedRefusals`: an alias in WHERE, a correlated name) where SQLite's prepare error is `string or blob too big`.
- Seed 2481: `the engine chooses a scan, and the model a scan of every row, delivered backward`, for a select whose select list names a column that the table does not have (`folLoWING`), beside a value. SQLite refuses it with `no such column`, and `stmttest.ChosenAccess` looked at `Select.Columns` only, which is nil when the list has a value. It now reports false for such a name in `Select.Results`; a case in `TestChosenAccess` shows it.
- Reading a sequence showed `select 1 = 1 = 1%!(EXTRA string=CROSS, string=AFTER)`: the five texts of `SelectListRefused` without a verb went through `fmt.Sprintf` with two arguments, so they were syntax errors, not the refusals they name. They are now written as they are, as `Others` does, and a subtest of `TestSequence_selectList` checks that no text of the profile has `%!` and that each such text is refused by the pass.

### What I learned

TestDifferential's counts of the select list vary a little from run to run (31 or 32 later-row failures), since each instance draws the directions of its scans from a random seed: a failure at the first row backward is one at a later row forward.

### What was tricky

A recount that fails writes no `.tsv`, so the counts in the file after a failed recount are the old ones.

### What warrants review

`Sequence.existsHooks`: the dropped WHERE draws from the select list's stream after the WHERE hook below it has drawn from its own, so the other streams stay as they were.

### Future work

None from this step.

## Step 2: the proofs of the kinds

**Author:** builder (select-list-workload-finish)

### Prompt Context

**Verbatim prompt:** "For each of the 13 `reached: listed: ...` lines in `internal/engine/testdata/reached/TestDifferential.kinds`: take the shape that reaches it out of the generator (or make it unreachable), run `go test -count=1 -run '^TestDifferential$' ./internal/engine/` at the default size, and see it fail on that kind; then put it back. Shapes may share one removal where one shape feeds several kinds; say which."
**Interpretation:** One run per removal, with the generator restored from a copy after each, and the failure lines of the kinds read from the output.
**Inferred intent:** Show that each floor is a check, not a number that holds whatever the generator does.

### What I did

A script in the scratch directory patched `/internal/sql/stmt/stmttest/selectlist.go`, `profile.go`, or `sequence.go`, ran `go test -count=1 -run '^TestDifferential$' ./internal/engine/`, and copied the files back. Each removal, and the kinds it made fail, with the count it left against the third of the recorded count that the `.tsv` requires:

| Removal | Kinds that failed |
|---|---|
| the WHERE of an EXISTS that fails for some rows (`Sequence.existsSelect`) | EXISTS failed before any row (0, needs 26) |
| every WHERE of an EXISTS replaced by a test of the key for NULL | EXISTS gave 1 (0, needs 209), and EXISTS failed before any row |
| no EXISTS at all, in the select list or a WHERE | EXISTS gave 0 (0, needs 280), EXISTS gave 1, EXISTS failed before any row |
| no division at a row (`Sequence.divisionAtRow`) | a failure at a later row (2, needs 10), a key of the sort failed (0, needs 6) |
| no failing arithmetic in the select list (also `failing` and `failingConstant`) | a failure at the first row (0, needs 37), and the two above |
| no alias first in the ORDER BY (`Sequence.aliasOrder`, both the division's and the others) | a key of the sort failed (2, needs 6), a select sorted by an alias of an expression (16, needs 30) |
| no text or blob of a byte over the limit among the edges of a type (`edgeOf`) | a literal or an argument too long (6, needs 7 in the `.kinds`) |
| the subquery area off in the profile | a scalar subquery failed before any row (0, needs 4) |
| no LIMIT in the profile | a select of LIMIT 0 (0, needs 14) |
| no select without FROM | a select without FROM (0, needs 52) |
| no select list and no EXISTS | every one of the 13, among them no row (0, needs 171) and rows (0, needs 98) |

### Why

Two kinds, no row and rows, have no shape of their own: any select of the area gives one of them, so only the removal of the whole area proves them.

### What worked

Restoring by copying the files back, with no git command in the loop, which the sandbox of the session refuses.

### What didn't work

- Removing only the division's alias from the ORDER BY left a key of the sort failing often enough, since the other aliases still name the division at times: `atRowOrder` failed only on a pinned excuse, `selectlist gives "excused: a statement with a select list or EXISTS that s4ql's rules refuse, judged by the rules" 242 times, and testdata/reached/TestDifferential.tsv pins 241`. The removal of both draws of aliases is the proof.
- Removing the text edges of the select list (`Sequence.listText`) did not touch "a literal or an argument too long": its source is the edge values over the limit that every area draws for conditions and arguments.
- `zsh script.sh` found neither `python3` nor `cp`; `bash script.sh` did.

### What I learned

The kind "a literal or an argument too long" does not come from the select list's own text edges but from `edgeOf`.

### What was tricky

The pinned excuses fail a run on any change of the generator, so a run's failure is not yet a proof: the line of the kind must be among its failures.

### What warrants review

That "a literal or an argument too long" fell only to 6 against a floor of 7: the floor catches the removal, narrowly.

### Future work

None.

## Step 3: the planted faults of the engine

**Author:** builder (select-list-workload-finish)

### Prompt Context

**Verbatim prompt:** "Plant each fault in the engine, alone, and see `TestDifferential` fail at the default size (if it only fails at `-sequences 400`, say so; if it does not fail at all, that is a finding [...]). [...] Left: result columns computed before `limit` (for rows that are not returned); a sort key computed only for the returned rows; a subquery skipped beside a condition that is never true; the last of two equal aliases winning in `order by`; a comparison with null as a result column giving 0 instead of null; `exists` giving 1 on a subquery whose `where` passes no row; the subqueries computed in another order than the text's; the declared type of an aliased plain column dropped."
**Interpretation:** One patch of the engine for each fault, a run of `TestDifferential` at the default size with it, and the engine's files restored from copies after each.
**Inferred intent:** Evidence that the judgement by rules catches the faults it exists for.

### What I did

Each fault, where it was planted, and what caught it at the default size (every one was caught; the profile is by the seed modulo 32, `selectlist` being 17):

- **Result columns computed before the LIMIT**: `resultRows.rows` in `/internal/engine/results.go` computed each row's columns one row ahead, before it gave the row before it. Caught in `selectlist` (9 sequences): "the engine gives the rows [] before its failure, and the rules [1,1]".
- **A sort key computed only for the returned rows**: `sortRows.rows` kept a key's error with its row and gave it only where the row came. Caught in `selectlist` (4): "the engine gives the rows [...] before its failure, and the rules []".
- **A subquery skipped beside a condition that is never true**: `build.compute` in `/internal/engine/subquery.go` computed no subquery where a condition compares with NULL. The full run stopped after ten failures in `mixed` and `subquery`, the judgement of slice 15; replaying only the 80 sequences of `selectlist` failed 12 of them, among them "the engine computed no scalar subquery, and none fails by the rules" of `pair.checkListed`.
- **The last of two equal aliases wins in ORDER BY**: `queryOf` in `/internal/engine/plan.go` moved a term's result column to the last with the same alias. Caught in `selectlist` (4): "the engine gives the rows [2,"É",null ... 2,"É",0], and the rules, in their order, [2,"É",0 ...]".
- **A comparison with NULL gives 0**: in `/internal/expr/expr.go`. Caught in `selectlist` (8): "the engine gives the rows [0,3], and the rules, in their order, [null,3]".
- **EXISTS gives 1 where its WHERE passes no row**: `build.exists`. Caught in `selectlist` (10, the run stopped there).
- **The subqueries in the reverse of the order of the text**: `build.compute`. The full run stopped in `mixed` and `subquery`; replaying `selectlist` alone failed 14 of 80, with "the engine computes null for subquery 1, and the rules [real 1]".
- **The declared type of an aliased column dropped**: `newResultList`. Caught in `selectlist` (10): `the columns are "x1 , OID REAL, [...] e , N ", and SQLite's "x1 , OID REAL, [...] e REAL, N "`.

### Why

The first builder planted two faults (sorted rows in scan order, EXISTS reading past its first passing row); these are the rest of the brief's list.

### What worked

Replaying the 80 seeds of the profile one by one (`-seed 17+32k -sequences 1` on a compiled test binary) to see whether `selectlist` itself catches a fault that an older profile caught first.

### What didn't work

Nothing failed to be caught. The first version of the plant of the subquery order used `slices.Backward`, and `subquery.go` does not import `slices`: `internal/engine/subquery.go:617:21: undefined: slices`.

### What I learned

The run stops after ten failed sequences, so a fault that the older profiles catch hides whether the newest one catches it too.

### What was tricky

The plant of the look-ahead had to give its pending row only while the consumer still takes rows, or the iterator would call `yield` after it returned false.

### What warrants review

Nothing in the code: the plants are not committed.

### Future work

None.

## Step 4: the long runs, and four slips they found

The first run at 400 sequences and the generator's new rates found four sequences that failed where the engine was right. Two slips of the judgement, none of the engine.

### Prompt Context

**Verbatim prompt:** the lead's brief, point 5: "`go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` (give the counts of the new kinds at this size in your report)".

**Interpretation:** a failure at that size is a finding about the judgement or the engine, to be fixed exactly.

### What I did

- Seed 7121: `stmttest.KeyAccess` gave a key for a select whose result columns name a column that the table lacks, which the engine refuses before it reads. It now reports no access then, as `stmttest.ChosenAccess` does (`resultMissing`), with cases in `TestChosenAccess`.
- Seeds 9585, 12657, and 17265: a literal of the select list longer than the length limit, beside a refusal or with no access. The engine measures those literals before the refusals of types; `engine.pair.leafTooLong` now counts them.
- Replayed each seed alone with `-seed N -sequences 1`: all pass. Recounted with `S4QL_RECOUNT=1`: the counts stayed.
- `TestSimulation` at 100 seeds: ok in 181 s. `FuzzSQL` for 90 s: 806,054 executions, 100 new interesting inputs, no failure.

### Why

A failure of a generated check that the engine is right about is a hole in the rules' model, and it would fail the nightly.

### What worked

Replaying one seed of the full run with `-seed` and `-sequences 1` in the engine's directory gives the failure in a second.

### What didn't work

Nothing beyond the four seeds.

### What I learned

The engine measures the literals of the select list among the lengths, before every refusal of types, so any model of "too long" must look at them too.

### What was tricky

Seed 7121's message, "the plan reads "", and the rule "a scan of every row"", came from `KeyAccess`, not from `ChosenAccess`, which had the same gap fixed the step before.

### What warrants review

`resultMissing` in `internal/sql/stmt/stmttest/rule.go`, and the first loop of the `*stmt.Select` case of `leafTooLong` in `internal/engine/expression_test.go`.

### Future work

None.

## Step 5: self-review

Two reviewers on Opus read `git diff origin/main...HEAD`. They agreed on two holes in the judgement and each found one more; I fixed five findings and left the rest as recorded below.

### Prompt Context

**Verbatim prompt:** "Self-review of the whole branch (`git diff origin/main...HEAD`) with `fabrik:code-review`; at most two reviewers, on Opus, not Fable; fix what is real."

**Interpretation:** fix what makes the judgement accept a wrong engine or fail a right one; record what stays loose.

### What I did

- **A scalar subquery due to fail** (both reviewers): `listedOutcome` took the engine's value where the rules give `ErrSubqueryRows`. It now fails the pair. Planted "a subquery that finds a second row gives the first" in `subquery.go`: before the fix 2 of the 80 sequences of the profile failed, both by another check of a plain update; after it 9, 7 of them by the new message.
- **A listed write that succeeded or failed otherwise was never walked** (both): `listedOutcome` now calls `writeOrder` for every write, as `checkArithmetic` does. The profile's run went from no listed write judged to 228 judged.
- **One pass or two** (reviewer B): the flat statement has no subqueries, so `stmttest.FirstFailure` walked an update in one pass where the engine reads one with a subquery in two (`build.changeOrder`). New field `stmttest.WriteAccess.TwoPass`, red first with a case in `TestFirstFailure`.
- **A long result name beside a correlated scalar subquery** (reviewer A): the engine refuses the correlation first; `namedRefusals` now takes those of `arithmeticRefusals` too.
- **The access of a listed select** (reviewer B): its rows were judged by the access that the engine reports, never checked. `listedRows` now calls `checkAccess`. Planting `pinByPlace` always on: 24 of 80 sequences fail, against 22 without the check; `unturnedBound`: 6 against 5. `listedExec` keeps the one direction of a delivered ORDER BY.
- Smaller: the unused `backward` of `stmttest.ExistsWalk` removed; a nil `Order` hook no longer wrapped; wrong rates in the docs of `results` and `existsSelect`; stale `[pair.checkSelectList]` links and the doc of `pair.other`.

### Why

Each of the first five let a wrong engine pass, or would have failed a right one once the profile writes arithmetic in a write.

### What worked

Planting the fault before and after a fix of the judge shows what the fix adds.

### What didn't work

The first plant run showed only 2 failures with the fault, both by the subquery check of a plain update, which looked like the judge caught it; counting the messages showed the listed path never did.

### What I learned

A judge that takes the engine's own report (its access, its computed values) as input must check that report against the rules somewhere, or it only checks consistency.

### What was tricky

Calling `writeOrder` for every listed write made the one-pass gap reachable for an error of evaluation, so both had to land together.

### What warrants review

`listedOutcome` and `listedRows` in `internal/engine/selectlist_test.go`, and `WriteAccess.TwoPass` in `internal/sql/stmt/stmttest/arithmetic.go`.

### Future work

- Listed statements run only by the rules' path on the other instance; before this branch `bothWays` ran select lists on the forced paths of `otherPaths` too. The judge could take them, since it reads by the reported access.
- The refusal branch accepts any refusal of the union, and `string or blob too big` beside any refusal, whatever the engine's order.
- An `exists` takes its value from the model's walk, never from SQLite's own `exists(...)`.

## Step 6: the run at 400 sequences after the review

`go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400 -v` passed in 445 s after the fixes of the review. Counts of the kinds, both instances: EXISTS failed 744, gave 0 7,524, gave 1 6,498, later row 292, first row 1,082, key failed 226, too long 244, scalar subquery failed 164, LIMIT 0 472, sorted alias 1,036, without FROM 1,280, no row 4,920, rows 2,644. `make lint`, `go test ./internal/sql/...`, the root package and the crosscheck module under `-short` pass. Step 4 of `docs/todo/select-list.md` records the rules, the checks, and what stays open.
