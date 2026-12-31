# Diary: a `real` column holds no negative zero

`0.0` and `-0.0` are equal and still differ, so which of the two stands for a group depended on the order of the rows. The owner decided on 2026-12-28 that a write of `-0.0` into a `real` column fails, and that a statement fails where a computed value puts both zeros into one group and the choice would show. This is that piece, on the branch `no-negative-zero`, from `main` at 42081c89.

## Step 1: the write

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Do not rename the Rex session. Read the brief at .../handoff-no-negative-zero/brief.md and carry it out." The brief: "**The write.** Every way a value reaches a `real` column fails where the value is `-0.0`: `insert` of values, parameters, and expressions, `insert ... select`, `update`, an upsert's `do update`, a default (refused when the column is defined, where the default is a constant; at the write, where it is computed). It is an error of the data, at the row, like `integer overflow`; choose its text and exported error in the style of the others."
**Interpretation:** one check of the row that each kind of write makes, after its NOT NULL and before the storage looks for its key, and a static refusal of the literal default.
**Inferred intent:** a stored column has one zero, so no rule and no check has to know of two.

### What I did

`/internal/engine/negativezero.go` has the check and its error, `s4ql: negative zero for the REAL column t.r`, which is `engine.ErrNegativeZero` and an evaluation error. `insert`, `insert ... select`, `update`, and `do update` call it for each row, in `/internal/engine/operator.go`, `insertselect.go`, and `upsert.go`. `DEFAULT -0.0`, also alone in parentheses, is refused in `/internal/sql/stmt/recognize.go`. The public package has `ErrNegativeZero`.

SQLite stores the value, so the oracle of the tests gives each REAL column of the tables that it creates a CHECK that fails for `-0.0` and for nothing else (`/internal/sql/stmt/stmttest/negativezero.go`), and gives its failure the text of s4ql's error. So SQLite says when a write fails, and in which row.

### Why

A check in the storage would have come after the search for the key, and every message of the commit format would have needed one. The row that is written is the one place that every way of writing passes.

### What worked

The CHECK as an oracle: SQLite evaluates it after NOT NULL and before uniqueness, which is where s4ql has its check, so the order of the errors is compared too, for free.

### What didn't work

`TestGenerate` failed at once, since its generator drew `-0.0` as a default. SQLite's message for the CHECK is the name of the column, `CHECK constraint failed: r`, and not the text of the expression, which the first version of the oracle looked for. SQLite sets the count of changes to 0 on a CHECK that fails, while an evaluation error of s4ql leaves it, so the oracle restores the count.

### What I learned

SQLite 3.55.0 keeps the sign of `-0.0` in a strict `real` column, in an index, and in a key, and takes the two for one key: a second row with the other zero fails with `UNIQUE constraint failed`, and an upsert keeps the zero that is stored.

### What was tricky

The proposed row of an upsert fails also where a conflict would drop it. SQLite's CHECK does the same.

### What warrants review

The order of the check beside NOT NULL and uniqueness, in `insert.checkStored` and in the `do update` of `upsert.go`.

### Future work

None.

## Step 2: the open zero

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the brief: "Where such values meet in one group [...] and **both zeros are there and which one stands for the group can show** in what the statement returns or stores, the statement fails, by the data, when it runs. Where the choice cannot show (the value is not returned, or only counted), it runs."
**Interpretation:** whether a choice shows depends on what the statement does with the value later, so the group cannot fail where the zeros meet.
**Inferred intent:** no answer that depends on an order that the statement does not state, and as few refusals as that allows.

### What I did

A zero whose sign the order of the rows would decide is a value of its own, the open zero (`/internal/expr/openzero.go`): the real `0.0` with a mark. Groups, `distinct`, `union`, `min`, and `max` give one where both zeros meet (`zeroBugs.meet` in `/internal/engine/openzero.go`), and `openTies` gives one in rows that tie in an `order by`, under a `limit`, and in the window of a `row_number()`. An expression over one is computed for both signs, and is an open zero only where the two results differ. A statement fails where it returns one or writes one into a column: `s4ql: 0.0 or -0.0 by the order of the rows in the result column 2`.

With that, the static rules for the zeros went: the refusal of a real from a `union all` in `sequence.go`, `numbersZeros`, `oneExtremum`, most of `oneOrder`, `distinct.zeros`, the zeros of a unique set, and the number of the arm that `distinctRows` kept for a `union`.

### Why

A static rule has to refuse every statement that could show a zero. The mark says it of the data that is there.

### What worked

Every statement of the hand test that should fail failed, and every one that should run ran, on the first run that got past the spool.

### What didn't work

The first version of the open zero was a NaN in the row, which survives the spools but sorts, compares, and binds as something else than 0.0: every reader would have needed a case. The mark, an unknown field of the protobuf value, leaves the value equal to 0.0 for all of them.

`ReadSpool.Replace` then failed with `invalid: a row of 21 bytes for one of 11 in the read spool`, since it took only a row of the same bytes. It counts the bytes that a row has more now.

### What I learned

Rows can tie with both zeros only by a term that is computed, or where a `union all` gives a row twice.

### What was tricky

With a `limit`, the last row that it takes can tie with the first that it leaves out, so the sort must not drop that one, and the operator reads on to the end of the tie.

### What warrants review

`openTies` in `/internal/engine/openzero.go`, and `build.ties`, which says where it is needed.

### Future work

None.

## Step 3: checks that compare every zero

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the brief: "Checks then compare zeros to the bit with no excuse; result same with/without every index", and "model says exactly when the write fails and when the statement fails by the data".
**Interpretation:** each generated check has to know, from SQLite alone, when a write must fail and when the order of the rows decides a zero, so that neither a missing failure nor one too many passes.
**Inferred intent:** no excuse in which a fault could hide.

### What I did

For the write, SQLite says it itself: `stmttest.NegativeZeroChecks` gives each REAL column a CHECK that fails for `-0.0`, so the row and the column of the failure are SQLite's. For the zeros of a group, `stmttest.OpenZerosOf` writes the statement so that SQLite reads each table, body, and arm in another order, and the failure is due where two orders show zeros of different signs. All four generated checks, and the hand tests through the oracle, use the two.

`otherZero`, `bodyorder.go`, the refusals `GroupsUnsure`, `ZeroKeyRefusals`, and `NumberedZeros`, the cases of the models for which zero shows, and 19 planted bugs that only those showed are gone. The generators store `0.0` and a column `sg` of 1 or -1, and read the real times it, since a table can no longer hold both zeros.

### Why

A list of cases, as the excuses were, has to know every way in which SQLite can read. Other orders of the rows need no such list.

### What worked

The witness found faults in the generators' and the judges' own rules, and none in the engine.

### What didn't work

`CREATE TABLE` through the driver's `Query` ran twice under the wrapper, and `no such function: atan2` came from mattn's build, which has no math functions, so the wrapper registers it. `shuffle` left out the `with` of an `insert`, so a zero that a common table expression decided was "not due". A table named `raise` in an `update` gave `near ".": syntax error`, and the terms of an `order by` of a compound that name a table of an arm gave `1st ORDER BY term does not match any column in the result set`; the term is a position now.

A run of a temporary test over all profiles looked clean since `go test` prints nothing of a test that passes. It had to run with `-v` to say anything.

### What I learned

SQLite's `sign(-0.0)` is `0.0`. `atan2(x, -1.0)` is what tells the two zeros apart in SQL.

### What was tricky

A failure that comes at a row that the caller does not read, as with `QueryRow`, is not due for that call.

### What warrants review

`/internal/sql/stmt/stmttest/openzero.go`: a `do update` with a subquery is `Unsure`, the one place where a failure is taken on the engine's word.

### Future work

None.

## Step 4: a merge that keeps state between runs

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the lead: "Mind one thing for your work: whatever your change decides from a statement's text and schema (a stored real column counts as fixed) may be kept with the text, but nothing that depends on a parameter's value or on the data (a parameter of -0.0, both zeros meeting in a group) may be: check that the kept state does not hold such a result, with a test that runs one text twice, first without and then with a -0.0."
**Interpretation:** merge `origin/main`, read what `kept.go` keeps, and test the texts whose failure depends on the run.
**Inferred intent:** a second run must not take the zeros of the first.

### What I did

Merged 15af8e00. `TestEngine_kept` has a subtest that runs each text with 0, 0, 0, -0.0, -0.0, 0, 0 and in the reverse order, over selects, groups, `min`, `limit`, `distinct`, an update, and upserts, and compares each run with that of an engine that keeps nothing.

### Why

What is kept is the names, the choice of an access, and whether the order is total. Ties of zeros are found at each run.

### What worked

The test found that a kept run had no pins, since the first run worked them out on the way to the access, so rows that `where k = ?` fixes counted as ties. `build.ties` works them out itself now.

### What didn't work

After the merge `TestDifferential_defaults` and `TestHegel_series` drew a literal default of `-0.0`, which `create table` refuses, and `TestEngine_windowCarried` was refused with `GROUP BY over a DISTINCT whose order shows`. A body with a DISTINCT now gives its rows as they came where a computed term of the GROUP BY reads them, so that refusal is gone.

### What I learned

A run that takes a kept access never calls what computed it, so anything the computation left behind is missing.

### What was tricky

Nothing else.

### What warrants review

`/internal/engine/openzero.go`, `build.ties`, and `/internal/engine/distinct.go`, `level.arrives`.

### Future work

None.

## Step 5: planted bugs that only a zero showed

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the brief: "every planted bug of those profiles at 1,000 seeds with its control".
**Interpretation:** a bug that the checks found only by the zero that a wrong order showed needs another symptom, or must go.
**Inferred intent:** no planted bug that nothing finds, and no fault that hides behind the new failure.

### What I did

At 60 seeds eight older bugs were found by nothing: `groupSignedZero`, `unionsJoined`, `windowBodyScanned`, `forwardBackward`, `bodyTurned`, `differenceUnsigned`, `differenceSigned`, and `distinctShowsLast` by its own symptom. The order of a body still shows in one place: a term of the GROUP BY that a window function computes again from the row that stands for the group, whose `abs` overflows for one row and not for another. `crossedDraw.firsts` draws that, over every kind of body. `differenceSigned` changed nothing that a caller sees and is gone.

### Why

The order of a body is still a promise of the engine, so a bug that breaks it must still be found.

### What worked

After the draw each of the seven is found by its own symptom, the rarest by one seed in 20.

### What didn't work

The first draws read the table `goods`, which has an index in half of the seeds. Then SQLite itself reads the rows of `select distinct g, h, r from goods` by the index on `g`, and the overflow follows the index: 3 of 200 seeds failed without a bug, with `the engine gives "1/1: integer overflow", which no operator of the text has for a row that SQLite reaches`. `main` gives the same 24 differences on 144 tables, so this is older than the branch. The draw reads `zeros`, which has no index.

The driver check failed on texts of several statements in two ways. `mattn's Exec fails with s4ql: negative zero for the REAL column .action`: the wrapper found no table since a later statement of the text was refused by `stmt.Split`, whose parts before the error it threw away. And `s4ql gives exec: 1 affected` where SQLite gave 0: SQLite's failed CHECK sets the count of changes, and s4ql's own error does not.

### What I learned

A sweep that counts the violations says less than the test of the planted bugs, which counts only those by the first symptom, so the symptom has to cover both directions of the overflow.

### What was tricky

A seed that fails without its bug says nothing about the bug. It has to be read first, since it is a fault in the draw, in the judge, or in the engine.

### What warrants review

`/internal/sql/stmt/stmttest/crossed.go`, `crossedDraw.firsts`.

### Future work

The error of a computed term of a GROUP BY beside a window function follows the index in SQLite and the primary key in s4ql, for bodies and tables alike. It is an error of one side and rows of the other, and no zero.

## Step 6: a search, and the second review

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the brief: "fabrik's `code-review` skill with two reviewers: one Claude sub-agent on Opus and one codex reviewer on `gpt-6.3-astra`", and "Fix what matters, each with a test that fails first".
**Interpretation:** a second round over the branch after the work of steps 4 and 5, and a search of my own beside it.
**Inferred intent:** find where a zero that the order decides is still given without an error.

### What I did

A generated search of 400,000 statements over random tables and indexes found nothing, but one difference of two runs of one text: an open zero in the bound of an index was a new one in each run. A condition now compares with 0.0 there (`compared` in `/internal/engine/openzero.go`).

Then two reviewers read commit `56f5f73f7`. Both found the same two faults, and codex found four more:

- `select k * 0.0 as z from t group by k * 0.0, k order by z` ran. Groups that come in their own order were taken for told apart, though the ORDER BY had only some of their terms.
- `select avg(k) * 0 as z ... group by k order by z limit 1` ran for an integer `k`. The rule for "can this be a real" looked at the argument of `avg` and `total`, and not at what they give.
- `select k, row_number() over (order by k) ... order by random() limit 1` gave the first row always. The sort for the window took the LIMIT, before the shuffle.
- `row_number()` over a body under a LIMIT held every row, though its order tells the rows apart.
- Each tie kept its bytes in the budget of the statement after it was given.
- Beside a window function, a body that reads groups of several terms can have them in another order than SQLite, and so give a row for SQLite's `integer overflow`. The refusal that was there for groups of a body with an ORDER BY now covers this too, also beside another table of a join.

Each has a test that failed first.

### Why

The search had missed the first two since neither of its generators drew them. Both now do, and so does the profile `crossed`.

### What worked

Two reviewers that work apart: the two faults that both found were the two worst. After the fixes and with the new forms, another 400,000 statements found nothing in the engine.

### What didn't work

The first fix of the bound went to the place that sets the value of a subquery, which the subqueries of the select list use too, so `select (select z.r * by ... limit 1)` gave `real 0` where it has to fail. `TestEngine_groupZeros` caught it.

The new forms showed a gap in the judge: `order by q.a, 1`, where `q.a` is no result column, came as `OPEN ZERO NOT DUE`, since `OpenZeros` turned the order of groups that tie only where every term is a result. It now adds the others to the results.

One codex prompt was stopped by its content filter, and passed in plainer words.

### What I learned

A LIMIT leaves rows out that SQLite computes on its way, so s4ql can give rows where SQLite gives an overflow. `main` does that over a table (`select abs(v) from t order by x, v limit 1`), and codex reported the same over groups and over a DISTINCT. The roadmap has the rule, so I left it and wrote it down.

### What was tricky

Telling a fault from a rule: four of codex's findings gave rows where SQLite gives an error. Two of them hang on the row that stands for a group, where s4ql refuses what it cannot tell, and two on what a LIMIT leaves out.

### What warrants review

`build.ties`, `level.resorted`, and `addResults` in `/internal/sql/stmt/stmttest/openzero.go`.

### Future work

A `limit` over rows that can tie on a zero holds all rows in the sort, by the text alone, so it can reach `Options.SpoolLimit`. Holding the first rows and those that show a zero would be enough.

## Step 7: the planted bugs at 1,000 seeds, and two merges

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the lead: "the run of every planted bug at 1,000 seeds happens once, in CI (premerge), not on this machine", and later: "main is at 4d97fea4 now: #463 landed (queries of scans, pass-through operators, and sorts run as a cursor in the caller's goroutine ...)".
**Interpretation:** measure only my new and changed bugs here, merge, and hand the rest to CI.
**Inferred intent:** no run twice, and a branch that CI can take as it is.

### What I did

The six profiles that finished before the change of plan showed a fault in the test: older bugs such as `distinctEvicts`, `unionNulls`, and `sequenceCompared` failed with `finds the bug by another violation: ... and the order of the rows decides the sign of a zero`. A bug that changes rows or their order also changes which zeros meet. Every bug now has the two violations of the zeros after its own, and its own is still needed twice.

The merge with the cursors conflicted in `/internal/engine/engine.go` and `/internal/engine/spool.go`. The check for an open zero stands in `Rows.taken`, which both forms use. The second spool of ranked groups that tie is opened around the cursor of the first.

### Why

Without the two violations, premerge would have failed for most profiles that have reals.

### What worked

Each profile as a process of its own, whose results stay when a later one stops.

### What didn't work

One process over all 27 profiles at 1,000 seeds, with a timeout of 600 minutes, was at 11,327 of its 12,720 parts after 9 hours and 34 minutes, at a load of 50 to 70. It judges all bugs at the end, so the timeout would have lost every result, and I stopped it.

The run of the eleven new and changed bugs that were left was stopped too, after three hours on three cores without a result. So `negativeInserted`, `negativeUpserted`, `negativeDefault`, `groupZeroFirst`, `extremumZeroFirst`, `distinctZeroFirst`, `unionZeroFirst`, `openZeroEager`, `storedSigned`, `groupSignedZero`, and `groupLastKey` have no rate at 1,000 seeds from here, and those that do have it from the engine before the merge with the cursors.

### What I learned

`-test.timeout` counts wall time, so on a loaded machine it is a bet.

### What was tricky

`openTies` holds the rows of a tie, so it has no cursor, and a statement that needs it is still read by a loop.

### What warrants review

`Rows.taken`, `spooledGroups.rows`, and the loop in `TestSimulation_plantedBugs` that adds the violations.

### Future work

A cursor for `openTies`, which is in `/docs/todo/statement-cost.md`.


## Step 8: the first complete run of CI and of premerge

**Author:** builder

### Prompt Context

**Verbatim prompt:** From the lead, about the failures of the run at ebba5421: "reproduce by its seed (one process, GOMAXPROCS=3), show it, fix it; a bug found too seldom gets a stronger check or workload, and a floor or symptom moves only with the replayed seed beside it; say which causes are yours and which are on main."
**Interpretation:** sort 35 failed jobs by cause first, then fix each cause with its seed.
**Inferred intent:** no symptom widened to make a run green.

### What I did

The jobs had twelve causes, and one of them was on `main`: `orderedTwice` in `/internal/sql/stmt/stmttest/merged.go` took the alias of an expression for the column of that name. The refusals that this work removed had hidden it.

Two models of the event did not know that a sort holds more rows where rows that tie can have both zeros. `OpenZeros` did not know `o.*`. An `insert ... select` that failed for an open zero was judged with 24 orders, which do not always show it, and is now judged with 20,000.

`groupUnstable` and `unionAllLast` were found by the sign of a zero alone, so they went from 148 and 120 of 1,000 seeds to none. Both are now in the profile `crossed`, where a value that overflows shows the row that stands for a group: 402 and 152. `spoolReverseTies` and `groupKeyLate` keep their profile and have another violation first, as in the seeds 51 and 371.

Thirteen bugs were found "by another violation" that they do cause. Each got it beside its own, after I had read the seed: a write that fails names another row first, a zero is SQLite's other one, and a bug that a select shows under `order by random()`.

### Why

A planted bug that only a zero showed says nothing once the zeros are an error, so it needed another sign of the order.

### What worked

Reading the violations of all 150 shards of premerge at once, and comparing the rate of each bug with that in the README.

### What didn't work

My first fix of the count of rows in a sort broke the other user of the model: `the event of the join has statement.spool_rows "9", and the model "13"` in `TestGenerated/sequences/insubquery-68` of drivercheck. The model adds the rows of an `in (select ...)` after the number that I had already taken from the event. It showed only because I ran drivercheck for another reason.

A panel of two, Claude (Opus) and OpenAI (codex, `gpt-6.3-astra`), read the fixes. Both found that the count of rows in a sort was open for every computed column, also an integer, and that an `insert` which fails for an open zero was no longer checked for rows left behind. codex found that a qualified term in the ORDER BY of a compound could take the column of another arm. All three are fixed, the first and the last with tests. I tried its request that such an `insert` has to be shown due, and not only undecided: five seeds of `bodychains` are undecided, each with an ON CONFLICT whose rows have both signs, so that stays. An instance that gives the error of an open zero there in place of the one of a stored `-0.0` is not found by the generated check.

### What I learned

The counts of drivercheck were not the same in each run: `order: random: ok` was 79 to 82 for `aggregates`. A `QueryRow` of a select with `order by random()` reads one row, and whether that row has the open zero is chance. It reads all rows now, and three runs over every profile gave the same files.

### What was tricky

`openZeroEager` fails where no order shows two signs, so each of its seeds ran all 20,000 orders, and its shard under the sanitizer timed out. With this bug planted the check runs 500.

### What warrants review

`JoinModel.judgeEvent`, and the lists of violations in `TestSimulation_plantedBugs`.

### Future work

`/internal/engine/testdata/costs.tsv` has estimates for the new bugs, to be written from the next run of CI.


## Step 9: the merge with the access rules, the replay suite, and the order of `returning`

**Author:** builder

### Prompt Context

**Verbatim prompt:** "When your fixes of the 35 failed jobs are pushed, the merge of origin/main is your next step, and nothing else lands before you: resolve it file by file (your rule decides what a real zero does; their rules decide access and the order of returning rows), run the replay suite and retire or mark records with causes, recount (make recount, each moved count explained), follow TestJobs and TestReachedFiles, rerun what the merge touches, push, and wait with STATUS: question, ready for premerge."
**Interpretation:** one merge of four pull requests of `main` (#462, #464, #465, #466), and later #468, into this branch.
**Inferred intent:** the two sides, each right alone, have to be right together.

### What I did

I resolved the conflicts file by file. What `main` had for stored zeros of two signs went, also the parts that were new there: `meetsZeroSame`, the "other zero" of a max that is read from the end of a key, and a term in the refusal of an insert whose rows meet. Its ordered list of access rules, the order of `returning`, and the refusal of an `on conflict` without an `order by` stayed as they are.

`TestSeedReplays` had 28 records to change in `/internal/engine/testdata/replays.tsv`: 18 are now `miss`, seven are `retired` because their bug is gone, and three because their bug moved to the profile `crossed`. Three that were `miss` find their bug again. In `/internal/engine/testdata/examples.tsv` 18 rows went and six came, and in that of drivercheck nine went.

A panel of two, Claude (Opus) and OpenAI (codex, `gpt-6.3-astra`), read the merge commit. A search of 150,000 generated statements over random tables and indexes found no answer other than SQLite's.

### Why

A record that only `-0.0` in a table could show has nothing to replay, and says so with its cause.

### What worked

For each count that moved I compared it with the count here plus that of `main` less that of the common ancestor. Nearly all are that sum, so only the few that are not had to be explained by hand.

### What didn't work

Both reviewers found one fault of the merge, and no generated check had. `main` marks the select of an `insert ... returning` as one whose rows come in a stated order, and this branch gives an open zero to tied rows of such a select. So `insert into t (k, r, n) select 1, 0.0, 1 union all select 1, -0.0, 1 order by 1, 2, 3 returning k` failed with `s4ql: 0.0 or -0.0 by the order of the rows`, and without `returning` with `s4ql: negative zero for the REAL column t.r`. The second is right in both, since every order stores the `-0.0`.

The merge had also lost a test of `main` that stood between two tests about zeros, one refused statement, and, in an earlier merge, two passages of `/internal/engine/README.md`.

My script that marked the records read the lines of `go test -v` without `=== CONT`, gave results to the wrong subtest, and set 72 states wrong before I corrected it.

### What I learned

A conflict hunk that holds deletions of one side can hold an unrelated addition of the other. Comparing the names of all subtests of both sides with those of the merge finds it.

### What was tricky

`insertorder` and `bodychains` were drawn anew on both sides, so their counts are those of a third generator, and the rate of `meetsArms` went from 296 to 147 of 1,000 seeds.

### What warrants review

`reading.stores` in `/internal/engine/access.go`, and the causes in `/internal/engine/testdata/replays.tsv`.

### Future work

No generated check draws an `insert ... select ... returning` with both zeros and without an `on conflict`. Tests by hand have it.


## Step 10: one seed of premerge

**Author:** builder

### Prompt Context

**Verbatim prompt:** "the full premerge run 52906728690 passed 196 jobs and failed one: bugs-engine (101), job 163795177060. Read it (gh api --allow-escape-sequences repos/maragudk/s4ql/actions/jobs/163795177060/logs, filtered), reproduce at 1,000 seeds (one process, GOMAXPROCS=4), fix with the cause shown by a replayed seed, add the seed to the replay suite, push, add a section to the report, and wait with STATUS: question, ready for premerge."
**Interpretation:** find why one seed of `extremumZeroFirst` found the bug by a violation that is not listed.
**Inferred intent:** a listed violation has a known cause.

### What I did

Seed 4611687117939032452 of `bodychains` stores `max(z)` of a body where both zeros meet, and the planted bug stores the first of them instead of failing. The violation is `and SQLite s4ql: 0.0 or -0.0 by the order of the rows`. I listed it beside the other violations of the zeros in `/internal/engine/simulation_test.go`, and added the seed to `/internal/engine/testdata/replays.tsv`.

### Why

The check of a statement runs SQLite in 4 orders of the rows, and the walk of the log in 100. For this seed 4 orders do not show both signs, and 100 do, so only the walk of the log sees it. With 100 orders in the check of the statement, the seed has the listed violation too.

### What worked

Replaying the seed took under a second.

### What didn't work

This bug passed at 1,000 seeds before the merge, 723 of them. The merge drew the statements of `bodychains` anew, and I ran the bug at 100 seeds only afterwards, so premerge was the first to see the seed.

### What I learned

A finding of the walk of the log needs its own text in the list of a bug's violations.

### What was tricky

Nothing beyond telling the two numbers of orders apart.

### What warrants review

`givenZero` in `/internal/engine/simulation_test.go`, which every planted bug now accepts in its two forms.

### Future work

None.
