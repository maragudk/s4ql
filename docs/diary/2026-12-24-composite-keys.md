# Diary: Primary keys of several columns

A table's primary key is one column. This task builds `primary key (a, b)`: the declaration, writes, upserts, access, joins, and everything else that takes a key, with generated checks and planted bugs.

## Step 1: The brief and the design

**Author:** composite keys builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-composite-keys/brief.md and carry it out.

The brief:

> # Brief: primary keys of several columns
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/composite-keys`, on the branch `composite-keys`, new from `main` at f1e0ae77. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/composite-keys/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/schema.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`keys`) **in slot 33 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: primary keys of several columns
>
> Today a table's primary key is one column; `primary key (a, b)` and `on conflict (a, b)` are refused. Markus decided on 2026-12-23 that keys of several columns are built (`docs/todo/schema.md`): 15 of 24 sampled applications declare one. Read `docs/research/unique-2026-12-23.md` in full, above all its section on keys of several columns: it measured SQLite, read s4ql's code, and proposes the design and the order of steps; it found that **the commit format and the storage core already support such keys, and that keys have no byte encoding of their own (SQLite orders them), so only the engine and the statement pass change**. Check both findings against the code before you rely on them, and say at the top of your report if either is wrong: a change to a storage format is then a question for the lead, asked before you make it. `unique` constraints are a later step by another builder: build nothing of them, but leave what the study says they share (how a set of columns is declared and looked up) in a shape they can use.
>
> 1. **The schema:** `primary key (a, b, ...)` as a table constraint in `create table`, with SQLite's rules, measured with the pinned 3.54.1: the order of the key's columns against the order of the table's columns, the types allowed, NULL in a key column of a `without rowid` table (`not null` implied), a column named twice, a key column that does not exist, both a column-level and a table-level key. `desc` in a key is refused with the rewrite, as the study recommends.
> 2. **Writes:** `insert` (one row and several), `update` including one that changes a key column, `delete`, and upserts with `on conflict (a, b)`: the target naming the key's columns in another order, a subset, or other columns (measure SQLite; its answer or a refusal with the rewrite), `do nothing`, `do update` with `excluded`. Errors as SQLite's, with its texts (`UNIQUE constraint failed: t.a, t.b`).
> 3. **Reads and access:** equality on all key columns finds one row; equality on a leading part, alone or with a range on the next column, reads a range in key order; `order by a, b` by the key (and its reverse) needs no sort where the existing rules for one column say so; `limit` with a total order by the whole key; `in` lists on the last column or on all (decide by the existing rule of `docs/todo/in-list.md`; what does not serve stays a filter). What cannot use the key is a filter or a scan, by the existing rules. Named indexes on tables with such a key, and their order with the key as tie-breaker.
> 4. **Joins:** a lookup of a join on all key columns or on a leading part, from columns of earlier tables and constants, for two tables and for more (joins of three or more tables are on `main` or about to be: merge `main` if they land while you work, and say so).
> 5. **Everything that takes a key today** must take a key of several columns or refuse with a rewrite: `group by` the key, `select distinct` (its rule "primary keys make a `limit` total"), `count(distinct ...)`, subqueries, the replay of the log, the simulation's model of a table, the driver. Search the code for every place that assumes one key column and list in the report what you changed and what you refused.
> 6. **Planted bugs** include: the key's columns compared in the table's order instead of the key's; a row found by the first column alone; a range over the leading part reading past its end; the upsert's conflict found on one column; an update of one key column leaving the old row; the replay ordering rows by the first column; a join's lookup on a leading part treated as unique; NULL accepted in a key column.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `keys` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/schema.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-composite-keys/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Build the declaration of a key of several columns and make everything that takes a key take a list, with the checks that the last features had, in slot 33 of the profiles.

**Inferred intent:** 15 of 24 sampled applications declare such a key, so their schemas should run. Trust in the answers comes first, so the checks are most of the work.

### What I did

The statement pass reads `primary key (a, b)` after the columns into `stmt.CreateTable.PrimaryKey`. In `/internal/engine`, the plan, the access, the insert, the update, the upsert, and `RETURNING *` hold the key as a list of positions in key order. A join looks up its inner table by the first columns of the key. `totalOrder` names the columns that an `order by` lacks. The core and the formats needed no change but a planted bug of the replay.

The checks are the profile `keys` in `/internal/sql/stmt/stmttest/keys.go`, nine planted bugs in `/internal/engine/bugs.go` and the core, `/internal/engine/keys_test.go`, and a test through the driver in `/conn_test.go`.

### Why

The study had found that the core and the commit format hold such keys, and that SQLite orders them, so the work was in the pass, the engine, and the checks.

### What worked

A search of my own, not committed, ran the generator's statements with different odds, and later 60,000 statements at seeds that no test uses, with no difference. Two reviewers ran searches of their own, about 59,000 statements and 208,858 comparisons, with none either. The rules of access, of `delivers`, and of DISTINCT already took a list, so they needed no new rule.

### What didn't work

- The first oracle check, a SQLite that fails every statement with a key of several columns, panicked in the harness, whose own `select count(*)` it broke. Two overlays, one that fails the reads and one that fails the writes, were reported as they should be.
- `keyFirstFinds` and `keyLookupUnique` were found by a violation that their lists did not have: a left join that loses its match gives a row of NULLs, and a `where` on that NULL then lets a row too many through. The list now has that symptom for a left join only.

### What I learned

The names of a table constraint must stay as they are written, since SQLite's error for a column that does not exist depends on whether the name has quotes.

### What was tricky

`stmttest.Slots` is 32, so slot 33 has no seeds under it. The seeds from `1<<62` up are those of the later slots, so that no other profile's seeds move.

### What warrants review

`totalOrder` in `/internal/engine/total.go`, `keyColumns` in `/internal/sql/stmt/recognize.go`, `sameColumns` in `/internal/engine/upsert.go`, and the lists of accepted symptoms at the end of the bugs in `/internal/engine/simulation_test.go`.

### Future work

`unique (a, b)` can use `keyColumns`, `sameColumns`, and `valuesAt`. Lookups by the elements of an `in` on the last column of the key stay open in `/docs/todo/in-list.md`.

## Step 2: The merge of `main` and the reviews

**Author:** composite keys builder

### Prompt Context

**Verbatim prompt:** the brief of step 1.
**Interpretation:** Take in what landed on `main` meanwhile, have three model families review the branch, and fix what is right.
**Inferred intent:** The branch merges without surprises, and its refusals can be followed literally.

### What I did

I merged `main` with joins of three or more tables (#384) and #386. The profile then draws a join of all three of its tables one time in three, and the planted bug `keyLookupUnique` went into the chain of loops.

Three rounds of `fabrik:code-review` followed, of the whole branch and then of the fixes of each round: codex on `gpt-6.3-astra` and Claude on Opus each time. Gemini could not take part, so a second Opus reviewer stood in for it.

### Why

The brief asks for another round whenever the engine's code changes after one.

### What worked

The reviewers followed the advice of each refusal and pasted it into a longer statement. That found what my tests, which followed each piece of advice alone, had not.

### What didn't work

- agy failed with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`, with a reset in 132 hours.
- All three reviewers of the first round reported that `TestEquivalent` failed: nine entries of `/internal/sql/mutation/equivalent.txt` named expressions that the branch had rewritten. Seven have a successor. The two on `NOT NULL` are not equivalent any more, since the check of a key's column now stands before that of `Nullable`, so they are gone.
- The advice of a `limit` named a column that an alias of the select list hides, as in `select v as b from t order by a limit 1`, and following it gave the same refusal again. It now writes `t.b`.
- My first rewrite of a row value before `in` had no parentheses around the `or`. In `v = 4 and (a, b) in (...)` it ran and found other rows. This was the one serious finding, and it was in a fix of the first round.
- The first message for `collate` told `collate nocase` to leave `collate binary` out, and the one for `on conflict replace` could not be followed by a table whose every column is in the key.
- The next message for `collate nocase` said to store `lower(a)`, which an `insert` refuses. A test now creates the table with the clause in SQLite and with the rewrite in s4ql, and compares the rows.
- Two rows of `conditional` and one of `all/aggregates` in `/internal/engine/testdata/reached` moved in the recount. The counts depend on the directions that a run draws: two runs of the shard of `conditional` alone gave 19 and 21 where the file has 22. I put the numbers of `main` back.

### What I learned

Advice is pasted into the place of what it replaces, so an `or` in it needs its own parentheses, and a test of it needs a second condition beside it.

### What was tricky

A chain of joins can hide a wrong lookup in the middle: the next join drops the row, the answer is right, and only `statement.join.table_lookups` or `statement.join.unmatched` differs from the model. The accepted symptoms of the bugs that find other rows have both now.

### What warrants review

`hides` in `/internal/engine/total.go`, and `orderRuleOf` in `/internal/sql/stmt/stmttest/rule.go`, which has the same rule for the tests. The advice in the table of `/internal/sql/stmt/README.md`.

### Future work

`on conflict replace` and `collate nocase` as constraints of a column still get a bare message, as before.

## Step 3: The merge with expressions in `values` and in `returning`

**Author:** sub-agent of the lead

### Prompt Context

**Verbatim prompt (excerpt):** "Merge `origin/main` (say which commit), resolve. [...] Computed value as key column's value [...] `COLLATE NOCASE`'s advice \"can become shorter\". If #389 is in: `returning a, b, a || b` for writes on such tables, and `update` of a key column with `returning`"
**Interpretation:** Take in #389 and what came before it, and check the features that the branch has never met.
**Inferred intent:** A key of several columns works with every feature that landed beside it.

### What I did

I merged `main` at 7ef50937 and then at a1ecb239, which landed meanwhile. `TestEngine_computedKeyOfSeveralColumns` and `TestEngine_returningWithKeyOfSeveralColumns` are new. The advice for `collate nocase` says `lower(?)` now, which `values` takes.

A search outside the tree ran generated statements over tables with keys of two and three columns against SQLite: computed keys, upserts, `returning` with expressions, `in`, `or`, `case`, `count(distinct a)`, and joins of three tables. After each sequence it compared the table after a replay of the log with the live one and with SQLite's.

### Why

The profile `keys` has no expressions in `values` or in `returning`, so nothing generated met them with such a key.

### What worked

The search found no other rows and no other table than SQLite's in 1,300 sequences of 24 statements. With each of the planted bugs `keyTableOrder`, `keyFirstFinds`, `keyRangePast`, `keyConflictFirst`, `keyPartKept`, `keyLookupUnique`, `keyDistinctPart`, and `replayFirstColumn`, it did.

### What didn't work

- The search reported other counts of changes at first. They came after a statement that s4ql had refused and SQLite had run, where the count of s4ql stays, as [the notes on the select list](../todo/select-list.md) say. It compares the count only after statements that both ran now.
- The search does not see `keyNullTaken`. The simulation does.
- Four rows of `conditional` and `time` in `/internal/engine/testdata/reached/TestDifferential.tsv` moved by one or two in the recount, as in step 2. I put the numbers of `main` back.

### What I learned

Under the address sanitizer, which runs no crashes, `keyFirstFinds` is found by its own violation in 5 of 100 seeds, the fewest of the nine bugs. The floor is 2, so the bugs stay in the default environment.

### What was tricky

An insert computes the parts of `returning` without a column before it looks for the key, and an update gives `returning` the row with its new key.

### What warrants review

The condition of the planted bug `uniqueFirst` in `insert.check`, which now asks for every column of the key.

### Future work

None.
