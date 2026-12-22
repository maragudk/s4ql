# The survivors of two mutation samples

Two samples of mutation testing since 8c53a53f left survivors: 22 in the round of 2026-11-26, and 41 in the round of 2026-12-22 over five files of the engine, with 4 mutants without a result. This piece of work explains each one: a test that kills it, a branch that goes, or an entry of the list of equivalent mutants.

## Step 1: Decide every survivor

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-mutation-survivors/brief.md and carry it out.

**Interpretation:** For each survivor on today's `main`, find its key as the runner names it now and decide by evidence whether it is a gap in the tests, dead code, or equivalent. Kill gaps against SQLite where a statement's answer shows them, prove the kill with the runner, delete what is dead, list the rest with a reason, and record the round. Start no workflow.

**Inferred intent:** The next sample should measure new gaps, not repeat known ones, and no survivor should be waved through by reading alone.

### What I did

I listed the mutants of today's code with `go run ./internal/sql/mutation -list` and matched the survivors of both rounds by key and line, because the numbers of equal mutants shift when code goes.

The gaps got tests in two new files. `/internal/engine/boundaries_test.go` compares the engine with SQLite: elements of `in` that name the first column, the first of two refused aliases, an alias in an aggregate of `order by`, and the length of SQLite's sort record at both ends of every size of integer, at a header of 128 bytes, and with and without the sequence number that a `limit` adds. `/internal/engine/boundaries_internal_test.go` counts the savepoints of an update, gives the engine plans that no statement gives, and runs an aggregate over a source that reuses its values. `/internal/expr/expr_test.go` got the length limits from 1 to 29 and two rows in the test of allocations.

Six checks and one repeated test in `/internal/engine/operator.go`, `/internal/engine/results.go`, and `/internal/engine/spool.go` went, each with its argument in the commit message. Twelve mutants of planted bugs and four equivalent ones went into `/internal/sql/mutation/equivalent.txt`, where two entries had shifted numbers and one was wrong. `/internal/sql/mutation/round.txt` names both samples in comments. Its commit stays 8c53a53f, because a sample completes no round.

### Why

A key with a number, such as `build.ordered condition: f != nil => true #3`, silently starts to excuse another mutant when a branch before it changes. Two entries had done that, so I ran the mutants at the old and the new number before I moved the entries.

### What worked

The sort record's tests ask SQLite for its answer at each length near the limit, instead of computing the expected length in the test alone. One subtest kills four mutants of `sorterLength`.

The runner's `-first` puts the new tests in a stage of their own, so a killed mutant takes about 13 s, 12 of them for the build. The runner killed all 17 mutants of the first selection, 16 of them in the first stage, and all 11 of the second that compile.

### What didn't work

My first version deleted five more guards as dead: the shape of `exists` in `walkConditions`, a column beside an aggregate, an aggregate missing from the plan, `count(*)` with an argument, and a missing read spool. No statement reaches them, but the comment at the top of `/internal/engine/operator.go` promises an internal error for a plan of another shape, and `TestBuild` has a table of such plans. Without the guards three of the plans panicked, one lost the argument without an error, and one got another internal error. They are back, and tests with such plans kill their mutants.

It also returned NULL uncopied from `cloneValue`. The fake source of `TestAggregate` reuses its values between rows, which a source may do, and a kept NULL would then turn into the next row's key and merge two groups. The copy is back with a test.

A test of the third group under `limit 3` with a text argument failed: `select ?, s, i from g group by s, i order by i, s limit 3` with 992 bytes under a limit of 1,000 gave three rows in SQLite and `18/18: string or blob too big` in the engine. SQLite checks the length of a record only when its buffer has to grow, and the first two groups had left one that was large enough. `/internal/engine/README.md` describes the same reuse for grouping records. With one long group behind two short ones both give the error, so the count of the sequence is right.

I also listed `bugs.annotation condition: !b.annotateText => false` as a variant of a planted bug, because it had survived in November. Gemini's review doubted the reason. The test of planted bugs kills the mutant in seconds today: `commitFailed` then shows the violations of `annotateText`, and the test fails with `seed 46 finds the bug by another violation`. The entry is gone. For the other variants the survival was from the run of the same day.

While regrouping commits I ran `git reset --soft main`. `main` had moved by two commits of documentation since the branch started, so the last commit took their changes back. The stat of the diff showed `AGENTS.md`, which I had not touched. I restored the files and put the branch back on 2c52d858.

A helper script named `re.py` shadowed Python's `re` and wrote an empty selection, which the runner reads as every mutant. I stopped that run within seconds.

### What I learned

The brief's "bugs.annotation" is the method `annotation` of `bugs` in `/internal/engine/bugs.go`, not a file of rules. The rule for planted bugs is in the README of the runner and in earlier entries of the list: a mutant that only changes which wrong answer a planted bug gives is listed, as long as the bug is still found.

"No statement reaches it" and "dead" differ in this package. A plan is an input of its own.

### What was tricky

The survivor `update.mayReplay condition: u.changes.by != nil => true` looks equivalent, since the answers stay the same. It takes a savepoint that the update does not need, and a fake transaction can count those.

`checkTypes` had a mutant that nothing killed because `checkNotNull` gave the same error first. Deleting the check in `checkNotNull` made an existing test kill it.

### What warrants review

The deletions, against their arguments in the commit message, and the reasons in the last section of `equivalent.txt`. `go test -count=1 ./internal/sql/mutation/` checks that every key exists.

Self-review ran `fabrik:code-review` with Claude (Fable), OpenAI (gpt-6.3-astra), and Gemini (through `agy`, once its quota had reset). Claude and OpenAI both objected to the guards that now panicked and to the uncopied NULL, which is why those are back. OpenAI found that no row of the table could tell a dropped element of `in` from a kept one, that the sequence was tested only at zero, and that two reasons in the list were wrong. Gemini found the entry of `bugs.annotation` and an assignment in `withoutTable` that nothing read after the deletion beside it. All of these are fixed. One request I left out: that no row come before the error of a sort record. The engine streams such groups by the rule in `/docs/roadmap.md`, so with several groups there can be rows before it, and I saw two in a failed version of the test.

### Future work

About 7,280 of the 7,685 mutants of the five files have not run. The sample found 10% survivors, and this work closed only the ones it drew, so another seed will find new ones at a similar rate.

`upsert.run` and `spooledRows.rows` hold twins of a guard that went and of one that stayed. Neither was in the sample, so I left them alone.
