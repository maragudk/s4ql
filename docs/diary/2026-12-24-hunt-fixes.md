# Diary: Two faults that the cross-feature hunt found

A hunt across features found two differences from SQLite that no generated check draws: a grouping column written with and without its table is refused, and a whole real through `coalesce` and its kind in `returning` has another type than in SQLite. This work corrects both, and gives three refusals a rewrite.

## Step 1: The requirements

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-hunt-fixes/brief.md and carry it out.

**Interpretation:** Two spellings that name one column of one table of the statement are one grouping term, in the select list, `group by`, `having`, and `order by`, with and without a join, through aliases and positions. For the real in `returning`, measure where SQLite hands out an integer, and then give SQLite's answer or refuse the form with a rewrite that runs. `t.n` in `do update set`, a computed column of a scalar subquery, and parentheses around a value get a message that names what to write, or run where that is as small. The profiles that should have drawn these statements draw them, and only they are recounted. Each fix has a planted bug that the generated checks find. A search of 3,000 grouped statements against SQLite checks the first. `/internal/engine/hunt_test.go` comes from the branch `hunt`, with the corrected cases moved to the passing ones. It is a fix, so it adds no profile and takes no slot.

**Inferred intent:** A report over a join is the kind of statement that applications write, and a refusal that says something false sends its reader to the wrong place.

### What I did

I read the brief, the report of the hunt, and the statement pass and the engine where names and groups are matched, and wrote this step.

### Why

The brief asks for the diary to begin with the requirements.

### What worked

The hunt's report names for each fault the clause, the rewrite that runs, and why no profile draws it.

### What didn't work

Nothing yet.

### What I learned

The pass matches names by their text, `recognizer.matchGroup` in `/internal/sql/stmt/recognize.go`. `writtenAs` there already takes `t.n` for `n` in the check of a `min` or `max`, and in one refusal.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

The rest of the brief.

## Step 2: One column in two spellings is one grouping term

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-hunt-fixes/brief.md and carry it out.

**Interpretation:** Match a grouping term by the column that its names stand for, and not by the text, in every clause and place.

**Inferred intent:** `select t.g, count(*) from t join u ... group by g` is ordinary, and the old message said that the column is outside `group by`, which was false.

### What I did

`recognizer.matchGroup` in `/internal/sql/stmt/recognize.go` takes `t.n` and `n` for one column wherever they stand in an equal expression. The engine looks each name up and refuses a term that stands twice, in `checkResolvedKeys` in `/internal/engine/join.go`, and `bindAggregate` in `/internal/engine/results.go` finds a group's value by any name of its column.

### Why

The statement pass knows no tables, so it cannot tell a wrong name. It can tell that `t.n` and `n` are one column if both are right, and the engine then finds the wrong ones with SQLite's error.

### What worked

A search of 21,000 generated grouped statements over one to three tables found no row that differs from SQLite's. Of 20,000 of them, 1,631 join a table with itself, 11,790 write a column in two ways, and 644 give SQLite's `ambiguous column name`. The engine refused 788, all for a term that stands twice.

### What didn't work

The model of the joins and the rule for one table both took a repeated term for two, so the first run of the generated checks failed on statements that the engine refused rightly: `column named twice in GROUP BY; leave out the later one`.

### What I learned

SQLite takes a repeated term and ignores it. s4ql has refused the plain form since `group by` was built, so I kept that rule for the repeats that differ in writing, instead of taking some and refusing others.

### What was tricky

A position or an alias of `group by` stands for a result column whose name may differ in writing from a third place, so a group has as many names as places that write it.

### What warrants review

`matchGroup`, `sameKey`, and `sameTokens` in `/internal/sql/stmt/recognize.go`, against `a.n` and `b.n` of a table joined with itself, in `TestGroupByName_spellings` in `/internal/engine/names_test.go`.

### Future work

None.

## Step 3: A whole real in `returning`, and `like` there

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Lead here, one more item for your brief (number 6), no reply needed: a codex review of #392 (like, now on main at 334649c2: merge origin/main first) found that Expression.Calls() in internal/sql/stmt/stmt.go (about line 1085) does not walk ExprLike. Shown effect: "delete from t where k = 2 returning 'a' like 'a' escape 'ab'" errors in s4ql where SQLite gives no rows (also update, and on conflict do nothing). Find every walker of expressions that misses ExprLike (calls, clock reads, draws, subqueries, parameters, columns), say what each miss can cause (a function call inside a like operand, such as s like lower(?) or s like unixepoch()), fix them with tests that fail first, and check the cases against SQLite.

**Interpretation:** This message is item 6. The brief's point 1 asks for the type of a real that `coalesce` and its kind give in `returning`.

**Inferred intent:** `returning` gives SQLite's answer or an error that says what to write.

### What I did

`wholeReal` in `/internal/engine/returning.go` refuses a `real` column that a `case` or a function gives in the `returning` of an `insert` and an `update`, and names `r + 0.0`. `stmt.Expression.Calls` counts a `like`. I read every other walk over expressions and tried a call, a parameter, the clock, a random byte, and a missing column inside each operand of a `like`.

### Why

SQLite writes a whole real of up to 48 bits as an integer in the record, and `returning` reads it back from there. An answer that has SQLite's type would change type from row to row, and the application's `float64` would fail on some.

### What worked

The rewrite `r + 0.0` gives a real in SQLite on every row that I tried, at both edges of 48 bits, for -0.0, and for NULL.

### What didn't work

Nothing failed in the change itself. The draws of the profile brought gaps of the tests to light, which are in the next step.

### What I learned

Only `Calls` missed `like`. The engine and the oracle's model share that function, so the generated checks could not have found the fault even with a `like` in the profile.

### What was tricky

A `delete` reads the table and gives the real, so refusing it there would have refused what SQLite answers.

### What warrants review

The places that count as giving a value, `stmt.Expression.Choices`: the first argument of `nullif` and not the second, and the values of a `case` and not its conditions.

### Future work

None.

## Step 4: The profiles draw what hid the faults

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-hunt-fixes/brief.md and carry it out.

**Interpretation:** Extend the profiles `aggregates`, `joins`, `joins3`, `selectlist`, and `returningexprs` so that each fault would have been found, count them again, and plant a bug for each fix.

**Inferred intent:** The generated checks are what the project trusts, so a fault that they missed says something about them too.

### What I did

`/internal/sql/stmt/stmttest/spelled.go` draws grouped selects that write one column with its table and without, for the four profiles. `returningexprs` draws a `like` and a `real` column in a `case` and in a function, and follows the advice. The planted bugs are `nameOneSpelling`, `returningLikeEarly`, and `returningWholeReal`. The count files of the five profiles are counted again.

### Why

`aggregates` and `selectlist` never wrote a table before a column of a group, and the joins always wrote it in the same way in one statement.

### What worked

Breaking the engine, SQLite's answer, and the model in turn with a build overlay made the checks fail in every one of the five profiles.

### What didn't work

Each run of the counts found a gap of the tests, and none found a fault in the engine:

- `TestSimulation` lacked the rule for a term that stands twice in one table, in seed 211 of `aggregates`.
- Its model of `count(distinct x)` knew no alias of a join, in seed 84 of `joins`.
- The test compared the name of a forced index by its exact letters, and the engine in any case, in seed 3200177.
- A `group by` with two repeated terms has two refusals, in seed 9600596. The generator now draws at most one.
- The generator quoted the column `without` as `"with"out`, in seed 2321, and wrote `casT.REName`, which is a syntax error, in seed 9600113. It now asks the parser whether a name can begin a term without quotes.
- At 400 sequences, five sequences of `selectlist` grouped by a text of about 1,000 bytes under the lowered length limit, such as seed 10225: `the engine gives not supported (s4ql: not supported: grouping record over the length limit within SQLite lookaside (at offset 93)), and the rules []`. The model does not measure records. `pair.groupTooBig` excuses it now, where SQLite gives the error too, or a row is long enough for the refusal.
- The same run failed on seed 15473: `the engine chooses a scan of every row, sorted, and the model a scan of every row`. In `select *, -? as a from t order by a`, the `a` of the `*` comes first, and `checkChoice` took the alias. It reads the names as the other checks do now.
- Three kinds of the count files came up fewer than three times, because the new draws took the place of others, such as `no run reaches "reached: returning: insert or nothing that fails"`. Their draws are more frequent now.

### What I learned

A generated statement that is wrong in both engines passes in silence. The broken name `"with"out` was a syntax error on both sides until the call said which refusal to expect.

### What was tricky

The statement pass sees a repeated term only if no term is an alias, so the generator says itself who refuses, and does not ask the pass.

### What warrants review

`/internal/sql/stmt/stmttest/spelled.go`, and that no row of another profile moved in `/internal/engine/testdata/reached/`.

### Future work

The profile `distinct` draws no `order by` with a wrong table, which would have found the first fault of the next step.

## Step 5: The review

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-hunt-fixes/brief.md and carry it out.

**Interpretation:** One Claude reviewer on Opus and one codex reviewer read the diff, and I fix what is right, with a failing test first. The engine changed after the first round, so there was a second.

**Inferred intent:** A second look at a change to what names mean.

### What I did

Both reviewers found that `select distinct v + 1 from t order by x.v + 1` gave rows where SQLite gives `no such column: x.v`. My change had made the statement pass take the two for one expression, and the engine ordered by the result column without a look at the names in `order by`. `orderKeys` in `/internal/engine/results.go` now looks them up as a grouped select does.

Both also found advice that gave other rows, or that did not run. `limit 0` and `where` make a constant subquery empty, `-((-2 + 1))` is not `2 + 1`, `current_date` without quotes is the date, two calls of `randomblob` are two draws, and a `like` is not taken by a CASE. Each has its own message now, and `TestEngine_rewrites` follows each that names one statement.

The second round, on commit f8678fb2, found no row that differs. The Claude reviewer ran 48,000 grouped statements of its own. Both found more advice to correct: for `update t set s = t.'s'` it led to `'s'`, a text, and so to other data. In `update ... from` the bare name can be ambiguous. In a correlated subquery, leaving out both tables gives other rows. The two signs of `-(((-2) + 1))` are not two signs of one value. A test for NULL in the application needs the `limit` there too.

The third round read only those corrections, on commit ea9d994c, and found two more of the same kind: `(select 5 where k = 1)` reads the outer table without a name of a table, and a test for NULL in the `on` of a `left join` cannot move to the application. The new excuse for a long grouping record accepted both instances of the test where one was too long, and measured columns that the statement does not name.

### Why

A rewrite that gives other rows is worse than a refusal without one.

### What worked

The two reviewers found the same worst fault on their own.

### What didn't work

My search of 21,000 statements had no `distinct`, so it could not find it. I ran 6,000 more with `distinct` and with wrong tables in `order by`, and none differed.

### What I learned

A rule that says "the engine finds the wrong names later" has to be checked at every place that uses the rule.

### What was tricky

The engine refuses `group by r * 1.0, t.r * 1.00` as one term twice, and leaving out the later one leaves a result column that is no term. The message now also says to write the literals in one way.

### What warrants review

`recognizer.rejectValue`, `insteadOfParentheses`, and `insteadOfResult` in `/internal/sql/stmt/recognize.go`.

### Future work

The open points of `/docs/todo/names.md`, and a merge with `main` at f231dc9f, which has conflicts in `/internal/sql/stmt/recognize.go`, the README and the digests of `stmttest`.

## Step 6: What a refusal of a body beside another table says to write

**Author:** hunt-fixes builder

### Prompt Context

**Verbatim prompt:** Lead here, one more item for your brief (number 7), no reply needed: the hunt has a finding 3 on main since #394 (merge origin/main; read it in the hunt report, section Findings, and the case in hunt:internal/engine/hunt_test.go). A CTE or subquery in from as the right side of a left join, whose select list computes a value (coalesce, a literal, iif, case, is null, exists), is refused with the advice "write its table in its place, with its conditions in ON"; written that way the statement gives the computed value for unmatched rows where SQLite gives NULL: the advice is wrong. And for a grouped body joined on its aggregate the advised join-and-group cannot be written. Fix the advice: say only what gives SQLite rows (follow each by test against SQLite), and where no exact rewrite exists the message says so plainly instead of naming one.

**Interpretation:** The statement stays refused. Only its message changes, and the generated checks compare the statement of the advice with the refused one.

**Inferred intent:** An agent follows the message without a second look, so a wrong rewrite is a wrong answer that nothing reports.

### What I did

I merged `main` at 95a47694. `bodyInJoin` in `/internal/sql/stmt/body.go` now reads what the body gives and how the `select` around it uses that, and chooses the message. A value that the body computes becomes `case when k is not null then ... end` after a `left join`. A body of one row gives its values as arguments. A join on an aggregate gets `k in (select max(k) ...)` where the `select` names no other column of the body, and otherwise "no general rewrite as one SELECT gives these rows" with two statements. The section on this in `/docs/todo/cte.md` has the rules.

A generated call that follows such advice holds the refused text in `Call.Rewrites`, and `pair.step` compares the rows that SQLite gives for the two.

### Why

The profile `cte` had followed the wrong advice for days. It compared s4ql with SQLite on the rewritten statement alone, and there the two agree.

### What worked

A search that applies the advice by rule and not by hand. On 36,000 drawn joins, 13,623 rewrites ran, each with SQLite's rows for the refused statement.

### What didn't work

The first version, commit b3598719, was wrong in many ways that its tests could not see, because I had written the rewrites of the tests by hand and with what I knew. The reviewers followed the words. A name such as `x.v` can be another column of the table, a total over two statements cannot be put together with `k in (?, ?)`, and a literal in `order by` becomes a position. The first check of `Rewrites` was also behind a `return`, so it never ran, and `TestPair_step_rewrites` now holds it. The second round found more: two grouped bodies side by side, the `where` of a grouped body, and an alias in `group by` that the table has as a column. The third found an alias in `where`, of the body or of the `select` around it, and a body of one row before a `left join`. The fourth found that a name can be an alias and a column at once, where the advice to write the value of the alias was wrong in turn, and a column outside the `group by` of a body, which SQLite takes from the row of its `max`. The search had drawn none of these, and now draws the aliases. The fifth and the sixth, on small diffs, found a value that is named by its text, groups by an expression, and an alias inside an expression in `order by`. No reviewer has read the last commit with those three.

`S4QL_RECOUNT=1` failed for `TestSimulation`: `the runs reach "cte: refused: write the table of the body in a left join" 8 times in all, and testdata/reached/TestSimulation.kinds requires 11 of them`. I had given each piece of advice a kind of its own, and the draws are too few for that. The kinds are those of `main` again, and a counter picks the form in turn, so that it draws nothing. `TestConn_differential` failed where a rolled-back transaction had left no tables and SQLite named a different one for each of the two statements.

### What I learned

Advice about a statement is a claim about all statements that get it. It can be tested only by something that writes the rewrite from the message.

### What was tricky

The message must hold for tables that the statement pass does not know. So it asks to write each name of the list out wherever the names could mean something else.

### What warrants review

The order of the cases in `bodyInJoin`, and `TestEngine_bodyRefusals` in `/internal/engine/body_test.go`.

### Future work

The open points at the end of the section in `/docs/todo/cte.md`.

## Step 7: A list of what the refusal may rewrite, and a check that follows the message

**Author:** hunt-fixes builder, a second one

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at [the lead's scratch directory] and carry it out.

**Interpretation:** The brief turns the advice of step 6 around: the refusal of a body beside another table writes a statement only for shapes on a list, each covered by a generated check, and every other body gets one message that holds for any statement. A generated check reads the message, does what it says, and fails on other rows, another error, or a second refusal. The brief also asks for the hunt's cases, the rest of the whole `real` in `returning` after #398, and a merge with `main`.

**Inferred intent:** The messages of step 6 were clever, and each review found another statement for which one was wrong. A short list can be right.

### What I did

`rewriteBodies` in `/internal/sql/stmt/rewrite.go` replaces the choice of `bodyInJoin`. It writes the whole statement, with the order of its arguments, or gives the other message. `stmttest.DrawBesides` draws joins on both sides of the list, and `followRewrite` and `followApart` in `/internal/engine/besides_test.go` do what the message says, on SQLite and on the engine. The planted bug `adviceComputes` puts a body that computes a value on the list. In `returning`, `min` and `max` of several values are now refused for a `real` as `case` and `coalesce` are. I measured every function that s4ql has: only `case`, `coalesce`, `ifnull`, `nullif`, `iif`, `if`, `min`, and `max` hand on the integer. `/internal/engine/hunt_test.go` is the file of the branch `hunt` with its findings 1 to 3 fixed.

I merged `main` at 30490f9e, at 6eaa15c7, and at 51e2c50d, which has `union`. A body with a `union` runs alone now, so beside another table it gets the message without a rewrite, and `DrawBesides` draws it.

### Why

An agent follows the message without a person. A wrong statement there costs more than a missing one.

### What worked

The generated search found a fault in my own list before any reviewer did: `... where y.h + 1 > 2 and y.h < 100` overflowed in a row that the body leaves out. The reviewers' searches with tables of odd column names found what mine could not draw.

### What didn't work

Four rounds of review were needed, each of one Claude reviewer on Opus and codex.

- Round 1: a column `true` of a table is `column2` in a body, so `x.column2` gave another column (111 and 222 in codex's case). `order by k, x.k` got a statement that the engine then refused with `column named twice in ORDER BY`. The advice to read a table by `k in (?, ?)` was wrong for an `on` with `>`: my check read the whole table, so it never tried the advice.
- Round 2: an alias `column2` beside a `*`, and `group by k + 1, x.k + 1`.
- Round 3, from both reviewers: `select a from (select p, a from c) as x join p ...`, where `c` has no `a`, read `p.a`. And a computed value in `where` can fail for a row that a join leaves out.
- Round 4: nothing that takes a form off the list.

Each fix but one made the list shorter. I had begun with a list that was too long.

The first recount failed. `cte-2268` gave `the engine computed 1 subqueries of a call whose subqueries SQLite does not run`, because the statements of the advice computed subqueries that the test counted for the call. `TestConn_differential` gave `"create index besides_items on items (h)": 8/8: attempt to write a readonly database`: a check that follows advice in the middle of a sequence must not write. It now takes the announced refusal there, and `TestEngine_besides` creates the indexes first.

A stray `cat >> /dev/null` in one of my commands waited for its input and cost 15 minutes. A run of `go test` without `-timeout` ended after ten minutes in the planted bugs.

### What I learned

SQLite gives a body names of its own for some columns, so "the same name" is no safe reason for a rewrite. And a check that follows advice must follow all of it, also the part that only saves reading.

### What was tricky

A name without its table. If each body has a list, the name can be written with its table, and a wrong list then gives an error. If a table without a list stands beside it, SQLite would refuse a name that both have, and the pass cannot know. That form is off the list.

### What warrants review

`rewriteBodies`, `owner`, and `termsDiffer` in `/internal/sql/stmt/rewrite.go`, with the reasons in the comment of `rewriteBodies`. To validate, run `go test ./internal/engine -run '^TestEngine_besides$' -besides 40000 -v`, which logs how many statements were written and which forms got the other message.

### Future work

The open points in the section "What a refusal beside another table says to do" of `/docs/todo/cte.md`. `between` with constants could join the plain conditions, with a draw of its own.

## Step 8: A planted bug that the sanitizer's runs hardly find, and the merge with the window functions

**Author:** hunt-fixes builder, a third one

### Prompt Context

**Interpretation:** CI's job `asan-engine (3)` failed, since `chainOrderCrossed` was found by its own violation in 1 of 100 seeds. Find the cause by counting, fix it by the project's practice, look for other bugs as thin, and then merge `main` with its window functions.

**Inferred intent:** No second shard should fail for the same reason, and no floor should fall without a reason.

### What I did

I counted the seeds that find `chainOrderCrossed` by its own violation, of 1,000:

| | Default | Default without crashes, as under the sanitizer | Hammer |
| --- | --- | --- | --- |
| `main` | 47 | 27 | 95 |
| This branch | 38 | 15 | 89 |

It now runs in the hammer environment, as `chainOnFilters` does, with 200 seeds. Then I ran the 151 planted bugs of the six profiles that this branch changes, without crashes. None failed, and seven needed more than half of their seeds. Of those, `returningDrawsOnce`, `bodyTurned`, and `chainOnMatches` moved to the hammer environment, `subqueriesReversed` and `groupScalarDraw`, which run there already, have 200 seeds, and `chainProbeShifted` is found by 112 of 1,000 and `tiesForward` has 200 seeds already, so both stay. `adviceComputes` moved too, from 10 of 1,000 seeds to 41.

In merging `main` at 7030994a, I kept the one message that this branch gives for every body without a rewrite, also for a body with a window function, in place of `run its SELECT and the rest as two statements`. No statement with a window function gets a rewrite, whether the function is in a body or around it.

### Why

The bug was thin on `main` already: without crashes, one block of 100 seeds there had 1. The profile `joins3` now spends 2 of 24 calls on groups with a column in two spellings, which draw no delivered order, and all its seeds draw other statements.

### What worked

A native build that leaves out the crashes gives what CI's sanitizer gave, seed for seed, so the counts needed no container.

### What didn't work

A run of the engine's tests under `-short` without `-timeout` ended after ten minutes in the planted bugs, which `-short` does not shorten.

### What warrants review

`rewriter.windowed` in `/internal/sql/stmt/rewrite.go`, and `orderNames` in `/internal/engine/spool.go`, which took over the refusal of the alias of a window function.
