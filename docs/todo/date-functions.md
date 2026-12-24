# Date functions

The decisions and notes of the builders of the piece of work "date functions". Markus agreed on 2026-12-02 that date functions come after [the select list](select-list.md) and before a `default` of an expression. Its first step is `strftime` of the current time, so that goqite's `strftime('%Y-%m-%dT%H:%M:%fZ')` works. The second, of 2026-12-23, is [the current time](expressions.md#the-current-time) by its other names, `current_timestamp` and `date()` among them. goqite is the milestone, not the specification. Markus agreed on 2026-11-24 that time comes from the host's clock, read once for each statement ([expressions.md](expressions.md)).

## strftime of the current time

Built on 2026-12-03 on branch `strftime-now`, in the statement pass, the evaluator, the engine, and the driver.

```sql
update t set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where k = ?;
select strftime('%s', 'now') as now;
```

### What is supported

- **The forms.** `strftime(format)` and `strftime(format, 'now')` are the same call. The typed form of the pass is one `ExprCall` of `stmt.FuncStrftime` with the format as its operand, and drops the `'now'`.
- **`'now'`** is a string literal in any case of its ASCII letters, as SQLite's `sqlite3StrICmp` reads it, with no space before or after it. `'NOW'` and `'nOw'` are taken. `' now'` and `'now '` are refused, where SQLite gives NULL.
- **The format** is any text expression that the argument of `lower` takes: a text literal, a parameter bound to text, a TEXT column, `||`, `lower`, `hex`, or `strftime`.
- **The places** are those of `lower` and `hex`: the `set` of an update, a `where` and its comparisons, the select list, also of a select without `from`, `do update set` and its `where`, and the `where` of a scalar subquery and of an `exists`. Since 2026-12-04 also the `default` of a column, where it sees the instant of the insert that computes it; see [default-expressions.md](default-expressions.md#strftime-and-randomblob-in-a-default).
- **The specifiers** are all of SQLite 3.54.1, each with SQLite's exact text: `%d %e %f %F %G %g %H %k %I %l %j %J %m %M %p %P %R %s %S %T %u %w %U %V %W %Y %%`. `%J` takes the first 17 digits of the double, cut off, and rounds them to 16 by the 17th alone, up from 5, as `sqlite3FpDecode` does.
- **NULL.** An unknown specifier, or a `%` at the end of the format, gives NULL, also after a part that is too long. A NULL format gives NULL.
- **The length limit.** `strftime` fails with SQLite's `string or blob too big` where SQLite's buffer of the text must hold a byte more than the limit, if its allocator gives no more room than SQLite asks for: for a result as long as the limit or longer, as `lower` does, and at a `%f` or a `%J`, before which SQLite's `printf` asks for room for the longest number that it may write, also where the number would fit (19 bytes for `%f` below 10 seconds, 20 from 10, and 25 for `%J`, or more below day 1). SQLite's allocator rounds each size up to 8 bytes, and where that extra room holds the text, SQLite gives it and s4ql fails. Everywhere else the two agree: the window is pinned in `TestBound_Eval_strftime` by a model of SQLite's buffer.
- **Storage.** A write stores the text. No storage format changed. The annotation of a statement is its SQL text and not the time, as agreed on 2026-11-26.
- **Telemetry.** Nothing is new. The time is on neither the span nor the event.

### The clock

- **One read for each run of a statement.** The engine reads the host's wall clock, `host.Host.Wall`, at the first call of `strftime` that the statement binds, after the refusals of its expression and before any value is computed. Every `strftime` of the statement sees that one time, also in its subqueries and over all its rows. The time is held by the statement's `moment` (`internal/engine/moment.go`), which the telemetry report carries.
- **SQLite reads its clock at each step,** not once in a run: `sqlite3VdbeExec` clears `iCurrentTime` as it starts, so a select whose rows are fetched while time passes, with a format from a column, gets a time for each row from SQLite, and one time from s4ql. s4ql keeps one time for the statement, its rule. The oracles of the tests stand still for the whole of a statement, so the difference never shows in a comparison.
- **Each statement reads it again,** also inside a transaction, and so does each run of a prepared statement. A statement without `strftime` does not read the clock for its time. With a tracer, the start of each span reads the wall clock, which no value sees.
- **A refused write in a read-only transaction reads the clock** before SQLite's `attempt to write a readonly database`, once. It is harmless and stays.
- **The time is taken to the millisecond, rounded down, in UTC,** as SQLite's Unix VFS reads it: the Julian day number times 86,400,000 is `24405875*8640000` plus the Unix milliseconds.
- **A time out of range is an error.** SQLite's date functions take a Julian day number times 86,400,000 from 1 to 464269060799999, which is after -4713-11-24 12:00:00.000 UTC and up to 9999-12-31 23:59:59.999 UTC. Outside it, `strftime` fails with the evaluation error `expr.ErrTimeRange`, "time outside the range of the date and time functions". The driver gives it as `s4ql.ErrEvaluation`, with no kind of its own. SQLite gives NULL there, but for `strftime(format)` after 9999, which it computes from a date of no time at all. s4ql gives the error for both forms, because NULL would hide a clock that is wrong. A NULL format still gives NULL.

### What is refused

Each refusal below has a message of its own and comes before any value is computed. Since 2026-12-23 the messages for a time value, a modifier, `timediff`, and a place also say what to write instead. The refusals of the pass come before the clock is read; a refusal of an argument comes before its own expression reads the clock, but may come after an earlier expression of the statement, such as the first assignment of a `set`, has read it.

- `strftime without a format` for `strftime()`, at the closing parenthesis. SQLite gives NULL.
- `time value other than 'now'` for any other second argument, at the argument: a date text, a number, a parameter, a column, `' now'`, and `('now')`.
- `modifier of a date and time function` for a third argument or more, at the first of them: `'utc'`, `'localtime'`, `'+1 day'`, and `'subsec'`.
- `timediff`, at the name.
- `function that s4ql does not have; ...` for every other function, with what to do instead ([text-functions.md](text-functions.md#the-refusals-and-what-they-say-to-write)). It was `function other than lower or hex` before this step, and `randomblob` joined the name with [randomness](randomness.md).
- **Inside a call,** the format is refused first, then the time value, then the first modifier: `strftime(1, 'x')` is `number as an argument`, and `strftime('%Y', 'now()', 'utc')` is `time value other than 'now'`.
- **A format of another type** is refused as for `lower`. The pass gives `number as an argument`, `NULL as an argument`, and `blob as an argument` for a literal. The evaluator gives `argument 1 in a call of strftime, which is an integer`, and the same for a real and a blob, and `column of type INT in a call of strftime`, and the same for INTEGER, REAL, and BLOB. SQLite writes such a format as text.
- **The other places:** `date or time in VALUES`, `date or time in the select list of a subquery`, and `index on an expression`. A `default` refused it as `function that a DEFAULT does not take` until 2026-12-04, and `returning` as `date or time in RETURNING` until [2026-12-23](writing.md#expressions-in-returning-2026-12-23).
- **SQLite's errors.** A syntax error is SQLite's, such as `incomplete input` for `select strftime('%Y', 'now'`. SQLite has no error for the number of arguments of `strftime` below 1,001. With 1,001 it gives `too many arguments on function strftime`, but the pass has refused the third argument first.

### How it is checked

`'now'` is judged exactly, never by timing: each test gives s4ql and SQLite the same time.

- **`internal/sqlite/clockvfs`** is a new package for tests: a VFS that wraps SQLite's default VFS and answers `xCurrentTimeInt64` and `xCurrentTime` from a time that a test sets. An oracle opened through it sees `'now'` as s4ql's time. The binding `internal/sqlite` is unchanged.
- **The pass.** `TestCheck` pins each form and each refusal with its offset. The tests of the pass open SQLite through a `clockvfs` whose clock stands still, since `checkMeaning` runs a supported text twice and compares the answers.
- **The evaluator.** `TestBound_Eval_strftime` in `internal/expr/strftime_test.go` compares every specifier with SQLite at chosen instants: the epoch, a time before 1970, leap days, the last millisecond of a year, the edges of ISO weeks, the years 0001 and 9999, and milliseconds with no exact double. It also compares every millisecond of a minute, eight days around January 1 of every year from -4712 to 9999, and 100,000 random instants. It checks `%J` at more than 10,000 ties, and the length limit by two models of SQLite's buffer: one whose allocator rounds to 8 bytes, which must give SQLite's answer, and one with no spare room, which must give s4ql's, at five limits, every specifier, every distance from the limit from 45 bytes below it to one above, and 50,000 random formats.
- **The evaluator's differential test.** Every sixth case of `TestDifferential` in `internal/expr` is a call of `strftime`, at a time that the case draws, often a tie of `%J`, a second below 10, or a time outside the range, with a format that puts the room of `%f` or `%J` next to the limit. Its oracle opens SQLite through `clockvfs` at the case's time, and the reference computes `strftime` from SQLite's text of each specifier alone. `FuzzExpr` fuzzes the time as an `int64`.
- **The engine.** `TestEngine_strftime` and the fuzz targets `FuzzSQL` and `FuzzSQL_core` give the engine and SQLite clocks that stand at the same time, so every pair compares exactly, with no excuse. In `FuzzSQL` and `FuzzSQL_core` the engine's clock moves within a statement: its first read gives the time at which SQLite's stands, and each later read a millisecond more, so a second read of a statement differs from SQLite. A subtest of `TestEngine_strftime` counts one read for each statement on that clock, in each place of `strftime`.
- **The driver.** `TestStrftime` in `conn_test.go` runs `strftime` through `database/sql` on a host whose clock the test sets: directly, prepared, in a transaction, and after a replay into an empty cache.
- **The driver check.** `TestSequences`, `TestGenerated`, and `FuzzSequence` of `internal/sqlite/crosscheck/drivercheck` give s4ql and SQLite one clock. s4ql runs on the production host with a wall clock that the test sets, through `internal/hostopen`, which the root package sets up when it is initialized and which only tests import (a rule of depguard). mattn's SQLite opens its databases through a `clockvfs` in its own copy of SQLite, `internal/sqlite/crosscheck/mattnclock`, so SQLite's own `strftime` computes the answer. The clock stands during each call, and while rows of a transaction are open, since SQLite reads it again at each step of a statement whose format is not a constant. Between calls it goes back by a span that the text and the number of calls choose, so that a sequence replays with the same times. Every statement with `strftime` is compared as any other: selects with their rows, writes and the tables after them, several statements in one text, and refusals and evaluation errors. `TestPair` also runs `strftime` in every place of a statement, with every specifier, at eight chosen times. A fault of the pass in a term of a select list is seen only by the hand-written outcomes and by the same term in a `where`, since the judge of select lists runs the typed statement.

### Open

[The current time](expressions.md#the-current-time) lists the forms and the places that are still refused, for `strftime` too.

- The generated workload of `stmttest` writes `strftime` in a WHERE and a SET with four plain formats alone, in the profile `time`. Only a default gets every kind of format.
- `core.leftLocked` (`internal/core/core.go`) subtracts two wall times with `time.Time.Sub`, which saturates at about -292 years, and then subtracts from the lease, which overflows. The driver check's clock reaches it, going back from 2001 to the year 1; the result falls to `retrySoon`, so it does nothing today.

## The review of strftime of the current time

On 2026-12-03 an independent review of the first step found two wrong answers and tests that could not see a fault. All were fixed on branch `strftime-fixes` before the pull request landed, each with a planted fault that the new test catches.

- **`%J` rounded a tie to even**, where SQLite rounds up: `strftime` now takes 17 digits exactly and rounds by the 17th. A subtest checks over 10,000 ties.
- **SQLite fails for the room that `printf` asks for at `%f` and `%J`**: s4ql now fails there too, and the docs no longer call the limit exact at the text. The one difference left is the window where SQLite's allocator rounds up to 8 bytes and gives the text, pinned by a model of SQLite's buffer.
- **`FuzzExpr` and the evaluator's `TestDifferential` dropped `strftime`**: both compare it exactly now, at a time of each case, through `clockvfs`. `FuzzExpr` found the missing room of `%J` from its seeds when it was planted.
- **One read for a statement was guarded for a few shapes**: the clock of `FuzzSQL` and `FuzzSQL_core` moves within a statement, and a subtest of `TestEngine_strftime` counts one read in every place. The five second reads of the review are each caught by both.
- **The test of `clockvfs` passed for SQLite computing a constant once**: it now reads a format from a column over three steps, and the docs say that SQLite reads its clock at each step.
- **The driver check compared `strftime` without rows**: it now gives both sides one clock and compares every statement in full (see "How it is checked").
- **The comment of `s4ql.ErrEvaluation`** now says that a time outside the range matches it and no kind.
- **"A statement without `strftime` does not read the clock"** now says that the start of a span reads it with a tracer.
- **The statement's instant** moved from the telemetry report to a `moment` of its own, which the report carries.
- **Comments** of the constants of `strftime.go`, of `stmt.isNow`, and of the library methods of `clockvfs` were corrected. The single-use `clock` of `stmt_test.go` stays: a VFS for each database made the tests of `stmt` about nine times slower, since SQLite walks its list of VFS at each registration.
- **NUL in a format**: the evaluator copies it, where SQLite's format ends. The engine refuses a text argument with NUL before it reads the clock, which an engine test pins, and no function makes one; `strftime`'s comment says so.
- **A refused write in a read-only transaction reads the clock**, once, before SQLite's error. It is harmless and stays.
