# Diary: Expressions in `values`

`values` takes only literals and parameters today. This task gives it the expressions that the `set` of an `update` takes and that name no column, the current time and random bytes among them, with the checks and planted bugs that a feature needs to count as done.

## Step 1: The brief

**Author:** values expressions builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-values-exprs/brief.md and carry it out.

The brief:

> # Brief: expressions in `values`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/values-exprs`, on the branch `values-exprs`, new from `main` at 40f0cdd7. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/values-exprs/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/writing.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`valuesexprs`) **in slot 29 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: expressions in `values`
>
> Today `values` takes only literals and parameters; every expression there is refused, the current time among them (`values (current_timestamp)` names a default or a parameter as the rewrite). Applications write `insert into t (id, created, name) values (?, unixepoch(), lower(?))` constantly, so this is built now. Read `docs/todo/expressions.md` (the current time, and the list of what `values` refuses), `docs/todo/writing.md`, `docs/todo/upserts.md`, and `docs/todo/default-expressions.md` first.
>
> 1. **In `values` of `insert`, with one row or several, with and without `on conflict`:** every expression that is supported in a `set` of an `update` on `main` and that names no column: arithmetic, `||`, the text functions, `strftime` and the time forms (`current_timestamp`, `unixepoch()`, `date('now')` and the rest), `randomblob`/`random` forms as far as `set` has them, comparisons as values where `set` has them, a scalar subquery if `set` allows one (same rules, same refusals), and parameters inside them. If `coalesce`/`case` are on `main` when you start or merge, they are included by the same rule. A column name in `values` stays SQLite's error.
> 2. **Rules,** judged against SQLite 3.54.1: expressions of a row are computed in the order of the text, rows in the order of the text; a statement reads the clock once, for every row and for defaults too (the rule of the time on `main`); a value drawn per evaluation is drawn per row and per place; an error of evaluation in row n fails the statement and nothing of it stays, also in a transaction; the stored value goes through the column's type check exactly as a literal of that value would. `excluded.c` in `do update` sees the computed value.
> 3. **The log:** decide from `docs/todo/expressions.md` (the agreed rule of 2026-11-26 on what the annotation records) and from how `set` with the time is logged and replayed today what a commit records, so that a replay gives the same rows without reading the clock or drawing again. Use what exists; if the commit format must change, say so at the top of the report (formats break freely; no migration; raise the version where one exists).
> 4. **`returning` stays as it is** (its expressions are a step of their own); the messages that named "a default or a parameter" as the rewrite for the time in `values` go, and every remaining refusal in `values` names a rewrite that a test follows.
> 5. **Planted bugs** include: the clock read per row; the clock read again for a default; a drawn value shared by the rows; rows computed before an earlier row's error is reported (wrong error or rows kept); the value stored without the column's type check; `excluded` seeing the uncomputed text; a replay that computes again.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `valuesexprs` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 120m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/`, each **only for the shard that holds your profile**, with `S4QL_TEST_SHARD=i/n` (see `docs/todo/ci.md` and `internal/engine/README.md`; with n equal to the number of profiles a shard is one profile), since CI and the nightly run the others; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/writing.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-values-exprs/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Let `values` hold every expression that `set` holds without a column, computed row by row, stored and logged as its value, and check it as the inserts of several rows were checked.
**Inferred intent:** Applications write `values (?, unixepoch(), lower(?))` all the time, and should not have to compute those values themselves.

## Step 2: Expressions in `values`, their profile, and their planted bugs

**Author:** values expressions builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Take what `set` takes, without a column, and check it as the inserts of several rows were checked.
**Inferred intent:** The feature should be right in the order of its errors too, since that is where an insert of several rows goes wrong.

### What I did

The statement pass now reads a value of `values` with the function that reads a value of `set` (`setValue` in `/internal/sql/stmt/recognize.go`), and adds to each refusal what to write instead (`insteadInValues`). The engine binds every expression of every row first, checks the types, and computes a row when it builds it (`/internal/engine/values.go`). The log needed no change: it holds the values, so a replay computes nothing.

For the checks I wrote the profile `valuesexprs` in slot 29 and a model, `stmttest.PlanValues`, which has SQLite compute each expression alone, writes the insert again with the values in their places, and lets `WalkInsert` run the rows. Eleven planted bugs follow, one of them in the core's replay, through a new hook in `coretest`.

### Why

The model has to know the order of the errors by the rule, and not from the engine, so it plans the statement from the text and from SQLite's values. Writing the insert again at the same length keeps every offset where it was.

### What worked

Comparing each expression in `values` with the same expression in `set`, over four column types and six arguments, settled most questions at once, since the brief defines the one by the other. A search of my own ran 7,500 statements against SQLite in 83 seconds and found no fault. Its three reports were a heuristic of mine that did not know what an overflow in the length of `randomblob` gives.

### What didn't work

`TestOpen_realBucket` fails here for lack of credentials, as it should. A recount of `TestGenerated.tsv` moved rows of other profiles. The same recount at `main` moved them too, since the counts depend on drawn directions and the committed file was a little behind, so I kept the committed rows and took only those of `valuesexprs`, by a script.

A shell line of mine had a `cat > file` without input. It waited on the standard input for five minutes and looked like a slow test.

### What I learned

SQLite reads the rows of a compound `values` from the last to the first when it looks names up, so the error of a name is that of the last row with one. The errors for the numbers of values come partly before the table is looked for and partly after it, by whether a row holds a value that is new at each evaluation.

### What was tricky

The digests of `arguments`, `several`, and `time` moved, because texts that those profiles wrote as refused in `values` are now supported, or refused with another message. A dump of all 600,548 lines before and after showed that only those texts changed in place, and that no seed moved.

### What warrants review

The order of errors in `insert.check` and `insert.complete` in `/internal/engine/operator.go`, against the rule in `/docs/roadmap.md`. `go test -run 'TestEngine_valuesExpressions|TestValuesAdvice' ./internal/engine/` runs each rule beside SQLite.

### Future work

`coalesce` and `case` come to `values` through `set`. The generator does not draw them there yet.

## Step 3: What the review found

**Author:** values expressions builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Run the panel of three model families over the branch, fix what is right with a test that fails first, and run the panel again on the fixes in the engine.
**Inferred intent:** The builder's own tests share the builder's blind spots.

### What I did

All three reviewers found the same serious fault: an insert of several rows with `returning` computed every row before it wrote the first, as SQLite does, and held the values in Go outside any budget. `insert into t (k, b) values (1, randomblob(100000000)), ... returning k` could take gigabytes while `SpoolLimit` saw a few bytes. The values are now in a spool of the kind that holds the rows of `returning`, against the same budget.

OpenAI and Gemini both found that a literal of the first row that is too long left the count of changes as it was, where SQLite sets it to 0. Running the same statement with a plain literal showed the same fault on `main`, for `values`, `set`, and the `where` of an update and a delete, and that a read-only transaction gave `string or blob too big` where SQLite gives `attempt to write a readonly database`. Both are fixed for all of them.

Three advices led nowhere: the one for `exists` gave the rows of its `select` in place of 0 or 1, the one for parentheses did not see a space or a comment after a minus sign, and `date(now)` advised selecting a column that `values` does not have.

### Why

The advice in a refusal is part of the interface: an agent acts on it without a person.

### What worked

The reviewers also read the oracle. It took the engine's own answer as SQLite's in one corner, accepted a row of `returning` where none was due, and counted `excluded` of a computed value that no update had read. Each has a test now.

### What didn't work

My test had followed the advice for `exists` with a value that I had written by hand, so it passed on advice that was wrong. It now runs the `select` that the advice names.

### What I learned

A test that follows advice has to take its values from what the advice says to run.

### What was tricky

The rows of a spool are encoded, and a row of the source has nil where a default is still to come. So the spool holds only the computed values, and the row takes them back in its places.

### What warrants review

The life of the spool on every path: `insert.check` closes it on an error, and `run` closes it when it ends (`/internal/engine/values.go`, `hold`, `takeHeld`, and `discardHeld`).

### Future work

None beyond step 2.

## Step 4: The panel on its own fixes

**Author:** builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** The brief asks for the panel again when engine code changes after it, so the fixes of step 3 went to all three families, and the fixes of those again.
**Inferred intent:** A fix written in a hurry after a review is code that nobody has reviewed.

### What I did

The second round read the fixes of step 3, and the third the fixes of the second. The second found that a panic while a later row is computed, such as one of the random source, left the spool open, with its temporary database; that a literal that is too long hid an argument that is too long further on, where SQLite binds every argument before it measures a literal; and that the spool limit could come before SQLite's error of a record that is too long. Each has a test that failed first. The same error of a literal in the select list of a subquery of a write is fixed with them.

The third round found no fault in the engine. It found that my new advice on doubled parentheses was worse than the old one.

### Why

SQLite's order of errors is what a caller sees through the count of changes and in a read-only transaction.

### What worked

The third round ran 116 statements with values that are too long against SQLite in both kinds of transaction, and every difference was one that the documents already name.

### What didn't work

To avoid one advice that led to a second refusal, I had written a rule for parentheses inside a call: leave them out. For `randomblob(((1 + 2)) * 3)` that gives `randomblob(1 + 2 * 3)`, which runs and stores 7 bytes and not 9. All three reviewers found it. The advice now says where a pair is needed, and a test follows it for this statement.

The final runs then found what three rounds of the panel and my narrow test runs had not. The error of a literal that is too long now sets the count of changes to 0, and the oracle held the old rule for the other profiles: it does not run such a call in SQLite, and left SQLite's count as it was. `go test -short ./internal/engine/` failed in `TestDifferential` with `SQLite counts 1 changes, and the engine's results 0` for a select after such an insert, in `TestDifferential_plantedBugs/randomServes`, and in `TestEngine_update`, and `TestSequences` of the drivercheck still expected `numbered parameter` without its advice. The oracle now requires the count of 0 for a literal and the old count for an argument, and the error of the write in a read-only transaction. Until then I had run only the shard of my own profile after a change that every profile meets.

`valuesRecomputed` failed at 1,000 seeds, where 100 had passed: in seed 1821 the bug computes a key again, and a later commit deletes the row of the key of the log, so the replay stops with `the log is broken: it deletes a row of the table "w" that is not there`. The seed passes without the bug. That symptom and its twin for a change of some columns are now among those that the bug may show.

After the oracle changed for every profile, I ran every profile with `-sequences 400`. `inserts` failed with `insertrows_test.go:572: "InSeRT ... typeof(((excluded.\"1\" * ?) * ?)) = 'real' returning 1": SQLite gives 18/18: string or blob too big`, from a query of the test itself. The archive of `main` at 40f0cdd7 fails with the same statement on this machine, and the nightly passed on Linux with that code, so it is not from this work, and I left it.

One finding of the third round did not hold: the model does not descend into an `or` in the `where` of `do update`, but s4ql refuses `or` there. The test that I wrote for it failed with that refusal, and I took both back.

### What I learned

Advice that is refused again costs an agent one more try. Advice that runs and stores another value costs the data. So the vaguer advice was the better one until the exact one was right.

### What was tricky

Leaving out the parenthesis after a minus sign can also start a comment, as in `-(-- a comment`, because a comment is not a token.

### What warrants review

`insteadInValues` in `/internal/sql/stmt/recognize.go`, and `checkValueLength` and `literalTooBig` in `/internal/engine/errors.go`.

### Future work

An update whose subquery passes the spool limit while the statement is built leaves the count of changes, where one that passes it later sets it to 0. SQLite has no such limit, so there is no answer to follow, and it was so before this work.

## Step 5: Merge with `case` and `coalesce`

`main` had gained `count(distinct x)`, `case`, `coalesce`, `ifnull`, `nullif`, and `iif` since the branch began. `values` and `set` read a value with the same `recognizer.setValue`, so the new forms run in `values` without more code.

### What worked

Drawing them in the profile would have moved every seed of `valuesexprs`, whose planted bugs had been run at 1,000 seeds. So `TestEngine_valuesChoices` compares them with SQLite instead, by hand and over 432 drawn inserts, with defaults that choose, `excluded`, transactions, and a replay. A run of 1,800 such inserts in scratch found no value that differs.

### What didn't work

Following the advice of each refusal of parentheses, over 20,000 drawn values, found one that changed the value. `case when 1 = 2 and (1 = 2 or 1 = 1) then 4 else 5 end` was told to leave the parentheses out, and without them the `or` takes the `and` beside it. It now says to write a `when` for each side.

### What was tricky

Two rows of the profile `time` moved in `TestGenerated`, although its new text is refused as the old one was. The clock of a pair there is seeded by the text of each statement.
