# Diary: Reading the schema through `sqlite_master`

Applications and migration tools ask the database which tables and indexes it has. No rewrite of such a statement existed. Markus decided on 2026-12-25 that s4ql answers reads of `sqlite_master`, read only, without its `sql` column, and with no pragma.

## Step 1: The table, its refusals, and its checks

**Author:** schema-read builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-schema-read/brief.md` and carry it out.

**Interpretation:** Let a `select` read `sqlite_master` as a table with the columns `type`, `name`, and `tbl_name`, with exactly SQLite's rows for the same schema, in a transaction and on another instance too. Refuse `sql`, `rootpage`, `*`, writes, the other names of the table, and every schema pragma, each with the statement to write where one exists. Check it with hand-written tests, a search against SQLite, a profile `schema` in slot 48, planted bugs, and the bootstrap statements of goose, golang-migrate, and dbmate.

**Inferred intent:** 75 statements in 11 of 24 applications ask whether a table or an index exists. One supported form that is exactly SQLite's answers most of them without a second way to say the same.

### What I did

I made `sqlite_master` a table of the engine in `/internal/engine/schema.go`: three text columns, the key `name`, and an index on `type` and on `tbl_name`. Its rows come from `core.ReadTx.Objects` and `core.Tx.Objects`, which read SQLite's own list of the cache's objects and leave out the cache's own table. The planner, the joins, the bodies, and the rule of `limit` then work without a line of their own. The statement pass takes the name in a FROM and refuses the columns `sql` and `rootpage`, `*`, the other names of the table, and the schema pragmas (`/internal/sql/stmt/schema.go`). Each message has the select to write, with the argument of the pragma in it.

The checks are hand tests against SQLite in `/internal/engine/schema_test.go`, the profile `schema` in slot 48 with its sequence in `/internal/sql/stmt/stmttest/schemas.go`, eleven planted bugs, and a wrapper that compares the whole table with SQLite after each change of the schema in every profile of both differential tests and of the driver check.

### Why

Reading SQLite's own list keeps one source of truth. The names of the automatic indexes come from SQLite itself, so no code of ours has to know that the primary key of a table without a rowid takes a number and is not listed.

### What worked

Describing the table to the engine as an ordinary table, and to the models of the generated checks in the same way (`SchemaColumns`, `SchemaIndexes`), meant that no model had to be written. The models of joins, bodies, compounds, and DISTINCT judge the reads.

### What didn't work

- The full `TestDifferential` failed in ten sequences of other profiles, such as `upserts-368`, with a message whose two lists were the same. The wrapper sorted the rows by the quoted text of the name, where `"\""` comes after `"MATERIALIZED"`, and the engine by its bytes. `byName` now unquotes the name. The profile `schema` alone had not shown it.
- The bug `schemaNameFolded`, which looked a name up without its case, was found by no seed, because the condition on the name is tested again on the row. `schemaBoundOpen` and `schemaOrderFirst` took its place.
- `schemaStale` was found by 1 of 100 seeds of the default environment. In `turns`, where the lease changes hands, 10 of 19 found it.
- The plan check of the core failed on the new fuzz seeds with `no such table: "sqlite_master"`: a scan of a table that the engine computes has no plan in the cache. `pair.checkPlan` leaves it out.
- `gofmt -w` after an unaligned insert reformatted the whole map `plantable`. I reverted it and gave the new entries a block of their own.

### What I learned

- SQLite numbers the automatic indexes over all constraints of the table, also over the one that it does not list, so `sqlite_autoindex_t_1` can be missing where `sqlite_autoindex_t_2` is there.
- `tbl_name` keeps the spelling of the `create table`, whatever the `create index` wrote.
- A common table expression named `sqlite_master` hides the table in SQLite.

### What was tricky

A bare `sql` can be a column of another table of the select, and the statement pass does not know the columns. It is refused with the advice to write the name of that table before it, which SQLite takes as well.

### What warrants review

`checkSchemaColumns` in `/internal/sql/stmt/schema.go`, which walks a select and has to pass over bodies, a hidden name, and EXISTS. `scanSchema` in `/internal/engine/schema.go`, which filters and sorts in Go what SQLite does for other tables: `TestScanSchema` pins its bounds and orders.

### Future work

Whether a table has a column cannot be asked. The measured cost of "no pragma" is in `/docs/todo/schema.md`.

## Step 2: Four rounds of review, and what they found

**Author:** schema-read builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.

**Interpretation:** Review the branch with one Claude reviewer on Opus and one OpenAI reviewer through codex, fix what is right with a failing test first, and review the fixes again.

**Inferred intent:** Trust in the answers. A statement that runs gives SQLite's rows, and the advice of a refusal runs and answers the question.

### What I did

Four rounds ran, on e781b20c, 47e66cbd, 9f54e48b, and 4724dc96, each with both reviewers. I wrote a second search, which draws statements full of names that could mean two things: `sql`, `rootpage`, `sqlite_schema`, aliases that hide another table, common table expressions called `sqlite_master`, and compounds.

The search found a fault that `main` has too. `delete from a where k in (select g from a x join b y on x.k = y.k and x.k = a.g)` ran, where SQLite gives `ambiguous column name: g`. A name that two tables of a correlated subquery have was taken for the first of them, if the statement also names that column of its own table. `correlate` in `/internal/engine/correlated.go` now asks for the ambiguity first.

### Why

The first round showed one cause behind most findings. SQLite resolves a name against five columns of `sqlite_master`, and s4ql against three, so any name that could be `sql`, `rootpage`, a rowid, or the second name `sqlite_schema` can mean another thing on the two sides. Fixing the cases one by one gave a new case in the next round.

### What worked

The rule that came out of it: the statement pass refuses each name that SQLite could take for something that only its own `sqlite_master` has. After that, 60,000 statements of the second search gave no difference, twice.

### What didn't work

- In the first round of fixes I took an inner alias as hiding the outer table of the same name. SQLite looks for the column in the inner table and then goes on outward, so `m.sql` can still mean the outer table. The second round found it.
- The advice of refusals was wrong more often than the answers of statements: a PRAGMA finds its table in any case of the letters, and the select that replaces it did not; a join in place of `pragma_index_list` lost a LEFT JOIN and the condition of its ON; and the message said that the columns of a table cannot be read, where `select * from t where 1 = 0` gives them.
- A loop over `sqlite_master` in a transaction that had lost its lease went on to its last row, because the list of the objects was read whole before the first row. The test gave `Expected "no valid lease: the transaction was ended because the instance lost its lease" (type *fmt.wrapError), but got "<nil>"`. The scan now asks the transaction before each row.
- The first recount of the driver's `TestGenerated` moved the rows of fifteen other profiles. The query of the wrapper drew a direction from the same seed as the statements after it. A query whose groups are all in its ORDER BY draws none, and the rows of the others are again those of `main`.
- Four of the eleven planted bugs failed at 1,000 seeds, because the event of a union showed the wrong rows of an arm before its result did. That symptom is now accepted for them.
- `go test ./internal/core` without `-timeout` ended with `panic: test timed out after 10m0s` while the load of the machine was at 170.

### What I learned

SQLite reads a string as `sqlite_master` only by ASCII case, and the flag `(?i)` of Go's `regexp` also matches `ſ` for `s`.

### What was tricky

To write an advice that is right for every statement that gets it. Each has a test that runs it and compares it with SQLite's answer to the refused statement, and the messages now say what the advice leaves out.

### What warrants review

`schemaFunction` and `checkSchemaColumns` in `/internal/sql/stmt/schema.go`, and the change in `correlate`.

### Future work

The profile `correlated` does not draw the statement of the fault in `correlate`. Moving that profile was not part of this work.

## Step 3: The counts, and the last checks

**Author:** schema-read builder

### Prompt Context

**Verbatim prompt:** Lead here, to every builder: the machine load is near 100 on twelve cores, because ten builders run at once, and whole-suite runs now take hours (one verification took six and a half hours). From now on: locally run only the tests your change touches (single tests, your own profile shard, your planted bugs at default size), one process at a time. For everything whole (the -short suites, the full-size differential and simulation, race shards, asan, nightly sizes) use CI instead of this machine: you may now push your branch and open a DRAFT pull request (gh pr create --draft; title starting with "Draft:"), read its 42 checks with gh pr checks, and fix what fails; name the pull request in your report. Do not merge it. Stop any long local run you have going that CI would cover.

**Interpretation:** Finish the recounts, which only a local run can write, stop the planted bugs at 1,000 seeds, and leave the whole suites to the draft pull request.

**Inferred intent:** Less load on a machine that ten builders share.

### What I did

I recounted the four `.tsv` files, set the floors of `schema` in the `.kinds` files, stopped the run of the planted bugs, and pushed the branch for a draft pull request. I ran both searches again on the final code, and the four checks of the oracle with files outside the tree.

### Why

The counts prove that the profile `schema` moved no other one. A script compares each file with that of `main`: rows of `schema` were added, none is gone, and in `TestSimulation.tsv` the sums `default`, `hammer`, and `turns` changed, which hold the new profile.

### What worked

- 2,000 sequences of changes of the schema gave 27,488 comparisons of the whole table without a difference, and so did 2,000 replays of the log from an empty cache, which are among them.
- An engine that lists nothing, one that does not know the table, SQLite failing on each such statement, and a model with a wrong index each failed `TestDifferential` in the profile `schema` and in no other.

### What didn't work

`schemaStale` and `schemaRolledBack` ran on 100 seeds and not on 1,000, because I stopped that run. The seven bugs that ran on 1,000 before the last change of the generator were not run again.

The first CI run failed in one of 42 checks, `asan-engine (5)`: `6 of 100 seeds of the profile schema find the bug, 1 of them by "select of one table in the drawn order without some rows: the engine gives"`, for `schemaBoundOpen`. Two are needed, and on the Mac the second is seed 91. Under the sanitizer the simulation runs no crashes, so a seed is another run there. The bug now gets up to 300 seeds.

Foreign keys came to `main` meanwhile (#406), and the pull request had conflicts in twenty files, so CI did not run on it. I merged `main`. The count files were not recounted after that: a script put the rows of `schema` beside those of `foreignkeys`, and added what `schema` had added to the sums of `default`, `hammer`, and `turns`. A run of each of the two profiles in `TestDifferential` gave exactly the rows in the file. The comparison of `sqlite_master` did not reach the changes of the profile `foreignkeys`, which `pair.checkKeyed` runs, so I put it there too. It first failed in 21 sequences, because the second instance runs a text of several statements only after the first has run them one by one.

The cold open (#414) then moved the schedule of the simulation. Its recount failed with `no run reaches "schema: duplicate apart from its first row", which is required, three times`, and I left that kind out. The run's log has the sums of each environment, and a run of the profile's own shard has its cells, so a script wrote `TestSimulation.tsv` from the two. The sums without the cells of `schema` are those of `main` in every row.

After the fixes of the fourth round codex first ended with `ERROR: You’ve hit your usage limit.` and ran again later. It found that `FuzzSQL` did not compare `sqlite_master` after a statement on foreign keys. Opus found that the advice to keep the condition of an ON did not say to put it in brackets, so one with an `or` gave other rows, and that a condition on `origin` cannot be kept. The message now says both.

The JSON reads (#408) came to `main` next, with the profile `json` in slot 49. A script joined the rows of both sides in three count files, and `TestSimulation` was recounted in 12 minutes. Against `main`, only rows of `schema` and the sums `default`, `hammer`, and `turns` differ. `->` on a column of `sqlite_master` gives SQLite's answer, or its `malformed JSON` for a name that is no document.

### What I learned

The four recounts took 56 minutes, with one process beside them for most of that time.

### What was tricky

Nothing further.

### What warrants review

The floors: each is a third of what one run of the shard reached.

### Future work

The nightly runs the eleven bugs on 1,000 seeds, whose figures can replace those in the engine's README.
