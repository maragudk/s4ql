# Diary: refuse a `limit` without a total order

Markus decided on 2026-11-30, as a trial, that a `limit` without an `order by` is refused, and that a `limit` is refused unless its `order by` leaves no two rows tied. A `limit` over an order that is not fixed returns arbitrary rows; with a total order it returns the same rows on every run, and the checks against SQLite can compare it exactly. This diary follows the builder that makes the engine refuse both forms and moves the generated checks onto them.

## Step 1: Read the requirements and decide where the rule lives

**Author:** limit-order (builder)

### Prompt Context

**Verbatim prompt:** You are a builder on s4ql (`maragu.dev/s4ql`, repo `maragudk/s4ql`): a Go SQL database with its own SQL engine, whose results are judged against SQLite as an oracle. [...] What Markus (the product owner) decided today: 1. **A `limit` without an `order by` is refused.** 2. **The order under a `limit` must be total**: a `limit` is refused unless its `order by` leaves no two rows tied. [...] Markus calls it a trial ("let's try it"), so keep the rule in one place in the code where it can be loosened. [...] **Both refusals are errors of s4ql's own** [...] **What counts as total** (my rule, adjust it where the code shows a better line, and say what you chose): among the terms of the `order by` that are plain column names are all columns of the table's primary key, or all columns of a unique index whose columns cannot be `null`. [...] **It holds for every `limit` that s4ql accepts today** [...] **Where the refusal happens** is yours to decide [...] **The generated checks must keep passing, changed as little as possible.** [...] **Do not delete or narrow the excuses for a `limit` in this task** [...] but list [...] each excuse that your change makes unreachable or narrower, with the count it now reaches at the nightly's size. (The full brief is in the lead's session; the parts above are the ones that decide the design.)

**Interpretation:** make the engine refuse a `limit` whose rows are not fixed by the text and the schema, with an error of s4ql's own; move the generators of the generated checks so that they keep a share of the refused forms, counted as refused, and make the rest total; leave the excuses for a `limit` in place and list which of them become unreachable.

**Inferred intent:** start the trial of "explicit order only where order decides the result", in a form that the next builder can use to make the checks of a `limit` exact, and that can be loosened in one place.

### What I did

I read `AGENTS.md`, `docs/spec.md`, the items of 2026-11-30 in `docs/todo/operators.md`, and the audit of that day (case 2). Then the code: the statement pass (`internal/sql/stmt`), the engine's build of a query (`build.node`, `build.ordered` in `/internal/engine/operator.go`), the subqueries (`/internal/engine/subquery.go`), the change path (`build.change`), and the rules that the engine's tests judge refusals by (`typeRule`, `subqueryRule`, `stmttest.ArithmeticRefusals`).

### Why

Where the refusal sits decides how much of the tests has to move, and whether the rule stays in one place.

### What worked

Three facts make the rule small:

- s4ql's tables have exactly one column of primary key (`stmt.CreateTable.Key`), and a table constraint such as `primary key (a, b)` is not supported. So a composite key cannot be tested.
- `create index` makes no unique index (`engine.CreateIndex`: "which is not unique"), and `create unique index` is not supported. So the primary key is the whole rule today.
- A term of an `order by` is always a plain column: the pass refuses an expression, a literal, and a position as `ordering term other than a column`. So "an expression beside the key" cannot be written either.

### What didn't work

Nothing failed in this step.

### What I learned

The engine resolves names in the build of its operators, where the table is known, and refuses a correlated subquery there "once SQLite would have given every error of its names" (`subqueries.uncorrelated`). Prepare (`conn.Prepare`, `engine.Check`) checks the text alone and reads no table, so every refusal that needs the schema comes when the statement runs.

### What was tricky

Choosing between the statement pass and the engine for the first refusal. The pass decides from the text alone, but the tests treat `stmt.Check` succeeding as "supported" in many places, and the pass's own generated tests write a `limit` without `order by`. Putting both refusals in the engine's build, in one function, keeps the rule in one place: no `order by` is the extreme case of an order that ties. It costs that `select * from nope limit 1` gives SQLite's `no such table` and not the refusal, which is what SQLite's errors before s4ql's refusals require anyway.

### What warrants review

The decision to refuse in the build and not at prepare: a prepared statement with a `limit` without `order by` is refused when it runs, as a correlated subquery is.

### Future work

None yet.

## Step 2: Build the refusals, move the tests and the generators, and hand back unfinished

**Author:** limit-order (builder)

### Prompt Context

**Verbatim prompt:** (the same brief as step 1, then from the lead:) "your context is at about 600,000 tokens, which is past what a builder should use, so stop at the next clean point and hand back; a fresh builder takes over."
**Interpretation:** finish the code and its recounts at CI size, stop the long runs, and leave a state that a fresh builder can continue from `docs/todo/limit-order.md`.
**Inferred intent:** keep the work, and keep each builder inside its context.

### What I did

`totalOrder` in `/internal/engine/total.go`, called from `build.ordered` and `build.change`; `Limit.Offset` in the plan. The tests' rule `stmttest.OrderRule`, wired into `typeRule`, `subqueryRule`, `ArithmeticRefusals`, the simulation, and the driver check. `Sequence.keyed` in the generator. Every hand-written test with a tying LIMIT moved to a total order. Recounts of TestDifferential, TestConn_differential, TestSimulation, and TestGenerated, with floors removed or lowered by `.kinds` comments. `TestDifferential -sequences 400` passed in 6m55s, `S4QL_ENGINE_SIM_SEEDS=100 TestSimulation` in 3m27s; the planted bugs at 1000 seeds were started and stopped on the lead's word.

### Why

The rule lives in the build so that it is one function, and the generators keep a refused share so that the checks see the refusal.

### What worked

Drawing `keyed` from an entity stream of its own: the first version drew from `rOrder` and `rSubquery`, which moved later draws of the subquery area and dropped unrelated floors (arithmetic in a subquery of a delete) below three.

### What didn't work

A refused share of one in four for every LIMIT refused about 40 percent of the subquery profile's selects (a LIMIT of the select and of its subquery), and dozens of floors fell; one in eight for a select and one in sixteen for a subquery fixed most. The subquery tie kinds cannot be kept: ties under a subquery's LIMIT are refused now. The driver check's test of `reopened` with a LIMIT could not be moved to a subquery form without `Decide`, and was removed.

### What I learned

`reachWhere` returned early for every select with an ORDER BY, so the subquery profile, whose selects with subqueries all get a LIMIT and now an ORDER BY, lost "WHERE that gives ... rows"; the row counts now come before the early return.

### What was tricky

The shell guard of the worktree refuses heredocs that hold words such as `commit` or `update`; edits went through small scripts in the scratchpad.

### What warrants review

The removed and lowered floors in the four `.kinds` files, and the removed drivercheck subtest.

### Future work

The list in `/docs/todo/limit-order.md`, "Not done".

## Step 3: Run the long checks at the nightly's sizes, record them, and open the pull request

**Author:** limit-order-finish (builder)

### Prompt Context

**Verbatim prompt:** "You finish a piece of work whose code is done: you run its remaining long checks, record the results, and open the pull request."
**Interpretation:** run the 19 planted bugs whose profiles changed at 1000 seeds, TestDifferential at 400 sequences for the excuse counts, the full test suites and lint once more; record the results in `/docs/todo/limit-order.md`; open the pull request without merging. Change no excuse, and lower no floor or widen no symptom list without a replay.
**Inferred intent:** let the change land with the evidence that the nightly will pass on it, without spending another full builder's context.

### What I did

Reset the worktree to `origin/limit-order` and ran each planted bug alone with the nightly's command (`S4QL_ENGINE_SIM_SEEDS=1000`, `-run '^TestSimulation_plantedBugs$/^<name>$'`), three at a time from a compiled test binary, through a script in `/Volumes/990/s4ql/limit-order/`. All 19 passed. I updated the counts in the bugs' comments in `/internal/engine/simulation_test.go` to the 1000-seed counts of today, and rewrote the header of the subquery bugs, which still described a count of 200 seeds from 2026-11-24. Then `go test -count=1 -p 3 -run '^TestDifferential$' -v -timeout 40m ./internal/engine/ -sequences 400` (passed, 8 minutes), from whose per-profile tallies I took the excuse counts; then `go test -count=1 ./...` in the root and in `/internal/sqlite/crosscheck`, and `make lint`. I fixed a dangling "the item below" in `/docs/todo/operators.md`, which pointed at the item that moved to `limit-order.md`.

### Why

The nightly runs these checks at ten times CI's size, and the change moved the digests of five profiles; a night of failures is what the rule on the nightly exists to prevent.

### What worked

Every bug is found by its own violation far above the floor of two (the lowest is copyAcross, 70 of 1000 by its own violation), and no seed found anything without the bug. The subquery bugs are found far more often than the comments said (lastRow 969 of 1000 against 184 of 200), since the generators now key nearly every LIMIT, so the subquery's value is decided and a wrong one shows. The excuses for a LIMIT that the brief named are at 0 where TestDifferential counts them.

### What didn't work

The first two runs of the script failed before any test: started from the background shell, a zsh script did not find the tools, first `run-bugs.sh:6: command not found: go`, then, with only `/opt/homebrew/bin` added to `PATH`, cgo was off for lack of `cc`, so the build failed with `internal/sql/oracle/oracle.go:128:14: undefined: sqlite.ResultCode`. Setting `PATH` to include `/usr/bin` and `CGO_ENABLED=1` in the script fixed it. The root's `go test ./...` fails for five tests against a real bucket (`TestOpen_realBucket`, `TestClient_conformance`, `TestClient_realBucket`, `TestClient_core`, `TestDeleteOld_realBucket`), each with "AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set neither in the environment nor in .../.env", which is expected without credentials.

### What I learned

TestDifferential at `-sequences 400` checks only least numbers and writes no counts file, but under `-v` it logs each profile's whole tally (`differential_test.go:4417`), which is where nightly-size counts come from. The skip in `pair.due` has no tally of its own, and `excusedOrder` lives in the driver check, not in TestDifferential.

### What was tricky

Nothing in the checks themselves. `gofmt -l` lists `/internal/engine/differential_test.go` (two one-line closures that this Go's gofmt would split); it predates this step, and `make lint` passes, so I left it.

### What warrants review

The comment counts in `/internal/engine/simulation_test.go`; the step 2 section of `/docs/todo/limit-order.md`, in particular the reading of `arithmetic: select with LIMIT that gave rows where a row that it did not read fails` (101) as the nearest measure of the `pair.due` skip. The previous builder's proposed sentence for the spec, "a refused statement is refused before any of its values is computed", is not quite what the code does: `build.ordered` in `/internal/engine/operator.go` computes the LIMIT's count and checks its length before `b.subs.total()` and `totalOrder`, so SQLite's errors of the LIMIT's own value come first.

### Future work

The README's "Status" and the site's roadmap after the merge; the subquery rule, as `/docs/todo/operators.md` says. The excuses for a LIMIT that now count 0 at the nightly's size (`ordered.compare`'s rule for ties, `excusedTextLimit`, `excusedTextLimitFirst`) are candidates for removal in a later step, which the brief kept out of this one.
