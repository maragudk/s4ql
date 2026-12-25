# Diary: `alter table ... add column`

Every `alter table` is refused today. This task builds `add column`: one change in the commit object that lists no rows, SQLite's own `alter table` on the cache, refusals of the other forms that name their rewrites, and generated checks that do not trust SQLite's padding of old rows on both sides.

## Step 1: The brief

**Author:** add-column builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-add-column/brief.md and carry it out.

The brief:

> # Brief: `alter table ... add column`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/add-column`, on the branch `add-column`, new from `main` at a1ecb239. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/add-column/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/schema.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`addcolumn`) **in slot 36 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: `alter table ... add column`
>
> Every `alter table` is refused today. Markus decided on 2026-12-23 that `add column` is built and that every other `alter table` form stays refused with its rewrite named (`docs/todo/schema.md`); 18 of 24 sampled applications use it, in migrations. Read `docs/research/add-column-2026-12-23.md` in full first: it read s4ql's code, measured SQLite, studied other engines and their bugs, and proposes the design and the order of steps. On 2026-12-24 Markus agreed to its two points of format: **existing rows take the new column's default by implication of the schema change, without any commit listing their values, and that default is a constant fixed when the column is added.** Check the study's claims about the code before you rely on them, and say at the top of your report where one is wrong.
>
> 1. **The statement:** `alter table t add [column] c type [not null] [default ...]`, with SQLite's restrictions, measured with the pinned 3.54.1, and its error texts: no `primary key`, no `unique` (refused with the rewrite `create unique index` once that exists; until then name what runs), `not null` only with a non-NULL default, a default of `current_timestamp` or of an expression in parentheses on a table with rows (SQLite's error), a column that exists, a table that does not, a table with indexes. The column's position in `select *` and in `insert` without a column list.
> 2. **The commit and the format:** one new change, `AddColumn` (table and column, with its type, `not null`, and constant default), no rows repeated; within a table it comes before the commit's deletes and upserts, created indexes stay last. Formats break freely: raise the version where one exists, no migration, and an older s4ql refuses a log from its first `add column` on with the error that is there for an unknown change (show it by test). No schema versions, column ids, or intermediate states: one writer, and a stale instance's swap fails.
> 3. **Existing rows and the cache:** the live transaction and the replay both run SQLite's own `alter table ... add column` on the cache; **replay computes nothing** (a default that reads the clock or draws is refused by SQLite on a table with rows; on an empty table decide by the study and say what a later replay does). Show that the table text the cache then holds is exactly what the storage core expects, also after a checkpoint and a rebuild of the cache from the log.
> 4. **The trap the study found, decided by the lead:** refuse, with the rewrite, a transaction that empties a table and then adds a `not null` column without a default, or one with an expression default, in the same transaction: SQLite accepts it on the now empty table, but the commit records the column before the deletes, and its replay would meet rows. The message says to add the column in a transaction of its own or to give it a constant default. Find by search whether other sequences in one transaction (create and add, add and drop the table, add twice, add then insert then roll back, add after writes to the same table) can make a commit that does not replay, and close each.
> 5. **Beside other work:** a statement prepared before the change (what `database/sql` and the driver do, as for `create index` today); a reader on another instance that replays the change while it reads; a write transaction that began before another instance's `add column` (its swap fails: show it). In a transaction: rolled back, and after writes in the same transaction.
> 6. **The other forms** (`rename to`, `rename column`, `drop column`, `alter column`) stay refused, each naming the multi-statement rewrite that the study gives, and a test follows each rewrite to the same table as SQLite's own form gives.
> 7. **Checks:** the differential tests pad rows on both sides with SQLite, so they cannot see a wrong default; the study asks for a model in Go and a twin table (the same rows in a table created with the column from the start) to check what old rows read. Replay across the change after every sequence. Planted bugs include: old rows reading NULL in place of the default; the default computed again at replay; `AddColumn` applied after the commit's upserts; the column appended in another position; a row written by position read with the schema of another point in the log; `not null` not enforced for rows written after the change; the stale writer's commit accepted.
> 8. **Telemetry:** decide with the observability skill; keep it small.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `addcolumn` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini's quota is spent until 29 December: do not start the agy reviewer; run a second, independent OpenAI reviewer (codex) in its place, with another focus than the first (one on correctness against SQLite, one on the tests and the oracle), and say so in the report.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/schema.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-add-column/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Build one form of `alter table` through every layer (format, storage core, statement pass, engine, generated checks), with the design of `docs/research/add-column-2026-12-23.md`, and close every sequence in one transaction whose commit would not replay.

**Inferred intent:** 18 of 24 sampled applications use `add column` in migrations. A commit that is acknowledged and cannot be replayed loses the database, so the replay is what has to be trusted.

### What I did

Read the brief, the study, and the spec, and copied the brief here.

### Why

The diary holds the requirements that the later steps are measured by.

### What worked

The study had already measured SQLite's errors and their order, so little of the behaviour was left to decide.

### What didn't work

Nothing failed in this step.

### What I learned

SQLite pads the rows that are older than a column when it reads them, so a comparison of two databases that both pad would agree on a wrong default.

### What was tricky

Nothing yet.

### What warrants review

Whether the brief is carried out point by point, in the steps below.

### Future work

None from this step.

## Step 2: The format, the storage core, the statement, and the engine

**Author:** add-column builder

### Prompt Context

**Verbatim prompt:** The prompt of step 1.
**Interpretation:** Points 1 to 6 of the brief.
**Inferred intent:** A form that applications use in migrations, whose every acknowledged commit replays.

### What I did

- The format: the change `AddColumn` in `/internal/format`, before the deletes and upserts of its table.
- The core: `core.Tx.AddColumn` in `/internal/core/column.go` runs SQLite's `alter table ... add column` on the cache, and so does the replay in `/internal/core/replay.go`. The text of the cache's table must be the one that the core writes for a table created with the column.
- The statement: `stmt.AddColumn` in `/internal/sql/stmt`, and a refusal for each other form of `alter table` that names its rewrite.
- The engine: `buildAddColumn` in `/internal/engine/operator.go`, with SQLite's errors in SQLite's order.

### Why

One path through SQLite for the live transaction and for the replay leaves nothing for the replay to compute.

### What worked

Running SQLite's own statement on the cache gives the older rows their default without a value in the log.

### What didn't work

The first length check looked only at the statement of the cache. SQLite writes statements of its own around the text of the column, and refuses some that s4ql took, which the first review found. `conn.addColumn` and `columnTooBig` measure those too.

### What I learned

`pragma table_info` and the table's text are both exactly those of a table created with the column, also where the key is a `primary key (a, b)`, before which SQLite puts the column.

### What was tricky

The emptied table. SQLite takes `alter table t add c int not null` after `delete from t`, but the replay adds the column before it deletes the rows. The core tells the two empty tables apart by the state that the transaction began from.

### What warrants review

`Tx.addColumn` and `Tx.widen` in `/internal/core/column.go`: they decide which rows the commit could hold and the replay could not write.

### Future work

The open points are in `/docs/todo/schema.md`.

## Step 3: The generated checks, and the merge of keys of several columns

**Author:** add-column builder

### Prompt Context

**Verbatim prompt:** The prompt of step 1.
**Interpretation:** Point 7 of the brief: a model, a twin table, a profile, and planted bugs.
**Inferred intent:** Checks that do not trust SQLite's padding on both sides.

### What I did

Added the profile `addcolumn`, the model `stmttest.RuleOfAdd`, the twin of the oracle in `/internal/engine/addcolumn_test.go`, and ten planted bugs (four in the engine, six in the core). Merged `main` when keys of several columns landed there, which moved the profile to the last place and its seeds to those of `main`. Ran a search of 1,500 sequences outside the tests: 67,500 statements, 25,788 of them `alter table`, with 2,475 replays that were all equal.

### Why

A twin that is created with every column from the start, and filled again, holds the values that padding would hide.

### What worked

Each planted fault of the oracle's own model was caught by at least one of the three generated tests.

### What didn't work

Runs of the planted bugs at 1,000 seeds stopped at seeds with a true symptom that the list of accepted symptoms lacked, such as

> seed 4611686018427415876 finds the bug by another violation: [the statement 97, "select /* id 97 */  r, s from E where \"s \"\"3\" is null", ...

The added name `"s ""3"` is escaped once or twice in a message, and the pattern took only one form. Each was widened to exactly that symptom.

### What I learned

`TestDifferential` runs no transactions, so it cannot see the refusal of an emptied table. `TestSimulation` and `TestConn_differential` do.

### What was tricky

Conflicts in the numbers that several builders pin: digests of the generator, counts of near misses, and the floors of what the tests reach.

### What warrants review

The accepted symptoms of the ten bugs in `/internal/engine/simulation_test.go`, and the excuses in `/internal/engine/addcolumn_test.go`.

### Future work

None beyond the open points.

## Step 4: The self-review

**Author:** add-column builder

### Prompt Context

**Verbatim prompt:** Lead here, a correction, no reply needed: I was wrong about Gemini. Its quota is still spent (agy answers 429 until 31 December). Review as your brief says: a second, independent OpenAI reviewer in place of Gemini. Carry on.
**Interpretation:** A panel of Claude on Opus and two OpenAI reviewers, one on correctness against SQLite, and one on the tests and the oracle.
**Inferred intent:** Independent readers before the merge, without waiting for Gemini.

### What I did

Ran the panel three times: on the whole branch, on the fixes of the first round, and on the fixes of the second. Then the lead changed the panel to one Claude reviewer on Opus and one OpenAI reviewer, and the two read the fixes of the third round and the merge of `main`. Acted on each finding that held, and recorded the others in `/docs/todo/schema.md`.

### Why

The engine and the core changed after each round.

### What worked

One OpenAI reviewer found, by reading SQLite's `OP_MakeRecord`, a commit that did not replay. SQLite checks the length of a record only when the buffer of the record before it is too small, so an update of two rows took a second one that was a byte too long. The new test failed with

> the instance has stopped: commit object 4c33bc9c84f2dfb7557f2103ea34b3f836acf54a321572c6eee9821c52ae58c5: the log is broken: sqlite: string or blob too big (code 18)

`Tx.widen` now writes each such row by itself, as the replay does.

### What didn't work

My search had not found that fault, since its rows were never within a few bytes of the limit. Two rewrites that the refusal of `unique` named did not run in every case: the first gave each older row the same value, and the second left `not null` without a default on a table with rows.

The first round gave `stmt.AddColumn` the field `SQL`, and `TestGenerate` then failed in the last run of the suites, since the generator's statement had none. I had rerun `TestCheck` after that change and not the whole package.

### What I learned

A check of a limit needs rows on both sides of it, a byte apart, and more than one row in the statement.

### What was tricky

A multi-statement text in the driver's check: the tables that a transaction emptied have to follow a `drop table` within the text.

### What warrants review

After the last review only two comments and the check of the driver changed. The logic of the engine and the core is as the third round read it, beside the merge.

### Future work

An older s4ql can serve from a cache that has the column, which is open in `/docs/todo/schema.md`. `pragma quick_check` swallows a failed read, which step 6 fixes.

## Step 5: The merges of the names of `group by` and `order by`, and of `like`

**Author:** add-column builder

### Prompt Context

**Verbatim prompt:** Lead here, a correction to my last note, no reply needed: the review panel is two reviewers, one Claude sub-agent on Opus and one OpenAI reviewer (codex). No Fable reviewer, no Gemini, no second OpenAI. Carry on.
**Interpretation:** The last round of review has these two readers. `main` had moved in the meantime, so the merge is part of what they read.
**Inferred intent:** A smaller panel, and a branch that merges without work for the lead.

### What I did

Merged `main` at a341b072, resolved six files, counted again what the four generated checks reach, and ran the suites again. `main` then took `like` (334649c2), so I did the same once more, with thirteen files.

### Why

Another builder's work had landed in the same tables of planted bugs, digests, and counts.

### What worked

A script compares each file of counts with that of `main`: only rows of `addcolumn` and the totals over all profiles moved.

### What didn't work

I took `main`'s side of the line of digests, which dropped the digest of my profile, and `TestNewSequence` failed with `Expected "32", but got "31"`.

### What I learned

The counts of a few `listed: a failure at` rows of the profiles `time` and `conditional` differ by one or two between runs of the same code, so a recount moves them without a cause in the change.

### What was tricky

The check of the driver took a table for emptied that a `drop table` through `QueryRow` had removed, since that call ends in `no rows` and counted as failed. The OpenAI reviewer found it.

### What warrants review

The resolutions in `/internal/engine/tx.go` and `/internal/engine/bugs.go`.

### Future work

None beyond the open points.

## Step 6: Stop for a failed read that SQLite does not report

The lead turned down the proposal to accept a failed read of `pragma quick_check`, and asked what seed 383 of the workload `disk-idle` was. The instance now stops for every failed read, write, and sync of its files, whether SQLite reports it or not.

**Author:** disk failure builder

### Prompt Context

**Verbatim prompt:** (excerpt from the lead's brief) "`pragma quick_check`, which SQLite runs after the change [inside `alter table ... add column`], swallows a failed read of the cache, where the spec says a local I/O failure stops the instance. [...] The lead does not accept that proposal as it stands: the spec's rule holds, and the simulation is right to check it. [...] The natural shape: the layer that sees the I/O failure records it, and the statement (or the transaction's end) checks the record and stops the instance even when SQLite returned success. Apply it to the live transaction and to replay. Look for the same hole elsewhere while you are there"
**Interpretation:** Find what seed 383 met, close the hole of the check, and close any other hole of the same kind.
**Inferred intent:** The spec's rule without exceptions, so that the simulation needs no excuses.

### What I did

A backtrace at each failure of the disk in seed 383 showed the failed read under `pagerUndoCallback`, `sqlite3BtreeRollback`, and `sqlite3RollbackAll`, inside `Tx.endForLease`. So the seed met SQLite's rollback, and not the check of an added column. Both are holes of the same kind.

The VFS wrapper of the binding (`/internal/sqlite/tempvfs.h`, `/internal/sqlite/tempfile.h`, and `/internal/sqlite/browser/vfs.js`) now records failures, and `Stmt.Step` fails for one that SQLite did not report. `DB.Begin` and `replay` in the core no longer drop a local failure of their rollback. The three excuses of the simulation and the hook `alter` of the core's options are gone.

### Why

At the step, the failure takes the path that every other I/O error takes, in a transaction, a replay, a read, and a spool, so no statement needs a check of its own.

### What worked

A sweep of one fault over each read, write, truncate, sync, and look at the size of 25 statements showed which ones SQLite is silent about: the added column, the rollback, and `pragma integrity_check`.

### What didn't work

My first run of 1,000 seeds had a filter that matched no subtest, and passed with "no tests to run".

The codex review of the fix did not happen: codex ended twice, the second time after a plainer prompt, with "This content was flagged for possible cybersecurity risk".

### What I learned

The excuses had grown from one place to three, each with its own bookkeeping, for one cause.

### What was tricky

The record is taken when a step gives it. If it stayed, a planted bug that drops a reported error would still stop the instance at the next step, and the simulation would no longer find it.

### What warrants review

`s4ql_file_note` and `s4ql_file_forward` in `/internal/sqlite/tempfile.h`, and `unreported` in `/internal/sqlite/sqlite.go`.

### Future work

An independent review of this step, and the address sanitizer over the binding, which needs CI or Docker.
