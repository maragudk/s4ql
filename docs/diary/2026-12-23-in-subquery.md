# Diary: `in (select ...)`

Add `x in (select ...)` and `x not in (select ...)`, uncorrelated, to the conditions of `where`, `on`, and `having`, with SQLite's rows and errors. That it is built was decided on 2026-12-23, from [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md).

## Step 1: The requirements

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-in-subquery/brief.md` and carry it out.

**Interpretation:** The subquery of `in` is any uncorrelated select of one column that runs as a scalar subquery or as a statement: with aggregates, `group by`, `distinct`, a join, or `order by` with `limit`, over the same table or another. It works in the `where` of `select`, `update`, and `delete`, in `on`, in `having`, and beside `and` and `or`. It runs once for each statement, before the rows of the statement, where a scalar subquery would run, so a write sees its table as it was. Its values go into a set that is charged to the budget of the statement. NULL, empty sets, and errors are SQLite's, and a comparison of two types is refused. A correlated subquery, `in (select ...)` as a value, a compound select, `in table`, and a row value stay refused, each with a rewrite that runs. The checks are hand-written tests, a search of several thousand statements against SQLite, a profile `insubquery` in slot 32 of every generated check, at least eight planted bugs, and an overlay test of the oracle itself.

**Inferred intent:** Let an application write the condition that 19 of 24 sampled applications use, 11 of them in a write, where no single statement can replace it.

### What I did

I read the agreements, the research, the statement pass, the engine's subqueries, joins, spools, and expressions, and the model of joins that the generated checks use.

### Why

The subquery can be any select that runs as a statement, so where its body is built decides how much of the engine is written twice.

### What worked

Reading how a query is built: every form that a statement supports, a join or a `distinct`, is already behind one function, `build.node`.

### What didn't work

Nothing failed here.

### What I learned

A list of `in` serves no lookup today, so a set has no rule of an access to take over.

### What was tricky

SQLite's order of errors differs between a select, which finds every table before any name, and an `update` or `delete`, which finds the table of a subquery when it reaches it.

### What warrants review

Nothing yet: no code changed.

### Future work

None from this step.

## Step 2: The form in the pass, the evaluator, and the engine

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** build the condition as a filter over a set that is read once.

**Inferred intent:** as in step 1.

### What I did

The statement pass recognizes the form in `/internal/sql/stmt/in.go`, with a refusal and a rewrite for each form around it. `/internal/engine/in.go` builds the body by `build.node`, as a statement, and reads it into a set. `/internal/expr/expr.go` computes it in HAVING through `expr.Env.Set`. The set was a Go map beside a `core.ReadSpool` until `main` got `core.ValueSet` with `count(distinct x)`; after the merge it is that set, which got `core.ValueSet.Has`.

### Why

A body that is built as a statement needs no second implementation of joins, groups, or `distinct`.

### What worked

The merge took code away: the map, the move to the spool, and `core.ReadSpool.Buffered` went.

### What didn't work

`select t.k from t join u on u.k = t.k and t.k = (select k from missing1) where t.k = (select k from missing2)` gave `no such table: missing1`, and SQLite `no such table: missing2`. It is older than this work and held for scalar subqueries and `exists` too. `subqueries.tables` now looks the tables of `on` up last.

### What I learned

SQLite resolves every name of a statement before it counts the columns of a subquery, so an error of the build must wait. `inSet.keep` holds one error of each kind until its turn.

### What was tricky

A write in a read-only transaction: the refusal of the body comes before `attempt to write a readonly database`.

### What warrants review

`subqueries.setNames` and `inSet.keep` in `/internal/engine/in.go`: the order of errors.

### Future work

A correlated subquery in `in`, and lookups by the values together with those of a list.

## Step 3: The generated checks and the planted bugs

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** a profile `insubquery` in slot 32, a model, eleven planted bugs, and a check of the oracle.

**Inferred intent:** as in step 1.

### What I did

`/internal/sql/stmt/stmttest/insubquery.go` draws the statements. `/internal/sql/stmt/stmttest/insubquerymodel.go` plans each body as a statement of its own and writes its values as a list. Slot 32 did not exist, since `stmttest.Slots` is 32 and the slots count from 0, so seeds from 2^40 are now those of the slots 32 to 63. A script compares every row, kind, and digest of the other profiles with `main`: none moved.

Three overlays, outside the tree, each made `TestDifferential` and `TestSimulation` fail within seconds: an engine that takes every condition of the form for true, SQLite failing on each such statement, and a model that forgets a NULL.

### Why

The model must not ask SQLite for the answer to the form itself, and the direct comparison beside it must.

### What worked

A search of my own: 3,000 seeds of 25 statements, in every draw of directions, gave 53,039 equal answers, 15,115 of them with rows, and seven differences, each of a known kind.

### What didn't work

At 1,000 seeds two bugs failed with `finds the bug by another violation`. Seed 1099511641856 of `inEmptyNull` had `the write fails with "s4ql: division by zero in / (at offset 34)", and the rows of its condition the error ""`, and seed 1099511640736 of `inOwnChanges` had `statement.in.values "3", and the model "2"`. Both seeds pass without the bug. The first wrong write there is one whose caller never learned its outcome, of which the simulation compares only the rows that its commit has. What the commit lacks shows in later statements.

### What I learned

A refusal of two types had no rewrite in its message. Reading the brief again found that, not a check.

### What was tricky

Python's `splitlines` splits a line of `testdata/reached` that holds a control character. `split('\n')` does not.

### What warrants review

`laterSeeds` in `/internal/sql/stmt/stmttest/profile.go`, and `setDrift` in `/internal/engine/simulation_test.go`.

### Future work

The simulation could compare the rows that SQLite changes with those of the commit also for a write of unknown outcome. That holds for every profile.

## Step 4: The review, in seven rounds

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** run the panel of three model families, fix what is right with a test that fails first, and run the panel again on each change of engine code.

**Inferred intent:** as in step 1.

### What I did

A Claude reviewer on Opus, OpenAI, and Gemini reviewed the whole branch. Later rounds reviewed each round's fixes. Gemini stopped in round 2 with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`, so a second Opus reviewer took its place in round 3, on the diff of rounds 2 and 3 together. Rounds 4 to 7 had Claude and OpenAI alone.

The faults in the engine that they found, and that are fixed:

- A condition of `having` on grouping columns with a subquery was tested on the rows, as one with a list is. SQLite tests it on the finished groups, so its `integer overflow` was lost. The model had the same fault, so no generated check could see it. `inHavingEarly` now plants it.
- An `order by` of a computed alias without a `limit` in the subquery made the engine panic with an index out of range, in `/internal/engine/operator.go`.
- The aliases of a scalar aggregate replaced those of the statement, so a correlated `in` after one gave `no such column`.
- A name with its table before `is null` was counted one level too low for SQLite's limit of depth. That is older than this work, and shows without a subquery.

### Why

The rest of the findings are about advice. A refusal says what to write instead, so advice that gives other rows is a wrong result one step later.

### What worked

A run of each claim through SQLite and the engine before a fix. Some were differences that are already recorded.

### What didn't work

- The first advice for a correlated `not in` was a left join on the equality alone. It gives other rows where either side is NULL.
- Its second form, with `or x is null or c is null`, was refused where a side is no column, where no equality gives a lookup, and where two types meet. Each round found the next such case. I had tested the advice only with `u.k = t.k` and bare columns.
- For `in (select distinct a ... order by k desc limit 1)` I advised a `group by` with `max(k) desc`, first for every descending key, then only for the first term. Each version gave other rows in the next plan that a reviewer tried. The advice is now to read the values first, and the advice for a `distinct` outside `in` is again that of `main`.
- The planted bugs at 1,000 seeds stopped at seed 1099511657888, which found something without a bug: `the engine refuses the join with "join without a lookup on posts; ...", and the rules with "left join without a lookup on posts; "`. The statement has two refused subqueries, and the model knew only the first in the text. Both refusals are right, so the model now takes either.
- `TestConn_differential` failed with `distinctmodel.go:801: SQLite does not prepare the model of a join, ... no such column: "x"`. A count of the model of `distinct` took the subquery of an `in` for a scalar one.

### What I learned

A rule for when advice holds is better stated narrowly than corrected case by case. The join is now advised only between columns of one type, and everything else gets the advice to run the subquery for each row.

### What was tricky

For `distinct` with an `order by` outside its list, SQLite's answer follows the row of each value that its scan visits first. No rewrite gives it in general.

### What warrants review

`inner.pairs` and `correlatedSet` in `/internal/engine/in.go`, and `build.atStart`, which gives the error of a long text at the time that SQLite computes it.

### Future work

- In a join, SQLite counts the depth of `having` one higher than the pass does.
- For a list of three constants or more inside an `or`, `textsAtStart` in `/internal/engine/or.go` computes a long text at the start, where SQLite waits. That is older than this work.

## Step 5: The merge with `case` and its functions

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** `main` moved by #383 before the final runs, so merge it first and run everything on the result.

**Inferred intent:** as in step 1.

### What I did

I merged `main`, which brought `case`, `coalesce`, `ifnull`, `nullif`, and `iif`. Twenty files conflicted. In `/internal/expr/expr.go` both sides had changed `Program.typeOf` and split `sortOf`. A subquery of `in` can now have values of several types, as in `r in (select case when a > 5 then r else 0 end from u)`, so `inSet.Type` gives `expr.TypeNumber` or `expr.TypeMixed` for it. The refusal then says to give the values one type, and not to convert them in the application.

`stmttest.Conditional` was my function and became `main`'s profile, so the function is `stmttest.FormOf`.

### Why

The final runs count only on the state that the lead merges.

### What worked

A merge of the documents word by word. Their paragraphs are single lines, so git reported whole paragraphs where a word had changed on each side.

### What didn't work

`sed 's/\bstmttest...'` on macOS knows no `\b` and changed nothing, which `go vet` showed.

### What I learned

`main`'s `Profile.DrawsJoins` is what the checks ask now, so a new profile with joins sets it there.

### What was tricky

The two reasons for a refusal of types meet at one place in the engine and one in the evaluator, and each needs its own advice.

### What warrants review

`unmet` with `subqueries.convert` in `/internal/engine/operator.go` and `/internal/engine/subquery.go`, and the case `stmt.ExprIn` of `Program.typeOf` in `/internal/expr/expr.go`.

### Future work

None from the merge.

## Step 6: What the final runs found

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** the brief's runs on the final code.

**Inferred intent:** as in step 1.

### What I did

The short suite and the differential test at 400 sequences failed, and I fixed each cause:

- `inHavingEarly` was found by 3 of 100 seeds. The profile had drawn a sum that overflows beside any `having`. Now a fifth of the grouped selects have it with `in (select ...)` alone on the grouping column, and 37 of 200 seeds find the bug.
- The differential test reported `the engine gives columns "k INT", rows ["3" "4"], and SQLite for the text 18/18: string or blob too big` for three seeds of 400. That is the known difference inside an `or`, which `judgeJoin` now accepts for that error alone, with an `or` in the statement.
- `TestIn` in `/conn_test.go` had the old text for an empty list, and a plan in `/internal/engine/results_test.go` lacked the aggregates that `main` now writes.

As the profile's sequences changed anyway, it also draws `case` and its functions on both sides of `in` now. That found a rule of the driver's check that took `select -k from posts` for `select *`.

### Why

A bug that few seeds find means that the profile is too weak, by the brief.

### What worked

Running at the nightly's size. The default size had passed.

### What didn't work

I had started the planted bugs at 1,000 seeds three times on a state that then changed.

### What I learned

The 100 seeds of the default run come first, and only then the 1,000.

### What was tricky

`update posts set g = ? where h in (select * from authors) and h in (select -k from posts where k < 4)`: s4ql gave SQLite's error, and the check expected a refusal.

### What warrants review

The exception in `judgeJoin` in `/internal/engine/join_test.go`.

### Future work

None.

## Step 7: The merge with joins of three tables, and the last review

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** #384 on `main` changed `stmt.Select.Join` into `Joins`, and conflicted with this branch in 16 files. The brief also asks for another review of engine code that changed after the panel.

**Inferred intent:** a branch that the lead can merge as it is.

### What I did

I merged `main`, and gave `insubquery` bodies that join three tables, and joins of three tables around the subquery. Claude and OpenAI reviewed the resolution. I fixed what they found, each with a test:

- `namesOf` in `/internal/engine/in.go` read the `on` of the first join of a subquery only, so a correlated name in a later one gave `1/1: no such column: t.n` where SQLite runs the statement.
- The advice for a correlated `in` in the `on` of a left join adds rows with NULL in the application. The joins after it would not have seen them, so a longer join gets advice of its own: write the keys that pass into `on`. The first text of it dropped a `where` that an earlier join looks up by, and did not ask for the columns that the condition names.
- `no such table` named the table of a subquery in `having` before one in `on`. SQLite looks them up in the other order, also for two tables.
- `statement.subqueries.access` said `full_scan+primary_key` for three lookups by primary key.
- The refusal inside `case` gave no way for a correlated subquery, or where the `in` is a value.
- `stmttest.JoinModel.Judge` would have panicked on a join of three tables with `in (select ...)` in `on`. Nothing drew one until then.
- The exception of step 6 took every select with an `or`. `stmttest.HasSetInOr` narrows it.

### Why

`main` had moved under the final runs, and the feature touches the same loops.

### What worked

Both reviewers looked at the merge alone. The search of my own, with joins of three tables added, found no difference in 26,766 statements that both ran or refused alike.

### What didn't work

At 1,000 seeds seven of the twelve planted bugs failed on symptoms that their lists did not name, such as `finds the bug by another violation: [... the event of the DISTINCT has statement.access "none", and the model "full_scan"]`. Each run stops at the first such seed, so it took several. I replayed each seed without its bug, where it passed, before I named the symptom.

### What I learned

A profile that draws only what one branch knows hides what a merge creates.

### What was tricky

`inOwnChanges` was once found only by the replay of the log at the end: the last write was a `delete` whose commit had an unknown outcome, and it deleted other rows.

### What warrants review

`lateSubqueries` in `/internal/engine/results.go`, `readSet` and `correlatedSet` in `/internal/engine/in.go`.

### Future work

None beyond the open points in `/docs/todo/in-list.md`.

## Step 8: One more review, and the merge with expressions in `values`

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** engine code changed after step 7's review, so it needed one more. #387 landed on `main` while the final runs went, and conflicted in 23 files.

**Inferred intent:** as in step 7.

### What I did

A Claude reviewer read the answers to the last review and ran about 90 statements. It found that `firstSubqueryTable` in `/internal/engine/results.go` looked up one table of a subquery that joins several, so `select z.* from t where k in (select x.k from u x join missing y on y.k = x.k)` gave `no such table: z` where SQLite gives `no such table: missing`. I fixed that and two stale lines in the documents.

Then I merged `main`. The conflicts were lists that both branches had added to, and I resolved them with a script: Go code by hand-written rules, and the long lines of the READMEs word by word with `git merge-file`.

### Why

OpenAI's quota was at 99% and Gemini's at 100%, so neither could review.

### What worked

The digest of `insubquery` and its count rows are the same before and after the merge, so the merge changed no statement that the profile draws.

### What didn't work

`git` merged `/internal/sql/stmt/recognize.go` without a conflict, and the result was wrong: `insert into t (k, a) values (1, 1 in (select a from u))` was refused as `IN of a subquery in SET`, and `in (select ...)` in a `case` in `values` got advice about the columns of a statement that has none. No test of either branch had such a statement. `TestValuesAdvice` and `/internal/sql/stmt/check_test.go` have them now.

### What I learned

Two branches that each name what they refuse need a look at every place where one's syntax stands in the other's, also where `git` reports no conflict.

### What was tricky

`main` had given `/internal/sql/stmt/stmttest/profile.go` slots that a profile names itself, which this branch had solved in another way. `InSubquery` now uses the way of `main`, with slot 32 as the last one allowed.

### What warrants review

`setInValue` and `noSet` in `/internal/sql/stmt/recognize.go`. No reviewer has seen the resolution of this merge.

### Future work

None beyond step 7's.

## Step 9: What CI found, and the merge with expressions in `returning`

**Author:** a second builder

### Prompt Context

**Verbatim prompt:** a brief of the lead: find the cause of the three failed checks of #388 (`sql`, `asan-engine (1)`, `asan-engine (4)`) and fix each there, review `fd5dc6b0` and the last merge, merge `main` again, and run what never ran on the final code.

**Interpretation:** no floor and no accepted symptom changes without its cause shown.

**Inferred intent:** a branch whose CI passes for the right reasons.

### What I did

- **`sql`:** `/internal/engine/testdata/reached/TestSimulation.tsv` had no exact row of `insubquery`, and the sums of `default` and `hammer` left its seeds out. The full `TestSimulation` had not run on the branch, only its shard, and a shard checks no exact count and no sum. I recounted in full.
- **`asan-engine (1)`:** a case of `TestEngine_inSubqueryErrors` required that SQLite take a record just over the limit. SQLite measures a record in `OP_MakeRecord` only where it needs more than `szMalloc`, the memory that the register has. The address sanitizer gives exactly what is asked for, so SQLite refuses there. The case takes both answers of SQLite now, and still one of s4ql.
- **`asan-engine (4)`:** `inLimitDropped` was found by its own violation in none of the first 100 seeds without crashes, and the sanitizer runs none. I moved it to the hammer environment, as `turnMixed` and `chainOnFilters`, and `inEmptyNull` and `inKept` with it, which were found in 7 and 10 of 300 there. The floors are the same.

Then I merged `main` with #389, and recounted.

### Why

A shard is quick, and it says nothing about the sums of a file of counts.

### What worked

An overlay that turns the crashes off gives on a Mac the counts of CI's sanitizer, seed for seed: 54 of 100, none by its own violation.

### What didn't work

The recount after the merge changed four rows of `conditional` and `time` in `TestDifferential.tsv`, `listed: a failure at the first row` and `at a later row`. Three runs of the same code gave 52, 53, and 51 for one of them. The second instance of a pair draws a seed of its own for its directions. I kept the rows of `main`.

The twelve planted bugs at 1,000 seeds then stopped at `inKept`: seed 1099511640544 finds it in the hammer environment by "the replay of the log holds", which was not among its symptoms. The seed passes without the bug. With it, an `UPDATE` late in the run, statement 343, takes the values of an earlier run, and writes the row 7 of `posts` where it should write the row 12. The count is right, the row 7 already held the `NULL` that the `UPDATE` sets, so the commit agrees with SQLite, and nothing reads the row 12 again before the replay. I added that symptom to `inKept` alone.

### What I learned

`in (select ...)` inside a `case` in `returning` was refused with the advice to run the subquery before the statement. For `delete from t where k = 2 returning case when k in (select k from t) then 1 end` that gives 1, where SQLite gives NULL. `exists` there had the same fault on `main`, and advised a left join too. Both give the message of a subquery in `returning` now.

### What was tricky

Nothing in the resolution: the lists of both sides are whole, and `ProfileOf` looks a profile up by its slot.

### What warrants review

`noSubquery` and `noSet` in `/internal/sql/stmt/recognize.go`.

### Future work

Seed the second instance of a pair from the sequence (`/docs/todo/generated-workload.md`).

## Step 10: Merge with a CTE or a subquery in `from`, names of `order by`, and keys of several columns

**Author:** a third builder

### Prompt Context

**Verbatim prompt:** a brief of the lead: merge `cte-from` and then `in-subquery` onto `names-order`, which holds keys of several columns, keep one mapping of the later seeds, and test the features where they meet.

**Interpretation:** the lists of every side stay whole, and each statement that two features make possible gives SQLite's answer or a refusal that runs.

**Inferred intent:** the three land together, and none is weaker for it.

### What I did

- **The stages of a statement.** `buildQuery` in `/internal/engine/operator.go` runs the checks of names, bodies, and subqueries of IN as one sequence, and a body gets its sets in `/internal/engine/body.go`.
- **The seeds.** `insubquery` takes its seeds from `1 << 62`, as `keys` does, so its counts are new. Its floors are a third of the new counts.
- **Messages.** A CTE or a subquery in the `from` of a subquery of IN says to write the values in the list. A correlated IN in a write of a table with a key of several columns says to write the keys in the `where`, since IN takes no row value.

### Why

A message that tells to write such keys in a list gives advice that s4ql then refuses.

### What worked

Generated statements over keys of two and three columns, with `in (select ...)` in a body and around one, `group by` and `order by` by alias and position, and writes with `returning`. Each gave SQLite's answer, or a refusal that the documents have.

### What didn't work

The recount found that no run reached `sub-select returns 2 columns - expected 1` any more. `judgeJoin` had learned from the names to return early for a statement that SQLite does not prepare, so the model of IN no longer saw one.

Five floors of kinds that few sequences reach fell out with the new seeds, such as `delete with in that the rules refuse`, which had three in one environment.

### What I learned

A count of zero for a kind that a third of the sequences used to reach is a fault of the harness, and not chance.

### What was tricky

`JoinModel.Query` moves a condition of HAVING on the grouping terms alone to the rows. An IN of a subquery has to stay on the groups.

### What warrants review

`check` and `stream` in `/internal/engine/body.go`, and `judgeJoin` in `/internal/engine/join_test.go`.

### Future work

None.

## Step 11: The merge with `like`

**Author:** a third builder

### Prompt Context

**Verbatim prompt:** a brief of the lead: merge `like`, show that the widened symptom of two planted bugs is theirs, account for five floors that the new seeds lost, and test the features where they meet.

**Interpretation:** a list that knows IN and OR has to know LIKE too, and a floor changes only with its cause shown.

**Inferred intent:** the branch reaches `main` with nothing weaker than on the three branches it came from.

### What I did

- **LIKE over a body.** `merge.condition` in `/internal/sql/stmt/merge.go` puts the values of a merged body into the pattern and the escape character, as it does for the list of IN. `Body.special` in `/internal/engine/body.go` counts a LIKE among the tests, so a condition on such a column streams the body.
- **The two bugs.** `TestEngine_bodyDirectionBugs` shows why `bodyConditionDropped` and `bodyListByName` draw no direction for a body: each lets an index or the key give the order.
- **The rare kinds.** The profile `insubquery` draws more writes that the rules refuse, more subqueries that fail in an OR, for some row or for none, and more texts that are too long. Each of the five kinds has its floor again.

### Why

The branch before the merge, run on the seeds that the profile has now, reaches the same counts as the merge in each of 2,000 sequences of the two differential tests and 800 seeds of the simulation. So the merge lost nothing, and the kinds were rare: a delete that the rules refuse came nine times in those 800 seeds. More seeds would have cost time in every run for a few statements.

### What worked

Reading each place that names IN, and asking whether LIKE belongs there. Both faults were in code that merged without a conflict.

### What didn't work

`select v from (select v from m) where v like 'P%'` failed with `internal error: LIKE with a value or with 0 operands after it`. A `like` in the list of a body, tested in the `where` around it, failed with `internal error: LIKE of the operator 14 with 2 operands in a comparison`.

### What I learned

No profile draws a LIKE over a body, so the generated checks of the merge would have passed with both faults. `TestEngine_bodyLike` holds these statements.

### What was tricky

The first draws missed their kinds. Each table has an index on `p`, so a join on `p` in a subquery is never refused, and one on `h` is. A text of arguments alone is computed before any row, so the error of a row needs a column in it.

`or` and `like` share one harness on `main`, and IN of a subquery had extended that of `or`. The three now share it, and `HasSet` keeps apart what only a subquery needs.

### What warrants review

`merge.condition`, `Body.special`, and the new draws in `setDraw.tested`, `setDraw.integers`, and `setDraw.change` in `/internal/sql/stmt/stmttest/insubquery.go`.

### Future work

None.
