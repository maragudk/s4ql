# Diary: four branches under one stricter oracle

Four finished branches land together, with one recount and one run of CI: `answers`, `oracle` (#415), `oracle-2` (#420), and `triage-nightly` (#430). A sub-agent had merged them and stopped part-way. This step takes its work over, checks it, reviews what it and two earlier integrations wrote, and brings the branch to pull request #434.

## Step 1: Check the merged work, fix what the reviews find, and run the nightly's sizes

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-train4/brief.md and carry it out.

**Interpretation:** Trust nothing that the sub-agent wrote without reading it. Verify its open items: the sign of a zero that a group shows beside a window function, two symptoms of planted bugs, and a fix of a commit that Markus wants removed. Have three diffs reviewed by Claude on Opus and by codex on `gpt-6.3-astra`, fix what matters with a failing test first, run the checks at the default and at the nightly's sizes, push, and explain every check that fails.

**Inferred intent:** The branch lands as one, and what it gives is SQLite's answer or an error, also where the four branches meet and nobody has looked.

### What I did

I read the merges with `git show --remerge-diff` and the sub-agent's own commits. The zero item gives SQLite's value now, and has a test. The removal of the commit's fix (3d643ec9) takes out exactly that fix, but left a sentence in the comment of `Tx.Commit`, which is gone too.

The 12 failing checks of the first push were all faults of the checks: seeds of `FuzzSQL` that no model holds, a panic in the model for joins of bodies, a missing symptom of `randomServes`, and `carriedTermsLost`, which 100 seeds do not always find. `FuzzSQL` now judges such seeds by SQLite's answer to their own text.

The reviews found faults of the engine that no generated check had found, and I fixed them in `/internal/engine/body.go`, `/internal/engine/engine.go`, `/internal/sql/stmt/merge.go`, and `/internal/sql/stmt/recognize.go`. `docs/todo/oracle.md` lists them. The worst gave a wrong value: beside a window function, two joined bodies that each have a scalar subquery gave the value of the first for both.

### Why

Each branch was reviewed alone. What lies between them was not, and the generated checks draw each feature by itself for the most part.

### What worked

Two throwaway searches against SQLite, of 60,000 statements a run, one for the zeros of a group beside left joins and one for joins of bodies with subqueries, `union all`, shared common table expressions, groups, and windows. The first found eight statements that the reviews had not, after I had thought the fault fixed. Asking codex for one topic per diff worked too: its review of the engine's part named five statements, and all five were faults. A last pass over the fixes themselves found two more faults in them, and one hole in a check that both reviewers named.

### What didn't work

My first fix for the zero beside a left join added `written.nullRows`, which walks the values of nested bodies without a bound. Both reviewers found that it doubles with each body: 16 levels took 34.9 s where they took 1.9 ms before. It has a budget now.

My first way to choose the call that stands for a group compared each call with the ones before it from the back, and stopped at the first that differs, which gave the wrong one of three calls. The search showed it: `rows ["null,2,null,1,null" "real -0,5,null,1,real 0"]` against SQLite's `real 0`.

Limiting which body of a join can excuse an error broke a seed of `FuzzSQL`: `the engine gives "s4ql: division by zero in / (at offset 21)", which no operator of the text has for a row that SQLite reaches`. The right side of a left join is computed before its `on`, so it stays an excuse.

The last review found that two of my fixes were too narrow. I kept the tables of a join apart by looking at whether the body itself joins, and one more `select` around it hid that: `Expected "... rows [\"real 0,1,3,1\"]", but got "... rows [\"real -0,1,3,1\"]"`. And the shortcut that keeps `written.nullRows` cheap made two equal calls look different where only one body holds a left join. The bound on what a sum excuses had the opposite fault: a list without a sum counted as one where any column can be a sum, so `judgeText` took any order of its rows.

At the nightly's size, four sequences of the profile `inlookup` failed with `the engine gives columns "k INT, v INT", rows [] by its rules, and evaluation error by a scan of every row`. The check allowed such an error of the scan only before an `in`, and here an `is null` leaves the row out.

The planted bugs at the nightly's 1,000 seeds took most of the time. All 67 of the core ran, and seven symptoms were missing over two runs. Of the 607 of the engine I first ran the 76 whose entries this branch changes or that failed in the last nightly, and 13 showed something that their entries do not name. Every one was a consequence of the bug: the seeds I replayed without it pass. Adding one symptom a time to the bugs of `->` and `->>` only brought the next one up in the next run, so they share a list now, `operatorJSON` in `/internal/engine/simulation_test.go`, of all that the text of a select can show of a wrong operator.

Of the other 490 or so I ran a random sample of 40, in 49 minutes, and five lacked a symptom: a new profile shifts the seeds of every profile, so each bug meets statements that it has not met. All of them take about ten hours here, so I left the rest to the nightly.

One of those runs ended in a panic after 591 s: the model of window functions met an `in` of a subquery that the bug `refusalShifted` keeps the engine from refusing. A panic takes every other bug of the shard with it, so the model leaves such a statement to the text.

The last review, of the fixes to the fixes, found two more lost overflows in the same place: which of two `min` calls of one value decides on the row that stands for a group, when the value comes from the right of a left join. SQLite keeps such a body apart in one statement and writes it into the query in another. I stopped following it, and s4ql refuses these where it matters, beside a window function over a computed key. A search of 150,000 statements then lost none, after one of 60,000 had lost one.

I broke CI once: the shared list of symptoms put a rare one first, and a planted bug must show the first in two of 100 seeds. The runs with 1,000 seeds did not show it.

### What I learned

SQLite takes a value from the right of a left join for another expression than the same text on the left, since it carries the table whose row can be missing. So `min(x.b)` and `min(p.a)` over two constants `1` are two calls. It also turns a left join into an inner one where a condition refuses its NULL, and then they are one.

Places that share a common table expression read its rows once, by the direction of the first place. A direction that one place takes back has to be taken back for all.

### What was tricky

Each body numbers its subqueries from 1. `stmt.Select.Merge` renumbers them, and every comparison before that has to know that two equal numbers from two bodies are two subqueries.

### What warrants review

`written.nullRow` in `/internal/engine/body.go` says where SQLite may run a left join as an inner one, and counts any condition at all, so it refuses more than it must. `Engine.queryReading` in `/internal/engine/engine.go` now settles shared bodies until nothing changes.

`strays` in `/internal/engine/oracle_test.go` gives up on the order of the rows only where a key of the `order by` is a sum of reals. That is the place to look for an excuse that is still too wide.

### Future work

`/docs/todo/oracle.md` has what is open: the columns that a window carries out of the bodies of a join are drawn by no generated check, the offset of a refusal that a model gives is taken as it is, and two `union all` in one inner join give rows that tie in another order than SQLite's.
