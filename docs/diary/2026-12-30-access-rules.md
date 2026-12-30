# Diary: the rules of a statement's access, as one ordered list, and three new ones

The access of a statement follows from the statement and the schema alone, by one ordered list of rules in one place, as a trial that Markus agreed to on 2026-12-30. Three rules come with it: a `min` or a `max` by the end of a key, an `or` by the ranges of one key, and an index that answers alone.

## Step 1: The list, the three rules, and what checks them

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** "Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-access-rules/brief.md and carry it out."
**Interpretation:** The brief asks for the choice of an access as one ordered list in code and in the roadmap, with every statement reading as before unless a new rule applies; for the three rules, each with a proof, tests against SQLite, and exact counts; for an attribute that shows the access; and for models, a profile, planted bugs, and a search of 300,000 statements.
**Inferred intent:** Rules that were added case by case start to conflict. A list with a place for each rule keeps the next ones cheap and predictable, and the three rules remove the largest reads that the profiles of 2026-12-29 showed.

### What I did

I wrote down where the engine chooses an access, and moved the order of precedence into `accessRules` in `/internal/engine/rules.go`. The three rules are entries of it, built in `/internal/engine/ends.go`, `/internal/engine/ranges.go`, and `/internal/engine/used.go`. The core got `core.IndexScan.Ranges` and `core.IndexScan.Columns`. The span and the event of a statement got `statement.reads`. The models in `/internal/sql/stmt/stmttest/` know the rules, the profile `access` draws the forms, and six planted bugs aim at them.

### Why

The choice already came from one function, but its order stood in the control flow. A new rule would have been another `if` whose place nobody had to state.

### What worked

A copy of the old choice, run beside the new one in every test, showed each statement that reads in another way, with no need to record accesses and compare files. It is not committed.

A scan that asks for some columns alone leaves the others without a value, not with NULL. The planted bug `columnsLacking` fails with "internal error: a comparison of a value of kind text with one of kind not set", so a mistake in this rule cannot give a wrong answer.

The profile found faults that my hand tests had not, below.

### What didn't work

The planted bugs first found almost nothing, because an engine with a planted bug never read an index alone. The cause was a real fault: a statement in a text of several had no names, so the rule of the columns did not hold for it, and the same statement read in two ways depending on how it was sent. `TestEngine_reads` pins it, and also a write that a read-only transaction refuses, which had the same gap in `/internal/engine/tx.go`. I found the second by printing a stack wherever the names were missing, over the hand tests.

I ran a test binary without the limit on its cores that the lead had asked for: `export GOMAXPROCS=3` in one shell call does not hold in the next. A process at 467 % showed it. The scripts set it in the command now.

### What I learned

SQLite may read the whole index for an OR of ranges in one statement. A `union all` of one select for each range seeks each, and its ORDER BY has to name the terms by their places.

### What was tricky

NULL at the start of a key. A `min` needs the rows with a value first and those without last, which is two scans, since a select whose rows are all NULL must still see that a row passed when it has a HAVING.

Which rows are read decides which error comes. The models had to learn that the rows after the first of a `max`, and those in no range of an OR, are not tested.

### What warrants review

The order of the list, whether a range of an OR can give a row twice or lose one (`keyOrdered` in `/internal/engine/ranges.go`), and whether a name can be used that the text does not have (`textNames` in `/internal/engine/used.go`).

### Future work

The open items are in `/docs/todo/access.md`.

## Step 2: The review, and what it and the checks found

**Author:** access-rules (fabrik:builder)

### Prompt Context

**Verbatim prompt:** The same brief as in step 1.
**Interpretation:** A review by a Claude reviewer on Opus and by codex on `gpt-6.3-astra`, each finding that matters fixed with a test that fails first, and then the checks again.
**Inferred intent:** The choice of an access touches every read, so faults in it should be found before the merge.

### What I did

Both reviewers read the first commit. I fixed eleven of their findings in `a12337a4d`, and ran the checks of the profile `access` and of the others again.

### Why

Both found the same main fault, independently: beside an OR with one side of `=`, a range outside the bounds around the OR was still read, so a condition could be tested on a row that no plan of SQLite reads.

### What worked

Three narrow questions to codex, on ranges, on reading an index alone, and on whether a value or the data can choose, gave concrete findings. No reviewer found a choice that depends on the data or on a value.

The planted bugs of other features, which I ran although they are not mine, showed what the new rules hid. `maxByLength` was found by 3 of 100 seeds, one by its own violation, since a `max` that reads the end of a key compares nothing. The bug now also reads on from the end, and 100 of 1,000 find it again.

The search ran again after the fixes: 310,000 random statements with five new seeds, on databases with and without each index, gave no difference from SQLite. The engine refused 28,591 of them.

### What didn't work

A reviewer called the map in `lowestValues` needless, and without it the accesses of two runs of one statement were no longer equal, which `TestEngine_ranges` compares. I took the change back.

A run of the profile `aggregates` over 1,000 seeds failed without a planted bug, at seed 15219: "the run reads the rows by a scan of the index REGEXP [...] that covers the statement, and the model chooses a scan of the index REGEXP". A generated table had a column called `1`, and the model took the number 1 of the text for its name. `stmttest.Unnamed` now leaves out numbers, parameters, and blobs.

The driver check failed on writes with an OR on a table with a primary key of several columns: "the model of joins does not hold it: a write to a table whose primary key does not have one column". SQLite judges those of this profile now.

The judge that reads the text of a statement, `/internal/sql/stmt/stmttest/raised.go`, demanded an error for a row that the engine no longer reads: seed 4611686018430588594 of the profile `crossed`, "the engine gives [...] rows [\"0,null\"], and a value of the text has the error \"18/18: string or blob too big\"". It knows the ranges of an OR and the end of a key now.

A simulation of the profile `crossed` with 250 seeds failed at seed 4611686018436993138, with "ESCAPE expression must be a single character () for a LIMIT of 0". The same seed fails on `main`, so it is not of this work.

### What I learned

SQLite's plan for an OR of ranges, "MULTI-INDEX OR", has an order of rows that depends on how the text writes the sides, so the tests take its rows and not its order.

### What was tricky

An update that changes the column by which it finds its rows. By an OR of `=` of one indexed column it can go through the index in one pass, as SQLite does, but by an OR of ranges a changed row could come again, so it keeps the primary key's order.

### What warrants review

`changeOrder` in `/internal/engine/operator.go`, and `inRanges` in `/internal/engine/ranges.go`, which leaves out the rows between ranges that are read as one.

### Future work

None beyond the open items in `/docs/todo/access.md`.
