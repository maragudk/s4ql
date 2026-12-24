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
