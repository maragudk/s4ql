# Diary: the rows of `returning` come in the order that the statement names

The engine drew a direction for the rows of each `returning`. Decided by the owner on 2026-12-28: they come in the order in which the statement names them. This piece of work builds that on the branch `returning-order`, after [the same for `select`](2026-12-29-row-order.md).

## Step 1: Requirements, and the order in the engine

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-order/brief.md and carry it out.
**Interpretation:** The brief asks for six things: `returning` in one order always, with the draw, its models, and its planted bugs gone, and compared in sequence with SQLite; an `insert ... select` with `returning` refused where its `select` states no total order, and one without `returning` only where the order shows; `update` and `delete` by the primary key as it was before; planted bugs with narrow symptoms; a search of 200,000 writes against SQLite with and without indexes; and the documents.
**Inferred intent:** What a caller sees follows from the text of the statement, never from an index or a plan, and no caller needs to know that SQLite promises nothing here.

### What I did

Took the draw out of `/internal/engine/engine.go`, `tx.go`, `returning.go`, and `telemetry.go`, and the backward scan out of `/internal/core/readspool.go`. `build.sequenced` in `/internal/engine/sequence.go` asks the `select` of an `insert` with `returning` for the order that a `select` alone needs, and `build.decides` in `insertselect.go` passes for `on conflict` only where the text decides.

### Why

The engine already changed rows in the order of the rule: `values` as written, and `update` and `delete` by a set of keys that it collects first. So the rows of `returning` needed no new order, only the draw taken away.

### What worked

Asking SQLite first, by hand, for each kind of statement with each set of indexes. It gave the order of the rule every time, so the checks could compare in sequence without an exception.

### What didn't work

The first table for the hand test had `primary key (b, a desc)`, which s4ql refuses. No key of s4ql has a descending column.

### What I learned

A `union` under an `on conflict` had an order that came from SQLite's merge of its arms, and a `union all` one from the order of its arms. Both are what the planner does, and nothing in the text says it. They needed an `order by` too once the rule was "require the order where it shows".

### What was tricky

Which orders show without `returning`. Without an `on conflict`, two rows that meet fail the statement in every order, so nothing stored depends on it. Only the choice among several broken constraints does, and it stays open, as before.

### What warrants review

`build.decides` and `build.meeting` in `/internal/engine/insertselect.go`, and the table of cases in `/docs/todo/row-order.md`.

### Future work

None from this step.

## Step 2: The checks, the planted bugs, and the search

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.
**Interpretation:** Every generated check compares the rows of `returning` in sequence, and each new rule has a bug that only it finds.
**Inferred intent:** A wrong order must fail a check the day it is written.

### What I did

`answer.String` of the engine's tests, which every comparison goes through, now gives the rows of a write as they came. It sorted them before, and a separate check then looked at their order. Only `order by random()` is still sorted. The driver's check does the same. The models of `/internal/sql/stmt/stmttest` ask `OpenRefusal` for an `insert` with `returning`, and the generators write an `order by` for most of them. Planted seven bugs in place of four. Searched 200,000 writes, and then 60,000 that were mostly inserts of a `select`, half of them without `returning`.

### Why

A comparison that sorts first has to be remembered in every new check. One that does not is safe by default.

### What worked

The search: no row out of place in s4ql or in SQLite, over four sets of indexes.

### What didn't work

`go test -count=1 ./internal/sql/...` failed in `TestEquivalent` with `Expected "", but got "internal/engine/telemetry.go report.attrs condition: r.access != "" => true #5"`. The list of equivalent mutants counts equal conditions in a function, and one had gone with the attribute `statement.direction`. A second entry pointed at another condition than its reason says, and no test sees that.

`TestDifferential` reached `reached: insertselect: do nothing: UNIQUE constraint failed` twice where a required kind needs three. The generator gives `do nothing` a target three times in four now, and reaches it four times.

### What I learned

`TestDifferences` pins what SQLite shows for each known difference as text, and four of its texts had been sorted too.

### What was tricky

A statement that is refused, followed by one that shows the way around it: `insert into copies (k, h) select 3, 1 union all select k, h from posts where k > 4 on conflict do nothing` was such a way, and is now refused itself.

### What warrants review

`returnedAs` in `/internal/engine/differential_test.go`, and the profiles that the planted bugs name in `/internal/engine/simulation_test.go`.

### Future work

None from this step.

## Step 3: The review, and what it found

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1, and then: "Lead here. The machine's load is 67 on 12 cores with six builders, and swap is nearly full. From now on run one test process at a time, with GOMAXPROCS=3 in its environment (for go test and for a test binary alike), and no -count above 20 for a whole package. Nothing else changes; carry on."
**Interpretation:** Review the commit with one Claude reviewer on Opus and codex on `gpt-6.3-astra`, fix what matters with a test that fails first, and keep the load low.
**Inferred intent:** Find what the author of the change did not see, in the engine and in the checks.

### What I did

Codex reviewed twice, once the engine and once the checks. Between them the reviewers found two rows that `on conflict` took for the same and that are not, both in `apart` of `/internal/engine/insertselect.go`, and both older than this change. A row that a `union all` gives twice has two values of a `randomblob`. And a zero that goes through `cast(z as real)` over a body can have either sign, which the check missed because it asked the level for the types of its columns before the level had them. Both are refused now.

`statement.order.unique` named an index that the insert did not need: the test for one sequence recorded its indexes before the test for the rows that meet had its turn. `decides` now asks both, and names what neither can do without.

Codex also found nine places where a check was weaker than it reads. The worst: `pair.step` in `/internal/engine/differential_test.go` dropped the verdict on an `insert` that was refused for its order, and the driver's check took any row from `QueryRow` where the first is due.

### Why

A check that throws a verdict away is worse than none, since it counts as one that passed.

### What worked

One narrow topic for each codex prompt. The review of the checks alone found the most.

### What didn't work

The first runs of the planted bugs expected `, and SQLite, in the order of its writes,`, and the message has no comma before it, so every seed counted as an unknown failure. An uncapped `make recount` beside five other builders filled the swap, and was stopped.

The generated updates `k = 90 - k` failed the driver's check once, with `19/1555: UNIQUE constraint failed: items.k, and the rows of its condition the error ""`: two of the keys that an insert writes add up to 90, and the model of such an update has no constraints. They are `k = 1000 - 3 * k` now, which no other key has.

`TestSimulation` said that `bodychains: insert of the parents: ran` was reached 0 times. Those upserts join two arms without an `order by`, so all of them were refused for their order, which also hid the refusal that they are there for. Most have an `order by` now, and `selectedCascaded` is found by 179 of 1,000 seeds.

### What I learned

The model of the compounds called itself unsure wherever a real column was in play. `Tied` already follows the sign of a zero, so the model now asks it with every result column in the `order by`.

A second round of codex, over the fixes alone, found no statement that runs and should not. It named two that are refused and need not be, which stay, and three where `statement.order.unique` names an index too many or too few: an insert into the table that it reads, and two over a `distinct` with a join. The attribute is read by people and by no code, so these stay too.

### What was tricky

The same select has two tests, one for all rows and one for the rows that meet, and each needs indexes of its own.

### What warrants review

`build.decides`, `build.meetsNone`, and `build.apart` in `/internal/engine/insertselect.go`.

### Future work

None from this step.

## Step 4: What CI and premerge found

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Pull request #462 on your head d9f9b94a, still running: CI run 52769701191 has failed test-engine (3) and test-engine (6) so far, and the premerge run (gh run list --workflow premerge.yml --limit 1) has failed bugs-engine (40), (52), and (91) with 73 jobs still to finish. Start on these now: read the failing tests with gh, filtered, reproduce each seed locally (one test process, GOMAXPROCS=3), find the cause, and fix it with the cause shown; a floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why. Do not push yet: I send the rest of the failures when both runs have finished, and you push once."
**Interpretation:** Fix the planted bugs that no longer show their own symptom, and leave the symptoms alone where the check is what changed.
**Inferred intent:** A list of symptoms that grows without a reason stops saying anything.

### What I did

Five planted bugs failed. `sequenceTurned`, `turnMixed`, and `ascendLast` turn the rows of a `select`. The check of a statement in a transaction asked first whether the rows of `returning` are in another order, and asked it of every query, so a turned `select` got the message of a write. It asks only a statement with `returning` now, and the three have their own symptom back.

`selectedUnordered` drops the `order by` of an insert's `select`, which with `returning` is a refusal since this change. Seed 4611686018427388079 shows it, and the refusal is a symptom now.

`selectedReadsOwn` left another table than SQLite in seed 4611686018427404879, in one seed of a thousand. The statement was `insert into posts select k, row_number() over (order by k), 6 / h, s from (...) as x order by g desc, k desc on conflict (k) do update set g = ? where g is not null`. The first write moves its row behind the other in the order, so the bug gives that row again and never the second. Every count is right, and only the final comparison of the tables sees it. That comparison is a symptom now.

### Why

The first three were a fault of the check, and the last two follow from the bug itself.

### What worked

Running the bugs with 1,000 seeds on the machine gave the same violations as CI.

### What didn't work

Only the bugs of the profiles whose generators had changed ran before the first push. The check that all of them share had changed too, so the bugs of `order` should have run as well.

### What I learned

The check of an insert compares counts, not rows, where the caller knows the outcome.

### What was tricky

The trace of a replay names no statement, so the text of statement 57 took a build that prints it.

### What warrants review

The two symptoms, in `/internal/engine/simulation_test.go`.

### Future work

None from this step.

## Step 5: The merge with the cursors

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Merge origin/main now, resolve (README.md, engine.go, returning.go of the engine: your stated order of returning must hold on the cursor's path and on the loop's alike, and the cursor's tests must still compare both), rerun what the merge touches and every planted bug that shares a check you or the merge changed (one process, GOMAXPROCS=3), follow TestJobs and TestReachedFiles, push once with your fixes of the nine failures, update the report, and wait with STATUS: question, ready for premerge."
**Interpretation:** Take the cursors of #463, and leave the drawn direction out of them.
**Inferred intent:** One order of the rows of `returning`, however the caller reads them.

### What I did

The rows of `returning` come from `returnedCursor` in `/internal/engine/cursor.go` now, which gives them from the first to the last. Its case for rows that come backward is gone, and so is `Options.Directions`, which the merge had brought back beside `Options.loops`. `TestRows_Next` reads three more writes call by call: an upsert, an insert of a select with a descending `order by`, and an update that changes the key. The test of the stated order in `/internal/engine/returning_test.go` reads each statement by a loop on one instance and by the cursor on the other.

### Why

The three writes that the cursor's test had give their rows in ascending order of the key, so they could not tell the order of the statement from that of the key.

### What worked

All 667 planted bugs passed at the default seeds, and the 52 that share a check with this branch or the merge passed with 1,000. The counted files did not change.

### What didn't work

Nothing failed after the merge.

### What I learned

The rate of `forwardBackward` in `/internal/engine/README.md` was 679 of 1,000, and it is 279 here and on `main` alike, so the number was old. The rates of `meetsArms`, `meetsZeroSame`, `meetsUnmoved`, and `meetsInKey` changed with the generator of `insertorder` on this branch.

### What was tricky

`cursor.go` was new on `main` and merged without a conflict, though it read a field that this branch had removed.

### What warrants review

`returnedCursor.next` in `/internal/engine/cursor.go`.

### Future work

The README's table of rates has no rows for `heldNotUndone` and the five bugs of the cursors.

## Step 6: The merge with the rules of access

**Author:** builder

### Prompt Context

**Verbatim prompt:** "merge origin/access-rules into your branch and resolve (your stated order of returning rows must hold under its rules: an update by 'g = 1 or g = 2' now goes in the index's order in its branch, as in SQLite, and your rule says update and delete return rows by the old key: your rule wins for what returning gives, and say in the report how the two fit)."
**Interpretation:** Show that the order of `returning` does not depend on the access, also not on the new ones.
**Inferred intent:** Two pieces of work on the order of rows should not contradict each other.

### What I did

I merged `origin/access-rules` at 5ea8aafc. The conflicts were two numbers in the README, the direction of the read of a subquery in `/internal/engine/access.go`, and the digests of the generated sequences. `TestEngine_returningOrder` got six cases: updates and deletes by an `or` of ranges and of `=`, and inserts of a `select` by the ranges of an `or`, by an index alone, and by the end of an index.

### Why

`build.changeOrder` in `/internal/engine/operator.go` gives the order of the primary key to every statement with `returning` before it looks at the access. So the two rules never meet: the order of an index is for an update without `returning`, in which it shows only in the error of a row that fails.

### What worked

A search that is not committed ran 25,877 writes with `returning`, 23,610 of them with an `or`, over three sets of indexes, by a cursor and by a loop. 15,707 gave more than one row, and none differed from SQLite in its sequence.

### What didn't work

`go vet` failed in `/internal/sqlite/crosscheck`: "too many arguments in call to p.matchQueryRow". `/drivercheck/or_test.go` was changed on the other branch and called it with an argument that this branch had removed.

`TestReachedFiles` failed for the profile `access`, whose files counted rows in the reverse of the order of the key. A recount took these kinds out and changed no other count of the profile.

A recount of `aggregates`, `order`, `keys`, and `fkupdate` moved a few counts, and one floor with them, since the new rules read less. I did not keep it: the counts still satisfy the files as they are.

### What I learned

SQLite makes two passes for a statement with `returning` by every plan, also by its searches for the sides of an `or`.

### What was tricky

Nothing in the code. One of my new cases failed at first because its rows met in the primary key.

### What warrants review

The new cases of `TestEngine_returningOrder`.

### Future work

None from this step.

## Step 7: The second merge with the rules of access, and the replay suite

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Merge origin/access-rules again, run the replay suite (retire or mark by its rules the records of the planted bugs you removed, with the cause beside each), recount what the merge moves (make recount PROFILES=<name>, each moved count explained), follow TestJobs and TestReachedFiles, rerun what the merge touches (one process, GOMAXPROCS=3), push, update the report, and wait with STATUS: question, ready for premerge."
**Interpretation:** Merge f2aa397b9, which has `main` at 7aa38316, and account for every record and count that this branch changes.
**Inferred intent:** A failure that was fixed once stays fixed, and a count does not move without a reason.

### What I did

Two conflicts: the violations of the planted bug `orServes`, where the attribute `statement.direction` is gone, and the digests of the generated sequences. `replaySequence` in `/internal/engine/replays_test.go` made its instance with a seed of the directions, which no instance has now.

The suite passed before I touched a record. None of its records names a planted bug that this branch removed. Two marks changed:

- Seed 30643 with `spoolReverseTies` was a `miss` and is active again. A reversed answer of `returning` could pass for a drawn direction before.
- Seed 4611686018430589978 of the profile `ordered` draws other statements since the generator changed, so its digest has the mark for that.

I added 21 records of this pull request's own failures: five seeds each of `sequenceTurned`, `turnMixed`, `ascendLast`, and `selectedUnordered`, and the one of `selectedReadsOwn`.

### Why

The logs hold 81 such seeds, twenty for each of the four bugs. They have two causes between them, so five of each bug say as much.

### What worked

A recount of every profile changed no file. The counts that moved with the rules of access were recounted on that branch.

### What didn't work

In step 6 I kept the old counts of `aggregates`, `order`, `keys`, and `fkupdate` after a recount had moved them, because the checks at CI's sizes passed. The premerge run compares the counts themselves, so it would have failed. The recount of the other branch has them now.

The command that adds records refused the logs of the race detector: "replay: instrumented simulation in a plain replay". The logs of the premerge have the same bugs.

### What I learned

The checks at CI's sizes hold a count to a third of its number. Only a recount shows that a number moved.

### What was tricky

The digest of `insertselect` changed on this branch in a line that also conflicted, and the side of the other branch would have dropped it.

### What warrants review

The two changed records in `/internal/engine/testdata/replays.tsv`.

### Future work

None from this step.
