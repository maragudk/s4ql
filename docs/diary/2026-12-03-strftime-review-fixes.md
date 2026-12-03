# Diary: the fixes of the review of strftime of 'now'

An independent review of pull request #311 (`strftime` of `'now'`, branch `strftime-now`) found two wrong answers of the evaluator, tests that could not see a fault, a test of `clockvfs` that passed for the wrong reason, and stale comments. This round fixes them on branch `strftime-fixes`, which is pushed to `strftime-now` and lands #311. The review is at `/Volumes/990/s4ql/strftime-review-2026-12-03.md`, outside the repository; the todo of date functions records each finding and what was done.

## Step 1: The wrong answers, the evaluator's differential test, and the clock rule

**Author:** builder

### Prompt Context

**Verbatim prompt:** The lead's brief, of which the essential parts: "Fix the findings of an independent review on PR #311 (`strftime` of 'now') ... **Must be fixed (wrong answers):** 1. `%J` rounds a tie to even, while SQLite rounds half up. ... 2. SQLite reserves room at %f (19 or 20 bytes) and %J (25 or more) and fails with `string or blob too big`. ... **Tests that must become able to see a fault:** 3. `FuzzExpr` and the evaluator's `TestDifferential` (in `internal/expr`) drop every case with `strftime`. Make them compare exactly ... 4. "One read for the statement" must be guarded generally. ... 5. The clockvfs test passes for the wrong reason ... 6. Tighten drivercheck `pair.withoutClock` ... **Minor findings:** ... For each fix, plant the old behaviour, see the new test fail, and take it out."
**Interpretation:** make the evaluator's `%J` and length limit exactly SQLite's (with the allocator's window as the one recorded difference), make every test that meets `strftime` compare it exactly at a set time, make a second read of the clock visible to the fuzz targets, correct the docs, and land.
**Inferred intent:** trust in correctness: no `strftime` path stays where a fault could hide.

### What I did

- Merged `origin/main` (#312 rewrote `drivercheck`'s select-list judgement; this branch had added `pair.withoutClock`) and kept both in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`.
- `/internal/expr/strftime.go`: `julianDay` computes the first 17 digits of the double exactly with `math/bits.Mul64` and a power of 5, cuts them, rounds on the 17th up from 5, and writes them as `%.16g` does; it also gives the room that `printf` reserves. `strftime` checks that room before `%f` (19 or 20) and `%J` (25, or 25 less the exponent below day 1), and before each byte.
- `/internal/expr/strftime_test.go`: a subtest of `%J` at ties (more than 10,000), and a subtest of the limit that models SQLite's `StrAccum` twice, with `ROUND8` rounding (must equal SQLite) and with no spare room (must equal s4ql), over five limits, seven instants, every specifier, every distance from 45 below the limit to one above, four shapes of format, and 50,000 random formats. A full run tallied NULL 16,672, both fail 33,125, room 1,822, text 157,271, and the window 1,438.
- `/internal/expr/differential_test.go`, `/internal/expr/generator_test.go`: the oracle opens through `clockvfs`; each case has a time; every sixth case is `strftime` from a second random stream, so the other cases stay as they were; the reference computes `strftime` from SQLite's text of each specifier alone through the same buffer model; `FuzzExpr` takes the time as a fuzzed `int64`, and its corpus files got `int64(0)`. Ten kinds of strftime were added to `TestDifferential.kinds` at a third of the day's totals.
- `/internal/engine/moment.go`: the time of a statement moved from fields of the telemetry `report` to a `moment` that the report carries. `Options.OnStatement` (test-only, a `*func()` so that `Options` stays comparable for `hegel_test.go`) is called as each moment is made.
- `/internal/engine/differential_test.go`: the test `clock` can move within statements (`moveWithin`): the first read of a statement gives the standing time, each later read a millisecond more. `FuzzSQL` and `FuzzSQL_core` use it; their set-up has a new table `ts (k, s text)`, and nine seeds with two calls of `strftime` run through Query and Exec. `/internal/engine/expression_test.go` has a subtest that counts one read for each statement in every place of the brief, and one that a format argument with NUL is refused before the clock.
- `/internal/sqlite/clockvfs/clockvfs_test.go`: the test reads a format from a column over three steps and sees three times. The package doc, `Set`, and the comment of the NULL library methods now say what SQLite does.
- Comments: `s4ql.ErrEvaluation`, `stmt.isNow`, the const block of `strftime.go`, `engine.startSpan`; `stmt_test.go`'s `var clock` was inlined into `openUnmanaged` with a VFS for each database, closed in a cleanup.

### Why

The review showed that s4ql's `%J` and its limit gave answers SQLite does not, and that no test could have found them, because every comparison either dropped `strftime` or ran on a clock that stands. The fixes come with tests that see each fault.

### What worked

Planted faults, each caught and taken out:

- `%J` through `strconv.FormatFloat(x, 'g', 16, 64)` (round half to even): the tie subtest ("Expected 2461378.000976563, but got …562"), and `TestDifferential` of `internal/expr` (`strftime(? || s)` with `%J%` at 403888266646875).
- No reserve at `%J`: the limit subtest at limit 30, `xxxxx%J`; `FuzzExpr` from its seeds of the generator (`STRFTIME(S)` at limit 404) and `TestDifferential`.
- A reserve of 19 at `%f` from 10 seconds: the limit subtest at limit 30, `xxxxxxxxxx%f` at 01:02:13.004.
- The five second reads of the review, each by reading `host.Wall` directly at the site: the do update of an upsert (`TestEngine_strftime` "the DO UPDATE of an upsert", 2 reads; `FuzzSQL` and `FuzzSQL_core` seeds 471/472); set and where of a do update apart (`TestEngine_strftime`, the upsert's row missing; same seeds); the where of `exists` (`TestEngine_strftime` "the WHERE of EXISTS"; seed 465); the set of an update against its where (`TestEngine_strftime`; seeds 467/468); the side of a comparison with a column (`TestEngine_strftime`, `strftime(s) = strftime('%f')` lost its row; seed 461).

### What didn't work

- The limit subtest first took 24 s, because it asked SQLite for the 256 specifier texts at each random instant. A pool of 200 instants brought it to 2.8 s.
- `undefined: dayMillis` in `strftime_test.go`, an unexported constant in an external test package; replaced by `86_400_000`.
- The first `TestDifferential` run with strftime failed on `string or blob too big` from SQLite for times after 9999, where SQLite computes `strftime(format)` from a date of no time at all; the check of the quirk now takes an error there.
- The fifth planted read passed my first seeds: `strftime('%f') || '' <= s` puts strftime on the side without a column, which is not the bound `test`. It needs `strftime(s)` on the side with the column. And half the seeds were added through Exec, which compares no rows of a select, so the seeds now run through both.
- The hand-written moving-clock test met several refusals of s4ql before it ran: `value compared with a value` for two sides without a column, `subquery` in a select list, and `result column other than a column or *` in `returning`.
- A `python3` heredoc and a `for` loop with `git checkout` were refused by the worktree's sandbox as too complex to verify; the plants were restored from copies on `/Volumes/990/s4ql/strftime-fixes/` instead.

### What I learned

- SQLite's `StrAccum` on `sqlite3_str_new(db)` has `db = 0`, so it allocates with `sqlite3Realloc` to `ROUND8(szNew)` in this build (no `SQLITE_MALLOCSIZE`), which makes the window deterministic on every platform: s4ql fails where the buffer must hold a byte more than the limit with no spare room, and SQLite gives the text where the eight-byte rounding happens to hold it.
- `sqlite3FpDecode` is exact for every Julian day of the range, because it multiplies by powers of ten from 10^10 to 10^24, which its table holds exactly.
- SQLite clears `iCurrentTime` at the start of `sqlite3VdbeExec`, so it reads the clock once per step; a constant `strftime('%f')` is computed once by SQLite's constant factoring, which is why the old `clockvfs` test passed.

### What was tricky

- Keeping the old cases of the evaluator's generator unchanged: the strftime cases draw from a stream of their own, swapped in while one is written.
- A planted second read only shows on a clock that moves within the statement, and only where two reads meet in one value or one row; a count of reads in the hand-written test sees it regardless.

### What warrants review

- `julianDay` in `/internal/expr/strftime.go`: the loop that finds 17 digits, and the shift for every jd of the range.
- The model in `/internal/expr/strftime_test.go` (`sqliteBuffer`, `modelStrftime`) is the oracle of the window; it must equal SQLite exactly, which the subtest asserts.
- `clock.read` in `/internal/engine/differential_test.go`: in the moving mode it never moves `at`, so the oracle and the first read agree.

### Future work

- Item 6 (the driver check) went to a sub-agent in a worktree of its own; see the next step.

## Step 2: The driver check, the self-review, and the long runs

**Author:** builder

### Prompt Context

**Verbatim prompt:** "6. Tighten drivercheck `pair.withoutClock`. This item is delegated to the sub-agent: formats with no time specifier are compared in full; preferably give both sides one instant through an internal seam and a clock VFS for mattn; otherwise compare refused writes and the non-strftime columns, and list the remainder; plant three review faults. This item may end with a recorded remainder." And: "Self-review: use the fabrik:code-review skill over `git diff origin/strftime-now...HEAD`; one reviewer, on Opus, if spawned."
**Interpretation:** merge the sub-agent's branch, record its outcome, review the whole round once, and run the final checks.
**Inferred intent:** land #311 with nothing about `strftime` left uncompared.

### What I did

- Merged the sub-agent's branch `worktree-agent-a56c870c4bec55882` (seven commits). It took the preferred route: `internal/hostopen`, which the root package sets in an `init` and only tests import (a depguard rule), opens s4ql on a host whose wall clock the test sets; `internal/sqlite/crosscheck/mattnclock` registers a `clockvfs` (through the new `clockvfs.NewIn`) in mattn's own copy of SQLite. `pair.withoutClock` is gone, and every statement with `strftime` is compared in full. Its planted faults: the select list 1 ms later and `set` 1 ms later than `where` caught by `TestSequences`, `TestPair`, and `FuzzSequence` seeds; `' now '` taken as `'now'` caught by `TestSequences` once a `where` with it was added; `%u` 0 on a Sunday caught by `TestPair` only.
- Wrote its text into `/docs/todo/date-functions.md` and `/docs/roadmap.md`, and the section on the review.
- Ran one reviewer on Opus over the round. It ran `julianDay` against SQLite 3.54.1 for 18,008,642 instants and against an exact big-integer reference for about 11 million, with no difference.
- Acted on the review: reverted the inlining of `stmt_test.go`'s `clock` (below); corrected the docs of `ErrTooLong` and `Bound.strftime`, `oracle.setClock`, `Options.started`/`OnStatement` (they fire for a text of several and a refused statement too), and the range of powers of ten in `julianDay`'s comment; dropped the branch of `julianDay` for a shift of 64 or more, which never runs (the shift is 19 to 56); made `TestPair`'s strftime subtest stand its clock from the start, so that no set time can move s4ql's wall clock forward past its lease.

### Why

The brief asked for item 6 to be as tight as possible; the seam is internal and production never calls it.

### What worked

The long runs: `go test -count=1 ./internal/sql/... ./internal/expr/...` passed (stmt 494.8 s); the engine's `TestDifferential -sequences 400` passed in 896.9 s; `FuzzSQL` 90 s (218,759 execs), `FuzzExpr` 90 s (4,933,310 execs), and `FuzzSequence` 90 s (7,157 execs) found nothing; the root, `hostopen`, `clockvfs`, and the crosscheck module passed under `-short`; `make lint`, the crosscheck lint, and `make check-browser` passed.

### What didn't work

Inlining the single-use `var clock` of `/internal/sql/stmt/stmt_test.go`, as the brief asked, gave each database a VFS of its own. The reviewer measured `TestGenerate` going from about 18 s to 142 s and the package from 54 s to 510 s, near `go test`'s 10-minute default and a risk for CI's `sql` job: `sqlite3_vfs_register` walks the list of all VFS, and the meaning check keeps thousands registered at once. I reverted it; the variable holds the one VFS of the test binary, which is a reason for it to exist.

### What I learned

The sub-agent found that mattn's `sqlite3_vfs_register` resolves to mattn's copy of SQLite because the binding's copy is static, and that cmd/go then links the package externally. A clock that goes back from 2001 keeps s4ql's lease alive by the wall clock, while context deadlines stay on the real clock.

### What was tricky

The reviewer's finding on `TestPair` held only on paper today (its set-up ends at 2001-02-03), but a set-up text that ticked the clock below 1996 would have moved it forward and expired the lease, with a confusing failure.

### What warrants review

- `/s4ql.go`'s `init` and `connectorOn`: production behaviour must be unchanged (`connector` passes `host.New()`).
- `/.golangci.yml`: the `hostopen` rule exempts any file named `s4ql.go`, not only the root one; there is no fixed root name to anchor it to.
- CI's crosscheck job has a 10-minute limit; the driver check now compares more and took 503 s under `-race` on a loaded machine (main's job took 5 min 10 s).

### Future work

- `core.leftLocked` saturates for wall times centuries apart; it does nothing today (recorded in the todo).
- If a driver-check test fails with mattn rows or a transaction open, the connection outlives the VFS; only on a failure path.
- `stmttest` writes no `strftime`; `TestGenerated` could take it now.
