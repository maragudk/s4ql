# Diary: The order of names, and `group by` and `order by` by alias or position

Two small corrections of names. A join must give the error that SQLite gives when names in several clauses are wrong, and `group by` and `order by` must take a position in the select list and an alias of it.

## Step 1: The requirements

**Author:** names-order builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-names-order/brief.md and carry it out.

**Interpretation:** First, measure in which order SQLite resolves the names of a join's clauses, write that order in the roadmap, and make s4ql's errors come in it. Remove the item from `/docs/todo/joins.md`. The profile `joins` also draws a bare column name that one table has, and an ambiguous one. Second, build `group by 1`, `group by alias`, `order by 2`, and `order by alias` wherever the expression they stand for is supported there today, by SQLite's rules for a name that both a column and an alias have. A position out of range gives SQLite's error. `1+0` and a parameter are no positions. What stays refused names a rewrite that runs. The branch adds no profile: it extends `joins` and `aggregates`, and says which of their digests and rows moved. Eight planted bugs or more, a search of several thousand statements against SQLite, and an overlay test of the oracle check the work.

**Inferred intent:** Applications and generated SQL write `group by 1` and `order by total desc` all the time, and a wrong statement should get the error that SQLite's users know.

### What I did

I measured SQLite 3.54.1 with small probes before writing code, since the order of names is written down nowhere. SQLite looks up the tables first (FROM, then those of the subqueries of the select list, of WHERE, and of ON), then the names of the select list, HAVING, WHERE, and ON, and then those of ORDER BY and GROUP BY. ON is the last condition of WHERE, so its names come after those of WHERE and have no offset. The rule is in `/docs/roadmap.md` under "Order of names".

In the statement pass, `/internal/sql/stmt/names.go` takes the positions and aliases that the text alone tells, and leaves those that depend on the columns of a table: a position after a `*`, and an alias in GROUP BY, which a column of the table beats. `/internal/engine/names.go` resolves the rest against the tables, in SQLite's order, before the plan is built. So everything after it sees the column or the expression written out, and logs the same event.

The generated checks draw the new forms in the profiles `joins` and `aggregates` (`/internal/sql/stmt/stmttest/names.go`), and `stmttest.Named` resolves them apart from the pass and the engine. Eleven bugs whose names start with `name` are planted in the engine.

### Why

A caller who gets SQLite's error for the first wrong name can fix the statement as with SQLite. Resolving names in one place, before the plan, means that no operator has to know what a position is.

### What worked

Asking SQLite before writing each rule. Three things that I had assumed were wrong: an alias of a column wins in ORDER BY but loses in GROUP BY, a position of zero fails before a missing name and a position beyond the list after it, and SQLite reports the terms of ORDER BY before those of GROUP BY.

The search of my own, thousands of random statements run on both, found a fault that no check of the profiles had: `select hex(k), sum(k) as v from a group by v`, where `v` is a column of the table and the alias of an aggregate, gave the internal error `a column of type TYPE_UNSPECIFIED`. The refusal of the alias was recorded before the column had won. `TestGroupByName_refused` holds it.

### What didn't work

- `namePendingLost`, a planted bug, was found by no seed at first. SQLite keeps the error of a missing name in `is null` and goes on, and a comparison later in ON ends the walk with that same error, so the bug could not show. The generator now puts `is null` first in ON.
- `nameOnFirst` turned the conditions around and left them so, which gave internal errors far from the names. It now restores their order (`nameBugs.onFirst`).
- The run at 200 seeds failed seven bugs with `seed 4852 finds something without the bug`, on `select h + 1 as g, * from posts order by g`. The model of joins, which now also judges a select of one table, ordered the rows that tie by the index that was read, and the rule is the primary key. The model was wrong, and the engine right.
- A recount failed with `no run reaches "reached: joins: names: error: a missing name in ORDER BY", which is required, three times`. My `sed` that should have removed the four rare kinds used `\|`, which the `sed` of macOS does not know, so it removed nothing and said nothing.
- `TestCleanRuns/7795` failed with `Not true`: the statements of the profile `aggregates` have changed, so that seed no longer meets the bug. It uses 9619 now.

### What I learned

SQLite stops its walk of the names at an AND or an OR on the right of another condition, when a name before it is missing. That is why parentheses, which change no row, change which error comes (`Condition.Grouped`).

A full recount writes the rows of every profile again, and the rows of the others move by a few, because `main` has not been recounted since inserts of several rows, and the directions of scans are drawn anew. The files here keep the rows of the other profiles as `main` has them.

### What was tricky

What a `*` hides. `order by 3` after a `*` can be a column of the table or a later result column, and an alias after a `*` loses to a column of the `*` with the same name. Only the engine can say, so refusals that the pass used to give, such as a column named twice, come from both places with one message.

### What warrants review

`Query.resolved` in `/internal/engine/names.go` holds SQLite's order, and `TestNameOrder` compares it with SQLite clause by clause. `Named` in `/internal/sql/stmt/stmttest/names.go` is the second implementation of the same rules: a fault that both share would be missed by the profiles, and only the hand-written tests, which ask SQLite, would show it.

### Future work

When joins of three tables are built, the names of each further ON come after those of the one before it, and the generator has to draw them. The note is in `/docs/todo/joins.md`.

## Step 2: The self-review

**Author:** names-order builder

### Prompt Context

**Verbatim prompt:** The brief of step 1, which asks for the `fabrik:code-review` panel of Claude, OpenAI, and Gemini, for a fix of what is right with a failing test first, and for the panel again if engine code changes after.

**Interpretation:** Review the branch with the three families, fix, and repeat on the fixes until nothing is left that a caller could meet.

**Inferred intent:** A reviewer that has not written the code finds what its author did not think of asking SQLite.

### What I did

I ran the panel six times, first on the whole branch and then on the fixes, each time with Claude (Opus), OpenAI through `codex`, and Gemini through `agy`. In the sixth Gemini's weekly quota was used up (`Individual quota reached`), and I started no other reviewer in its place, so Gemini has read the branch up to 2ce5a017. I checked each finding with a statement on SQLite 3.54.1 and on the engine before fixing it, and wrote the failing test first. The search of my own ran again after each round, 60,000 statements a seed.

The findings that mattered to statements that somebody writes: the parameters of an expression that `group by 1` copies were counted twice, a position is one result column where an alias is the last equal one, a scalar subquery with a repeated term said so before the names after it, `min(k)` and `min(t.k)` counted as two aggregates and moved the row that a group shows, and `order by max(t.v)` was not taken for the result column `max(v)`. The last two were in the engine before this branch.

The rest is which error comes first where a subquery groups by an alias of an aggregate. Each round found one more such case. `subqueries.values` in `/internal/engine/subquery.go` now says which aliases of the outer query hold no column, and where two misuses compete in a write, s4ql refuses.

The sixth round found faults in the checks alone: the model of grouped selects took the engine's own answer to which group an ORDER BY sorts by, and the check of a correlated subquery took `order by 1` for a column named `1`.

### Why

Each fix is a new place for the same kind of fault, so the fixes were reviewed as the branch was.

### What worked

Reviewers who read the source of SQLite in the repository. They found by reading what no generated statement had met, such as the sorter that leaves out a result column which repeats a key.

Widening the search after each round to the shape that a reviewer had found. With `returning no` added, it found `delete from a where g = (select sum(h) from b group by max(g)) returning no`, which three reviewers had passed by.

### What didn't work

- My fix of the parameters compared offsets with `!=`, which broke `group by (g + ?)`. It is `<` now.
- My first `failedGroups` gave the scope of an aggregate without the aliases of the select, so `select g as n, count(*) from a group by sum(n)` lost its error. The next round found it.
- The model of `distinct`, taught to refuse a term that ORDER BY names twice, also refused `order by n, 0 - g` for `0 - g as n`, which s4ql takes. A reviewer found it by reading and was right about its effect: the short suite failed with `the engine refuses the DISTINCT with "", and the rules with "column named twice in ORDER BY; leave out the later one"` in twelve planted bugs, `TestDifferential`, and `TestSimulation`.
- `TestPrepare` failed with `Not true: no error`, since it had `order by 1` as its example of what is not supported. I had run the packages under `/internal` and not the one at the root.
- At 1,000 seeds, `nameFromZero`, `nameTableColumns`, and `nameStarOne` failed with `finds the bug by another violation`: `with other rows before its error`. Another order gives other rows before an overflow, and the list of symptoms had only the other rows without an error.
- A seed that I had added for `FuzzSQL` failed: `the engine gives not supported (s4ql: not supported: LIMIT without ORDER BY on every GROUP BY column (at offset 88)), and the rules []`. The rule compared the number of terms, and not whether they are those of GROUP BY. The engine was right.
- Ten minutes of `FuzzSQL` found `seleCt 0 from ts where k=(seleCt*from t1 order BY 1)`: `the engine computed no scalar subquery, and none fails by the rules`. The check of a subquery's value did not know the position. The next ten minutes found `seleCt sum(seC)from d4 group BY dAY*uniXepoCh()`, which fails on 40f0cdd7 too: the rules expect no refusal of a text column in arithmetic in GROUP BY.
- `TestDifferential` of `joins` at 400 sequences failed twice in 1,200 with `select of one table in sorted order with another error`, for a text of 640 bytes under a length limit of 1,000. The model sorted `select *` in a subquery, where SQLite keeps the key twice, and got `string or blob too big`. SQLite gives the rows for the text itself, as the engine does. The model sorts the primary keys alone now.

### What I learned

A grouping term that decides nothing for the groups still decides which of their rows comes first. So advice to leave it out can change the sign of a zero, or whether a `sum` overflows. The note is in `/docs/todo/joins.md`.

### What was tricky

Knowing when to stop. From the fourth round on, most findings were statements that both databases refuse, with another of two errors.

### What warrants review

`orderBy.group` in `/internal/engine/total.go` and `aggregateMisuse` in `/internal/engine/subquery.go`, for the errors of grouped subqueries. `recognizer.checkGroupColumns` and `writtenAs` in `/internal/sql/stmt/recognize.go`, for names with and without their table.

### Future work

`main` has got `count(distinct x)` since this branch began, in the same functions. A merge has to run the tests of both.

The rules of `FuzzSQL` need the refusal of a text column in the arithmetic of GROUP BY.

## Step 3: The merge with `count(distinct x)` and `case`

`main` had got `count(distinct x)` and `case` with its functions, both in the functions that this branch changes. The code that is no test merged by itself, and the work was in the tests.

### Why

Two features that were each checked alone are not checked together.

### What worked

A search of 38,000 statements against SQLite with both features in it found no fault. Reading which violations found the planted bugs `nameOrderColumn`, `nameValuePosition`, `nameGroupRange`, and `nameStarLast` showed why they were found so seldom, and a few changed statements in `namedGroups` and `joinDraw.alone` were enough.

### What didn't work

- `FuzzSQL` on `select sum(sec) from d4 group by day*unixepoch()` failed with `the engine gives not supported (column of type TEXT in arithmetic (at offset 33)), and the rules []`. The engine was right. The rules now look at `group by`, `having`, and `order by`.
- `TestDifferential` of the profile `conditional` failed after the merge with `the model of joins does not hold the statement: a column of the type REAL`. The profile draws joins, and so its selects of one table with a `*` and an ORDER BY went to the model of the joins, which this branch gives them. I had seen this in the simulation, and not here. The short run of `internal/sql` did not show it.
- The first recount refused to write: `no run reaches "names: ORDER BY a position after *", which is required, three times`. The new statements made an old one rarer. That one now draws its rare terms twice as often, and the number that is required stayed.

### What I learned

A profile that shares a switch, such as `DrawsJoins`, takes part in every change of what the switch does.

### What was tricky

A statement whose order is that of an index tells of a name that is read wrongly by its access first, before its rows.

### What warrants review

The condition in `pair.stepAlone` in `/internal/engine/differential_test.go`, and `clauseRefusals` in `/internal/sql/stmt/stmttest/selectlist.go`.

### Future work

Joins of three or more tables come after this branch, and need the same search.

## Step 4: The merge with joins of up to eight tables and expressions in VALUES

`main` had got joins of three to eight tables, which this branch had resolved names for in two only. SQLite's order over several ONs is the order of the text, after `where`, and the engine gives it. The profile `joins3` draws names now.

### Why

The rule was measured on two tables, and a join of more adds an ON for each.

### What worked

A probe with a wrong name in every pair of clauses over four tables gave SQLite's order at once. In `rootOf` of `/internal/engine/plan.go`, the first condition of an `on` with several is `Grouped` when a `where` or an earlier `on` comes before it.

### What didn't work

- The first run of `joins3` in `TestDifferential` failed with `the engine gives not supported, and SQLite 1/1: ON clause references tables to its right`. `judgeJoin` took every error of SQLite's prepare for one of names, and the refusal of a left join whose `on` names a later table never came to the model.
- The first recount had no row of the names over three tables, since the files hold only the kinds in `.kinds`. It ran again with floors for them.

- `chainLaterOnFirst` failed in the short suite at seed 153 with `the engine gives 1/1: no such column: other.k, and SQLite 1/1: ambiguous column name: h`. The bug takes a later `on` first, so it names the later wrong name. Its list of symptoms has that now.

### What I learned

A kind that is not in a `.kinds` file is counted and then dropped without a word.

### What was tricky

An `on` with one condition replaces a missing name that waits under `is null`, and one with two ends the lookup at it.

### What warrants review

`rootOf` in `/internal/engine/plan.go`, and `chainDraw.named` in `/internal/sql/stmt/stmttest/names.go`.

### Future work

The numbers of seeds that find the bugs `chain*` in `/internal/engine/README.md` were measured before `joins3` drew names.

## Step 5: The merge with expressions in RETURNING

`main` had got expressions in `returning`. Its names resolve in one table, and SQLite shows no alias there to another result column, so nothing of this branch's order applies. The merge also settled two open points of step 4: sums in `TestSimulation.tsv` that seemed not to be those of their cells, and the wider list of symptoms of `chainLaterOnFirst`.

### Why

A number that nobody can explain, or a list of symptoms that was widened because a run failed, hides the next fault.

### What worked

- With the counts below three printed too, each of the 5,140 sums of `TestSimulation` is exactly that of its cells. 498 of them have a cell with a count of 1 or 2.
- 12,000 joins with wrong names in several clauses gave SQLite's answer each time. With `chainLaterOnFirst`, 7,503 gave another error, and each of them named a later `on` than SQLite does. So the symptom is that of the bug alone.
- 1,500 writes with aliases, `t.c`, and wrong names in `returning` gave SQLite's rows and errors, or a refusal.

### What didn't work

- My script of step 4 reported `not by the cells of the two 53 largest 4`. It added the rows of the file, and the file has no row for a count below three.
- Three runs of the profile `selectlist` in `TestDifferential` gave 112, 112, and 111 for `listed: a failure at the first row`, and three of `conditional` 51, 49, and 52. `newPairWith` made its second instance without a seed, so that instance drew one at random.

### What I learned

SQLite gives no offset for a wrong name in an `on`, so a check of which `on` is named needs names that differ.

### What was tricky

`main` changed the counts of `aggregates`, `time`, and others without a change of their digests: a statement that each of them draws, `delete ... returning v + 1`, runs now, and was refused.

### What warrants review

The seed of the second instance in `newPairWith` of `/internal/engine/differential_test.go`.

### Future work

None.

## Step 6: The merge with primary keys of several columns

`main` had got primary keys of several columns, with a profile `keys`. The two meet in the model of joins and in what an `order by` of one table leaves tied.

### Why

This branch wrote the model of a select of one table for a key of one column, and `main` had the model read keys of several.

### What worked

- Every digest and count outside `aggregates`, `joins`, `joins3`, and `selectlist` is that of `main`, but for two of `time` in `TestDifferential.tsv`, which moved with the seed of `newPairWith` in step 5. Those of the four profiles are the branch's.
- Each of the 5,568 sums of `TestSimulation` is exactly that of its cells, with the counts of 1 and 2.
- 300 statements over keys of two and three columns gave SQLite's answer 220 times, and 80 were refused, or divided by zero, where the documents say so.

### What didn't work

My check of the order of the sorted columns reported six other orders, and all six were its own faults: it split a row at spaces, and took the second of two results with the name `z`.

### What I learned

The model's `if m.one` at the end of `JoinModel.Judge` can go: the kinds of the profile `joins` have a prefix of their own, so what `keyKinds` counts for a select of one table there is in no file.

### What was tricky

`JoinModel.nest` sorted the first column of the key alone and joined each back to its row, and `JoinModel.arrival` broke ties by it. Both merged without a conflict, and both were wrong for a key of several columns. They take every column of the key now.

### What warrants review

`JoinModel.nest` and `JoinModel.arrival` in `/internal/sql/stmt/stmttest/joinmodel.go`.

### Future work

None.
