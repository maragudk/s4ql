# Diary: `insert ... select`

Markus decided on 2026-12-25 that `insert ... select` runs, with the query computed in full before the first row is inserted. This is the diary of the builder on the branch `insert-select`, from the brief of the lead.

## Step 1: The requirements

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/.../scratchpad/handoff-insert-select/brief.md and carry it out.
**Interpretation:** Build `insert into t [(columns)] select ...` through every layer, for any `select` that runs alone today, with `on conflict`, `returning`, and `with` where SQLite takes it, and check it as the last features were checked.
**Inferred intent:** The rewrite for a changed table, and 25 runtime statements in 9 of 24 sampled applications, should not carry rows through the application.

### What I did

I read the brief, the spec, the roadmap, and the records of the last features, and wrote the requirements down:

- **The rule.** The rows of the query are computed in full, from the state before the statement, and then inserted in the order in which the query gives them. The statement never reads its own writes, also with one table as source and target.
- **Forms.** Joins, groups, `distinct`, `order by` with `limit`, `union`, `with` before the `insert` and before the `select`, window functions, correlated subqueries, and parameters; `on conflict` and `returning`. `insert or ignore` and its like stay refused. A `select` without `where` before `on conflict` is SQLite's syntax error, and the message should say `where true`.
- **Limits, types, and constraints.** The computed rows are charged to the spool. A value of another type than its column is refused, with the `cast` named. A failure in one row rolls the statement back.
- **Checks.** Tests by hand against SQLite, a search of 3,000 statements, the profile `insertselect` in slot 47, at least eight planted bugs, the oracle checked by faults, and refusals whose advice runs.

### Why

The gap list of 2026-12-25 put the form among what stands between s4ql and real applications.

### What worked

Nothing to report yet.

### What didn't work

The brief names `docs/todo/insert-select.md`, which does not exist yet; this step creates it.

### What I learned

The form had been left out on 2026-12-23 because Markus was not sure that it is needed.

### What was tricky

Nothing yet.

### What warrants review

The rule, against the brief.

### Future work

The steps below.

## Step 2: The statement, its model, and its planted bugs

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.
**Interpretation:** Build the form in the statement pass and in the engine, and the generated checks with it.
**Inferred intent:** The oracle must be able to see a fault before anyone trusts the feature.

### What I did

- `/internal/sql/stmt/insertselect.go` reads the select of an insert as `recognizer.wholeSelect` reads one that is a statement, with the WITH of both places in scope, `where true`, and the advice for a missing `where true`.
- `/internal/engine/insertselect.go` checks in SQLite's order, plans the select, computes every row into the spool of the statement, and hands the rows to the path that rows of VALUES take. I split `build.buildBodies` in `/internal/engine/body.go` into `prepareLevels`, `checkLevels`, `planLevels`, and `streamPlanned`, so that the insert can stop between them.
- `/internal/sql/stmt/stmttest/insertselects.go` draws the profile, and `/internal/sql/stmt/stmttest/insertselectmodel.go` judges it: the select by the model of its form, its rows then as an insert of VALUES.
- Eleven planted bugs in `selectedBugs` of `/internal/engine/bugs.go`, the ALTER TABLE advice, tests by hand, seeds for `FuzzSQL`, and the pair of the driver.

### Why

A select judged by the models that exist, and its rows judged by the model of VALUES, needs few new rules, so there is little in the model that can be wrong in the same way as the engine.

### What worked

The rows of the select take the path of VALUES from the spool on, so ON CONFLICT, RETURNING, the count of changes, and the log needed almost no code.

### What didn't work

- The first model dropped the forced index of an instance for a compound, although `stmttest.PlanCompound` asks each arm. Seed 4611686018427391823 of `TestSimulation` failed on it.
- `InsertRefused` of the profile `inserts` held `insert ... select` as a refused form, which now runs, so `TestNewSequence` failed with `the digest of the profile inserts is "0ea03b87162f6290", and the test pins "37b2a636ae9e964b"`. The text is now VALUES before a UNION ALL.

### What I learned

SQLite computes the select first only where it reads the target or where there is a RETURNING. Otherwise the constraint error of an earlier row comes before the error of the select. s4ql always gives that of the select.

### What was tricky

SQLite's grammar reads the ON of an ON CONFLICT right after a FROM as that of a join. The error is at the DO, so the advice has to be found from the tokens before it.

### What warrants review

The order of errors in `buildInsertSelect`, against `TestEngine_insertSelect`.

### Future work

Mutation testing in CI.

## Step 3: The search, the reviews, and the counts

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.
**Interpretation:** Look for faults outside the generated checks, have two model families review, and record what the checks reach.
**Inferred intent:** The panel only reads, so the search must run statements.

### What I did

- A search with a generator of its own, uncommitted: 9,500 statements on four instances with different draws, half with one table as source and target, compared on rows, order, error, offset, count of changes, and tables. Another 2,000 sequences of ten inserts compared the live tables with those of the warm cache opened again and of a replay into an empty one.
- `fabrik:code-review` three times, each with a Claude reviewer on Opus and OpenAI's `codex`: on efea5d5c, 9941b426, and 4e10e36a.
- Three faults put in by an overlay, to check the oracle: an engine that inserts nothing, a SQLite that fails on every such insert, and a model with the rows reversed. In each, every sequence that ran failed.

### Why

The search and the generated checks draw from different texts, and the reviewers from neither.

### What worked

Both reviewers found the same wrong answer on their own: `insert into c (k, a) select k, n as true from z where true` inserted every row, where SQLite reads TRUE as the result column with that alias. Neither the profile nor the search draws an alias named `true`.

### What didn't work

- My first fix for a refusal behind the error of a default built the source of the select a second time on failure. That ran its subqueries, and it missed DO UPDATE, whose constants are computed when the sink is built. Both reviewers said so. The select is now planned before anything is computed, in `build.planLevels`.
- `TestConn_differential` had never run with the profile and failed in 11 of 160 sequences, all in the harness: it asked for the advice of a refusal where a table did not exist, and it compared the logs of two instances after it had repaired one of them. `pair.repaired` now says so.

### What I learned

A name in WHERE is a column first, then an alias of the select list, and only then TRUE.

### What was tricky

The CAST that a refusal advises can store what SQLite refuses. `cast('1e3' as int)` gives 1, and SQLite stores 1000 in the column. The message now says what the CAST does.

### What warrants review

`pair.repaired`, which stops the comparison of the logs for the rest of a sequence. The simulation compares the log with the model for each commit.

### Future work

`insert ... select` holds every row, also where it could stream.
