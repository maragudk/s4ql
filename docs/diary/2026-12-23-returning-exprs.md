# Diary: expressions in `returning`

Let `returning` of an `insert`, an `update`, and a `delete` take what the select list of a one-table `select` takes: expressions, aliases, `*` beside other columns, and qualified columns.

## Step 1: The requirements

**Author:** returning-exprs builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-exprs/brief.md and carry it out.

**Interpretation:** Today `returning` takes `*` alone or bare names. It is to take every result column that the select list of a one-table `select` takes on `main`, over the written row: the row after an `insert`, an `update`, or an upsert, and the row as it was for a `delete`. `do nothing` gives no row. Aggregates stay SQLite's error, and a subquery is built only if the rule of the select list carries over exactly. The clock is read once for each statement, and a drawn value is drawn for each row. What an error of evaluation in `returning` leaves behind is measured in SQLite and done the same, or refused. Nothing of `returning` reaches the log. The column names are SQLite's. The work is checked by hand-written tests, a search of several thousand statements against SQLite, a profile `returning` in slot 30 of the generated checks, at least eight planted bugs, and an overlay test of the oracle itself. Another builder adds expressions to `values` on another branch, so `values` stays untouched.

**Inferred intent:** Applications write `returning id, lower(email) as email` and `returning *, unixepoch()`. They should get SQLite's answer, or an error, without a second statement.

### What I did

I read the spec, the roadmap, the notes of slice 14, of expressions, of upserts, and of joins, and the code of the statement pass and of the engine that `returning` and the select list run through.

### Why

`returning` and the select list have been two pieces of code with one rule. The select list grew, and `returning` stayed as slice 14 left it.

### What worked

The select list of the engine, `resultList` in `/internal/engine/results.go`, already resolves, measures, binds, and computes every form that the brief asks for, from a row of one table.

### What didn't work

Nothing failed here.

### What I learned

SQLite runs `returning` as a trigger that writes each row into a table of its own, so what it computes, it computes when the row is written and not when the row is read.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None from this step.

## Step 2: The expressions, in the statement pass and in the engine

**Author:** returning-exprs builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.

**Interpretation:** Build the feature test first, and compare every rule with SQLite before it is written down.

**Inferred intent:** One evaluator and one set of rules for a select list and for `returning`, so that what is added to one is there for the other.

### What I did

The statement pass gives a `returning` with anything more than names or `*` as `Returning.Results`, in the form of a select list. The engine builds it as the `resultList` of a one-table select, in `/internal/engine/returning.go`, checks its lengths, binds it, and computes it for each row right after the row is written. `Conn.Exec` keeps a `returning` that computes, so that its errors come, and holds no row. I planted thirteen bugs, wrote the profile `returningexprs` in slot 30 with its model in `/internal/sql/stmt/stmttest/returningmodel.go`, and drew it in the differential test, on connections, in the simulation, and through the driver.

### Why

SQLite runs `returning` inside the write loop. If the list were computed from the spool afterwards, an error of row 1 would come after a constraint that row 2 breaks.

### What worked

SQLite is its own oracle here. The model only writes the statement again with tests that raise s4ql's own errors, through `json_extract` with a bad path that names the operator and its offset.

### What didn't work

A comparison of random bytes could not tell a value drawn once from one drawn for each row, because the bytes in the tests are a function of their length. The planted bug `returningDrawsOnce` stayed unseen until the test compared how often `randomblob` draws.

`TestConn_differential` failed on the seed 64000302. A write in a text of several statements ran twice on the second instance, once in the walk and once in the text. `pair.checkReturning` and `pair.checkValues` now leave the second instance alone during the walk.

### What I learned

SQLite computes the operators without a column once, when the statement starts, so `delete from t where k = 99 returning 1 / (1 - 1)` fails where s4ql counts the division as an error, on an empty table too.

### What was tricky

An alias is not visible to the other items, and `t.*` is SQLite's error `RETURNING may not use "TABLE.*" wildcards`. s4ql refuses `t.*` with the advice to write `*`.

### What warrants review

The order of the errors before the first row, in `insert.check`, `build.change`, and `buildSink`.

### Future work

None beyond [the open points](../todo/writing.md#expressions-in-returning-2026-12-23).

## Step 3: Four rounds of review, and what SQLite computes early

**Author:** returning-exprs builder

### Prompt Context

**Verbatim prompt:** The same as in step 1.

**Interpretation:** Review the diff with three model families, fix what is right with a test that fails first, and review what the fixes changed.

**Inferred intent:** A wrong rule that the engine and its model share passes every generated check, so somebody else has to read it.

### What I did

I ran the panel of the `code-review` skill four times, with Claude on Opus, codex, and agy: over the whole branch, and then over the fixes of each round.

### Why

All of the serious findings were about one rule: which part of a list SQLite computes before the first row.

### What worked

In round 1 all three families found that `lower(? || ?)` was computed before any row, although SQLite computes a constant with a call only when it reaches the first row. The model had copied the rule from the engine, so no generated check saw it. Since then, the test compares an early error of SQLite's own with SQLite's answer to the statement as it is written.

### What didn't work

My fixes had faults of their own:

- Round 2 found the left side of `in` and the elements of a longer list, which SQLite does not compute early. It also found that `insert into t (k, i) values (null, 'a') returning 1 + 1` gave a refusal in place of `NOT NULL constraint failed`.
- Round 3 found that the fix forgot `s || (? || ?) in ('a')`: SQLite's parser reads an `in` of one constant as an equality. It also found that a refused insert drew the random bytes of its defaults, which the rules forbid.
- Round 4 found no fault in the engine, and three places where the test's oracle was too strict.

### What I learned

SQLite codes the left side of an `in` with constant factoring turned off, and puts a list of more than two constants in a table once. Operators inside an element are still computed before.

### What was tricky

A refusal of a type must come before anything is computed, and `NOT NULL` of a single row comes before the refusal. So `insert.check` looks at the types first, keeps the refusal, and gives it only once `NOT NULL` did not fail.

### What warrants review

`returning.eachEarly` in `/internal/engine/returning.go` and `insert.check` in `/internal/engine/operator.go`. `TestEngine_returningExpressions` has the lists that tell the rules apart, each on five writes.

### Future work

None from this step.

## Step 4: The search, the counts, and the long runs

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** The brief's list of runs, among them a search of several thousand statements against SQLite, "your planted bugs at 1,000 seeds", and "no row of another profile in the count files under `testdata/reached`: show it by script".

**Interpretation:** Verify the final code at the sizes of the nightly, and record what the profile reaches.

**Inferred intent:** The tests of a feature are only worth what they find.

### What I did

I ran 30,000 generated writes with an expression in `returning` against SQLite, and 15,000 more with a length limit of 1,000 and long texts. I recounted what the four generated checks reach, added the kinds of the profile, and ran the thirteen planted bugs at 1,000 seeds each.

### Why

A review reads a rule. A search asks SQLite.

### What worked

The first search found no difference. The second found only the known ones about lengths, and ten statements of one kind that `/docs/todo/in-list.md` knew and this feature's list did not: s4ql refuses an element of `in` within two bytes of the length limit, also where SQLite builds no table of the list. Each planted bug is found by more than a tenth of the seeds. `returningDrawsOnce` is the rarest, with 113 of 1,000.

### What didn't work

- `returningNothing` and `returningClock` failed at 1,000 seeds, although they passed at 60, with "seed 5150 finds the bug by another violation" and "seed 14142 finds the bug by another violation". Both are symptoms that the bug does cause: the row that `do nothing` passes over fails first, and a later clock is read back by a select of the same transaction. The two are now in the lists.
- `TestConn_differential` required the kind "refused for its types" of the profile in transactions, which the profile does not reach there. I had written the kinds before the recount.
- `make lint` failed with "QF1001: could apply De Morgan's law" in `returning.eachEarly`, a condition that came with the last fixes of the review. It is written the other way now, with the same meaning.
- `make test-engine-race RACESHARD=1/3` ran into its timeout of 20 minutes with the machine's load above 60.

### What I learned

Statements of other profiles have expressions in `returning` too. They were refused before and change rows now, so a few counts of other profiles moved although no sequence did.

### What was tricky

A full recount moves about a hundred rows of other profiles by one or two. Only the rows that a check compares exactly, or whose kind is gone, were changed.

### What warrants review

`git diff 40f0cdd7 -- internal/engine/testdata/reached`, without the rows of `returningexprs`.

### Future work

Mutation testing of the changed code, as a round of its own.
