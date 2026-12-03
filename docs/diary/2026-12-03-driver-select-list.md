# Diary: the driver's generated test runs the select list's forms and judges them by rules

`drivercheck`'s `TestGenerated` skipped the profile `SelectList`, and its pair judged select lists and EXISTS by loose excuses (`excusedSelectList`, `excusedExists`, `excusedExistsRefusal`): any refusal, evaluation error, or text too long of s4ql passed where SQLite gave rows, and rows were compared as a multiset. This task switches the profile on and replaces the excuses by s4ql's rules, as far as `database/sql` lets the driver see them.

## Step 1: the judge, `pair.checkListed`

**Author:** builder (driver-select-list)

### Prompt Context

**Verbatim prompt:** "## Your task: the driver's generated test runs the select list's forms and judges them by rules. 1. Switch the profile `SelectList` on in `TestGenerated`. 2. Find the cause of every failure that follows. A fault in s4ql ... is fixed in s4ql with a hand-written test through `database/sql` that fails without the fix. A judgement of the test is changed only where you can show the exact cause, written into `docs/todo/select-list.md`. 3. Replace the loose excuses of the driver check for select lists and `exists` by rules, as far as the driver can see: column names and declared types (`Rows.Columns`, `ColumnTypes`); the rows in the order the rules require where an order is due; the Go types values scan into; a refusal that the rules give for the statement, found independently of s4ql ...; an evaluation error justified by the rules; a prepared statement run again with other arguments; `Exec` of a select; a statement in a read-only and in a write transaction. Say exactly what stays loose and why. The driver cannot see the engine's access path, so ... find what the driver check can use instead (the rules' own choice of access, or acceptance of each outcome a legal access can give, never 'any error'). 4. `FuzzSequence` and `TestSequences` go through the same tightened judgement ... 5. The record of the kinds that `TestGenerated` reaches ... gets kinds for the new forms through the driver ..."

**Interpretation:** Write a judge for the driver's pair that decides, from SQLite's tables and s4ql's rules alone, what each call of a listed statement must give, wire it into `pair.compare` so that every path (generated, fuzzed, hand-written sequences) goes through it, delete the old excuses, and pin what the workload reaches.

**Inferred intent:** Trust in the driver's answers for the new forms: a fault in s4ql's select list or EXISTS that shows through `database/sql` must fail the driver check, not be excused.

### What I did

- Wrote `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`: `pair.checkListed` and `pair.listedRun` (arguments by SQLite's own count, the pinned build's prepare error through `internal/sqlite`, the refusals of `stmttest`, a write in a read-only transaction), `pair.listedOutcome` (constants, LIMIT 0, subqueries in text order), `pair.listedSelect`, `pair.listedSorted`, `pair.listedGiven` (rows, failures, QueryRow, Exec), `pair.listedWrite`, and the helpers that read the schema from SQLite (`pair.tableOf`) and choose the access by the rules (`pair.listedAccess`, through `stmttest.ChosenAccess`).
- Added `/internal/sql/stmt/stmttest/access.go` with `Flatten`, `AccessKey`, `AccessRange`, `AccessText`, and `LiteralTerm`, and tests for them in `/internal/sql/stmt/stmttest/access_test.go`.
- In `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`: `pair.compare` sends every statement that `listedStatement` reports to `pair.checkListed`; `outcome` keeps the rows read before a failure at `Next` (`before`); a transaction keeps the first row of rows it leaves open, and `pair.closeRows` judges such a listed select by `pair.listedRun`; deleted `checkSelectList`, `checkExists`, `missingWithoutFrom`, and the three excuses.
- Switched the profile on, at 120 sequences (`generatedOf`), added 20 kinds to `TestGenerated.kinds` and one rare floor in `TestGenerated`, and recounted the `.tsv` with `S4QL_RECOUNT=1`.

### Why

The driver cannot see the engine's access, so the judge takes the rules' own choice of access on the schema that SQLite reports, and accepts the outcome of either direction where s4ql may draw one. Everything the judge compares with is computed in SQLite (mattn's build for values and rows, the pinned build for prepare errors), so a fault in s4ql cannot repeat itself in the judgement.

### What worked

- Porting the engine's `pair.listedRows` shape (walk the passing rows in the order of the access in SQLite, with a `case` per result column that gives the code of its first failure) carried over to the driver almost unchanged; the difference is that the access is the rules' choice and both directions are tried.
- A probe through `database/sql` fixed the stages before writing the judge: a constant or subquery fails at `Query`, a row value or a sort key at `Rows.Err`, an `Exec` of a select fails with the same error, a `QueryRow` at `Scan`.

### What didn't work

- The harness refused shell commands with here-docs of Python inside the worktree: "this command is too complex to verify that it stays inside the worktree". Scripts went to `/Volumes/990/s4ql/driver-select-list/` through the Write tool and ran with `python3 <file>`.
- First runs failed in the judge, not in s4ql: `select  from` (a flat select with no `Results` built an empty list; fixed by `*` or the columns); "the rules choose no access for its WHERE" (`stmttest.SelectOf` of the flattened statement had fewer parameters than the arguments, since `Flatten` drops the subqueries; fixed by taking the select of the original statement and flattening that); mattn's single run of a `callStmtExec` inside a transaction failed with `no such table` because the statement was prepared outside it (fixed by mapping to `callPrepareExec`/`callPrepareQuery` for SQLite's run); a `QueryRow` of LIMIT 0 gives `no rows` (accepted for `QueryRow`); a listed select left open in a transaction reached `pair.orderedDiffers`, whose window query fails on a select list (fixed by judging it through `pair.listedRun` at close).
- A local-run hook (`S4QL_ONLY`, `S4QL_N`) leaked into the first two commits: `drivercheck_test.go:6487:14: undefined: os` under `go test -race`. The toggle script's "off" branch never replaced the first hook because its "off" text is a substring of its "on" text. Fixed in `f682693e`; the first two commits do not build alone.
- Recount refused at first: `no run reaches "reached: listed: a write failed by the rules", which is required, three times: the runs reach it selectlist 2 times; testdata/reached/TestGenerated.tsv is not written`. It is reached exactly twice in every run, so its floor went to the rare kinds in `TestGenerated`.

### What I learned

- `database/sql` reports a prepared statement's parameter count through the error "sql: expected %d arguments, got %d" when given too many, so SQLite's own count is available without trusting s4ql's pass.
- The DQS-on build of mattn reads a name in double quotes as a string, so the pinned build (through `internal/sqlite` on a copy of the schema) is the one to ask for the prepare error.

### What was tricky

- The order of the judgement must match the order in which s4ql gives its errors: argument count, argument types, prepare errors, refusals, read-only, then evaluation. Getting it wrong shows up as a false failure only on rare combinations.
- `Exec` of a select on the pool: `changes()` belongs to whichever connection `database/sql` takes, so the count is compared only on a pinned connection or in a transaction.

### What warrants review

- `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`, `pair.listedSelect` and `pair.listedGiven`: the direction loop and the acceptance of the first direction that matches.
- `pair.listedWrite`: the loose UNIQUE case.
- `/internal/sql/stmt/stmttest/access.go`: `AccessRange` for `None` tests the first key column for NULL, which is never NULL for a primary key.

### Future work

- `pair.quoted` and `pair.checkArguments` still judge the other statements as before; see `docs/todo/select-list.md`.

## Step 2: proofs, a wider run, and SQLite's count of parameters

**Author:** builder (driver-select-list)

### Prompt Context

**Verbatim prompt:** "Prove what you add: for each new kind, take the shape away and see the test fail; for each rule plant a fault in s4ql (e.g. alias dropped from Columns; declared type of aliased column dropped; sorted rows in scan order; comparison with null scanning as 0; exists giving 1 where no row passes; result columns computed before limit; arguments of a rerun kept from first run) and see TestGenerated fail; for each fix plant again."

**Interpretation:** Show that each floor and each rule of the judge can fail, and run the judge wider than CI does.

**Inferred intent:** A judge that cannot fail is worth nothing; the proofs are the evidence that it can.

### What I did

- Planted seven faults in s4ql, one at a time, with a script that patches the file, runs `TestGenerated` on the profile alone (a local hook, not committed), and restores the file: all seven fail. A planted miscount of parameters (`countArguments`) failed through the listed path and, in the profile `arguments`, through `pair.checkArguments`, which now counts with SQLite (`c34761bc`).
- Removed four shapes from the generator in `/internal/sql/stmt/stmttest/selectlist.go` (the select without FROM, the division at a row, the aliases first in the `order by`, EXISTS in the `where`), each run against the full `TestGenerated`: each fails on its kinds.
- Ran 2,000 sequences of `selectlist` after the test's own and 1,000 of `mixed` with a scratch test file. Seed 16657 failed: the judge accepted a NOT NULL error of a write with EXISTS without running it in SQLite. Fixed in `pair.listedWrite` and pinned with a sequence of `TestSequences` (`bfb05bd3`); the wide run then passed.
- `FuzzSequence` for 90 s, `TestGenerated` under `-race`, `go test ./internal/sql/...`, the root package with `-short`, `make lint`.

### Why

The brief asked for each kind and each rule to be shown needed. The wider run is where a rare judgement bug shows; it did.

### What worked

- Planting through a Python script with a backup and restore kept the worktree clean between plants; `git status` after each confirmed it.

### What didn't work

- The first try of the alias shape replaced `aliasOrder` by the plain columns, which let through an ORDER BY that the slice-1 check refuses: "s4ql does not support a statement of slice 1: exec: exec failed with s4ql: not supported: al...". Turning off the two alias blocks inside `aliasOrder` instead worked; each alone does not lower the floors, both together do.
- Running a shape with `S4QL_ONLY` stops at `is.True(t, total[comparedWithSQLite] >= 8487, ...)` before the floors are checked, so the shapes ran on all profiles.
- Python's stdout is buffered when redirected, so the shape script's output file stayed empty until the end; `python3 -u` fixes it.
- Wide run failure, verbatim: `"\ndRoP /*-*/ INDEX\t\"s4ql\"   " with the arguments [][]interface {}{[]interface {}(nil)}: s4ql gives exec: 0 affected, last insert id 0 and SQLite exec: 1 affected, last insert id 0` at seed 16657, profile selectlist, pinned true. The statement before it was `update "indexed" set after=Null, ... where after = (select ...) and exists (...) and exists (...)`, which s4ql failed with `19/1299: NOT NULL constraint failed: INDEXED.after`.

### What I learned

- SQLite sets its count of changes to 0 when a statement fails with a constraint and rolls back its statement transaction, so after SQLite's own error the count is 0 on both sides; after an evaluation error that only s4ql gives, the statement never runs in SQLite and the count is that before it on both sides.

### What was tricky

- The rerun plant at first kept the first arguments for every prepared statement, which failed on an insert long before any listed statement; restricting it to texts with EXISTS made it test what it should.

### What warrants review

- `pair.listedWrite` in `/internal/sqlite/crosscheck/drivercheck/selectlist_test.go`: the NOT NULL branch now falls through to SQLite's run and compares the full outcome.
- `pair.checkArguments` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`: falls back to `engine.Check` where SQLite does not prepare the text.

### Future work

- The engine's `TestDifferential` at 400 sequences and `TestSimulation` were not run: `stmttest` changed only by new functions that neither calls.

## Step 3: self-review and the merge of main

**Author:** builder (driver-select-list)

### Prompt Context

**Verbatim prompt:** "Self-review with `fabrik:code-review` skill over `git diff origin/main...HEAD`, at most two reviewers on Opus. ... When done: merge `origin/main` if moved, `git push -u origin driver-select-list`, `gh pr create --reviewer markuswustenberg` ..."

**Interpretation:** Two independent reviews of the diff, fix what is real, then bring in main and open the pull request.

**Inferred intent:** Catch what the builder missed before the lead reviews it.

### What I did

- Two Opus reviewers. Both found: the loose UNIQUE branch of `pair.listedWrite` left SQLite's count of changes stale (the sibling of the NOT NULL fix); an Exec of LIMIT 0 never compared its count; stale comments naming `checkSelectList` and `checkExists`; a comment of `listedAccess` that named the engine; `pair.sqliteParameters` parsed an error text of `database/sql`; the copies in `stmttest` of the engine test's helpers; missing tests of `Flatten` and `AccessRange`; the never-reached `ConstantFailure` branch. One reviewer each found two serious ones, both confirmed: a select without FROM of quoted columns only (`select "k", "j"`) no longer reached the pinned build's error, since `listedStatement` took only selects with `Results` (a `TestSequences` step failed with mattn's row `"k","j"` against s4ql's `no such column`); and an evaluation error in the WHERE of a scalar subquery (`select k + 1 as m from t3 where n = (select n from t3 where 10 / (k - 1) = 1)`, s4ql's `division by zero in / (at offset 60)`) failed the judge with "the select fails nowhere", since the subquery's value came from SQLite.
- Fixed all of them in `ec58b893`: `listedStatement` takes every select without FROM; a scalar subquery's own error is justified by `stmttest.Justify`; the UNIQUE branch runs in SQLite and requires a constraint error there; `pair.execChanges` serves both Exec paths; the count of parameters comes from the pinned build, by the first parameter that `BindNull` refuses with SQLITE_RANGE; `LiteralTerm` panics on an unknown type. Each new `TestSequences` step was seen to fail without its fix.
- Left as noted in the todo: the duplicate helpers in the engine's tests (outside this task's files), the walk query near SQLite's depth limit (as in the engine's pair), double counting of a select left open in a transaction, `excusedListedRefusal` as a single-use constant (it follows the convention of the excuses, whose texts are pinned in the TSV).
- Merged `origin/main`, which had tightened `checkSelectList` and `checkExists` (f15d1e8e, e5f775df) in the code this branch replaces. Kept this branch's judge, kept main's early routing of any run with the wrong number of arguments for the other statements, and adapted main's new subtests of `TestPair` to `pair.checkListed`: a wrong count on a later run now passes where its error is right (SQLite counts 1 parameter, s4ql says so), and a second case with a wrong count in the message fails; a statement prepared outside a transaction needs no excuse; the quoted name reaches "SQLite's error when it prepares the text" in place of `excusedQuoted`.

### Why

The review found two false failures that the nightly's `FuzzSequence` could have hit, and a judge that relied on a message of the standard library.

### What worked

- Writing each finding as a `TestSequences` step first, and watching it fail, separated the real ones from the theoretical.

### What didn't work

- A bare `git stash push -m dsl-notnull-fix` was used once to show a step fails without a fix; it was applied by its SHA and dropped by its tag, but a temporary copy of the file (as later) is the safer way.
- Main's test asserted the old message "where its check of the text"; the merge needed those assertions rewritten, not only the conflicts.

### What I learned

- `sqlite3_bind_*` past the last parameter gives SQLITE_RANGE, which gives the count without any other API.

### What was tricky

- The merge: main had grown the old oracles by 600 lines in the region this branch deletes, so the conflict was resolved by taking this branch's side and then going through main's new tests one by one.

### What warrants review

- The adapted subtests of `TestPair` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` (search for "checkListed checks").
- `pair.pinnedPrepare` now also counts parameters.

### Future work

- Move the engine's judge onto `stmttest.Flatten`, `AccessRange`, and `LiteralTerm`, so the two judges cannot drift.
