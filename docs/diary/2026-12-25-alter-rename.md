# Diary: `alter table ... rename column` and `rename to`

Both renames are refused today. This task builds them: two changes of a commit object, the order of the schema changes in a commit, SQLite's own `alter table` on the cache, and generated checks that replay every sequence. The design is in `/docs/research/alter-rename-drop-2026-12-25.md`.

## Step 1: The brief

**Author:** alter-rename builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alter-rename/brief.md and carry it out.

The brief:

> # Brief: alter table rename column and rename to
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/alter-rename`, on the branch `alter-rename`, new from `main` at 3b6b9e33. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/alter-rename/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/schema.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`alterrename`) **in slot 56 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: `alter table ... rename column` and `alter table ... rename to`
>
> Markus decided on 2026-12-25 that these run (and `drop column`, which another builder builds in parallel on the branch `alter-drop`: do not build it). Read `docs/research/alter-rename-drop-2026-12-25.md` in full: it is the design (what each statement must update: indexes, unique sets, defaults stored as trees, foreign keys of this and of other tables, which landed today in #406; what SQLite refuses; the order of changes in a commit), and check its claims. The spec now says: "A commit object records results, not statements: the rows a commit inserted or changed and the keys of the rows it deleted, as the net effect of the commit, and its schema changes in the order in which they were made." So a commit keeps its schema changes in the order executed (the study's commit order: dropped indexes, schema changes as executed, rows, created indexes: confirm against the code and the foreign-keys work), and replay applies them in that order. "Replaying the log applies these results and does not run SQL": the cache may use SQLite's own `alter table` as the study proposes, as an implementation detail, if replay stays exact.
>
> - **Rules:** SQLite's answer or an error; strict where SQLite has quirks (AGENTS.md "When a function or form has quirks, be strict and refuse"): a rename that SQLite's legacy modes would treat differently, a rename to a name differing only in case, to a keyword, of a column of a primary key or a unique set or a foreign key (runs, with every reference updated, or refused with a rewrite: decide each by the study and say), a table renamed while another table references it (the references follow), names that collide with an index. Errors' texts match SQLite's.
> - **In a transaction:** renames beside row changes of the same table in one commit, a rename then a create of the old name, a rename and back, a failing statement between; reads of one's own writes after the rename; prepared statements across a rename (the driver).
> - **Format:** new schema changes in the commit format (formats break freely; older builds refuse by the existing rule; no upgrade code); the cache layout rises if needed. Say what changes for stored data.
> - **Checks:** a generated profile in a slot of your own drawing sequences of schema changes with rows between, compared across the live writer, replay from empty, a warm cache, and SQLite; the study's model found that applying schema changes without their order failed in 214 of 4,500 databases, 11 silently: make that a planted bug (order lost), with: a rename not applied to an index, to a unique set, to a default tree, to a foreign key of another table; a rename applied twice on replay; the old name still readable. A search of your own of a few hundred statements against SQLite.
> - **Coordinate:** `alter-drop` changes the same files (the commit format's schema changes, replay, the recognizer for `alter table`). Keep the shared plumbing minimal and say in your report what it is, so that the second branch to land can merge.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `alterrename` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini is cancelled: do not start the agy reviewer. The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex). Say in the report which ran on which commit.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/schema.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-alter-rename/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

A message of the lead while the code was read:

> Lead here: the machine is overloaded (load near 80 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report.

**Interpretation:** Build two forms of `alter table` through every layer, and first the order of schema changes in a commit object that they need. The runs of whole suites go to CI through a draft pull request.

**Inferred intent:** Migrations rename columns and tables. A commit that is acknowledged and does not replay, or replays to another schema, loses the database, so the replay is what has to be trusted.

### What I did

Read the brief, the study, the spec, the storage core, and the diary of `add column`, and copied the brief here.

### Why

The diary holds the requirements that the later steps are measured by.

### What worked

The study had measured SQLite's errors and modelled the order of the changes, so little of the behaviour was left to decide.

### What didn't work

Nothing failed in this step.

### What I learned

Today's commit object merges an added column into the `CreateTable` of a table that the transaction made, and writes the changes of each table together. Neither survives a rename.

### What was tricky

Nothing yet.

### What warrants review

Whether the brief is carried out point by point, in the steps below.

### Future work

None from this step.

## Step 2: The format, the core, and the statements

**Author:** alter-rename builder

### Prompt Context

**Verbatim prompt:** The brief of step 1.
**Interpretation:** Build the renames from the commit format up.
**Inferred intent:** A log that says what was renamed, and that every replay understands in one way.

### What I did

`s4qlpb.RenameColumn` and `s4qlpb.RenameTable` are members 8 and 9 of the change of a commit object. `/internal/core/tx.go` keeps the changes of the schema in one list in the order made (`Tx.schema`), where it grouped them by table before. `/internal/core/rename.go` runs SQLite's own `alter table` on the cache, in the transaction and at replay, and checks the text that SQLite then keeps. The pass, the plan, the operators, the errors, the event, and the simulator's box of supported statements follow.

### Why

An exchange of two names through a third, and a new table under the old name of another, mean something only in one order over all tables.

### What worked

The records of the changed rows live in temporary tables that belong to an entry and not to a name, so a rename moves the entry and no row.

### What didn't work

The new order made a hole that I found by reasoning: a table that is created and dropped in one transaction left nothing in the commit, but `alter table old add column c int references new (k)` between the two stays in it, also where `old` is dropped later. The replay would have stopped with a log that is broken. `Tx.namedByOthers` keeps the create and the drop then, and a test has the case.

### What I learned

SQLite rewrites the text of every table that references a renamed one also while foreign keys are off, unless `legacy_alter_table` is on. So the replay, which runs without enforcement, gets the same text as the live transaction.

### What was tricky

SQLite gives the error of a duplicate column when it steps the statement, after the read-only error, and names the later of the two columns in table order. The error of a missing column comes at prepare.

### What warrants review

`Tx.schema` and the order of a commit object in `/internal/core/tx.go`, and `conn.renamed` in `/internal/core/rename.go`.

### Future work

`drop column`, on the branch `alter-drop`, takes member 10 and the same list.

## Step 3: The profile, the planted bugs, and the driver

**Author:** alter-rename builder

### Prompt Context

**Verbatim prompt:** The brief of step 1. Then, from the lead: "the machine is overloaded (load near 80 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report." And: "#414 moved the engine simulation schedule: when you merge origin/main, recount with S4QL_RECOUNT=1 go test -run "^TestSimulation$" ./internal/engine/".
**Interpretation:** Generated checks for the renames in all four generated tests, and permanent planted bugs that they find.
**Inferred intent:** Trust that does not rest on the hand-written cases.

### What I did

`renameSequence` in `/internal/sql/stmt/stmttest/renames.go` draws the profile `alterrename` in slot 56, and `RuleOfRename` in `renamemodel.go` is the model. `/internal/engine/rename_test.go` judges a rename in the differential tests and in the simulation, `/internal/sqlite/crosscheck/drivercheck/renames_test.go` counts it in the driver check, and `TestRename` in `/conn_test.go` runs prepared statements across renames. Eleven bugs are planted, seven in the core and four in the engine.

### Why

Names stand in the key, indexes, unique sets, defaults, and foreign keys of several tables, so one wrong name shows only in a statement that uses that role later.

### What worked

The planted bugs measured the generator. The first version found `schemaPerTable`, `renamedIndexLost`, `renamedUniqueLost`, and `renamedDefaultLost` in 0 of 40 seeds.

### What didn't work

- The profile found a fault of mine: `no such column: "b"` had no offset, and SQLite gives that of the name.
- The exchange of two names used `between` as the third name, a keyword, so SQLite and s4ql both gave `near "between": syntax error` and agreed. A tally of the outcomes showed it, and not a failure. It is `middle` now.
- In the simulation most statements met `no such table`, since the instance without the lease refused the setup. One call in ten now creates the tables again.
- One seed failed without a bug: `the statement 71 of the transaction 16, whose net effect is nothing, is in commit 6`. The transaction created `c` and renamed it to `E`, and the check looked for `c` alone.
- The profile `addcolumn` drew the two renames as refused forms. It draws two others that are still refused, so its digest moved from `cb062bc21077a311` to `5ba2c0f551ad0205`.

### What I learned

A generated check that agrees with SQLite on an error can hide that the feature never ran. The counts of kinds are what shows it.

### What was tricky

The event of a statement in a text of several is not kept by the simulation, so `run.logged` keeps it for a rename.

### What warrants review

The accepted symptoms of the planted bugs in `/internal/engine/simulation_test.go`.

### Future work

The simulation of the core draws no rename.

## Step 4: Self-review, and what it changed

**Author:** alter-rename builder

### Prompt Context

**Verbatim prompt:** The brief of step 1, and then from the lead: "codex usage ran out for a while today and has been refilled. If your codex reviewer failed or returned nothing in a review round, run it again before you report; say in your report which commits both families reviewed." And: "do NOT merge main or recount now unless you are about to report. Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it."
**Interpretation:** Review with one Claude reviewer on Opus and one of codex, answer what they find, review the answers too, and leave the recount to the end.
**Inferred intent:** Independent eyes on the feature, without a machine that stands still.

### What I did

Five rounds of the panel, each after the first over what had changed since: `0daed387`, `c24b67db`, `b91e8d83`, `51a25356`, and the commit before the merge of `main`. Then a search of my own, a scratch generator that asks SQLite for the schema before each statement and writes names with and without quotes, keywords among them: 500 sequences, 29,145 statements, 11,557 of them renames, with the state, the indexes, and a restart on an old and on an empty cache compared. In `/internal/core/tx.go`, `Tx.pruneSchema` took the place of a check at each drop, and `/internal/sql/stmt/recognize.go` refuses five keywords.

### Why

The profile writes only names that I thought of, and the reviewers and the search do not.

### What worked

The first codex review found a real difference that no check of mine drew: `alter table t rename a to current_time` succeeds in s4ql where SQLite gives `error in index i after rename: non-deterministic functions prohibited in index expressions`. SQLite writes a bare new name where the old one was bare. A script over the 147 keywords of SQLite named the five that matter: `cast`, `raise`, `current_date`, `current_time`, and `current_timestamp`.

### What didn't work

- `Tx.namedByOthers` kept a table that the transaction created and dropped when an earlier table had referenced itself by the same name, so a transaction without an effect made a commit. The model of the test had the same rule, so the random test could not see it.
- `Conn.writeIn` copies the planted bugs group by group, and I had not added the renames. In an explicit transaction the four bugs of the engine did nothing, which is why `renamedIndexLost` was found in 3 of 100 seeds. With that and `renameSequence.alone`, 58 to 88 of 100 find each.
- CI failed on `TestDifferential` for `addcolumn`: `addcolumn reaches "reached: addcolumn: refused: make the table under the new name" 0 times, and at least 8 were expected`. The kind has the name of the advice, and I had changed that with the form. The counts are the same under the new names.
- CI failed on `TestEquivalent` with `no such mutant: internal/core/tx.go Tx.touch condition: e.created != nil => false`, and on `TestHuntLog_contents`, which expected `drop t` alone where the commit now has `add t.a; drop t`.
- My first bound for names under a lowered length limit counted the text of 3.54.1. A reviewer read the source of 3.55.0, whose one `update` has each name four times beside 698 bytes, and showed that the bound would be wrong after the next move of the pin.
- The answer to that said `the rename of the table X or of a column of it` where only the first is refused, and forgot the digits of a length in the statement. Both reviewers of the last round saw the first, and codex the second. What followed that round are messages, 20 bytes more in the bound, and tests.
- The nightly's 400 sequences failed in 2 of 1,200, where the 40 of CI pass: `not supported ("s4ql: not supported: an integer literal for the column E.u of type TEXT" at 0)` against SQLite's `19/3091: cannot store TEXT value in INT column E.n`. s4ql was right. The profile keeps the classes of the places in its tables of five columns the same, so that a value fits also where a name has moved, and `add column` gave `p`, which has four, a fifth. It now adds two.
- At 1,000 seeds, three planted bugs were found by symptoms that 100 seeds had not shown: a foreign key whose column the replay does not have, a temporary table with another number of columns, and a renamed column of a table that is not there. Each is the bug's own.
- The answer to the fourth round had a wording for a column of a table whose name is too long for any rename. A test for it could not make the table: `18/18: string or blob too big` at the lowest limit, 1,000 bytes. The wording is gone.

### What I learned

A planted bug that is found rarely says as much about how it is planted as about the generator.

### What was tricky

The pruning has to follow what stays, not what references what: two dropped tables can name each other.

### What warrants review

`Tx.pruneSchema`, and `renameTooBig` in `/internal/engine/errors.go` once the pin is at 3.55.0.

### Future work

None beyond the open points in `/docs/todo/schema.md`.

## Step 5: Merge `main` with the JSON reads, and recount

**Author:** alter-rename builder

### Prompt Context

**Verbatim prompt:** "Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it."
**Interpretation:** Take the profile `json` in beside `alterrename`, count the simulation again alone, and show what moved.
**Inferred intent:** A branch that merges cleanly, with counts that nobody has to doubt.

### What I did

I took the side of `main` in each of the 15 files with conflicts and put mine after `json`. The rows of the differentials and of the driver's check were joined by a script, and `S4QL_RECOUNT=1 go test -run "^TestSimulation$" ./internal/engine/` wrote those of the simulation in 13.5 minutes.

### Why

Every conflict was between two profiles that both come last in the list.

### What worked

A script compares every row under `testdata/reached` with that of `main`. Besides the rows of `alterrename` and the sums of the default and the hammer environment, it found the two kinds of `addcolumn` that have the name of an advice, with the same counts, and `create tables with a default in the log`, up to 4 lower for `addcolumn` and 1 for `foreignkeys`: a table that is created and altered in one commit is now listed as created, and its later column as added.

### What didn't work

The nightly, started on the branch, showed that the planted bug `addedAfterRows` had grown with the new order of the changes: it moved every added column behind all creations, also of a table without changed rows, and one seed of the core found it by `and the caller made changes with the net effect`. It keeps to tables with changed rows now, and 505 of 1,000 seeds of the core and 422 of the engine find it, all by its own symptom. The other failures of that run are the same on `main`, by a replay of each. I cancelled the rest of the run when the lead said that the runners are the bottleneck; ten of the eleven planted bugs of the renames had finished, and the last ran locally.

Nine sums differ by 1 or 2 from the sum of their parts, since a kind that a profile reaches fewer than three times has no row.

### What I learned

The conflicts are all in lists that every profile has to add itself to, about fifteen places.

### What was tricky

Nothing.

### What warrants review

The floors of `alterrename` in `/internal/engine/testdata/reached/TestSimulation.kinds`.

### Future work

None.
