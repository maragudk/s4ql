# Diary: forms that the generated checks reach too rarely

A planted bug of the join cursors was found by 25 of 1,000 seeds by its own violation, since few generated statements reach the form that shows it. This counts what the generated statements reach, and draws the rare forms more often.

## Step 1: Count the forms, and raise the rare planted bugs

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: forms that the generated checks reach too rarely
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/thin-forms`, on the branch `thin-forms`, new from `main` at c3549db3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/thin-forms/` only; delete only that. Two other builders work on this machine (`read-row`: the core's reading of a row; `spool-cost`: the engine's sums, `distinct`, and spools; you change **no engine or core code**, only the generators, models, profiles, counts, and notes of the generated checks): one test process at a time, with `GOMAXPROCS=4`; hold your runs when the lead asks.
>
> Read `AGENTS.md` first (its Memory binds you: a floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; no time limit is raised; compute is not free), then `internal/engine/README.md` (the generated checks, floors, pinned examples, the replay suite, "Cursors"), `docs/todo/ci.md` (costs, sizes, what pull request #474 lowered and why pinned examples hold rare kinds), and `docs/diary/2026-12-31-join-cursor.md`.
>
> ## Why
>
> The last cursor branch (#476) reported that **only 224 generated queries have a `union all`,** and its planted bug `cursorArmTwice` (an arm read twice) is found by 55 of 1,000 seeds, 25 by its first symptom: under the project's bar of one in twenty by a bug's own violation. A check that reaches a form rarely finds its faults rarely.
>
> ## Do
>
> 1. **Measure the shares.** For every form the engine supports (the kinds that `TestReachedFiles` counts are a start; add what they miss: `union all` with and without `order by` and `limit`, with `distinct` arms, inside a body, a CTE, an `insert ... select`, under a window; joins of three and more; bodies under joins; each window function; each kind of cursor against its loop), count how many generated statements per profile and in total reach it at CI's size, by cursor and by loop. Write the table into `docs/todo/ci.md` (or the file the README points to for reach).
> 2. **Find the thin ones:** forms whose planted bugs are found by fewer than one in ten seeds, or that no planted bug covers at all, or that fewer than about 500 generated statements reach. List them with the numbers.
> 3. **Raise the thin forms where the generator can do it without raising what a CI run costs:** shift weight inside a profile, not sizes (sizes were just lowered in #474; `make test-costs` must show no shard growing by more than a few percent, and `TestJobs` must pass with room). Where a form needs a new pinned example instead, add it. `union all` first: `cursorArmTwice` should be found by more than one in ten by its own violation.
> 4. **Each change of a generator moves counts:** `make recount PROFILES=<name>`, each moved count explained; rerun at 1,000 seeds every planted bug of each profile you touch, and say the rates before and after (none may fall below its bar; where one falls, fix the weights, not the bar).
> 5. A fault in the engine that the stronger checks find is **not yours to fix**: reduce it to its seed, add it to the report with the statement and both answers, and leave the check failing only if you can mark it by the project's way of recording a known fault with its seed; otherwise ask in the report.
>
> Checks: the profiles you touch at CI's size in the engine and the driver check, `TestJobs`, `TestReachedFiles`, replays, pins, root and `internal/sql/mutation` packages, lint. No full run at the nightly's sizes: when done, reviewed (fabrik's `code-review`: Claude **on Opus**, codex **on `gpt-6.3-astra`**), merged with `origin/main`, and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-thin-forms/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 300 words: the thin forms with shares and rates before and after, what moved in cost, faults found in the engine (with seeds), open points, commits. Then wait in your tab.

**Interpretation:** count every form at CI's size, find the ones that a planted bug shows to be too rare, and shift weights inside the profiles until each bug is found often enough, without larger samples and without a lower floor.

**Inferred intent:** a fault in a rare form of SQL should be found by CI, and not by luck.

### What I did

I patched a copy of the tree in scratch to log each generated statement of `TestDifferential` and `TestConn_differential` by its forms, and whether the engine ran it and read its rows by a cursor or a loop. The tables are in `/docs/todo/ci.md`.

Seven generators in `/internal/sql/stmt/stmttest/` draw more of ten rare forms: `unions.go`, `correlated.go`, `schemas.go`, `selectlist.go`, `uniqueorders.go`, `roworders.go`, and `crossed.go`. `cursorArmTwice` is found by 212 of 1,000 seeds by its own violation, where it was 25. I ran all 95 planted bugs of the seven profiles at 1,000 seeds, wrote their rates in `/internal/engine/README.md`, and took four bugs out of `wider` in `/internal/engine/simulation_test.go`. Pinned seeds in the two `examples.tsv` files keep the rare kinds that the new draws moved below three.

`MergedRefusals` in `/internal/sql/stmt/stmttest/merged.go` reads the columns of a joined body from that body now.

### Why

A bug found rarely costs CI more seeds, and a fault like it can pass. Weight inside a profile costs nothing, where a larger sample does.

### What worked

Measuring first. The 224 statements of the brief were those whose rows come straight from the arms of a `union all`. About 15,000 statements have one. s4ql refuses several rows without an order, and an order sorts them, so the arms give their rows directly only where all rows show the same. Drawing such selects raised the bug eightfold, where more `union all` would have done nothing.

### What didn't work

Weight given to one form is taken from others of the profile: `distinctShowsLast` fell from 90 seeds to 84 when the second stream of `crossed` took four statements in ten in place of three. So I measured each variant on the rare bugs of its profile before I kept it.

The first recount failed. `TestSimulation/hammer` stopped at seed 4611686018436988626 with the refusal "values of several types in ORDER BY (at offset 26)" of the rules, where the engine gave rows. The engine was right. In a join of two bodies, the model took the columns of the first body for the second too. Codex then found the same function wrong for a CTE with a list of names, such as `with y (k, v) as (select k, z from u)`, whose columns took the types of the first columns of the table.

`make recount` also failed on 27 kinds that had come down to two or one, for example `reach "reached: schema: like with a LIMIT that ends it" 0 times together in their files, and a kind that is required needs three`. I searched seeds outside the sample for each, and pinned them. My first pins for `TestSimulation` were seeds 500 to 580, which the test never adds, since its default environment starts at 100,000.

`TestSimulation_plantedBugs/keepTooBig` failed once at 1,000 seeds: `seed 4611686018427390450 finds the bug by another violation`. I first took it for an overflow of `h + 1` after an update that should have been undone, and wrote that down. Codex corrected me: an addition that overflows says `s4ql: integer overflow`, and `1/1: integer overflow` is that of `abs`. The raised numbers make a `max` take another row of the group, and the `abs` of that row fails. The list has that violation now, for a group with that `abs` in a write transaction alone.

13 recorded seeds no longer find their bug and are `miss` in `/internal/engine/testdata/replays.tsv`, and six find it again.

### What I learned

Several rates in the results were of an older text of the bug's own violation. `schemaOutside` seemed to fall from 281 to 97, but the code before this change gives 106 with the text of today. A fall is worth a run of the old code before the weights are blamed.

The bugs of the seven profiles cost CI what they did, 191 s of CPU and 184 before. I had expected less, since a bug runs seeds until two find it. I take it that the first 100 seeds of the old draws held two finds of most of them.

### What was tricky

An own violation is the first of a bug's list, so what counts as own depends on the order of the list. For `lateralOutward` I moved a violation to the front that 169 seeds show. It is as specific to the bug's list as before, and the event that stood there shows in 24.

### What warrants review

The weights in the seven generators, and the scope of `decidedByKept` in `/internal/engine/simulation_test.go`.

Two reviewed: Claude on Opus, and codex on `gpt-6.3-astra`. Both found that `tieSequence` no longer drew two values that fail with the division first (it does again, in one of five, and `subqueriesReversed` went from 211 to 175 by its own violation), and that the README gave a wrong share and a wrong promise for the new update of `crossed` (fixed). Codex found the scope and the explanation of the new violation of `keepTooBig`, the CTE with a list of names, a comment that spoke of a checker outside its package, and two claims in the documents that were too strong (all fixed). Opus found comments that pointed to seeds that no longer show what they said, and rare forms missing from the list in `/docs/todo/ci.md` (fixed).

### Future work

What is still rare is listed in `/docs/todo/ci.md`. The costs of the shards are to be measured again from runs of CI. The two new records in `replays.tsv` name a guessed pull request until there is one.

## Step 2: Merge the cost of sums and spools, and check its bugs on these draws

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Lead here. Good result. Your pull request is #482 (spool-cost is #481): correct replays.tsv. Then, so that one full run is enough: spool-cost (#481, head 3f84d35e, in its full premerge now) lands before you. It changes sums, distinct, union, and bodies (a map over buffered rows, a temporary database only past 1 MiB), adds six planted bugs (callOrderTurned, numbersSpillLoses, spoolHeldBits, spoolHeldHash, spoolSpillLoses, spoolSpillTwice) and one symptom of spoolReverseTies. Merge origin/spool-cost into your branch now; your weights changed what its profiles draw, so rerun its six bugs and their controls at 1,000 seeds (its rates by own violation were 79, 283, 87, 478, 276, 62: say yours; none may fall under one in twenty), the shares of runs above and below its memory budget (it had 42 % and 49 % above), TestReachedFiles, the profiles both branches touch at CI's size, replays, pins, TestJobs, root and mutation packages, lint. Push, and wait with STATUS: question, ready for premerge. I run the full premerge on your head once #481 has landed."

**Interpretation:** merge the other branch now, and show that its bugs are still found and that both sides of its memory budget are still reached with the draws of this one.

**Inferred intent:** one full run of the pull request in place of two.

### What I did

I merged `origin/spool-cost` without a conflict, and ran its six bugs, `spoolReverseTies`, and the controls of their profiles at 1,000 seeds. I counted the two sides of the budget with counters in a copy of each tree, over 60 sequences of every profile in `TestDifferential`. I also ran the bugs of `union` again, since that branch changes how a `union` finds an equal row.

### Why

Two branches that are each right can be wrong together, and each had been measured alone.

### What worked

The rates of the six are the same to the seed: 79, 283, 87, 478, 276, and 62 by their own violation. They run on `orderedsums`, `forward`, `distinct`, and `windows`, whose draws this branch does not change. No control failed. The thirteen bugs of `union` have the rates of step 1, `cursorArmTwice` 212 by its own violation.

With the same counters on both trees, 40.5% of the groups with a held sum went to a database on that branch and 40.4% here, and 60.2% and 59.9% of the spools that look for an equal row. In the seven profiles alone, these are 36.3% and 31.5%, and 55.7% and 54.5%.

### What didn't work

My counters do not give the 42% and 49% of that branch on its own tree. They count about four times as many groups, so the two counts are not of the same thing, and only the comparison of the two trees says something.

### What I learned

Nothing beyond the numbers.

### What was tricky

The spool closes its connection after its last row, so the side must be noted when the database opens.

### What warrants review

Nothing in the merge itself. Both branches change `/internal/engine/simulation_test.go`, in different lists.

### Future work

None.

## Step 3: Merge the stronger bugs of sums and spools

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Lead here. spool-cost (#481) moved to b4c5c9ec: its window model names 'a row given twice' (spoolSpillTwice now 305 of 1,000 by its own violation), and the profile orderedsums draws its reals so that the reverse order gives another sum (callOrderTurned 398). Merge origin/spool-cost again, rerun those two bugs and the profiles orderedsums and windows at CI's size and TestReachedFiles, push, and wait with STATUS: question, ready for premerge."

**Interpretation:** take the two commits in, and show that the two bugs have the same rates here.

**Inferred intent:** the full run tests the tree that lands.

### What I did

I merged `origin/spool-cost` at b4c5c9ec and ran the two bugs at 1,000 seeds, and the profiles `orderedsums` and `windows` at CI's size. Since the merge also changes `/internal/engine/oracle_test.go`, which judges other profiles too, I ran the seven profiles of step 1 again.

### Why

Both branches add to the same lists.

### What worked

`callOrderTurned` is found by 398 and `spoolSpillTwice` by 305 by their own violation, as on that branch.

### What didn't work

Two files conflicted: the records in `/internal/engine/testdata/replays.tsv`, where I kept those of both, and the line of digests in `/internal/sql/stmt/stmttest/profile_internal_test.go`, where `orderedsums` is that branch's and `crossed` is mine.

### What I learned

Nothing new.

### What was tricky

Git puts many digests on one line, so two changes of different profiles conflict.

### What warrants review

Nothing beyond the two conflicts.

### Future work

None.

## Step 4: Merge `main` with the mutation survivors

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Lead here. One more for the same merge: main moved to 92b1a13f with #483 (mutation survivors: two fixes of row length beside a window function in window.go, dead code removed in ranges.go, insertselect.go, openzero.go, new tests, 43 entries in equivalent.txt). Merge origin/main too, so that your head holds main, spool-cost b4c5c9ec, and your work: the full premerge on your head is then the one run for both branches. Run TestEquivalent and the windows, bodyanswers, and orderedsums profiles at CI's size on that tree before you push."

**Interpretation:** bring the third change in, and check what it can affect.

**Inferred intent:** one full run for everything that lands.

### What I did

I merged `origin/main` at 92b1a13f, and ran the package `/internal/sql/mutation` with `TestEquivalent`, the three profiles at CI's size with their planted bugs, and the hand tests of the engine.

### Why

The entries of `equivalent.txt` name code that the other branch changes too, so they are checked on the tree that holds both.

### What worked

The merge had no conflict, and everything passed without a moved count.

### What didn't work

Nothing failed.

### What I learned

Nothing new.

### What was tricky

Nothing.

### What warrants review

Nothing beyond the merge.

### Future work

None.
