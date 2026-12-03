# Diary: `strftime` of the current time

goqite sets its timestamps with `strftime('%Y-%m-%dT%H:%M:%fZ')`, in column defaults and in updates. This piece of work makes s4ql compute `strftime(format)` and `strftime(format, 'now')` from the host's clock, read once per statement, with every format specifier of SQLite 3.54.1, wherever `lower` and `hex` work. `default (expression)` is the next builder's.

## Step 1: the statement pass and a VFS with a clock for the oracle

**Author:** builder (strftime-now)

### Prompt Context

**Verbatim prompt:** The lead's brief "`strftime` of the current time", which opens: "You build one piece of the Go project s4ql ... The milestone is to run the web framework glue with the queue goqite on s4ql. goqite's table sets its timestamps with `strftime('%Y-%m-%dT%H:%M:%fZ')`, in column defaults and in updates. ... The product owner, Markus, agreed on 2026-12-02 that after the select list come date functions and then `default (expression)`." The lead had proposed "build 1 next ... Then 2 and 3", where 2 was "Date functions with 'now': strftime and julianday", and Markus answered: "Leave out count(*) for now, otherwise agreed". The brief narrows it to `strftime(format)` and `strftime(format, 'now')`, with every specifier, the clock read once per statement through `host.Host`, refusals with messages of their own, and judging 'now' against the oracle exactly, not by timing.
**Interpretation:** accept the two forms of strftime in the pass, evaluate them in `internal/expr` from an instant that the engine reads once per statement from `host.Host.Wall`, and give the oracle of the tests the same instant, preferably through a VFS whose clock a test sets.
**Inferred intent:** goqite's timestamps work on s4ql, and the answer is SQLite's to the byte for the same instant, which tests can check exactly.

### What I did

Read the spec, `docs/todo/expressions.md`, `docs/todo/text-functions.md`, `docs/todo/refusals.md`, and the roadmap's sections. Read `strftimeFunc`, `isDate`, `parseDateOrTime`, `setDateTimeToCurrent`, `computeJD`, `computeYMD`, `computeHMS`, and the `daysAfter...` helpers in `/internal/sqlite/c/sqlite3.c`.

- `/internal/sqlite/clockvfs`: a VFS that wraps SQLite's default VFS, passes every method to it with the real VFS as its argument, and answers `xCurrentTimeInt64` and `xCurrentTime` from a value that `VFS.Set` stores atomically. It is a package of its own beside `faultvfs`; the binding `internal/sqlite` is unchanged. `clockvfs.JulianMillis` is SQLite's own conversion of the Unix VFS: `24405875*8640000 + t.UnixMilli()`.
- `/internal/sql/stmt`: `FuncStrftime`, read by `recognizer.call` with one argument or with a second that is the string literal 'now' in any case of its ASCII letters (`isNow`). The typed form drops the 'now'. New refusals: `strftime without a format`, `time value other than 'now'`, `modifier of strftime`, `date and time function other than strftime`; the old `function other than lower or hex` is now `function other than lower, hex, or strftime`. 41 cases in `TestCheck`, the README's vocabulary, and the allow list (`FuncCall.Commas`).
- The pass's tests open SQLite through one `clockvfs` VFS whose clock stands still (`clock` in `stmt_test.go`), since `checkMeaning` runs a supported text twice and compares.

### Why

The engine reads the instant from the host, and the oracle must see the same instant for any pair to compare `strftime` exactly. A VFS is the only seam SQLite offers for its clock (`sqlite3StmtCurrentTime` calls `sqlite3OsCurrentTimeInt64` of the connection's VFS, once per run of a statement, cached in `Vdbe.iCurrentTime`).

### What worked

Copying faultvfs's pattern: C that sees only `sqlite3.h` and reaches SQLite through function pointers. Passing the real VFS to every delegated method avoids any question of whether the Unix VFS depends on the identity of its `sqlite3_vfs`.

### What didn't work

- `go test ./internal/sql/stmt/` failed in `FuzzCheck` once the pass took strftime: `Expected "text "2026-12-03T19:21:41.178Z"; ", but got "text "2026-12-03T19:21:41.179Z"; "` for `select strftime('%Y-%m-%dT%H:%M:%fZ')`, because `checkMeaning` runs a text twice on SQLite's real clock. Fixed with the standing clock.
- `TestAllowList`: `"update t set v = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') where k = ?" is supported, and has FuncCall.Commas, which slices 1 to 15, ... do not have`. Allowed now.
- My first test of the VFS compared `julianday('now') * 86400000` with the instant's milliseconds, which fails at 9999-12-31 23:59:59.999 because the product does not round back exactly; it compares `julianday('now')` with the bound real now.
- Heredocs with quotes in a Bash call are refused by the sandbox's worktree check ("this command is too complex to verify"); scripts go in the scratchpad and run as plain commands.

### What I learned

- SQLite reads 'now' as `sqlite3StrICmp(zDate, "now")`: any case of the ASCII letters, no space before or after (`' now'` and `'now '` give NULL). `strftime()` with no argument is NULL, not an error, since strftime takes any number of arguments.
- `strftime(f)` goes through `isDate` with no argument, which returns after `setDateTimeToCurrent` without checking the range; `strftime(f, 'now')` checks `validJulianDay`. So outside years -4713 to 9999 they differ in SQLite (the first computes from a cleared date); s4ql treats both alike (see the next step).
- Passing an instant explicitly as the real `iJD/86400000.0` gives the same text as 'now' at that instant for every specifier, at the five instants of `TestVFS` (epoch, year 0001, year 0000, 9999-12-31 23:59:59.999, and one with 5 ms).

### What was tricky

Where a test of the pass runs a statement twice: `checkMeaning` compares two runs, so any non-deterministic function would fail it; a standing clock makes 'now' deterministic there without excusing anything.

### What warrants review

`recognizer.call` in `/internal/sql/stmt/recognize.go`: the order of refusals inside a strftime (format first, then the time value at its first token, then the first modifier after its comma), and `isNow`.

### Future work

The evaluator, the engine, the driver, and the checks follow in the next steps.

## Step 2: the evaluator

**Author:** builder (strftime-now)

### Prompt Context

**Verbatim prompt:** (the brief of Step 1) "Every specifier of SQLite 3.54.1 gives SQLite's exact text. An unknown specifier gives NULL. The format may be any supported text expression; a null format gives null; a non-text format is refused before computing. The length limit holds."
**Interpretation:** compute strftime in `internal/expr` from the statement's time, byte for byte as `strftimeFunc` does, and check it against SQLite for the instant passed explicitly and for 'now' through `clockvfs`.
**Inferred intent:** no specifier, instant, or limit where s4ql's text differs from SQLite's.

### What I did

- `/internal/expr/strftime.go`: `julianMillis` (SQLite's iJD from the Unix milliseconds, rounded down), `dateOf` and `ymd` (computeYMD with the same int and double arithmetic), `daysAfterJan01` (computeJD of January 1 at the same time of day, done in integers), and `strftime`, one case per specifier. `%f` is written from the integer milliseconds, `%J` with `strconv.FormatFloat(..., 'g', 16, 64)`.
- `/internal/expr/expr.go`: `placeStrftime`, `Bind(args, limit, now func() time.Time)`, which calls `now` once, after every refusal, and only if the program has a strftime (`readsTime`); a NULL format gives NULL before the time is looked at; a time outside SQLite's range (iJD from 1 to 464269060799999) is the new `expr.ErrTimeRange`, an evaluation error; a text as long as the limit is `ErrTooLong`.
- `/internal/expr/strftime_test.go`: every specifier and combined formats at 34 instants (epoch, the millisecond before it, 1900, leap days 2000 and 2024, 1900-02-28, 2100-03-01, the last millisecond of 2026, the ISO week edges 2008/2009, 2020/2021, 2024/2025, 2009/2010, years 0001, 0000, -0001, 9999, iJD 1, 8640000, 8640001, milliseconds with no exact double, the hours that turn %I and %p, sub-millisecond times before and after 1970, a time in CET), each compared with SQLite's 'now' and with SQLite at the instant passed as a real; every millisecond of one minute; every minute of one day; eight days around January 1 of every year from -4712 to 9999; 100,000 random instants over the whole range; the out-of-range instants; NULL formats; the length limit at 30, 100, and 1000; refused types; and the reads of the clock.

### Why

goqite's `%f` and the week specifiers are where a hand port goes wrong (rounding of a double, the Thursday of the ISO week, `daysAfterJan01` through `computeJD`), so the tests sweep where those edges are rather than sample them.

### What worked

Porting the C arithmetic literally, with Go's int and float64 for C's int and double: the year-edge sweep over 14,712 years and the random 100,000 agree with SQLite on the first run.

### What didn't work

- My first length test expected SQLite's error for a text exactly as long as the limit: `Expected "string or blob too big", but got "2026-12-032026-12-032026-12-03"` for `%F%F%F` under a limit of 30. `sqlite3StrAccumEnlarge` fails only when it has to grow past the limit for the terminating byte, and macOS's allocator had given room for it already; `sqlite3 :memory:` with `.limit length 30` gives `length(strftime('%F%F%F'))` = 30 too. s4ql gives `ErrTooLong` there, as for lower and ||, and the test accepts either answer from SQLite at exactly the limit, and only the error beyond it.
- `Reset` of the binding repeats the step's error, so the oracle helper's `is.NotError(t, s.Reset())` failed with `sqlite: string or blob too big (code 18)`.

### What I learned

- SQLite's `'now'` reading is `sqlite3StrICmp`, so ASCII case only; `strftime(f)` without a time value skips `validJulianDay`, `strftime(f, 'now')` checks it: at iJD 0 and beyond 9999 SQLite gives NULL for 'now'. s4ql gives `ErrTimeRange` for both forms there, since NULL for a clock that is wrong would hide the fault.

### What was tricky

Telling SQLite's quirks from my own mistakes: each surprise (the limit, the Reset) was checked in the `sqlite3` shell or in the C source before the test was changed. The planted faults of this step (a local time, a truncated `%f`, a `%V` without the Thursday, a clock rounded to the nearest millisecond) each failed several subtests at once, among them the hand-picked instants.

### What warrants review

`daysAfterJan01` in `/internal/expr/strftime.go`: SQLite computes January 1 with a double; the integer form `(2*(x1+x2+1+b)-3049) * 43200000` equals `(x1+x2+1+b-1524.5) * 86400000` exactly. The year-edge sweep is the evidence.

### Future work

None for the evaluator.

## Step 3: the engine's clock

**Author:** builder (strftime-now)

### Prompt Context

**Verbatim prompt:** (the brief of Step 1) "It is read once per statement at its start, from `host.Host`. Every strftime in the statement and its subqueries sees that one instant, also over many rows. Each run of a prepared statement and each statement of a transaction re-reads it."
**Interpretation:** the report of each statement run holds the time; every bind of an expression of the statement takes it from there.
**Inferred intent:** one statement, one instant, as in SQLite; a new instant for every statement run.

### What I did

- `/internal/engine/telemetry.go`: `report.clock`, which reads `host.Wall` at its first call and gives the same time afterwards. It is not an attribute of the span or the event.
- `/internal/engine/operator.go`, `expression.go`, `results.go`, `subquery.go`, `upsert.go`, `engine.go`, `tx.go`: `buildQuery`, `buildSink`, `build`, `update.bind`, and `bindExpression` carry `now func() time.Time`, which `expr.Program.Bind` calls.
- Tests: the instances of `/internal/engine` get a `clock` that stands at `standing` (2026-12-03 12:34:56.789 UTC) and can tick by a step at each read (`instance.clocked`); every `oracle` opens SQLite through its own `clockvfs` VFS at the same time (`oracle.setClock`). `TestEngine_strftime` in `/internal/engine/expression_test.go`; strftime seeds in `fuzzSQL`.

### Why

SQLite reads its clock at the first use in a statement run and caches it in `Vdbe.iCurrentTime`; reading at the first bind does the same, and a statement without strftime reads nothing.

### What worked

The standing clocks made every existing pair exact without excuses: a plant that moves the oracle's clock by one millisecond fails FuzzSQL and FuzzSQL_core at once.

### What didn't work

- Reading the clock unconditionally at the start of each statement failed `TestReport_span`: `trace_internal_test.go:497: the wall clock is read`, which holds that an engine without a tracer never reads the wall clock. The clock is read lazily now, which is also what SQLite does.
- Reading it in `bindExpression` before `Bind` meant that a refused argument (`strftime(?)` with an integer) had read the clock; `Bind` takes the function and calls it after its refusals.
- Several shapes I first wrote in the engine test are not supported, and the test said so: `OR`, a subquery whose result is not a column, `value compared with a value`, `DISTINCT`, an ordering term other than a column.

### What I learned

The pass gives no SQLite error for a wrong number of arguments of strftime: SQLite has none below 1,001 arguments, and with 1,001 the pass refuses the third (`modifier of strftime`) before SQLite's `too many arguments on function strftime` could apply.

### What was tricky

The engine's tests build engines in three places (`instance.open`, `newMemoryInstance`, `sameDirections`); all go through `instance.clocked`. `TestSimulation` builds its own and is left alone; it generates no strftime.

### What warrants review

That every place that binds an expression gets the report's clock: `grep -n "bindExpression(" internal/engine/*.go`.

### Future work

The driver's tests and the crosscheck module follow.

## Step 4: the driver, the crosscheck module, and the planted faults

**Author:** builder (strftime-now)

### Prompt Context

**Verbatim prompt:** (the brief of Step 1) "The fuzzed pairs (FuzzSQL, FuzzSQL_core, and the crosscheck module's FuzzSequence/TestSequences on mattn) must not fail from two clocks and must not get excuses that accept any value. Where the clock can't be set (mattn), compare with SQLite at the explicit instant, or else leave strftime statements out of the value comparison while comparing errors, names, and types, and record exactly what and why."
**Interpretation:** test through `database/sql` with a host whose clock the test sets, and give drivercheck a rule for the texts with strftime.
**Inferred intent:** no pair compares two clocks, and nothing is excused that could hide a wrong text.

### What I did

- `TestStrftime` in `/conn_test.go`: a `clockHost` (the world's `sim.Free` with a wall clock the test sets) through `s4ql.OpenStore`; goqite's format in SET, the select list, and WHERE; a prepared update with RETURNING run three times at three times; two updates and a select in one transaction at three times; a replay into an empty cache by a second instance; a time before Julian day 0 as `s4ql.ErrEvaluation`; the refusals with their offsets.
- `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`: `readsClock` finds a call of strftime in the typed statements that `stmt.Split` reads (by reflection over the statement), and `pair.withoutClock` runs a select with strftime on both sides and compares it without its rows (`timeless`), or leaves a write or a text of several statements out on both sides, counted as excused. A run that s4ql fails with its own error goes the usual way. A hand-written sequence "strftime of the time of the statement" seeds TestSequences and FuzzSequence.

### Why

`s4ql.Open` takes no host, and mattn's SQLite reads the system clock; the instant s4ql used is not known outside it, so comparing with SQLite at the explicit instant is not possible from the module. The texts themselves are judged exactly in the evaluator's and the engine's tests.

### What worked

The planted faults, each failing the tests named in the report: the clock read at every call (TestEngine_strftime, "56.789","56.790"), the first run's clock kept (TestEngine_strftime, TestStrftime), a modifier accepted and ignored (TestCheck, TestEngine_strftime, FuzzSQL's seed, drivercheck's sequence), local time (TestBound_Eval_strftime), a truncated %f, a %V without the Thursday, and a clock rounded to the nearest millisecond (all TestBound_Eval_strftime).

### What didn't work

- `s4ql: no valid lease: not_holder` from my first `TestStrftime`, which did not wait until the instance served: it pings now.
- I expected `1764763199` for `%s` at 2026-12-03 11:59:59; it is `1796299199` (`date -u -r 1796299199`).
- drivercheck ran a text of several statements through `pair.several` before my rule saw it: `"update t4 set s = '%d'; select strftime(s) from t4" gives exec: 1 affected`. The rule comes before `several` now.
- Removing the rows from the drivercheck rule did not make FuzzSequence fail: both sides mostly run in the same millisecond, so the difference is flaky rather than certain, which is the reason for the rule rather than evidence of it.

### What I learned

Under the plant that kept the first clock, the update at a time before Julian day 0 reached the core, which refused the commit: `header.commit_time is not valid: proto: timestamp (seconds:-210898296001 nanos:999000000) before 0001-01-01`. The core takes its commit time from the same host clock; strftime's own error comes first without the plant.

### What was tricky

The driver's host is shared by the core, whose lease reads the wall clock; the test only moves its clock back or keeps it, so the lease never runs out.

### What warrants review

`pair.withoutClock` in drivercheck: what it leaves out, and that it gives false for s4ql's own errors so that refusals keep their usual checks.

### Future work

Documentation, self-review, and the long runs follow.

## Step 5: self-review and the long runs

Two Opus reviewers read `git diff origin/main...HEAD` with the code-review skill. Both found the port of `strftimeFunc` true to SQLite's C. Reviewer A found one serious issue; everything else from both was minor. Fixed:

- **`FuzzExpr` would fail on any input with `strftime`** (serious, A). It binds with no clock, and its reference has none, so a fuzzed `strftime('a')` gave `ErrInternal`. It now counts such a case as "not a case: strftime", with a seed of its own. Planting the old line back made the seed fail: `the binding gives s4ql: internal error: a call of strftime without the time of the statement`.
- **The fallback of `pair.withoutClock` for selects** (A) took the normal path when any run of `callPrepareExecRuns` failed in s4ql, so `select strftime('%f'), 9223372036854775806 + ?` compared the rows of the runs that did not overflow against mattn's clock. Now the normal path is taken only when every run fails in s4ql, and a mix is excused. The sequence has that step now, and planting the old fallback makes `TestSequences` fail.
- **The select list of `EXISTS` read the clock** (B), although it is bound only for its refusals. It gets a clock that reads nothing, and the engine test checks that `select exists (select strftime('%f') from t)` reads no clock.
- **No test of the clock across a text of several statements** (B). `TestEngine_strftime` now runs two updates in one text and checks two reads and two times.
- **`walk.tooLong` in `stmttest`** (B) treated `strftime` as `lower` and measured the format. It now measures the text of the call at the statement's own time.
- **The whole text of `strftime` was built before the length check** (A): a format of 100 MB of `%J` would allocate about 850 MB. `strftime` now takes the limit, and drops the text once it is too long, but still reads the format to the end for a NULL.
- **A wrong claim about SQLite out of range** (A): it gives NULL there for both forms, except `strftime(format)` after 9999, which `isDate` computes before `validJulianDay` runs. The claim is fixed in `errors.go`, `expr.go`, the README of `expr`, and `docs/todo/date-functions.md`.
- **`AccessOf` and `PathAccessOf` passed no clock** (A), so a statement with `strftime` would silently have no access. They pass a fixed clock.
- **Nothing tied `clockvfs.JulianMillis` to SQLite's real clock** (A). `TestVFS` now reads `strftime` through the default VFS between two reads of `time.Now`, and the clock VFS at those two times must bracket it. A clock planted an hour off fails.
- **Smaller fixes:**
  - `oneToken`'s doc comment, which had landed above `nowThenEnd`, is back in place.
  - The doc comments of `typeOf`, `Program.Bind`, and `call` are rewrapped.
  - `minMillis`, `maxMillis`, and `unixEpoch` are inlined, and the specifiers of the test moved into it.
  - The package doc of `clockvfs` no longer names its callers.
  - `oracle.close` keeps the VFS if the connection did not close.
  - `clockvfs` says why it has no `xDl*` methods: options.h defines `SQLITE_OMIT_LOAD_EXTENSION`.

Left as they are:

- **drivercheck runs a write with `strftime`, or a text of several statements with one, on neither side** (A, B). A write cannot be tried on s4ql first without the two sides drifting apart. Texts that s4ql's pass refuses never reach the rule, because `readsClock` needs a statement that the pass took. What remains excused is a write that the evaluator refuses or fails, which the engine's tests cover.
- **`EvaluationKinds` has no `ErrTimeRange`.** The generated workload writes no `strftime`, and the seeds of `FuzzSQL` run at 2026.
- **The README sentence of `expr` that "a caller can read its clock there"** describes the contract of `Bind`, not a caller, so it stays.

### Long runs

- **`TestDifferential -sequences 400 -timeout 40m`:** ok in 1199 s. The first try failed at go test's default timeout of 10 minutes, not on a fault: `panic: test timed out after 10m0s`.
- **`S4QL_ENGINE_SIM_SEEDS=100 TestSimulation`:** ok in 488 s.
- **The fuzz runs:**
  - `FuzzSQL`, 90 s: 246,542 runs, 31 new interesting.
  - drivercheck's `FuzzSequence`, 90 s: 3,562 runs, 14 new interesting.
  - `FuzzExpr`, 60 s after its fix: 2,558,210 runs.
- **`-short`:** the root package and the crosscheck module are ok.
- **`-race -count=30`:** `TestStrftime`, `TestVFS`, and `TestEngine_strftime` are ok, and `TestBound_Eval_strftime` with `-short` is ok in 472 s.

I did not run `TestSimulation_plantedBugs` at 1000 seeds, because the statements it generates hold no `strftime`, and no planted bug changed.

The machine was shared with another builder's simulation runs, so the times are long.
- **`make lint` and `make check-browser`:** both pass. Lint found two calls of the deprecated `attribute.Value.Emit` in `TestEngine_strftime`, which now call `String`.
