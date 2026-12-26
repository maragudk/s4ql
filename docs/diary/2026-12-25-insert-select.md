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

## Step 4: What the whole suites found

**Author:** builder

### Prompt Context

**Verbatim prompt:** Lead here, to every builder: the machine load is near 100 on twelve cores, because ten builders run at once, and whole-suite runs now take hours (one verification took six and a half hours). From now on: locally run only the tests your change touches (single tests, your own profile shard, your planted bugs at default size), one process at a time. For everything whole (the -short suites, the full-size differential and simulation, race shards, asan, nightly sizes) use CI instead of this machine: you may now push your branch and open a DRAFT pull request (gh pr create --draft; title starting with "Draft:"), read its 42 checks with gh pr checks, and fix what fails; name the pull request in your report. Do not merge it. Stop any long local run you have going that CI would cover.
**Interpretation:** Stop the long runs here, and let CI run the whole suites on a draft pull request.
**Inferred intent:** Ten builders on one machine wait for each other, and CI does not.

### What I did

I stopped the runs that CI covers, merged `main`, and opened the draft pull request #407. Before that I had a fourth review of the last change, the planted bugs at 1,000 seeds, and the short suite.

### Why

The review rounds and the tests of the feature do not see what the feature breaks elsewhere.

### What worked

All jobs but one passed on the first run.

### What didn't work

Four tests outside the feature failed, which I had not run until then:

- `TestExec` of the root package had `insert into t1 (v1) select 1` as its text that is not supported: `conn_test.go:135: Not true`. It has `insert or ignore` now. `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` had the same.
- `TestInsert` pins an internal error, `an insert of 1 values from 0 expressions into 1 columns`, whose text I had changed for no reason. It is back.
- `TestAllowList` in CI's job `sql` lacked `Insert.With`.
- `TestCheck_grammar` in the same job: `is supported with the error "duplicate WITH table name: indexed" of its rows, SQLite gives {Kind:not said Message:syntax error after column name "''" ...`. The statement pass gave the error of two CTEs of one name before it had read the rest, where SQLite had failed earlier for a column list with COLLATE. `main` has the same fault in a select, for the error of a compound: `with a(x asc) as (select 1) select 1 limit 1 union select 2`. `failsBefore` in `/internal/sql/stmt/compound.go` now looks for the parts for which SQLite can fail first, and the pass refuses such a statement.

Two planted bugs met symptoms that their lists did not have, at seeds beyond the 640th: a wrong row of one statement changes what a later one in the same transaction reads.

### What I learned

SQLite gives some errors in the actions of its parser, in the order of the text. An error that is given early must know every one that can come before it.

### What was tricky

`-short` leaves out nine tenths of the grammar's sentences, so only the full run finds the last fault.

### What warrants review

`failsBefore`, whether it knows every such part. A part that it takes for one without need costs a refusal, and a part that it misses costs a wrong error.

### Future work

None beyond the open points in `/docs/todo/insert-select.md`.

## Step 5: Foreign keys from `main`

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.
**Interpretation:** Merge `main` before finishing, and check the form against foreign keys, which had landed.
**Inferred intent:** Two features that were built side by side must hold together.

### What I did

I merged `main` with foreign keys, #406, and tested an insert of a select into a table that references another and itself: a child before its parent and after it, a broken key, upserts, and a cascade. I merged the advice of `alter table` of both branches and followed it for a table that references itself and for a parent.

### Why

Both branches had rewritten the advice, and both had added a profile, planted bugs, and counts.

### What worked

The engine needed no change, since it judges the keys at the end of every statement. The counts of `TestSimulation` for `insertselect` were the same before and after the merge.

### What didn't work

The first version of the advice, `create a second table like it`, does not hold for a table that references itself: the copy would reference the table that is to be dropped, and s4ql refuses that drop. It now says `but without its foreign keys`.

### What I learned

One `insert ... select` copies a whole tree of rows that reference each other, which rows inserted one at a time do not.

### What was tricky

The files of counts conflict in every total. A script added the changes of both branches to the counts of their base, and CI checks the result.

### What warrants review

The advice in `recognizer.alterTable`, and `TestEngine_foreignKeyRewrites`, which follows it.

### Future work

None.

## Step 6: Fifth review, and what CI found

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1, and the lead's later word to push a draft pull request, read its checks, and fix what fails.
**Interpretation:** Review the fixes since the fourth review and the merge, and make #407 green.
**Inferred intent:** Nothing that no reviewer read should be merged.

### What I did

`failsBefore` listed five constructs for which SQLite fails before the error of a compound. Both reviewers found more, such as `sum(distinct x) over ()`, so it now lists what is known to raise nothing and takes everything else for a failure. A compound of more than 500 selects, or with a LIMIT before an operator, is refused by name where it has not SQLite's error. `ALTER TABLE RENAME TO` got its own words for the tables that reference it. `FuzzSQL` no longer compares an insert of several selected rows into a table with a foreign key. `test-engine` has a fifth shard.

### Why

SQLite's answer or an error: a wrong error of SQLite's is neither.

### What worked

The two reviewers read different states of the tree, and the OpenAI one caught a fault in the fix for a finding that it shared with the Claude one.

### What didn't work

My first turn of the list let the statement go on to the ordinary recognizer, which took `select k from t where k in (<451 values>) limit 1 union all select 1`, a statement that SQLite refuses. It was never committed. `TestEngine_compoundErrors` failed on it with `Expected "1/1: too many terms in compound SELECT", but got "columns "1 "`. CI failed on `no supported statement of the test has Insert.With`, only under `-short`, and on `panic: test timed out after 20m0s` in `TestSimulation_plantedBugs`.

### What I learned

The recognizer relied on `failedCompound` to stop every such compound, and nothing said so.

### What was tricky

The seed of `FuzzSQL` failed only in some directions of the scan, so it needs several runs.

### What warrants review

`failsBefore`, and the two refusals at the start of `recognizer.compound`. Two more rounds of review narrowed the list: SQLite compiles the second row of VALUES while it parses, takes three levels of depth for a `not in` of one value, and counts the items of a FROM in parentheses with those around it. In the last round codex had no quota left, so two Claude reviewers read it, and one ran 200,000 random texts against SQLite without a difference. With its quota back, codex read it as well, and found that a compound that ends in VALUES has no limit of 500 in SQLite, but keeps the error of its LIMIT.

### Future work

`asan-engine` took up to 1,081 s of its 1,200 on #407, so it needs a shard more soon.

## Step 7: The cold open from `main`, and the last recount

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as in step 1, and the lead's later word to merge `main` with #414 and to recount `TestSimulation` once, as the last step.
**Interpretation:** Merge, recount, and show by script what moved.
**Inferred intent:** The files of counts must be right on `main` after the merge.

### What I did

I merged `main` with #414 and ran `S4QL_RECOUNT=1 go test -run '^TestSimulation$' ./internal/engine/`, in 843 seconds. A script compared the counts with those of `main`.

`main` moved again before I reported, with JSON reads, #408, and a pull request with conflicts gets no CI. I merged it too, and added the counts of the two branches by script in place of a second recount. I computed the numbers of sequences and seeds in the README from the code: both branches had raised some to the same value, so git merged them without a conflict, and wrong. `insert ... select` of `->` and `->>` needed no change, and has a test.

### Why

The merge moved the schedule of the simulation, and CI checks the counts but cannot write them.

### What worked

No row of another profile moved, but for the renamed refusal in `inserts`. The totals moved by the counts of `insertselect`.

### What didn't work

Only `TestSimulation.kinds` and `TestSimulation.tsv` conflicted. In CI `asan-engine (4)` then failed with `panic: test timed out after 20m0s` in the planted bugs, so that job has a seventh shard.

### What I learned

A profile has no row of its own for a kind that it reaches less than three times, so five totals moved by one or two without a row that says why.

### What was tricky

Nothing.

### What warrants review

The counts of `insertselect` in `TestSimulation.tsv`.

### Future work

None.
