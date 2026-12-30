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
