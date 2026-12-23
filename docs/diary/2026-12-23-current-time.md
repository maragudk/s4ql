# Diary: The current time

`current_timestamp`, `current_date`, `current_time`, and the date and time functions of SQLite are refused, while `strftime` of the current time runs. This task builds those whose behaviour the rules of `strftime` decide, with their checks.

## Step 1: The brief and the design

**Author:** current time builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-current-time/brief.md and carry it out.

The brief:

> # Brief: the current time
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/current-time`, on the branch `current-time`, new from `main` at 290f7aff. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/current-time/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/expressions.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`time`) and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: the current time
>
> `current_timestamp` is among the refused forms that an application hits most (`docs/research/refusals-2026-12-22.md`). Markus agreed on 2026-12-23 to build the time forms. Read `docs/todo/expressions.md`, `docs/todo/default-expressions.md`, and the roadmap's sections on functions, on defaults, and on values drawn at execution (`randomblob`).
>
> 1. **`current_timestamp`, `current_date`, and `current_time`,** and whichever date and time functions are refused today although their neighbours run: the inventory's rewrite for `current_timestamp` was `strftime('%Y-%m-%d %H:%M:%S')`, so `strftime` runs; find what `datetime('now')`, `date('now')`, `time('now')`, `unixepoch()`, and `julianday('now')` do today, and build those whose behaviour the existing rules decide. Leave the rest refused with the rewrite, and list them.
> 2. **The existing rules decide these.** Read how s4ql fixes the time of a statement for `strftime` (once per statement, as SQLite does within one step; the same value on replay of a commit; what a default stores) and apply the same, so that a write's stored value is what every replica replays, and a retry after a conflict behaves as the roadmap says for other values drawn at execution. If the existing rule is not enough to decide what a replayed or retried write stores, that is a question for the lead: stop and ask.
> 3. **In a default** (`default current_timestamp`), the most common use: it must work if `strftime` in a default works today. If the commit format's encoding of defaults needs a new case, change it, raise the version, build no upgrade, and say so at the top of the report, because the lead tells Markus when logs become unreadable.
> 4. **Checking the time against SQLite:** a test cannot compare `now` across two engines by value without depending on timing. Fix the clock on both sides the way the existing tests of `strftime('now')` do, or compare shape and bounds from the slow side only; never sleep or assume a duration.
> 5. **Parameters are not part of this task:** `:name`, `@name`, `$name`, and `?NNN` stay as they are.
> 6. **Planted bugs** here include: the time drawn per row instead of per statement; drawn again on replay; drawn again on a retry where the rule says it is kept (or kept where it is drawn again); a default's time taken at table creation; `current_date` in local time; `current_time` with a date. Fewer than eight is fine if these are all that differ in what they break: say so.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `time` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 60m ./internal/engine/ -sequences 400`; `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 40m ./internal/engine/`; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/expressions.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-current-time/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Build the forms whose behaviour the rules of `strftime` decide, refuse the rest with a rewrite that runs, and add the checks that found the faults of earlier features: hand-written tests, a search against SQLite, a profile, planted bugs, and faults planted in the oracle.

**Inferred intent:** `created text default current_timestamp` is what an agent writes first in a schema. It should run, and what does not run should say what to write.

### What I did

I gave the pass, the evaluator, and the commit format five functions without an argument: `date`, `time`, `datetime`, `unixepoch`, and `julianday`. The three keywords are the first three of them. They read the time of the statement from `/internal/engine/moment.go`, as `strftime` does.

Each refusal in `/internal/sql/stmt/recognize.go` names a rewrite, and `TestEngine_currentTime` follows each one and compares the result with SQLite's answer to the refused statement.

### Why

The rules were decided: the host's clock, one read for each statement, rows that hold values. So no question went to the lead. The commit format needed new functions, because a stored default must be computed at each insert.

### What worked

Keeping the functions apart from `strftime` paid at once: `date()` writes the year -5 as `-0005`, and `strftime('%Y')` as `-005`.

### What didn't work

The message for the time in the select list of a subquery first said `date or time in RETURNING`, since the two places share the code. Only the profile showed it, as it follows the advice. It has a message of its own now.

### What I learned

SQLite gives NULL for `date('now')` after the year 9999, but `0000-00-00` for `date()`. s4ql gives its error for both.

### What was tricky

A rewrite must give what SQLite gives for the refused form. For `(select current_date)` that is the function itself, but with a FROM the subquery is NULL over no rows, so the message says `max()` there.

### What warrants review

`FUNCTION_DATE` to `FUNCTION_JULIANDAY` in `/proto/s4ql/v1/commit.proto`: a commit object with one is unreadable for a build before this one, which says that a newer version wrote it. The format's version stays 0.

### Future work

The time in VALUES. It is refused because every expression is, and it is likely the form that applications meet most.

## Step 2: The profile, the search, and the planted bugs

**Author:** current time builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** Make every random check draw the current time with an oracle that can tell a second reading of the clock from the first.

**Inferred intent:** a wrong time looks right to a reader, so the tests must find it.

### What I did

The profile `time` is in `/internal/sql/stmt/stmttest/times.go`. Each call has a time, often the last millisecond of a second, an hour, or a day. SQLite's clock stands there, and the engine's moves at each later reading. Twelve bugs are planted, and `shiftOf` in `/internal/engine/simulation_test.go` names how a wrong time differs, such as `insert: a moment later`.

The search ran 39,861 statements against SQLite by ten paths and directions each, with the tables after each write.

### Why

A clock that stands still on both sides cannot see `timePerExpression`. A clock that moves on SQLite's side too would make every comparison false.

### What worked

The three faults in the oracle (an engine that gives an empty value, a SQLite that fails, a model that takes `unixepoch` for text) were each reported by `TestDifferential`, `TestConn_differential`, `TestSimulation`, and `FuzzSQL`.

### What didn't work

- The simulator panicked in `WhereRule` with an index of -1 for a condition between two values, such as `unixepoch() > (select …)`. The rules of `stmttest` do not read those, so such a select goes to SQLite directly.
- `timePerSubquery` was found in 2 of 60 seeds. A condition `sec - unixepoch() = (select min(sec - unixepoch()) from events)` brought it to 49.
- The search first reported 1,380 differences. All came from its own generator, which kept the arguments of texts that it had drawn and thrown away.
- A text of the profiles `mixed`, `textfunctions`, and `aggregates`, `%[2]v || current_time = 'a'`, was drawn as one that s4ql refuses. When it ran, 460 counts of other profiles moved. I replaced it by `time('now', 'utc')`, which is refused. The counts stand still again, and three pinned digests changed, for the text alone.

### What I learned

The driver check draws the directions of its scans from the real host, so some counts of `aggregates` and `joins` differ between any two runs. A recount there must keep the rows of the other profiles by hand.

### What was tricky

The simulator runs several statements at once on one engine, and the engine reads the clock without a context. The test's clock finds its statement by the goroutine.

### What warrants review

That nothing of another profile moved but the text above: `git diff` of the `.tsv` files shows rows of `time`, the sums `default`, `hammer`, and `all/aggregates`, and nothing else.

### Future work

The model of joins does not hold the types of these functions. Its joins are compared with SQLite's answer, not with a model.

## Step 3: The review, and what it changed

**Author:** current time builder

### Prompt Context

**Verbatim prompt:** as in step 1, and later from the lead: "when you run the code-review panel, run its Claude reviewer on Opus (a sub-agent with model opus), not Fable."

**Interpretation:** Review the branch with three model families, fix what is right with a failing test first, and review the fixes again.

**Inferred intent:** The messages of the refusals are read by agents that act on them, so a wrong one is a fault.

### What I did

Claude (Opus), codex (gpt-6.3-astra, xhigh), and agy (Gemini 4) reviewed commit 54f880f8 with the documentation, and then the fixes. No reviewer found a wrong value or a wrong error of an accepted statement. Most of what they found was in the refusal messages:

- A DEFAULT cannot hold a `?`, so the messages in a DEFAULT now say to leave it out and pass the value in each INSERT.
- `returning current_timestamp` told a DELETE to store the value. The message now says to select the time in a statement of its own, or to return a column that the statement stores it in.
- A call with a column in any argument, such as `date('now', '-' || k || ' day')`, was told to pass a `?`, which cannot hold a value for each row. It now says to select the column.
- `max()` for a subquery is wrong where the format is a column, and where there is a LIMIT other than 1.
- `datetime('now', 'subsec')` was told to write `%Y`, which has a digit less before the year 0.
- `date("now")` was told to select a column.
- The refusal of every other function still named four functions.

`TestEngine_currentTime` follows each of these messages and compares the rows, and the tables after a write, with SQLite's.

The oracles changed too. The driver check excused an integer overflow wherever the text had a `+` or a `*`, also the one in `count(*)`; it now asks SQLite for the operator's own result. The driver check and the simulation compare the order of the rows where the statement has an ORDER BY.

### Why

Every message of this step is one that an agent follows without asking.

### What worked

Two families or more agreed on nearly every fault of the messages, so there was little to weigh.

### What didn't work

- At 1,000 seeds, eleven of the twelve planted bugs failed with "finds the bug by another violation", where 60 seeds had passed. A time that is multiplied or negated shifts by another amount or the other way, such as `unixepoch() * 1000`, and a comparison lets other rows through.
- My first fix of RETURNING passed an empty name for an expression that is too deep, and gave `s4ql: not supported:  (at offset 7030)`. All three reviewers found it in the second round.
- The finds that I widened for those seeds were one list for all twelve bugs, which the second round called too broad. A build that logged how `shiftOf` names every violation, at 1,000 seeds, showed which names each bug causes, and each bug now has its own.
- A third round, of the fixes alone, found that `timeResult` no longer looked at the arguments: it told `(select strftime(hex(randomblob(1))) from t)` to use `max()`, which is another value than that of the first row, and sent `date('now', '+1 day')` to a place that refuses it again. It also found that the driver check excused an evaluation error of the select list by a row that the WHERE excludes.
- `TestDifferential -sequences 400` hit its timeout of 60 minutes, `panic: test timed out after 1h0m0s`, on a machine with a load of 50. It was still opening databases, and with 180 minutes it passed in 73.
- My first fix of `max()` sent `(select date('now', '+1 day') from t where k = 100)` to a `?` in place of the subquery, which gives rows where SQLite's NULL gives none.

### What I learned

`make lint` and 60 seeds say nothing about the seventh hundred seed. A list of accepted symptoms is only right at the size at which it was measured.

### What was tricky

The place and the arguments of a call each have an advice, and only one of them runs. `isPlainTime` decides which: a call that s4ql takes elsewhere moves there, and any other is computed in the application.

### What warrants review

`timeResult`, `isPlainTime`, `inApplication`, and `timeValue` in `/internal/sql/stmt/recognize.go`, and the finds of the bugs of the time in `/internal/engine/simulation_test.go`.

Left as they are: `unixepoch() - 86400` gives a number on the first day of SQLite's range, 4713 years before the year 0, where `'-1 day'` gives NULL; and a `select` of the time beside a RETURNING gives its value once and not once for each row.

### Future work

`date(created)`, for grouping by day, is the form that these refusals will meet most after the time in VALUES.
