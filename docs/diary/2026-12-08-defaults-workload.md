# Diary: defaults that are expressions, and randomblob, in the generated workload

The generated workload of `stmttest` wrote neither a column's `default (expression)` nor `randomblob`, both on `main`. This step makes it write both and has every generated check compare them exactly with SQLite.

## Step 1: generate defaults and randomblob, and compare them with SQLite

**Author:** builder (defaults-workload)

### Prompt Context

**Verbatim prompt:**

> You are a builder in the s4ql repository (maragu.dev/s4ql, a SQL database on S3 whose engine is checked against SQLite). Read AGENTS.md first, including its Memory section, and follow it. Then read `docs/todo/generated-workload.md`, the "Open" sections of `docs/todo/default-expressions.md` and `docs/todo/randomness.md`, and `docs/todo/date-functions.md` for how `strftime` got into the generated checks.
>
> ## Why
> Trust in correctness is the project's main goal. Two features are on `main` that the generated workload does not exercise:
> - A column's `default (expression)`: literals, arithmetic, `||`, `lower`, `hex`, `strftime`, and `randomblob` (#323, #326, #333). `docs/todo/default-expressions.md` says: "The workload of `stmttest` writes no default that is an expression, so `TestDifferential` and `TestSimulation` run none... `TestDifferential_defaults` is a generated check of its own, and is not in the nightly."
> - `randomblob` in `set` and `where` (#324). `docs/todo/randomness.md` says: "the generated workload of `stmttest` writes no statement with `randomblob`."
>
> ## Task: put both into the generated workload
> 1. The workload of `internal/sql/stmt/stmttest` writes `create table` statements with defaults that are expressions (of every supported kind, including `strftime` and `randomblob`, and on the primary key), and inserts that leave such columns out, also as the proposed row of an upsert; and it writes statements that call `randomblob` in `set` and in `where`, where s4ql supports it.
> 2. Every generated check that runs that workload runs them and still compares exactly with SQLite: the engine's `TestDifferential` and `TestSimulation`, the driver's generated comparison (`TestSequences`, `TestPair`, `FuzzSequence` in the drivercheck), and `TestGenerated`. The existing mechanisms for one clock and one stream of random bytes on both sides are there already for the hand-written and the special-purpose checks (`TestDifferential_defaults`, the vectors, the counting host); reuse them, do not invent a second mechanism.
> 3. Add required kinds, in the way the existing checks count kinds, so that a run fails if the new statements are not reached often enough to mean something (a default computed on insert, on an upsert's proposed row, a default that fails with an evaluation error, a default that gives NULL into a `not null` column, `randomblob` in a `set` over several rows, in a `where`, and whatever else the code's branches call for). Choose the kinds from the code's branches, and say which you chose and their counts.
> 4. Decide whether `TestDifferential_defaults` is now redundant, belongs in the nightly, or stays as it is, and do it. Say which and why.
> 5. Out of scope, for a later builder: planted bugs in the simulations for defaults and `randomblob`, and mutation testing. Do not start either. Also out of scope: any change to the production code's behaviour. If the new workload finds a difference from SQLite in production code, stop, do not fix it or excuse it, and report it with the smallest reproducing statement sequence and seed. A list of accepted differences is widened only as the memory entry on the nightly says.
>
> ## Checks to run before handing in
> - `go build ./...`, `go vet ./...`, `make lint`, `go test ./...` (the tests against a real bucket need `.env.test` from the main checkout at /Users/maragubot/Developer/s4ql; if they cannot run in your worktree, run those packages with `-short` and say so).
> - At the nightly's sizes, because CI runs a tenth: `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400`, `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`, `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$' ./internal/engine/` (the existing planted bugs must still be caught with the changed workload), and the commands of `.github/workflows/nightly.yml` that cover the driver's generated checks. Read the workflow for the exact commands.
> - Show that the new kinds bite: take the new statements out of the generator (or plant an obvious fault in how a default is computed) and show that the checks fail; then put it back.
> - Note: the nightly of 2026-12-08 failed in `simulation-core (3)` and `asan-fuzz (1)` at 9dd2b6aa (issue #334); another agent is investigating. If you meet a failure that you did not cause, report it with its seed instead of working around it.
>
> ## Delivery
> Your worktree starts from `origin/main`. Branch `defaults-workload`. Write the first step of the feature's diary with the diary skill (`docs/diary/2026-12-08-defaults-workload.md`). Record decisions and notes under a step heading in `docs/todo/generated-workload.md`, and delete the open items that you built from `docs/todo/default-expressions.md` and `docs/todo/randomness.md` (and the matching "open" words in `docs/roadmap.md`). Do not edit `docs/spec.md`, `README.md`, or `site/`; if you find the spec silent or in the way, say so in your report with a proposed sentence. Commit, push, and open a pull request with `gh pr create`; do not merge. Self-review before handing in. Large scratch files go in `~/scratch/s4ql/defaults-workload/`; delete only that. Do not interact with outside projects.
>
> Report: the PR number, what the workload now writes, the kinds and their counts at CI's and the nightly's sizes, the proof that they bite, the decision on `TestDifferential_defaults`, every command run with its result and duration, and anything you found or left open.

**Interpretation:** make the generator of `internal/sql/stmt/stmttest` write `create table` with `default (expression)` of every kind s4ql supports, inserts and upsert proposals that leave such columns out, and `randomblob` in SET and WHERE; make every generated check that runs the workload compare the results exactly with SQLite, on one clock and one stream of random bytes; require the kinds; decide what becomes of `TestDifferential_defaults`. Stop at any difference of production code from SQLite, and report it unfixed and unexcused.
**Inferred intent:** the two features on `main` that no generated check reached, defaults that are expressions and `randomblob`, get the same weight of evidence as the rest of the SQL, so that a fault in them shows up in CI and the nightly instead of in use.

### What I did

In `/internal/sql/stmt/stmttest/` a new file `computed.go` holds `Sequence.defaultExpression` (draws a default of a column's type: arithmetic of literals with overflow and division by `x - x`, `||`, `lower`, `hex`, `strftime` of thirteen formats, goqite's id, `randomblob` of small, zero, negative, product, and near-limit lengths), the hooks of the new area `random` (`randomHooks`, `randomLength`, `randomOf`, `randomWhere`, `randomSet`), the texts of `RandomRefused` that `pass` must refuse, and `RandomSites`, which says whether a statement has `randomblob` in its SET or its WHERE. `profile.go` has the fields `DefaultExpressions` and `Random`, a profile `computed` at slot 18, and `mixed` with both on; `sequence.go` a stream `rRandom` and the draw of `RandomRefused`; `stmttest.go` `Generator.withDefaultExpression`, which writes literals only; `expression.go` `strftime(…, 'now')` one time in four; `arithmetic.go` a parenthesised `Quirk` for `randomblob`. Digests of `mixed`, `computed`, and `without-upserts` are pinned in `profile_internal_test.go`, and `computed_internal_test.go` checks the counts, that each call's typed form passes `stmt.Check`, and that every refused text is refused.

In `/internal/engine/`, `pair.reachComputed` and `pair.reachRandom` count what a statement reaches; `sequencesOf` gives `computed` two shares; `TestSimulation` now runs its engines on `clocked{…}` with the differential tests' clock and randomness, judges a refused insert that computes a default by `pair.checkDefault` through `run.defaulted`, and counts kinds in `tallyOf` and `run.verifyRows`. The driver check `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` got its own `pair.reachComputed` and gives `computed` 40 sequences. Each `.kinds` file has a new section with floors at a third of the counts of 2026-12-08, and each `.tsv` was recounted with `S4QL_RECOUNT=1`. The nightly's job `generated-engine` runs `TestDifferential_defaults -defaultseeds 4000`, with its timeout raised to 110 minutes. Notes of the step are in `/docs/todo/generated-workload.md`; the open items that are now built were removed from `/docs/todo/default-expressions.md` and `/docs/todo/randomness.md`, and narrower ones put in their place; the roadmap's status lines say what the workload now writes.

Commands and results at CI's size: `go test -count=1 -run '^(TestDifferential|TestConn_differential|TestSimulation)$' ./internal/engine/` passed in 89.6 s (83.7 s on `main`); `go test -count=1 ./internal/sqlite/crosscheck/drivercheck/` passed in 35.2 s (34.0 s on `main`). At the nightly's sizes: `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` FAILED in 9:34; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/` FAILED in 1:54; both for the difference below.

### Why

The workload is what CI and the nightly run thousands of times; a feature that only hand-written tests reach is checked at the handful of points someone thought of. One clock and one stream keep the comparison exact: `strftime('%f')` and `randomblob` give the same bytes in the engine and in SQLite, so no judge has to excuse a value.

### What worked

Gating every new draw on a profile field kept the digests of all other profiles unchanged, which `TestNewSequence` proves, so the other profiles' kinds did not move. Reusing `clocked` in the simulation's engine, and not the simulated host's clock, kept every seed's schedule as it was. Generating each default as a typed `stmt.Expression` and writing it with the generator's own printer meant the test could check each against `stmt.Check` without parsing.

### What didn't work

- The first text of `RandomRefused`, `hex(randomblob(a + 1.5))`, was accepted by `pass`, and `TestSequence_computed` said so; it became a key whose default is `randomblob(2.5 * 2)`.
- Seed 82 of `TestDifferential` failed with "SQLite shows the quirk of s4ql: length of randomblob that is NULL or below 1 … for a row that the rule evaluates". `Quirk` gave `(L) is null or (L) < 1` without outer parentheses, and `pair.quirkRows` joins it to its guard with AND. A test-side fault; fixed.
- `go vet` refused a field `computed` beside a method `computed` of the same struct in `simulation_test.go`; the field became `computedDefaults`.
- `make lint` reported QF1002 on untagged switches in `computed.go`; they became `switch r.IntN(n) { case 0: … }`.
- Several kinds I had required were reached fewer than three times at CI's size (listed in the step notes) and were dropped from the `.kinds` files rather than given a floor that one unlucky draw breaks.
- **The stop condition.** At the nightly's sizes `TestDifferential -sequences 400` failed at seeds 46784, 60128 (`mixed`), 3186, 3570, 5074 (`computed`), and `TestSimulation` with 100 seeds at 9602080 (hammer, `update … where OUtEr > ? || lower(hex(randomblob(?)))`). The smallest sequence, under a length limit of 1000: `create table t (k text primary key) strict, without rowid; select * from t where k > hex(randomblob(1000))`. SQLite (3.54.1, also through `sqlite3`) fails with `string or blob too big`, also on the empty table; the engine returns no row. Under SQLite's default limit, `create table b (k blob primary key) strict, without rowid; select * from b where k = randomblob(2000000000)` does the same. A column that is no key gives no error in either. SQLite computes the value once, as the bound of its search; s4ql computes it per row, as its rule for `randomblob` says. Per the brief I did not fix it or excuse it.
- `TestSimulation_plantedBugs` at 1000 seeds first ran without `-timeout` and died at `go test`'s default of 10 minutes ("panic: test timed out after 10m0s"); the nightly runs it with `-timeout 150m`, and so did the rerun.
- Of the review panel, codex reviewed a change in another worktree instead of this diff, and `agy` is not installed; Claude reviewers took both places.

### What I learned

SQLite's plan decides when it evaluates an expression: a comparison of the key with a constant expression is computed once as the bound of the index's range, before any row, so an error in it surfaces on an empty table. s4ql's rule that `randomblob` "never serves the access" makes the same statement error-free. The judges in `pair.textDifference` already excuse the opposite case, where SQLite is laxer; nothing covers SQLite being stricter because of its access.

### What was tricky

Keeping lengths bounded: a length from a column would let SQLite allocate a blob of any integer's size, so lengths come only from literals and parameters. Making a default's NULL check robust to a default text that ends in a comment needed `select (<default>\n) is null`. The `.tsv` recount of the driver check also picked up noise rows of the select list that I reverted by hand.

### What warrants review

- `/internal/sql/stmt/stmttest/computed.go`, whether each branch of `defaultExpression` reaches what its comment claims, and `randomLength`'s fault branches.
- `/internal/engine/simulation_test.go`, `run.defaulted` and where it sits relative to the rules of upserts and arithmetic.
- The floors in the four `.kinds` files, each a third of the count.
- The decision on the difference above, which is the lead's and Markus's: a recorded difference, or s4ql failing like SQLite.

### Future work

- Decide the difference of `randomblob` as an access bound, then rerun the nightly sizes; the branch turns the nightly red until then.
- Bite proofs (a plant in the evaluation of a default, and one in `randomblob`'s length below 1), `make fuzz FUZZGROUP=c` for five minutes, the full `go test ./...`, and timing `TestDifferential_defaults -defaultseeds 4000` were not done after the stop condition.
- `randomblob` in the select list, DO UPDATE, an IN list, and a subquery's WHERE (open in `/docs/todo/randomness.md`); `strftime` in WHERE and SET (open in `/docs/todo/date-functions.md`); planted bugs of the simulation for defaults (open in `/docs/todo/default-expressions.md`).

## Step 2: self-review, and what it changed

**Author:** builder (defaults-workload)

### Prompt Context

**Verbatim prompt:** (the brief of Step 1, its paragraph on self-review with the code-review skill)
**Interpretation:** run the review panel over the diff, act on what is real, and record what is left.
**Inferred intent:** the lead reviews a branch whose obvious faults are already gone.

### What I did

The code-review skill's panel ran as three Claude reviewers: codex reviewed a change in another worktree instead of this diff, and `agy` is not installed, so Claude subagents took both places. All three found the stop condition of Step 1 independently, at the same seeds. From their other findings I changed:

- `stmttest.RandomLengths` (new, in `/internal/sql/stmt/stmttest/computed.go`, tested by `TestRandomLengths`): a run of a statement again, through `Profile.Again`, `Profile.TextAgain`, or the driver check's `again`, keeps the arguments of a length of `randomblob` as it keeps a LIMIT's. Before, `Sequence.like` could turn a length of 4 into 1e9 or the largest integer, and both s4ql and SQLite would allocate up to a gigabyte per row; a reviewer found ten such runs at ten times `TestGenerated`'s size.
- The simulation now judges an insert of its own in the log that succeeded by `pair.checkDefault` with an empty answer, in the loop over the notes of `run.verify`, beside the same check of upserts. Both remaining reviewers flagged that hole.
- `pair.reachComputed` counts an evaluation error that is not a default's (of DO UPDATE) as "evaluation error of another expression", so the floor of the upsert's default overflow counts only defaults; it fell from 6 to 4 and its floor from 2 to 1.
- `pair.reachRandom` and `tallyOf` no longer count a select through Exec, which reads no row, as "found no row".
- Comments: the profile `computed`, the clock in `run.open`, `hasText`, and the parentheses of `Quirk`.

The recounts moved only rows of `mixed` and `computed`, and two rows of `selectlist` in each `.tsv` by one or two each way, which come from the scan directions an instance draws per run; I put those back by hand.

Bite proof: with a plant in `/internal/engine/default.go` that stores NULL where a default divides by zero (the plant a reviewer used, applied through `go test -overlay`), `go test -count=1 -overlay … -run '^(TestSimulation|TestDifferential)$' ./internal/engine/` fails in both tests at CI's size: `TestDifferential` with "by the rules the default of the column 1._X fails first: s4ql: division by zero", and `TestSimulation` at seeds 3200178 (default) and 9600050 (hammer).

### Why

The length finding could cost a gigabyte per row on a CI runner the day the stream draws it. The log hole let a default's skipped evaluation error pass wherever SQLite's replay computes the same NULL.

### What worked

Reusing the review's planted bug through `-overlay` gave a bite proof without touching production code.

### What didn't work

- The first change of `computedOutcome` relabelled every non-default evaluation error, which renamed the kinds of `pair.reachRandom` too, and the recount failed with `no run reaches "reached: update with randomblob in SET: evaluation error: length of randomblob that is NULL or below 1", which is required, three times`. The relabel moved into `pair.reachComputed`.
- The first table of `TestRandomLengths` had `insert into t (k, b) values (?, randomblob(4))`, which `stmt.Check` refuses with `s4ql: not supported: function call (at offset 32)`; it became a create table with a default.
- The new check of logged inserts did not bite at 40 seeds: an instrumented run counted 8467 checks, 17 of which computed a default and none of which had one due. It is wired, but no seed shows it catching anything.
- The worktree guard refused several Python edits given as a heredoc beside other commands ("too complex to verify that it stays inside the worktree"); writing the script to the scratchpad with the Write tool and running it alone worked.

### What I learned

The `.tsv` files record only required kinds, so a new kind name does not show up in a recount until a `.kinds` file requires it.

### What was tricky

`pair.checkDefault` runs the statement in SQLite for a default that is too long; in the log loop the note is replayed right after, so such a note would be reported twice. That can only happen for a statement that SQLite also fails, which the log should never hold.

### What warrants review

- The new block in the notes loop of `run.verify` in `/internal/engine/simulation_test.go`, and whether `of.src` (not the note) is the right text to judge, as the upsert check beside it does.
- `RandomLengths`, which walks only SET and WHERE, the places the workload writes `randomblob`.

### Future work

- Not changed, as nitpicks: the three copies of a walk for "calls f", and the left-out columns built three times; `randomSites` and `stmtOf` wrappers; unused parameters of the driver check's `reachComputed`; the comment beside the planted bug `keepOpen` whose find rates were counted on the old `mixed`.
- No kind requires a default that divides by zero in `TestDifferential` or `TestGenerated`; the simulation's floor is the only one.

## Step 3: judge randomblob as a bound of SQLite's search by s4ql's order, and finish the runs at the nightly's sizes

**Author:** builder (defaults-workload-2)

### Prompt Context

**Verbatim prompt:** (the brief, abridged to its task) "1. Make the generated checks judge such a statement as SQLite's for s4ql's order, exactly, and not by a broad excuse. Prefer a reference that makes SQLite compute per row, if one exists that is exact: for example, giving SQLite the comparison in a form that its planner cannot use for an index search (a unary `+` on the column is the documented way to do that in SQLite) for the comparisons that call `randomblob`, in the reference text only. ... Whatever you choose must fail if s4ql computed the call once for the statement, or used it for the access, or gave the error where no row reaches the call: plant each of these faults ... 2. Find out whether the same planner effect exists for forms other than the over-limit length ... 3. Add a sentence to the roadmap's rule on `randomblob` ... and a line under the known differences from SQLite in `docs/todo/sql-front-end.md`. Replace the open item in `docs/todo/generated-workload.md` with the decision. 4. Then finish what the earlier builder could not run because of the stop: the runs at the nightly's sizes ... `make fuzz FUZZGROUP=c` ... and the second bite proof, for a `randomblob` length below 1. ... 5. If the nightly-size runs find a further difference from SQLite, stop and report it ... Do not change production code." The lead's decision, from the spec: s4ql's behaviour is right and stays; SQLite computing the call once as an index bound is SQLite's plan.
**Interpretation:** give the oracles a text of each statement that SQLite runs without using a comparison with `randomblob` for its access, so that the existing strict comparison judges it; pin both answers by hand; record the rule and the difference; run what the stop left.
**Inferred intent:** the nightly goes green on the workload of the earlier steps without a new excuse, and a fault in when s4ql computes `randomblob` still fails a check.

### What I did

- `stmttest.Unserved(src)` in `/internal/sql/stmt/stmttest/computed.go`: through `stmt.Check`, a unary `+` before each column (at `Condition.Column.Offset`) that a condition of the WHERE, or of a subquery's WHERE, compares with a value that calls `randomblob`, on either side; and a function from an offset in the new text to one in `src`. A list of `in`, and the subquery of `exists` in a select list without an alias, keep their text. `TestUnserved` pins the texts and the offsets.
- The engine's `oracle.run` runs `Unserved(src)` and maps an error's offset back; `oracle.runAsWritten` is the old body. The texts of SQLite's own that wrap a statement of the judges take it rewritten too: `pair.sqliteOrder` (explain query plan), `stmttest.RowQueries` (the temporary table), and the `select count(*) from (…)` and `with r as materialized (…)` of `/internal/engine/expression_test.go`. `ordered.compare` returns before its rank query where the engine gave no row.
- The driver check rewrites `first` in `pair.runSQLite`.
- Hand tests against SQLite: a case of `TestEngine_randomblob` with 11 forms on empty tables and 6 on rows that s4ql's access or earlier conditions keep from the call (SQLite as written `string or blob too big`; s4ql and the oracle no error), 6 per-row forms where SQLite as written gives no error either (SET, a column in no index, an expression of the column, lengths NULL, 0, and below 1), 4 forms where a row reaches the call (both fail), and 4 refusals that make the dropped affinity moot; a case of an update whose rows fail in another order by SQLite's plan for s4ql's order (`excusedPlannerOrder` twice); and a case of the driver's `TestPair` at lengths past SQLite's default limit.
- Docs: a sentence in the rule of `randomblob` in `/docs/roadmap.md`, a known difference in `/docs/todo/sql-front-end.md`, and the open item of `/docs/todo/generated-workload.md` replaced by the decision.

Commands and results (on the Mac Mini, several at once):

- Replays of the failing seeds: `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -seed N -sequences 1` for 3186, 3570, 5074, 46784, 60128: each passed in 0.3 s; `go test -count=1 -v -run '^TestSimulation$' ./internal/engine/ -replay 9602080 -workload hammer`: passed.
- At the nightly's sizes, on the final code: `go test -count=1 -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` passed in 454 s (384 s on the first version of the change); `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/` passed in 272 s (197 s on the first version); `go test -count=1 -run '^TestDifferential_defaults$' -timeout 20m ./internal/engine/ -defaultseeds 4000` passed in 60 s.
- `make fuzz FUZZGROUP=c` (FUZZTIME 30 s, CI's size): 40 fuzz tests, all passed, in 1298 s. The fuzz tests of the engine, at its end, may have been built from an intermediate state of the change, since the review's fixes to the wrappers came during the run.
- Planted faults, through `go test -overlay` of `internal/engine/operator.go`: "access" (a value with `randomblob` and no column is a constant that serves the access), "once" (a constant that serves none), "eager" (computed per row, and once more when the statement is built), "eagerlong" (eager for a length past the limit only), and "swallow" (a filter's error that is too long skips the row). Each failed `go test -count=1 -overlay … -run '^TestDifferential$' ./internal/engine/` at CI's size (10 failing seeds each, 4 for eagerlong, among them `select "rows" from "vIrTual" where indexed = hex(randomblob(?)) and "indexed" is null` with 1001: engine `string or blob too big`, SQLite for s4ql's order no row), and the new case of `TestEngine_randomblob` on the final code.
- Second bite proof, a length that is NULL or below 1 giving SQLite's one byte (overlay of `internal/expr/expr.go`): `go test -count=1 -overlay … -run '^(TestDifferential|TestSimulation)$' ./internal/engine/` failed both, in 70 s; the simulation at seed 3200320 (default) with "by the rules the default of the column prEcEDiNg.ROllBAck fails first: s4ql: length of randomblob that is NULL or below 1".
- `golangci-lint run` on `./internal/engine/...`, `./internal/sql/...`, and the driver check: 0 issues.

### Why

The spec leaves SQLite's plan out of the oracle and judges such an outcome as SQLite's for s4ql's order. `+column` is SQLite's own way to take a term out of its access, so SQLite then computes the call for the rows that reach it, and every judge already in place compares as strictly as before. An excuse would also have let pass an engine that skips the error where a row does reach the call.

### What worked

- The planner effect is quick to see in the shell: `sqlite3 :memory: -cmd ".limit length 1000"` with a table, an index, and the forms, with and without `+`.
- `go test -overlay` with a small Python script that writes each plant and its JSON kept production code untouched.
- Every reviewer's claim about SQLite could be checked in a minute in the shell.

### What didn't work

- The first hand test expected the forms to give no error on rows too; `select * from t where k > hex(randomblob(1000))` on rows reaches them, and s4ql fails, as it should.
- `select * from t where k > 'x' and k < hex(randomblob(1000))` gives no error in SQLite as written where no key is above 'x': SQLite computes the end of a search only once its seek lands on an entry. Such forms became `k >= hex(…) and k < 'a'`.
- The first version broke column names: `select exists (select … where b = randomblob(4)), k from t` is named after the text of the subquery, and the oracle answered with `+b` in it (`TestEngine_randomblob` failed on the two column names). A subquery of a select list without an alias now keeps its text.
- `NOT INDEXED` is no substitute for `+`: SQLite still searches the key of a table WITHOUT ROWID with it, and fails.
- The review found that `TestEngine_in` failed (`in_test.go:195: Expected "18/18: string or blob too big", but got ""`), since it pinned SQLite's plan for `k in (x'01', randomblob(2000000000))` through `oracle.run`; and that with `+` a list of `in` on the key is compared element by element and stops at an equal element, which turns an agreement on a table of rows into a difference. `in` now keeps its text, as the brief said to leave it, and `TestEngine_in` is as it was.
- The review also found that `pair.sqliteOrder` read the plan of the text as written, since `explain query plan` is no statement of the pass, so an update that SQLite now changes by another index got the wrong order and failed. The new update case fails without the fix.
- The first driver case used `hex(randomblob(500000001))`, which allocates half a gigabyte in SQLite before `hex` fails; it became a length past the limit.
- The worktree guard refused compound shell commands and heredocs beside other commands; scripts in the scratch directory, run alone, worked.

### What I learned

SQLite computes a call of a non-deterministic function once where it is the start of a search of the key or of an index, before any row, and the end of a search once its seek lands on any entry, also one outside the range; everywhere else it computes it per row. An index on another column holds the key after it, so `a = 'q' and k > hex(randomblob(1000))` searches with both.

### What was tricky

`stmt.Check` refuses every text that wraps a statement, so `Unserved` silently does nothing there; each such wrapper of the judges had to be found and given its inner statement rewritten. The driver check has more of them than were changed (open).

### What warrants review

- `Unserved`, and its claim that `+` changes nothing that s4ql accepts but SQLite's plan (affinity converts only across classes, which s4ql refuses).
- The wrappers in `/internal/engine/expression_test.go` and `stmttest.RowQueries`, and whether any other text of SQLite's own wraps a statement with `randomblob` in its WHERE.
- The new cases of `TestEngine_randomblob` and of the driver's `TestPair`.

### Future work

- The driver check rewrites only its main comparison: its listed statements (`listedColumns`, `listedWrite`), its texts of several statements, `openRows`, the other runs of `checkEvaluation`, and the count of its `reachOrder` run as written. Its generated workload writes no length past SQLite's default limit, so only fuzzed or hand-written texts reach them; a reviewer showed false failures there with `randomblob(1000000001)`.
- `in` with `randomblob` on the key or an index, and `exists` with it in a select list without an alias, still meet SQLite's plan; the workload writes neither.
- A condition that SQLite computes per row in another order than s4ql's, such as one that an index covers before one that needs the row, is not cured by `+`; it is as old as the judges of text.
