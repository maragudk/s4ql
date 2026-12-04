# Diary: randomblob

The function `randomblob(N)` in s4ql, the last missing piece of goqite's id `default ('m_' || lower(hex(randomblob(16))))` beside `strftime` (landed in #311) and `default (expression)` (another builder, branch `default-expression`). The random bytes come from the host (`host.Host`), and an expression that calls `randomblob` is computed anew for every row and every call, never once for a statement.

## Step 1: random bytes from the host

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the lead's brief, abridged where it repeats the docs) "You build one piece of the Go project s4ql ... The milestone is to run the web framework glue with the queue goqite on s4ql. goqite's table gives its rows an id with `default ('m_' || lower(hex(randomblob(16))))`. `default (expression)` is being built by another builder right now (branch `default-expression`), with the expressions s4ql had before; `strftime` landed yesterday; you build `randomblob`. A small follow-up joins the three. For the diary's prompt context: the product owner, Markus, agreed on 2026-12-02 to the order of features (after the select list: date functions, then `default (expression)` with `randomblob`): "Leave out count(*) for now, otherwise agreed". ... Your task: `randomblob(N)` ... 1. `randomblob(N)` wherever an expression with a function is supported today ... 2. N is an integer expression ... 3. How often it is computed: the rule (decided; write it into the roadmap's "Order of rows and expressions"). An expression that calls `randomblob` is never a constant. ... 4. What a write stores is the bytes ... 5. Telemetry: none new. ... Judging randomness against the oracle ... SQLite's own `randomblob`, by shape ... One stream on both sides, for exact comparison everywhere else ... Freshness and the count of draws, by a counting host ..."
**Interpretation:** build `randomblob` through every layer (pass, evaluator, engine, driver), make every once-computed place compute it per row or refuse it, and judge it against SQLite in three ways: SQLite's real function by shape, a replacement function whose bytes are a pure function of N on both sides, and a counting host.
**Inferred intent:** goqite's id needs `randomblob`; Markus cares about trust in correctness, so a random function must not open a hole in the oracle comparison.

### What I did

`host.Host` had only `Uint64`. I added `Random(p []byte)` beside it: `crypto/rand.Read` in production (`/internal/host/host.go`), and in the simulation (`/internal/sim/sim.go`) the bytes of the next numbers of the seed's generator, eight per number, little-endian, so `Random` and `Uint64` draw from one sequence and a seed replays both. `sim.Scheduler.Random` delegates to its world instance, as `Uint64` does. The simulator's `procHost` embeds `*sim.Instance` and the test hosts embed `host.Host`, so nothing else needed a method. Tests: `TestNew` (production fills every byte, differs at each call) and `TestScheduler_Run` (the same seed gives the same bytes, which are those of `Uint64`, and the next number follows them).

### Why

A separate method, and not bytes built from `Uint64` in the engine, so that a test host can give the bytes of `randomblob` as a pure function of N without also deciding the direction of the scan, which the engine draws from `Uint64`.

### What worked

Everything compiled at once: every other host embeds one of these.

### What didn't work

Nothing in this step.

### What I learned

`internal/sim.Scheduler` keeps its world as an `*Instance`, so methods of the scheduler that draw delegate to it.

### What was tricky

Nothing in this step.

### What warrants review

That the simulation's bytes come from the seed's generator under the scheduler's lock, as `Uint64` does.

### Future work

None from this step.

## Step 2: the pass, the evaluator, and a replacement of SQLite's randomblob

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1)
**Interpretation:** recognize `randomblob(N)` in the statement pass, compute it in the evaluator, and give the tests a `randomblob` in SQLite whose bytes s4ql can give too.
**Inferred intent:** the exact comparison with SQLite must keep working for statements that draw.

### What I did

`/internal/sqlite/fixedrandom.h` is SQLite's `randomBlob` with `sqlite3_randomness` replaced by a splitmix64-style function of the length and the 8-byte chunk; `/internal/sqlite/fixedrandom/fixedrandom.go` gives the same bytes in Go (`Fill`). `sqlite.Conn.AddTestRandomblob` registers it on a test connection, without `SQLITE_DETERMINISTIC`, so SQLite computes it at each call as it does its own. `TestConn_AddTestRandomblob` holds it to the real function by shape (type, length, error) for NULL, 0, -1, MinInt64, '16', 'abc', 2.7, x'3136', the limit and one above, MaxInt64, and 1e300. A depguard rule keeps `fixedrandom` out of non-test code.

The pass (`/internal/sql/stmt/recognize.go`) gives `ExprCall` of `stmt.FuncRandomblob`, refuses the quirks of the length that it can see (a literal below 1, a real, text, blob, or NULL literal, and `random()`), and adds `Expression.Random()` and `Expression.PerRow()` (= `HasColumn() || Random()`). The evaluator takes `expr.Env{Now, Random}` in `Bind` in place of `now`, refuses a real, text, or blob length from a column or an argument at `Check` or `Bind`, and fails a NULL or non-positive computed length with the new `expr.ErrRandomLength`; a length above the limit is `ErrTooLong` before `make`. Every ninth generated case of the evaluator's `TestDifferential` is a case of randomblob, compared exactly through the fixed stream.

### Why

SQLite's randomblob is random, so without a replacement every statement with it could be judged by shape only. A pure function of the length gives both sides the same blob however often each side draws, which matters because SQLite's plan may compute an expression a different number of times than s4ql's rules do.

### What worked

The C function and `Fill` matched at the first run.

### What didn't work

Nothing in this step.

### What I learned

SQLite checks the length of `randomblob` against `SQLITE_LIMIT_LENGTH` with no +1, where a text needs one byte more, so a blob as long as the limit works.

### What was tricky

The quirks: SQLite reads any value as a 64-bit integer, so `'16'` and `x'3136'` give 16 bytes and `2.7` gives 2. Each is refused in s4ql: at the pass where the type shows, at the binding for an argument, and as an evaluation error where the value is known only when computed.

### What warrants review

That every refusal of the length comes before any value is computed, so a refused statement draws nothing.

### Future work

None from this step.

## Step 3: the engine computes randomblob for each row and each call

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1, its rule) "An expression that calls `randomblob` is never a constant ... Every place that computes once must not compute it once ... otherwise refuse it"
**Interpretation:** find each place in `/internal/engine` that computes an expression once and make it ask `PerRow()` instead of `HasColumn()`.
**Inferred intent:** no draw is shared between rows or calls, and the count and order of the draws follow from the rules alone.

### What I did

`build.arithmetic` (the conditions of a WHERE) makes a value with randomblob a filter of each row, never a constant, key, or bound. `update.evalConstants` skips it. `build.parts` in `/internal/engine/upsert.go` no longer takes it as a DO UPDATE part computed before the insert, though a part without a column and without randomblob inside it still is. An update whose SET or WHERE draws (`update.draws`) runs once in the order of its changes and is never replayed, and `update.check` reads no rows for NOT NULL before it, since a second read would draw again. `scalarOf`, `protoScalar`, and `compareScalars` got a class for blobs, which only randomblob brings into a comparison of an expression. Nothing needed refusing: every once-place could compute per row.

`TestEngine_randomblob` compares each place with SQLite through the fixed stream, pins the length limit and the evaluation errors, and a counting host (bytes numbered by the draw) checks the draws: per row, two calls, the WHERE once per row visited and not as an index bound, a subquery once, the select list of EXISTS never, LIMIT 0 and refused statements nothing, DO UPDATE only on a conflict, the sorted alias, and an update that draws not replayed.

### Why

Asking `PerRow()` wherever `HasColumn()` decided "once or per row" keeps the change small: without randomblob the two are equal, so statements without it behave exactly as before.

### What worked

The rules of the test oracles (`/internal/sql/stmt/stmttest`, the engine's `upsertQuirk`, and drivercheck's) moved to `PerRow()` the same way.

### What didn't work

- FuzzSQL's new seeds failed on the refusal model of `stmttest`: `column of type INT in a call of randomblob`, which s4ql does not give. Fixed with `lengthRefusals` and a blob class in `expressionClass`.
- `TestEquivalent` in `/internal/sql/mutation` failed on the stale entry `internal/engine/operator.go update.newRow boolean: false => true`, which is no longer equivalent; removed.
- I tried keeping the sorted alias's value in a map from the sort key, then saw that the pass refuses `column named twice` in ORDER BY, so the existing code already shows the sorted value; reverted.

### What I learned

`ErrRandomLength` is a fourth evaluation kind, and the walk of `stmttest` encoded the failure of a step as 4 * step + kind, so the codes are now 8 * step + kind.

### What was tricky

The update with a NULL for a NOT NULL column: `check` reads the rows before the run to fail early, which draws for a WHERE with randomblob; it is now skipped for an update that draws.

### What warrants review

`update.draws`, `mayReplay`, and `run` in `/internal/engine/operator.go`.

### Future work

A generated workload with randomblob and its planted bugs.

## Step 4: mattn, the driver check, and the driver

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1) "One stream on both sides ... drivercheck TestSequences/TestPair/FuzzSequence" and "Through the driver ... two rows inserted or updated by one statement differ."
**Interpretation:** give mattn's SQLite the same replacement, add a sequence of randomblob to drivercheck, and test through `database/sql`.
**Inferred intent:** the whole stack, not only the engine, is judged against SQLite.

### What I did

`/internal/sqlite/crosscheck/mattnrandom` registers the C function in mattn's copy of SQLite through `sqlite3_auto_extension`, because mattn's connect hook gives no `sqlite3*`. `TestRegister` checks its bytes against `Fill` and its shape against the binding's real randomblob. drivercheck's host gives `Fill`, and a new hand-written sequence "randomblob" covers every place, prepared statements, transactions, upserts, subqueries, errors, and refusals. `TestRandomblob` in `/conn_test.go` (simulated host) checks distinct goqite ids for the rows of one update, prepared and in a transaction, a replay into an empty cache, and the errors; `/internal/hostopen/hostopen_test.go` checks distinct ids on the production host.

### Why

mattn is the oracle of the driver check, so it needs the same stream as s4ql's host.

### What worked

The automatic extension reached every connection that mattn opens.

### What didn't work

- drivercheck: `message names no kind of evaluation error` for the new message; `evaluationPattern` of `stmttest` now reads `length of randomblob that is NULL or below 1` and the op `randomblob`.
- hostopen: `no valid lease: not_holder` on the first statement; the test pings first, as the other subtest does.

### What I learned

The go command rebuilds a package only when a file in its own directory changes. With the header in `internal/sqlite/fixedrandom/`, a planted off-by-one in it survived `TestConn_AddTestRandomblob` until `sqlite.go` was touched. The header moved into `/internal/sqlite/`; `mattnrandom` still includes it from another directory, and its doc says so.

### What was tricky

The stale build: a test that passes because the binding was not rebuilt looks exactly like a test that passes.

### What warrants review

The comment on the stale build in `/internal/sqlite/crosscheck/mattnrandom/mattnrandom.go`.

### Future work

None from this step.

## Step 5: planted faults

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1) "plant each fault, see a test fail, revert, and name the pairs."
**Interpretation:** for each listed fault, plant it, record the test that fails, and revert.
**Inferred intent:** show that the tests see each way in which randomblob could go wrong.

### What I did

Each was planted, seen to fail, and reverted:

- SET once (`evalConstants` asks `HasColumn`): counting "the SET of an update of every row", 1 draw for 4.
- WHERE value once, a lookup key (`build.arithmetic` asks `HasColumn`): counting "the WHERE of each row, and not a bound of the index", 1 for 4.
- DO UPDATE part once (`build.parts` asks `HasColumn`): counting "the DO UPDATE of a conflict", 3 for 2.
- Result column once (a cache in the result rows): the comparison with SQLite fails; a variant without a column fails counting "the select list over four rows".
- Two calls share a draw (a cache in the evaluator by row and length): counting "two calls of one row", and `TestBound_Eval_randomblob`.
- A draw for every statement (`moment.env` draws a byte): the length-limit subtest (13 for 18), the refusals (0 for 15), and counting.
- N<1 gives one byte: the evaluator's `TestDifferential` and the engine's evaluation-error subtest.
- The limit after the allocation: a `makeslice` panic in the evaluator's `TestDifferential` and in the engine's limit subtest.
- The sorted alias computed again: counting ORDER BY, 10 for 5.
- Time-seeded randomness in `moment.env`: the comparison of `TestEngine_randomblob`, and FuzzSQL seed #479.
- The replacement's length off by one (`(int)n - 1` in the header): `TestConn_AddTestRandomblob` and `mattnrandom.TestRegister`, without touching another file once the header moved.
- An update that draws replayed (`mayReplay` and `run` without `!u.draws`): "should run an update that draws in SQLite's order, once", 4 for 2.
- `update.check` reading the rows of an update that draws: a new counting case, 10 for 5.
- A value written first computed twice (the mutant `condition.computed !c.valueFirst => true`, listed as equivalent before the self-review): a new counting case, 8 for 4.

### Why

These are the faults of the brief, and three more of the update and of the self-review.

### What worked

Every fault fails at least one test.

### What didn't work

"Result column once" first survived, because the planted cache wrote to a copy of the item; planted again through `p.list.items[i]`, it failed.

### What I learned

The exact comparison with SQLite through the fixed stream catches none of the "computed once" faults, by design: every call of one length gives the same bytes. Only the counting host catches them.

### What was tricky

Nothing more in this step.

### What warrants review

That the counting cases cover each place of the rule.

### Future work

The planted bugs of the simulation and mutation testing, which the brief leaves out.

## Step 6: merge, documentation, self-review, and the long runs

**Author:** randomblob builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1) "Merge origin/main when it moves", the list of documents, the final checks, and "self-review with the `fabrik:code-review` skill ... (at most two reviewers, Opus, not Fable)".
**Interpretation:** bring the branch up to date, document it, have it reviewed, and run the long checks once on the final code.
**Inferred intent:** a branch that the lead can push and open as a pull request.

### What I did

origin/main moved by the simulation of upserts (#320) and fixes of `stmttest` (#318, #321, #322). Two conflicts: `buildSink` in `/internal/engine/operator.go`, where main's planted bugs of DO UPDATE met this branch's `env`; and `stmttest.Quirk`, where main's switch of the arithmetic operators met the quirk of randomblob, which now also returns "0" for an arithmetic operator asked about `ErrRandomLength`. `lengthRefusals` got the guards of a missing column and an out-of-range parameter that main gave its siblings (unreachable today, as theirs are), and main's new unit tests of `stmttest` got cases of randomblob.

A writer sub-agent wrote `/docs/todo/randomness.md` and the entries in the roadmap, the todo, `README.md`, and the READMEs of `expr`, `engine`, and `sqlite`. I fixed what it reported as stale: the examples of `function other than lower, hex, strftime, or randomblob` in `/internal/sql/stmt/README.md`, the walk's code in `/docs/todo/exact-errors.md`, and the count of `EvaluationKinds` in `/docs/todo/subquery-rows.md`.

The review was two Claude reviewers on Opus. Both reported, and I acted on:
- the mutant `condition.computed !c.valueFirst => true` in `/internal/sql/mutation/equivalent.txt` is no longer equivalent (it draws twice): removed, with a counting case that fails on it;
- `fixedrandom.Host` was used only by its own test: removed;
- comments that named their includers and callers (the header, `AddTestRandomblob`, the package doc of `fixedrandom`): rewritten;
- the depguard exception for `mattnrandom` was dead, since only its test imports `fixedrandom`: removed;
- `Env.Random` and `host.Host.Random` now say that they keep no reference to `p`, which the blob aliases.

Both also found that `col = randomblob(...)` never serves the access in s4ql, where SQLite uses it as an index key or bound and computes it once (`SEARCH t USING COVERING INDEX t_b (b=?)`), so with an index s4ql gives the answer of SQLite's plan without the index. That is the rule of the brief, so I left it and recorded the blind spot that let it through review of the tests: the fixed stream gives every call of a length the same bytes, so no comparison with SQLite can tell once from per row. It is in the Open list of `/docs/todo/randomness.md`.

### Why

The rule and the refusal were decided by the lead; a change to them is a question for Markus.

### What worked

The long runs, on the merged code:
- `go test -count=1 -timeout 40m -run '^TestDifferential$' ./internal/engine/ -sequences 400`: ok, 530 s.
- `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`: ok, 221 s.
- `S4QL_ENGINE_SIM_SEEDS=1000 ... -run '^TestSimulation_plantedBugs$/^(setFromNew|nullCompares|evalStops|errorSkipsRow|copyAcross|copySelf|nothingWrites|whereIgnored|excludedOld|countNoInsert|returnProposed|partsOnConflict|anyTarget)$'`: ok, 1403 s; the upsert bugs found by exactly the counts recorded in the code (625, 590, 596, 992, 178, 244, 484 seeds).
- FuzzSQL, FuzzExpr, and drivercheck FuzzSequence, 90 s each: ok (297,753, 6,256,088, and 2,647 execs).
- `make lint`, `make check-browser`, `make test-browser BROWSERPKGS='./internal/sim ./internal/sqlite'`, and `make asan-test ASANPKGS='maragu.dev/s4ql/internal/sqlite maragu.dev/s4ql/internal/sqlite/crosscheck/mattnrandom'` in the Linux container: all ok.

### What didn't work

- The first run of the differential test started before I saw that origin/main had moved; I stopped it and ran it again after the merge.
- A `git checkout -m` to revert a planted fault during the merge was refused by the permission check, rightly: it would have discarded the resolution. The plant was reverted by the script that planted it.
- The missing-column guard of `lengthRefusals` could not be shown by a planted fault, because `setRefusals` and `whereRefusals` skip a missing column before they reach it.

### What I learned

The planted bugs of the simulation that the walk of `stmttest` judges found the same number of seeds after the walk's code changed from 4 to 8 times the step, which is the check that the new encoding judges as the old one did.

### What was tricky

Deciding which planted bugs to run: only those judged by the walk, the arithmetic profile, or the DO UPDATE parts go through code this branch changed for statements without randomblob, and those are the 13 above.

### What warrants review

The design question of the access with an index, in the report to the lead.

### Future work

- Ask Markus whether a comparison of an indexed column with an expression that calls `randomblob` and has no column should serve the access (computed once, as SQLite's planner does) or be refused, instead of the filter of each row that it is now.
- A stream that depends on the number of the call, so that the comparison with SQLite checks the draws too.
