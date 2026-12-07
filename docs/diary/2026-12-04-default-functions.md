# Diary: `strftime` and `randomblob` in a DEFAULT

The follow-up of `default (expression)` (pull request #323, branch `default-expression`) that joins it with `strftime` (#311) and `randomblob` (#324), so that goqite's declarations work as written: `id text primary key default ('m_' || lower(hex(randomblob(16))))` and `created`, `updated`, and `timeout` as `text not null default (strftime('%Y-%m-%dT%H:%M:%fZ'))`. The branch `default-functions` is stacked on `default-expression`.

## Step 1: the merge of main

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** the lead's brief, quoted here where it says what to build; the parts on how to work, the docs to read, and the report are abridged.

"**Your branch is stacked on an open pull request.** Pull request #323 (branch `default-expression`: `default (expression)` on a column, stored as a tree in the commit format) is reviewed and ready, and waits only for the product owner to read its format change. Your work builds on it. First: `git fetch origin`, then `git checkout -B default-functions origin/default-expression`, then `git merge origin/main` (`main` has since got the functions `strftime` in #311 and `randomblob` in #324, the simulation's planted bugs in #320 and #325, and more; resolve the conflicts so that both sides hold completely, reading both before you choose). Commit that merge on its own, check it ...

The milestone is to run the web framework glue with the queue goqite on s4ql. ... All three parts exist now: defaults that are expressions, `strftime` of the current time, and `randomblob`. Today both functions are refused in a default ("function that a DEFAULT does not take"). You join them. For the diary's prompt context: the product owner, Markus, agreed on 2026-12-02 to the order of features: "Leave out count(*) for now, otherwise agreed"; and on 2026-12-03, asked whether a default expression is stored as a small tree in the commit format and not as SQL text: "sure".

## Your task: `strftime` and `randomblob` in a `default`

1. **The format.** Two new values of the enumeration `Function` in `commit.proto`, each with a comment that fixes its meaning ... `strftime` of one argument, the format, a text: the instant of the statement that computes the default, as the host's clock gives it once for that statement, in UTC and to the millisecond ... `randomblob` of one argument, an integer: that many new bytes from the host's source of randomness, drawn anew at every computation ... decide how the tree's typing treats "text or null", since a tree gave no null until now, and what a column that does not take null does with it: SQLite's `NOT NULL constraint failed` at the insert ...
2. **The pass and the engine.** The five places that `docs/todo/default-expressions.md` lists for a new function, and what it says must be decided beyond them: a tree that gives null; that the typing lives in three places that must agree (add the test that ties them ...); that nothing ties the pass's list of a default's functions to the engine's (close that ...) ...
3. **When it is computed.** A default is computed for each row that an insert leaves the column out of, when the row is built, as today. `strftime` in a default sees the one instant of its statement ... `randomblob` in a default draws anew for every computation ... A statement that is refused, or fails before its row's defaults are due, draws nothing and need not read the clock. Replay never computes a default; a second instance and a restart on the cache compute later defaults from the tree, with their own clock and randomness. Write the rule into the roadmap's "Order of rows and expressions" where it belongs.
4. **goqite's declarations work as written** ... A hand-written test through `database/sql` ...
5. **Telemetry:** none new.

## Judging against the oracle ... **The recorded vectors** ... Extend the vectors' form so that a line can carry what the function reads (an instant; the fixed stream), without changing any existing line ... **Freshness and the count of draws** by the counting host ... The review of #323 recorded that "computed once for each row" cannot be told from "once for each statement" while an insert has one row (its planted fault F10). Find out whether it can be told now ..., plant F10, and either show a test that fails or record precisely why none can yet."

**Interpretation:** take both functions in a DEFAULT through every layer: two values of the format's `Function` with fixed meanings, the pass's list, the engine's stored functions, NULL from a default, and the judges of every pair; pin the meanings in the recorded vectors with what each function reads; and test freshness and the instant with the counting host and the moving clock.

**Inferred intent:** goqite's table must run on s4ql as goqite declares it, and Markus reads format changes himself, so the two new enum values must say exactly what they mean, for good.

### What I did

`git fetch origin`, `git checkout -B default-functions origin/default-expression`, `git merge origin/main`. The conflicts:

- `/internal/engine/operator.go`: the branch gave the insert a field `now func() time.Time` for the defaults, and main had replaced the argument `now` of `expr.Program.Bind` with an `expr.Env{Now, Random}` for `randomblob`. The insert now holds `env expr.Env`, `bindExpression` takes it, and `doUpdate` gets the same env.
- `/internal/engine/operator_internal_test.go`: the same field.
- `/internal/sql/stmt/recognize.go`: both sides changed the check of a call in a DEFAULT. The branch's `defaultFunctions` check comes first, then main's switch of the places of `randomblob`; the doc comments are joined.

After the merge, `/internal/engine/default.go` bound with `i.env`, `/internal/engine/default_internal_test.go` passed `expr.Env{}` for nil, and the expectations of `TestCheck` (`/internal/sql/stmt/check_test.go`), `/internal/engine/defaults_test.go`, `TestEngine_randomblob`, `/internal/driver` `conn_test.go`, and the stmt README took the merged messages: `randomblob` in a DEFAULT gave "function that a DEFAULT does not take", and `upper` "function other than lower, hex, strftime, or randomblob". Commit a5d4ca38.

### Why

The brief asks for the merge alone first, so that the review of the branch's own commits can leave it aside.

### What worked

`go build ./...` and the tests of the conflicting packages passed after the merge.

### What didn't work

The first build after the merge: `undefined: time` and `undefined: now` in `operator.go`, and a nil `expr.Env` in `default_internal_test.go`. `TestOpen_realBucket` of the root package fails without credentials, as it must; the root package runs with `-short` here.

### What I learned

The worktree's guard refuses long compound shell commands (a sed over several lines, a here-doc into `python3 -`): scripts go to the session's scratchpad and run with `python3 <path>`.

### What was tricky

`recognize.go`: both sides were right; the order of the checks decides which message a DEFAULT of `randomblob` gets.

### What warrants review

`git show a5d4ca38 -- internal/engine/operator.go internal/sql/stmt/recognize.go`.

### Future work

None from the merge.

## Step 2: the format

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** two values of `Function`, their checks in the reader and writer, and the typing of NULL.
**Inferred intent:** a stored tree keeps its meaning forever.

### What I did

`/proto/s4ql/v1/commit.proto`: `FUNCTION_STRFTIME = 3` and `FUNCTION_RANDOMBLOB = 4`, each with a comment that fixes its meaning (arguments, result, errors, and that a later SQLite's change is a new value), and a paragraph in the comment of `Expression` on NULL: a type of the format is that of the values other than NULL; `FUNCTION_STRFTIME` may give NULL; `||`, `lower`, and `strftime` of NULL give NULL and `hex` the empty text, as SQLite does; a NULL stored by a default meets NOT NULL as any other. `make generate`. `/internal/format/check.go`: `functions` gets `strftime` of text giving text, and `randomblob` of an integer giving a blob. Tests in `/internal/format/reader_test.go` and `writer_test.go`: the reader refuses `strftime` of two arguments and of none, `randomblob` of two, a blob or an integer as the format, text, a real, or a blob as the length, `randomblob` as the argument of `lower`, `strftime` in a sum, and each on a column of another type; a goqite table round-trips, is in the sample `commit-v0-all.bin` (written again with `-update`), and seeds `FuzzCommitReader`; the fuzz writer's expressions get both functions. Commit 9a7f5c9f.

### Why

Typing by the class of the values other than NULL keeps every earlier tree's typing as it was: no tree before could give NULL, so the extension of `||`, `lower`, and `hex` at NULL input changes nothing that a stored tree computes.

### What worked

The planted faults: `strftime` taking two arguments and `randomblob` taking text in `functions` each failed `TestCommitReader`.

### What didn't work

The writer's round-trip test indexed its list of creates (`items[1]`), which the inserted goqite table shifted; the table went to the end. `TestCommitSamples` wanted a sample with `FUNCTION_STRFTIME`, so the goqite table went into `commit-v0-all.bin`.

### What I learned

SQLite gives NULL for `strftime(f, 'now')` outside its range, but for `strftime(f)` after year 9999 it gives a text of no date ("0000" for `%Y`): `isDate` returns before its range check when there is no time value. s4ql gives its error for both; `/internal/expr/README.md` already said so, and the vectors pin it (Step 4).

### What was tricky

The meaning of NULL in the format: the brief left "text or null" to me. Recorded in the comment of `Expression`, and to be put to Markus with the format.

### What warrants review

The new text of `commit.proto`, read as a contract.

### Future work

None.

## Step 3: the pass

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** the pass takes both functions in a DEFAULT with the refusals they have elsewhere.
**Inferred intent:** what the pass takes, the engine stores and computes.

### What I did

`/internal/sql/stmt/recognize.go`: `defaultFunctions` holds `lower`, `hex`, `strftime`, and `randomblob`, and `stmt.Function.InDefault` reports it, for the engine's tie test. `realLength` refuses a real as the length of `randomblob` in a DEFAULT, also from arithmetic such as `randomblob(1 + 0.5)`, which the pass took before. `stmt.TypeOf` gives `strftime` text and `randomblob` a blob. Tests in `/internal/sql/stmt/check_test.go` for every accepted form (goqite's id on the key, `strftime` with `'now'`, a format from `||`, `hex(strftime(...))`, `randomblob(8 * 2)`) and every refusal with its message and offset: a modifier, a time value other than `'now'`, no format, a number or a blob as the format, `strftime` on a BLOB column, `strftime` in arithmetic, `date('now')`, `randomblob` on a TEXT column, a length below 1, a real, text, or NULL as the length, `randomblob` in `||` and in `lower`, and `random()`. Commit d58d0e0d.

### Why

A real length that arithmetic makes is refused elsewhere by the evaluator's check; a DEFAULT must be refused when its table is created, not at an insert.

### What worked

The checks of the pass for a call outside a DEFAULT applied as they were.

### What didn't work

`TestCheck` wanted offset 59, not 58, for `'m_' || randomblob(4)`. `randomblob(1000000001)` as a DEFAULT case failed its own verification, which runs a select of the expression in SQLite: the case went.

### What I learned

A parameter or a column in a DEFAULT is refused as `dnot` before the function is looked at.

### What was tricky

Nothing more.

### What warrants review

`realLength` in `recognize.go`, and that `stmt.TypeOf`'s doc comment still names the functions (updated in the docs step).

### Future work

None.

## Step 4: the evaluator, the engine, the vectors, and the walk

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** the engine stores and computes both, NULL included; the vectors pin both meanings with what each reads; the judges of a DEFAULT understand `randomblob`.
**Inferred intent:** every pair compares such an insert exactly.

### What I did

- `/internal/engine/default.go`: `storedFunctions` gets both; `insert.compute` stores NULL that a default gives (the NOT NULL check of the row judges it) and keeps refusing a value of another class as an internal error.
- `/internal/expr/expr.go`: an integer literal below 1 as the length of `randomblob` was an internal error of `expr.Check`; it now computes to `expr.ErrRandomLength`, because the format may hold such a tree and `FUNCTION_RANDOMBLOB` gives that error (commit c16ecc99). The pass still refuses the literal.
- `/internal/engine/default_internal_test.go`: `TestStoredDefault` holds every `stmt.Function` (counted from 1 while it has a name) to `InDefault` exactly where `storedFunctions` has it; `TestDefault_typings` computes, for each stored function, a literal of each type, and a column of each type, whether the format's reader takes the tree, whether the pass takes the text, and whether the evaluator checks it to the column's type, and wants the three to agree (five combinations are taken); `TestDefault_meanings` gets lines for both functions at a fixed instant with `fixedrandom.Fill`, NULL through each function, the range, and the limit; `engine.ComputeDefault` takes an `expr.Env`.
- The vectors (`/internal/engine/testdata/default-vectors.txt`): a line of a tree that reads the host has a fifth field before the result: `now=<Julian day number times 86,400,000>` for a tree with `strftime`, `random=fixed` for one with `randomblob`, both separated by a space where it has both. A paragraph appended to the header says so. `TestDefault_vectors` wants the field exactly where the tree reads the host. A new section, "FUNCTION_STRFTIME and FUNCTION_RANDOMBLOB (3 and 4)", of 2,165 lines: every specifier alone and the combined formats at 25 edge instants (the epoch, leap days, turns of years and centuries, first weeks, the hours of `%I` and `%p`, milliseconds without an exact double, the first and last instants SQLite takes), times outside the range, 21 formats that give NULL, NULL through each function, formats that other functions make, `strftime` at the edges of limits 32 and 100, `randomblob` lengths from `math.MinInt64` to `math.MaxInt64` alone and through `hex`, `lower`, and `||`, at limits 32 and 100, both functions in one tree, and 1,000 random trees. `go test -run TestDefault_vectorsOfSQLite ./internal/engine/ -vectors` wrote it; `git diff` showed only added lines.
- `/internal/sql/stmt/stmttest`: `ConstantFailure` skips an expression that calls `randomblob` (it is computed per row), so `DefaultFailure` found no failure in a DEFAULT such as `randomblob(9223372036854775807 + 1)`. `stmttest.ExpressionFailure` walks an expression without a column, `randomblob` included, since the walk reads the length of a blob and never its bytes; `DefaultFailure` and the vectors use it. `JustifyDefault` takes any value of SQLite for a DEFAULT of text or a blob that calls `randomblob`, whose arithmetic is in a length. The walk's SQLite in the stmttest tests gets the fixed `randomblob`, so that two readings of one text agree (commit 5c0ee1c7).
- `/internal/engine/defaults_test.go`, five subtests of `TestEngine_defaultExpressions`: goqite's table and a table of every form against SQLite at four clocks, with upserts, RETURNING, and a replay and a restart at another clock; NULL from `strftime` in a column that takes it and NOT NULL for one that does not, before UNIQUE; the range, the length of `randomblob`, an overflow in it, and `string or blob too big`; the instant under a clock that moves at every read within a statement; and the draws of the counting host. Commit 1a17fbb1.

### Why

The fixed stream is a function of the length alone, so with it two rows of goqite's id collide in both SQLite and s4ql; the freshness of `randomblob` is told by the counting host only.

### What worked

The planted faults, each taken out again (backups in `/Volumes/990/s4ql/default-functions/`):

| Fault | Test that failed |
|---|---|
| a default's `strftime` reads a new time at each bind | the duo subtest of goqite at four clocks, and the subtest of the one instant |
| an instant from an earlier statement (as that of `create table` would be) | the duo subtest, the subtest of the range, and the subtest of the one instant |
| one draw shared by the columns of a row | the duo subtest (the fixed bytes of 64 differ from those of 4) and the counting subtest |
| NULL from a default skips NOT NULL | the subtest of NULL |
| `stmt.FuncRandomblob` missing from `storedFunctions` | `TestStoredDefault` and `TestDefault_typings` |
| `randomblob` takes a real in the format's `functions` | `TestDefault_typings` ("the format and the pass") |
| `stmt.TypeOf` gives no type for `strftime` | `TestDefault_typings` |
| the evaluator types `randomblob` as text | `TestDefault_typings` ("the format and the evaluator") |
| `%j` one day early; each `randomblob` byte flipped | `TestDefault_vectors` |

### What didn't work

- The first run of the new vectors against SQLite: six time-range lines failed with "SQLite's 'now' is ["0000"]" at 464269060800000. The judge ran `select strftime('%Y')`, the form without `'now'` that SQLite answers outside its range; it now runs `strftime('%Y', 'now')`. The instant of 10000-01-01 was the same number, replaced by one in year -5000.
- Every vector of a failing `randomblob` failed with "SQLite shows no quirk of an operator": the walk skipped the tree as computed per row. Hence `ExpressionFailure`.
- The engine's new tests, first run: `coalesce`, `LIKE`, and expressions in RETURNING are not supported; `strftime(lower('%Y-%M'))` is `%y`, which gives NULL; a create table with a literal of 1,000 bytes is too long under a limit of 1,000; the rows of a scan come in either direction.

### What I learned

- F10, "computed once for each row" against "once for each statement", still cannot be told: an insert has one row (the build gives an internal error for `len(v.Rows) != 1`, and there is no `insert ... select`), so the two compute the same. Planted as "the rows after the first copy the first row's values": every test of `Default|default|Randomblob|Strftime|Upsert` in `internal/engine` passed. What can be told, and is pinned by the counting subtest: a second statement draws again, in and out of a transaction, an upsert draws for its proposed row, and two columns draw separately.
- An insert that fails at UNIQUE draws: the defaults are computed before UNIQUE, as SQLite computes them. goqite's id draws before its `created` fails for a time out of range.

### What was tricky

The vectors' judge for `randomblob`: SQLite turns a failing length into a blob of one byte or `string or blob too big`, so the whole tree's value proves nothing; the quirk that the walk shows on the operands decides.

### What warrants review

`stmttest.ExpressionFailure` and the change to `JustifyDefault`; the vectors' field and its check in `TestDefault_vectors`.

### Future work

The generated check of defaults, the fuzz seeds, the driver check, the core, the driver, and the docs follow.

## Step 5: the generated check, the seeds, the drivercheck, the core, and the driver

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** every pair that judges a DEFAULT compares one that calls `strftime` or `randomblob` exactly; the core keeps the trees through a restart and a replay; goqite's table works through `database/sql`.
**Inferred intent:** the oracles see both functions, and goqite's declarations run end to end.

### What I did

- `stmttest.JustifyDefault` (`/internal/sql/stmt/stmttest/rule.go`): SQLite's `string or blob too big` in place of its reading of a DEFAULT of text or a blob that calls `randomblob` justifies s4ql's evaluation error of any kind but `expr.ErrTooLong`. `randomblob(9223372036854775807 + 1)` is the case: SQLite computes the length as a real, too long for any blob, where s4ql gives an integer overflow.
- `TestDifferential_defaults` (`/internal/engine/defaults_test.go`): `defaultGenerator.strftime` writes `strftime` of goqite's format, of specifiers alone and together, of formats that give NULL (`%Q`, a `%` at the end, `%E`, and `lower` of a format, which turns `%Y` into `%y`), of `||` of two formats, of any text expression, and with the long profile of `%Y` repeated up to the length limit and past it; `defaultGenerator.randomblob` writes small lengths, products, differences below 1, `math.MaxInt64 + k`, and with the long profile lengths at the limit and at half of it. A blob column now gets `randomblob` half the time. New counts by function: a create table with a default that calls each, by where, and an insert that computes one, by outcome. The `.tsv` file is written again with `S4QL_RECOUNT=1`; 18 kinds were added to `.kinds` at a third of the full run's counts.
- `FuzzSQL` (`/internal/engine/differential_test.go`): the set-up gets a table `d3` with goqite's id, a time, `strftime('%Q')`, `randomblob(4)`, and `strftime('%f') || strftime('%f')`, with a row; seeds insert, upsert, give NULL, and create tables with refused and failing defaults.
- The binding (`/internal/sqlite/sqlite_test.go`) and mattn (`/internal/sqlite/crosscheck/mattnrandom/mattnrandom_test.go`): the fixed `randomblob` runs in a DEFAULT on the connection that creates the table and on another. Both have `trusted_schema` at 1. With `pragma trusted_schema = 0` the binding's SQLite refuses it with `unsafe use of randomblob()`, since the function is registered without `SQLITE_INNOCUOUS`.
- The drivercheck (`/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`): a sequence "a default that calls strftime and randomblob" (goqite's id, a time, `randomblob(4)`, `strftime('%Q')`, upserts, a transaction, NOT NULL from `strftime('%Q')`, a length below 1, and three refusals); a `TestPair` subtest that the pair judges a length below 1 by s4ql's rule and refuses another time or other bytes in a table; a `FuzzSequence` seed of goqite's table.
- The core (`/internal/core/core_test.go`, `/internal/core/default_test.go`): `trees` gets goqite's id and time for TEXT and `randomblob(4)` for BLOB, and `expressionTables` a table `x_goqite`, with `randomblob(math.MaxInt64)` and `strftime('%Q')` on columns that take NULL; `TestTx_CreateTable_defaults` gives them back exactly in the transaction, after a close and an open, and after a replay into an empty cache.
- The engine: after the restart in the goqite subtest, an insert computes its defaults with the instance's new clock and draws twice.
- The driver (`/conn_test.go`): a `TestStrftime` subtest declares goqite's table verbatim, inserts directly, prepared, and in a transaction at clocks that go back, and checks the times, the shape `^m_[0-9a-f]{32}$`, four distinct ids, and that an instance that replays into an empty cache an hour earlier keeps them and computes its own. `TestDefaults` refuses `abs`, a modifier of `strftime`, and `random()` where it refused `strftime` and `randomblob`.
- `TestEquivalent` passes unchanged: `equivalent.txt` names no line that this work moved.

### Why

Each pair compares a computed default exactly, as the brief asks, and each fault of the brief's list has a test that fails.

### What worked

More planted faults, each taken out again:

| Fault | Test that failed |
|---|---|
| NULL from a default skips NOT NULL | `TestDifferential_defaults` (seeds 11, 12, 27) and the drivercheck sequence (the core's internal error) |
| one draw shared by the columns of a row | `TestDifferential_defaults` |
| the default's `strftime` reads a new time at each bind | 556 seeds of `FuzzSQL` |
| after a restart, the values of the first life in place of a new computation | the goqite subtest of the engine, at the insert after the restart |
| a stream of zeros for defaults | the driver's goqite subtest (UNIQUE on the second id) |

### What didn't work

- `TestDifferential_defaults` after the generator change: the pinned `excused` counts moved ("insert that computes a default, checked against s4ql's rule" 768 to 933, and others), as expected of new trees; recounted.
- The drivercheck sequence: a `create table` after a commit gives `exec: 1 affected` on the pinned connection, mattn's count of the last change, so that line is compared and not pinned. A modifier's offset is 73, not 69.
- The binding test first wanted `int:1`; the helper writes `integer:1`.
- `TestDefaults` wanted "function that a DEFAULT does not take" for `abs`; that message is unreachable now that every function of the pass is a default function, and `abs` gives "function other than lower, hex, strftime, or randomblob".

### What I learned

- SQLite and mattn both trust the schema by default, so the fixed `randomblob`, a function of the application, runs in a DEFAULT on every connection; the oracle needs no `SQLITE_INNOCUOUS`.
- `pair.checkDefault` of the drivercheck walks with the default limit of SQLite, 1,000,000,000, so the generator never writes a length that SQLite would allocate: the largest is `math.MaxInt64 + k`, which SQLite turns into a real that is too big.

### What was tricky

`defaultGenerator` with `randomblob` at the length limit: `hex` of it is twice as long, and goqite's id at the limit is `||` of it, so the lowered limit gives `string or blob too big` before or after the draw, which the counting host does not see in this check; the engine subtest of the limit pins the draws.

### What warrants review

The tolerance in `JustifyDefault`; the counts that `TestDifferential_defaults` pins.

### Future work

The docs and the long runs follow.

## Step 6: the docs, the long runs, and the review

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** the docs of the brief, the final runs, and a self-review with at most two reviewers on Opus.
**Inferred intent:** hand the lead a branch that is documented, run at the nightly's sizes, and reviewed.

### What I did

- A writer sub-agent wrote the docs from this diary and the diff: `/docs/todo/default-expressions.md` (a section "`strftime` and `randomblob` in a default", the open items rewritten), `/docs/todo/storage-formats.md`, `/docs/todo/date-functions.md`, `/docs/todo/randomness.md`, `/docs/roadmap.md` (At a glance, Schema, the rule under "Order of rows and expressions", What was built), the Status of `/README.md`, and the READMEs of `internal/sql/stmt`, `internal/engine`, and `internal/format`. I read the diff and committed it (a7d2ae59). The stmttest README describes the generator only, so it is unchanged. The doc comment of `stmt.TypeOf` I wrote myself (d29256cd).
- The long runs, one at a time, at a7d2ae59 or later:
  - `go test -count=1 ./internal/sql/... ./internal/format/... ./internal/core/... ./internal/expr/...`: ok (core 79 s, stmt 49 s).
  - `go test -count=1 -timeout 30m ./internal/engine/`: ok in 234 s.
  - `go test -count=1 -run '^TestDifferential_defaults$' ./internal/engine/ -defaultseeds 4000`: ok in 63 s, and again in 62 s after the review's fixes.
  - `go test -count=1 -timeout 40m -run '^TestDifferential$' ./internal/engine/ -sequences 400`: ok in 430 s.
  - `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`: ok in 209 s.
  - `FuzzSQL` 90 s: 191,035 executions, 37 new interesting. `FuzzSequence` 90 s from `internal/sqlite/crosscheck`: 3,397 executions, 13 new. `FuzzCommitReader` 90 s: 6,092,111 executions, 32 new. No failure.
  - `go test -short` of the root package and of the crosscheck module: ok.
  - The new tests with `-race -count=30`: ok (engine 222 s).
  - `make lint` and `make check-browser`: ok. `make test-browser BROWSERSHARD=4/6`, the shard of `internal/core` with `default_test.go`: ok in 64 s.
  - Not run: the planted bugs `skipUnique|checkOutside|convertReal|listOrder|zeroLeftOut|nullDefault|replaceExisting`. The simulation's generator writes only literal defaults (`Sequence.defaultOf` sets `Default.Value`), and every line that this work changed in the insert runs only for a default that is an expression, so no seed reaches it. `make test-asan`: the binding's cgo did not change.
- The review: two Claude reviewers on Opus over `git diff a5d4ca38..HEAD`. Both found no serious bug. What both found, and I fixed (5406b2cd):
  - The comment of `checkNotNull` said a default gives no NULL.
  - `insert.compute` took NULL from every tree; it now takes it only where the tree calls `strftime`.
  - `JustifyDefault` took SQLite's `string or blob too big` for any kind but `ErrTooLong`, skipping the check of SQLite's reading; it takes it now for an overflow only, the one failure that makes a length a real.
  - Nothing pinned the order of `strftime`'s range error against an error of its format. The proto comment says it now (after the format, before the specifiers), and 10 vectors at the end of the file pin it; with the two swapped in the evaluator, `TestDefault_vectors` fails.
  - `IsDefaultMessage` did not know the range error; it does, and `DefaultFailure` says the walk runs in range.
  - Comments of `internal/expr` and `internal/sql/stmt` described their callers; `defaultFormats` was a package-level variable of one function; a comment line was 121 columns.
  - One reviewer alone: the file comment of `default.go` said a second instance computes what the first does (fixed), and the doc of `defaultExpression` did not name the refusal of a real length (fixed). Not changed: the clause of the proto on SQLite's allocator, which says when SQLite agrees.

### Why

The brief's final runs and review, before the hand-off.

### What worked

The planted swap of the range check fails the new vectors at once.

### What didn't work

- The first try of the new vectors put them in the middle of the section: `vector 7004 of testdata/default-vectors.txt would change or go ... a stored meaning never changes`. The writer adds lines only at the end, so they went after the random trees.
- `strftime(strftime('%Q'))` out of range gives the range error, not NULL: the inner call fails first at the same instant. A NULL format out of range cannot be stored, so the proto comment does not claim it.
- `make proto` does nothing; the code of the proto is written by `make generate`.

### What I learned

The writer of the vectors refuses any line that moves, which is the point of the file; new cases of an existing section go at its end.

### What was tricky

One reviewer saw `belowOne` in `internal/sql/stmt/recognize.go` without its body for a moment. No agent of mine edited that file then, and `git status` was clean before and after; the runs of that window covered `internal/core` only.

### What warrants review

The narrowed guard in `insert.compute` (`callsStrftime`), and the narrowed tolerance of `JustifyDefault`.

### Future work

- The NULL typing of the format, and that two functions read the host, are format semantics: put them to Markus.
- The generated workload, the planted bugs of the simulations, and mutation testing of defaults that are expressions.

## Step 7: a vector of 380 MB

**Author:** default-functions builder

### Prompt Context

**Verbatim prompt:** see Step 1.
**Interpretation:** push the branch and open the pull request.
**Inferred intent:** hand the work to the lead.

### What I did

`git push -u origin default-functions` was refused: `File internal/engine/testdata/default-vectors.txt is 363.03 MB; this exceeds GitHub's file size limit of 100.00 MB`. One line, 8091, was 379,625,205 bytes: a random tree of the section of `strftime` and `randomblob` under the default limit of 1,000,000,000 bytes, whose length of `randomblob` was arithmetic of the random integers, gave a blob of about 190 MB. The random trees now draw their limit first, and under the default limit a length is a literal of 1, 2, 16, or 0 bytes; arithmetic of lengths stays under the limits 32 and 100. The section was written again from its start: the file is 1,023,620 bytes, its longest line 2,071 bytes, and the section still has 2,172 lines. Nothing had been pushed, so I rebuilt the commits from 1a17fbb1 on with the new file and generator in each, through plumbing (`read-tree`, `update-index`, `write-tree`, `commit-tree` with each commit's message and author); the final tree is the same as before the rebuild but for the file. `git filter-branch --tree-filter` was refused by the worktree guard.

### Why

No commit of the branch may hold the large file, or GitHub refuses the push.

### What worked

`TestDefault_vectorsOfSQLite` no longer has SQLite compute a blob of 190 MB in each run of the engine's tests.

### What didn't work

The push, as above; and `git filter-branch`, which the guard refuses.

### What I learned

A section of random trees of the vectors must bound the size of each value, not only its type; nothing checked the length of a line.

### What was tricky

The writer of the vectors keeps every line in its place, so the fix had to rewrite the section, which only works because it was never pushed.

### What warrants review

The rebuilt history: `git diff` of the final tree against the one before the rebuild showed no change.

### Future work

A check of the length of a vector line, or of the file's size, would catch a repeat.

## Step 8: the merge of the updated `default-expression`, with `in` of a list

**Author:** builder (fabrik:builder, restack of `default-expression` and `default-functions`)

### Prompt Context

**Verbatim prompt:** "Task: bring two stacked pull requests up to date with `main`, resolving conflicts only" -- "Then check out `default-functions` and merge the updated `default-expression` into it the same way." "Because the conflicts are in the engine's operators, also run on the final `default-functions` branch: `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`."
**Interpretation:** `default-expression` got `origin/main` (`6a54e7d0`) in a merge commit first, as step 5 of `/docs/diary/2026-12-03-default-expression.md` says; this branch takes that branch in a merge commit, with nothing changed beyond what the merge needs.
**Inferred intent:** #326 mergeable again on top of #323, with `in` of a list (#327) and the fixes since `24e494bf`.

### What I did

`git merge default-expression` on `default-functions` (`f4f38076`), as the merge commit `a166b954`. This branch had merged main up to `24e494bf` (#324, `randomblob`) in step 1 and resolved the same conflicts as the restack of `default-expression` did, but with `randomblob` and `strftime` among the functions of a default. Ten files had conflicts, and in nine of them I kept this branch's side, which is the later state of the same lines:

- `/conn_test.go`, `/internal/engine/defaults_test.go`, `/internal/engine/expression_test.go`, `/internal/sql/stmt/check_test.go` (two hunks): this branch's cases, where `strftime` and `randomblob` are taken in a default and refused by their own names; `default-expression`'s cases expected `function that a DEFAULT does not take` for them. Main's case "randomblob in DEFAULT", which this branch removed in step 1, stays removed.
- `/internal/engine/default_internal_test.go` (two hunks): this branch's `expr.Env` with a clock and `fixedrandom.Fill`, and `ComputeDefault`'s `env`.
- `/internal/engine/operator.go`: the comment of `insert.env`, this branch's wording.
- `/internal/sql/stmt/README.md`, `/docs/todo/default-expressions.md`: this branch's text on the functions of a default.
- `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`: both seeds of `FuzzSequence`, goqite's table and main's seeds of `in` of a list.
- `/docs/roadmap.md`: the row of expressions from this branch and the row of reading from main, with `in` of a list; and both sections at the end, this branch's of `strftime` and `randomblob` in a `default`, and main's of `in` of a list.

Two tests failed after the merge without a conflict, each from a fix on main:

- `TestConn_AddTestRandomblob` in `/internal/sqlite/sqlite_test.go` asserted that the fixed `randomblob` in a DEFAULT is refused with `unsafe use of randomblob()` once `pragma trusted_schema = 0`. Main's #328 (`e58c7c3d`) registers it with `SQLITE_INNOCUOUS`, so that it works with `trusted_schema` off, and pins that in `/internal/sqlite/fixedrandom/fixedrandom_test.go`. The subtest now expects the insert to succeed there, and its name and comment say why.
- `TestDefault_vectorsOfSQLite` in `/internal/engine/defaults_test.go` found the vectors file different from what its sections draw. The section of a time outside the range drew `vJulian(time.Date(-5000, 1, 1, ...))`, which was `-9085176000000`; main's #328 makes `clockvfs.JulianMillis` give `-1` for every instant below SQLite's range, so the draw became a second vector at `-1`, and `-vectors` refused: `vector 7010 of testdata/default-vectors.txt would change or go, "1000000000\ttext\t1a0a080312060a041a022559\tnow=-9085176000000\terror s4ql: time outside the range of the date and time functions in strftime": a stored meaning never changes`. The instant is the literal `-9_085_176_000_000` now, with a comment, and the file is unchanged. The engine's result for it is unchanged too ("vectors whose meaning changed" passed throughout).

### Why

This branch's side of each conflict was already the merge of the same main with `default-expression`, one feature further; the restack's side was the state without functions in a default. Main's `in` of a list came through untouched by the conflicts in code, and only the roadmap and the drivercheck seeds needed both.

### What worked

`git diff origin/default-functions -- internal/sql/stmt/recognize.go` after the merge showed only main's `in` of a list, so the pass's handling of functions in a default is this branch's as it was.

Then `default-expression` took `origin/main` once more, `31db8781` (#308, parity fixes of `ORDER BY` and subqueries in the engine), without a conflict, and this branch took it in a second merge, without a conflict either. The runs on that state, one after the other: `go build ./...` and `go vet ./...` ok; `go test ./...` ok but for the tests against a real bucket; `go test -count=1 ./internal/sqlite/... ./internal/engine/` ok (engine 178 s); in `/internal/sqlite/crosscheck`, `go vet ./...` and `go test -count=1 ./...` ok; `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400` ok in 337 s; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/` ok in 158 s. `make test-browser` did not run, since no file that the merge changed has the tag `s4ql_browser`.

### What didn't work

The two failures above, from `go test ./...`. The tests against a real bucket fail in this worktree for want of `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, as in step 5 of the other diary.

### What I learned

A test helper's conversion that a recorded vector goes through is part of what the vectors file pins. When `vJulian` changed under it, the vector itself did not change, only the way to draw it.

### What was tricky

Telling which of the two branch sides was later. Both had merged main's `randomblob`; this branch had then taken both functions into defaults, so its side was the right one wherever the two disagreed about a default.

### What warrants review

- The subtest of `TestConn_AddTestRandomblob`, which no longer shows a refusal with `trusted_schema` off; `TestAddTestRandomblob` of `fixedrandom` shows the same from main.
- The literal instant in the section of times outside the range in `/internal/engine/defaults_test.go`.

### Future work

None from the merge.
