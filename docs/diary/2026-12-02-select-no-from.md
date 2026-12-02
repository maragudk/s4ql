# Diary: a select without FROM (the select list, step 2)

Step 2 of the richer select list: `select <result columns>` without FROM, such as glue's ping `select 1` and its tests' `select 'test' as value`. It gives one row, through every path that a select takes through the driver, judged against SQLite.

## Step 1: the statement pass

**Author:** builder (select-no-from)

### Prompt Context

**Verbatim prompt:** The lead's brief, of which the product owner's words on the whole feature were: "Leave out count(*) for now, otherwise agreed". The brief: "`select <result columns>` without `from` gives exactly one row. A result column is any expression that step 1 accepts as a result column and that needs no table ... Refused as not supported, with s4ql's own error, each with its own message: `where`, `order by`, and `limit` on a `select` without `from` ... A `select` without `from` inside another statement ... support it if it falls out of your change without new rules and you test it against the oracle; otherwise refuse it as not supported and record it as open."
**Interpretation:** Teach `stmt.Check` to take a select list without FROM, refuse the three clauses by name, and leave SQLite's errors of `*` and names to the engine.
**Inferred intent:** glue's ping and tests run on s4ql, with nothing that SQLite answers differently.

### What I did

- `/internal/sql/stmt/recognize.go`: `selectOf` hands a select without FROM to the new `withoutFrom`, which refuses `WHERE without FROM`, `ORDER BY without FROM`, and `LIMIT without FROM` at their first token, and gives a `Select` with the zero `Table`. A subquery without FROM keeps `SELECT without FROM`.
- `/internal/sql/stmt/stmt.go`: `Select.HasTable`, and the doc of `Table`.
- The name of an unaliased value (`ResultColumn.Text`) runs to the end of the text when no token follows it, which only a select without FROM can have.
- Tests: `checkWithoutFrom` in `/internal/sql/stmt/stmt_test.go` (called from `checkMeaning`), which runs each accepted text in SQLite: `no tables specified` for `*`, `no such column` for the first name, else one row whose names and values match a parenthesized reference text and the canonical text. Cases in `checkCases`, and a subtest of `TestCheck` with 22 texts. `canonical`, `checkSelectPositions`, and `checkResultPositions` know a select without a table.
- The near miss `select %[2]v` of `nearMisses` became `select %[2]v where 1`, in a commit of its own (1a4cc813).

### Why

SQLite's errors for `*` and for a name without FROM need no table, but the pass never decides names, so they stay with the engine, as `no such column` does for a select with FROM.

### What worked

The existing machinery of `verify` caught every gap at once: the canonical text with `from ""`, the position check of the select list against the table's offset, and the name of a trailing comment.

### What didn't work

- `go test -count=1 -run '^TestCheck$' ./internal/sql/stmt/` first failed with `"select 1  +  1 /* c */ , 2 -- c\n": the text "2" of the value at {25 26}, want "2 -- c"`. The sqlite3 shell (3.54.1) confirmed SQLite names the column `2 -- c` and `select 4 /* e */` as `4 /* e */`: the name runs to the next token, which at the end of the text is the end of the text. Step 1 never met this, since a FROM always followed.
- `select 1 / 0` is refused by the pass (`division by zero` of a literal 0), so the subtest uses `select 1 / (1 - 1)`.
- The first `checkWithoutFrom` called `d.parameters(sql)` before running, which prepares and fails for `select *`; it now checks the count only after a run without error.

### What I learned

SQLite's order for a select list without FROM: `too many columns in result set` (counting a `*` as no column) before `no tables specified`, before `no such column`. A `*` anywhere in the list gives `no tables specified`, also after a missing name (`select x, *`).

### What was tricky

Nothing else in the pass; the harness of the tests was the work.

### What warrants review

`withoutFrom` relies on WHERE, ORDER BY, and LIMIT being the next token whenever they are present, since the select list before them is either taken whole or refused.

### Future work

The engine: `no tables specified`, `no such column`, and the one row.

## Step 2: the engine, the driver, and the planted faults

**Author:** builder (select-no-from)

### Prompt Context

**Verbatim prompt:** the lead's brief, as in step 1: "Gives exactly one row ... Works everywhere a select works through the driver ... It's a read like any other".
**Interpretation:** build the one row in the engine in SQLite's order of errors, make it run through the same read path as every query, and test it at the driver through `database/sql`.
**Inferred intent:** glue's `select 1` and `select 'test' as value` work, with no path that answers without the instance.

### What I did

`/internal/engine/plan.go` gives a select without a table a `Project` over a `Values` of one row of no values. `/internal/engine/results.go` has `build.withoutTable`, which checks `too many columns in result set`, then `no tables specified` for any `*`, then `no such column` for the first name, then the lengths and types of the list as step 1 does, and gives `resultRows` over `oneRow`, a source of one empty row. `newResultList` takes the table instead of a `*scan`, so the same list serves both. `/internal/engine/errors.go` has `noTablesSpecified`. Tests: five subtests in `TestEngine_selectList`, two cases in `TestEngine_errors`, one in `TestEngine_report`, `TestBuild` cases; FuzzSQL seeds; a `drivercheck` sequence; five driver subtests of `TestSelectList` in `/conn_test.go`. Then nine planted faults, one at a time (listed in `/docs/todo/select-list.md`), and the docs in `/docs/roadmap.md` and `/docs/todo/select-list.md`.

### Why

Running the row inside the read transaction of `Conn.Query` is what makes it "a read like any other" without any code of its own for the lease, stop, or clock: the fault "row given without the read transaction" fails `TestEngine_report` and the driver's subtest on an instance that does not serve.

### What worked

Planting each fault and running the three layers' tests: every fault failed at least one test at the engine and at the driver, except the name cut at its last token, which only the pass and the engine see (the driver does not look at that name).

### What didn't work

- The first run of `go test -run TestSelectList .` hung past 180 s and went to the background. The cause was my test: it ran `exec(t, db, "insert into items (k) values (9)")` on the `*sql.DB` while a write transaction was open on the same instance, so the second writer waited. I removed that line, and the subtest takes 0.27 s.
- `pkill -f "s4ql.test"` to clear the hung binary was refused by the auto mode classifier; `TaskStop` had already ended it, and `pgrep` showed nothing left.
- The script of long runs failed at once with `run: command not found: go` (exit 127) because the background `zsh` had no Homebrew in `PATH`; I added `export PATH=/opt/homebrew/bin:...` at its top.
- Writing the script with a heredoc in Bash was refused by the worktree isolation ("too complex to verify"); the Write tool did it.

### What I learned

The driver test of the planted "no such column before no tables specified" fault needed the case `select k, *`; `select *` alone cannot tell the order apart.

### What was tricky

The order of the checks against SQLite: a `*` counts as no column for the limit of 2,000, so `select 1, ... (2000 values), *` is `no tables specified` and 2,001 values give the error of the columns.

### What warrants review

`build.withoutTable` returns an internal error for a `Values` that is not one row of none, since no statement gives one; `oneRow` checks the context before its row.

### Future work

The generated checks, planted bugs of the simulation, the driver's generated test, and mutation testing, as the brief left out.

## Step 3: self-review and the long runs

**Author:** builder (select-no-from)

### Prompt Context

**Verbatim prompt:** "For self-review, use the `fabrik:code-review` skill over `git diff origin/main...HEAD` yourself; if you spawn reviewers for it, use Opus, not Fable".
**Interpretation:** two competing Opus reviewers over the branch, then fix what both found and what is serious, and run the long checks of the brief one at a time.
**Inferred intent:** a branch that the lead can push without a second round.

### What I did

Ran the two reviewers. Both found that `queryOf` in `/internal/engine/plan.go` drops the WHERE of a select without a table, which only the statement pass keeps out; it now panics for a WHERE, ORDER BY, LIMIT, or subquery there, with a test in `TestNewPlan`. Both found the same stale or misleading comments (`stmt.Select.Table`, `engine.build.withoutTable`, `engine.resultList`, the `scanned` contract, `Rows.Access`), now fixed, and both noted the excuse of the fuzzed pairs as weak (recorded under Open). One reviewer found a real false failure in `drivercheck`: mattn's SQLite has DQS on, so `select "x"` gives a row there; I confirmed it with a probe (`select "x"`, `select 1, "x"`, `select "x" + 1` all failed the pair) and added `missingWithoutFrom` so that `pair.quoted` checks s4ql's error; two new steps of the sequence pin it, and the sequence fails with the check taken out. The other found that `QueryRow` dropped its row from the comparison; a select without FROM now compares it. A test name that named glue went.

### Why

A wrong answer must not be possible even if the pass changes, and the fuzzed pair must not fail on a correct answer.

### What worked

The long runs, one at a time: `go test -count=1 ./internal/sql/...` (61 s), `TestDifferential -sequences 400` (9 min 43 s), `TestSimulation` at 100 seeds (3 min 53 s), and `FuzzSequence` 90 s passed.

### What didn't work

`FuzzSQL` for 90 s failed after 24 s on `"seleCt.2/(1 - v1)As n from t1 order bY n"` (input `64c5199df97a24fa`): "the engine gives evaluation error ("s4ql: integer overflow in - (at offset 10)") as the rules choose, and evaluation error ("s4ql: division by zero in / (at offset 6)") by the path". I extracted `origin/main` into `/Volumes/990/s4ql/select-no-from/main` with `git archive` and the input fails there too (`go test -count=5 -run 'FuzzSQL/64c5199df97a24fa' ./internal/engine/`), so it is from step 1; I removed the input from the worktree and recorded it in `/docs/todo/select-list.md`. `git archive -o <path>` was refused by the worktree isolation; a redirect worked. A probe file in `drivercheck` failed the crosscheck `-short` run of the first round, so I ran that again.

After the review fixes, `FuzzSequence` for 90 s failed on my change: `"seleCt''||A" with the arguments [][]interface {}{[]interface {}(nil)}: s4ql gives prepare, exec: exec failed with 1/1: no such column: A and SQLite prepare, exec: prepare failed with 1/1: no such column: A`. `pair.compare` excuses an error that SQLite gives at prepare and s4ql at the run, but `pair.checkSelectList` compared exactly. I moved the rule into `atPrepare`, used it in both, added `no tables specified` and `too many columns in result set` to `prepareKinds` and `messageKind`, kept the input in the corpus (regressions are tracked there), and pinned both errors through Prepare in the sequence.

The next 90 s of `FuzzSequence` failed after 3 s on `seleCt?` with call 0 and no argument: "drivercheck_test.go:235: mattn/go-sqlite3 gives not enough args to execute query: want 1 got 0". `pair.compare` sent every select with `Results` to `pair.checkSelectList` before it looked at s4ql's "wrong number of arguments", so mattn ran the text without its argument. That branch now steps aside for that error, which `pair.checkArguments` judges; the input stays in the corpus. After that, `FuzzSequence` (90 s, 2,560 executions), the crosscheck module with `-short`, its lint, and a second `FuzzSQL` of 90 s passed; so did the race runs at `-count=30` of the new tests, `make lint`, `make check-browser`, and `make test-browser`.

### What I learned

`drivercheck` compares with a build of SQLite that has DQS on, so every new shape of name needs the pinned build's answer through `pair.quoted`; the engine's differential test does not have this problem.

### What was tricky

`missingWithoutFrom` must step aside where s4ql gives another outcome first: `*` and more than 2,000 columns, and the outcomes that `compare` sends elsewhere (not supported, wrong number of arguments).

### What warrants review

`missingWithoutFrom` follows `stmttest.MissingName` for the order of names inside a call, as SQLite looks them up.

### Future work

The quoted name in an expression of a select with FROM in `drivercheck`, and the `FuzzSQL` input above, both from step 1.
