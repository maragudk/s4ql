# Diary: Fixes for the findings of the codex review

A review of s4ql by another model family confirmed seven findings by running them: a writer lock that can stay held for ever, an error of an insert that comes in the wrong order, and five refusals whose advised rewrite does something else than the refused statement. This task fixes them, each with a test that fails first, a planted bug where a generated check can find it, and a profile of generated statements of its own.

## Step 1: The brief and the reading

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-review-fixes-2/brief.md and carry it out.

The brief:

> # Brief: fixes for the findings of the codex review
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/review-fixes-2`, on the branch `review-fixes-2`, new from `main` at 1964588a. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/review-fixes-2/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/review-fixes-2.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`mixed`) **in slot 59 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to fix: findings of a review by another model family, each confirmed by a run
>
> A review by OpenAI's model through codex, verified claim by claim by an Opus agent, confirmed these. The findings, with reproductions and codex's raw output, are in `~/scratch/s4ql/review-codex/findings.md` (read only). Reproduce each first; for every fix plant the fault again, show the new test fails, and take it out. Another builder (branch `review-fixes`) fixes other findings and a third (`refusals`) reworks refusal messages: keep your changes narrow.
>
> 1. **The writer lock can stay held for ever (matters most).** `Tx.leave` (`internal/core/tx.go` near 269) checks `tx.lease` and lowers `users` in separate critical sections. If the lease task ends the transaction between them, nobody releases the writer lock, and the instance never serves again until reopened. No wrong data. The reviewer forced the window with a hook; how often it occurs naturally is unmeasured. Fix the race itself (one critical section, or an ownership rule that makes exactly one side release), then look for the same pattern everywhere a transaction's end can come from two sides (the lease task, the caller's commit or rollback, a cancelled context, the stop of the instance): read `tx.go`, the lease's code, and the stop path with that question. Tests: deterministic, by a hook or the simulation's scheduler at exactly that point, never by timing (AGENTS.md "A test must not depend on timing"); run under `-race` with `-count=50`; a planted bug in the core simulation that reintroduces the window, found by its seeds.
> 2. **A wrong error first:** `insert into t (nope) values (cast(1 as int)), (2, 3)` gives the VALUES-width error; SQLite gives the missing column. Follow SQLite's order of these checks ("Errors match SQLite's"); look at the neighbouring checks of an insert for the same kind of misorder (measure SQLite for each pair of errors an insert's text can have) and fix what differs.
> 3. **Refusals whose advised rewrite behaves differently.** The project's rule: advice that can give other rows is worse than none; a rewrite is named only where an allow-list shows it equal, and a test follows every named rewrite. For each, narrow the advice to the cases where it is equal or drop it, with tests on the case found: `REPLACE` / `OR IGNORE` with `ON CONFLICT`, given a second unique column; `ON UPDATE SET DEFAULT`, when the new parent key is the default; `ON UPDATE RESTRICT`, when parent and child move together; `INSERT OR FAIL` with a foreign key violation. (`CAST` with a comment inside the type: negligible; fix only if it is a line.)
>
> In the same review an interim lead on the lease and commit path was cut off by codex's filter before it finished: it is in the raw outputs beside the findings; read it, and confirm or refute it by a run.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `mixed` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 120m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/`, each **only for the shard that holds your profile**, with `S4QL_TEST_SHARD=i/n` (see `docs/todo/ci.md` and `internal/engine/README.md`; with n equal to the number of profiles a shard is one profile), since CI and the nightly run the others; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini is cancelled: do not start the agy reviewer. The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex). Say in the report which ran on which commit.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/review-fixes-2.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-review-fixes-2/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

A message from the lead while I was reading:

> Lead here: the machine is loaded (about 50 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report.


**Interpretation:** Reproduce and fix three findings of a review, check them as thoroughly as a feature, and say whether the interim lead of a blocked run is real.
**Inferred intent:** The findings are about trust: an instance that stops writing for ever, an error that is not SQLite's, and advice that quietly changes an application's rows.

### What I did

Read the findings, `/docs/spec.md`, the roadmap, and the code of the lease, of the rows of an insert, and of the refusals.

### Why

Finding 1 was a race between two critical sections, so the question was which other places have its shape, not only how to repair one.

### What worked

Reading every place that lowers a count of users before writing anything. Only `Tx.leave` against the end for the lease was reachable, but two more places had the shape.

### What didn't work

Nothing in this step.

### What I learned

The brief's profile name `mixed` is taken by the existing profile. The new one is `inserterrors`, in the reserved slot 59.

### What was tricky

Nothing in this step.

### What warrants review

Whether the list of places in `/docs/todo/review-fixes-2.md` is complete.

### Future work

None.

## Step 2: The writer lock that nobody gave back

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** See step 1.
**Interpretation:** Fix the race, and test it without depending on timing.
**Inferred intent:** The shape should not come back.

### What I did

`Tx.leave` in `/internal/core/tx.go` looks for an end that was left to it and lowers the count of calls in one critical section. `ReadTx.leave` does the same, and `DB.unuse` is split into `unuse` and `unuseLocked`. The planted bug `leaveInTwoLooks` puts the two sections back with a yield between them.

### Why

The end for the lease could come between the two sections. It still saw the call and left the lock to it, and the call had looked already.

### What worked

The workload `idling` finds the planted bug in 65 of 200 seeds, and in none of 200 seeds of its control.

### What didn't work

A test on real goroutines that looped over the race did not find the split section when I planted it, so it was removed. A yield site of the simulation is deterministic and finds it.

### What I learned

A race between two critical sections of one mutex is no data race, so `-race` says nothing about it.

### What was tricky

Which side gives the lock back. The rule is that a call looks for work that was left to it in the critical section in which it lowers the count.

### What warrants review

`/internal/core/tx.go` and `/internal/core/read.go`, and `TestLease_openTx`.

### Future work

None.

## Step 3: The errors of an insert with a CAST

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** See step 1.
**Interpretation:** Find SQLite's rule, and not only repair the statement of the finding.
**Inferred intent:** SQLite's answer or an error, also where the answer is an error.

### What I did

`stmt.RowShape` has `Cast`, and `stmt.partsOf` does not join a row to a part whose first row has one. A search of 26,000 generated inserts against SQLite, not committed, found no other difference in an error.

### Why

SQLite computes the rows of VALUES in a coroutine, but not after a first row whose value has an affinity, and a CAST has one.

### What worked

Reading `sqlite3MultiValues` and then letting the search judge.

### What didn't work

I first wrote a case with the CAST in the second row and expected `no such table`. SQLite gives the error of the numbers of values there, because only the first row of a part counts.

### What I learned

The count of changes that SQLite reports after an error of a text is that of the statement before, so a list of steps in a test begins with a statement that sets it.

### What was tricky

A CAST inside another expression does not count.

### What warrants review

`partsOf` in `/internal/sql/stmt/stmt.go`.

### Future work

None.

## Step 4: Advice that says where it differs

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** See step 1.
**Interpretation:** Keep the refusals, and make each message name the condition under which its rewrite gives the same rows.
**Inferred intent:** An agent follows the message without a person, so a silent difference in it is a wrong answer.

### What I did

Changed the messages for `replace` and `insert or replace`, `or ignore`, and `or fail` beside `on conflict`, `on conflict fail` of a constraint, and `on update restrict`, `set default`, and `set null`. `TestInsertAdvice`, `TestEngine_foreignKeyRewrites`, and `TestEngine_updateRestrict` follow each and compare with the refused statement in SQLite.

### Why

`replace` deletes the row that another unique value meets, and `or fail` keeps rows but for an error of a foreign key. The old messages said nothing of either.

### What worked

A search of 40,000 draws that ran the refused form and the advised one, and sorted the differences by the condition in the message.

### What didn't work

`TestCheck_corpus` failed at first, because the README of the statement pass pins the text of every message.

### What I learned

`or fail` rolls the statement back for an immediate foreign key, as `abort` does.

### What was tricky

Keeping the messages short enough to read while each condition is exact.

### What warrants review

The wording in `/internal/sql/stmt/recognize.go` and `/internal/sql/stmt/foreignkey.go`.

### Future work

None.

## Step 5: The profile, the planted bugs, and the lead of the blocked run

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** See step 1, and two messages of the lead: "do NOT merge main or recount now unless you are about to report. Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it." and "If your codex reviewer failed or returned nothing in a review round, run it again before you report; say in your report which commits both families reviewed."
**Interpretation:** Generate texts with several errors at once, and leave everything whole to CI.
**Inferred intent:** The order of errors is a rule with many pairs, which no list of cases by hand covers.

### What I did

Added the profile `inserterrors` in slot 59 to the four generated checks, with its kinds and counts, eleven planted bugs, and seeds for `FuzzSQL`. A subtest of `TestTx_Commit_unknownOutcome` refutes the lead of the blocked run.

### Why

Each planted bug moves one lookup to another place in the order, which is how a refactoring would break it.

### What worked

Three overlays, none in the tree: the old order of errors, a SQLite that fails every insert with a CAST, and advice that does not run. `TestDifferential` reported each.

### What didn't work

The first form of the lead's test lost the answers to the uploads too, and the commit ended as "not committed", which is right, since no swap was sent. I then started the merge of `main` and a recount while the machine was at a load above 100, and stopped both when the lead said to wait.

### What I learned

A lost answer to an upload is harmless, because nothing names the object before the swap.

### What was tricky

`insertWidthsFirst` first broke the lookup of names too, and gave an internal error in place of a wrong order.

### What warrants review

The accepted violations of the eleven planted bugs in `/internal/engine/simulation_test.go`.

### Future work

None.

## Step 6: What the self-review found

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** See step 1.
**Interpretation:** Review with two families, fix what matters, and review the fixes again.
**Inferred intent:** The builder's own reading misses what it did not think of.

### What I did

Ran six rounds, each with a Claude reviewer on Opus and codex on `gpt-6.3-astra`: over the branch at 2ba6e7e2, and over the fixes at 3401f6ca, 16f32225, 77d8b1c7, 1fd193bc, and a1aa3264. Every claim about SQLite that changed something was run against SQLite first.

### Why

The messages are read by agents that follow them to the letter, so a difference that a message does not name is a fault.

### What worked

Both families found the same faults independently in every round. The first found that `on conflict fail` lacked the condition of `or fail`, that the message for `or fail` looked at the last `on conflict` alone, that the planted bugs sat in the struct of foreign keys, and that the new test of the writer lock shows the fault only with the planted bug. Codex found that an `update` that reads the referencing columns misses its rows once the rewrite has set them to NULL, which the first search had not drawn.

### What didn't work

My first record of the race had the two sections the wrong way round, and claimed a change of `Tx.end` that is not there. The planted bugs passed at the default seeds, and at 1,000 seeds three failed with "finds the bug by another violation", since a wrong order can also name the same missing column at another offset.

### What I learned

The oracle compared the text of an error and not its offset for an insert without an expression, so a wrong order between two names with one spelling was not seen. The profile now compares offsets and requires an event of each statement, in the differential test and in the simulation. Two more overlays show that both are reported.

### What was tricky

When to stop. The last rounds found ever rarer statements, such as a default that mixes the time with random bytes. `/docs/todo/review-fixes-2.md` lists what the messages leave out on purpose.

### What warrants review

The last commit adds the words "by that FOREIGN KEY" to two messages, as both reviewers asked. No reviewer has read it.

### Future work

None.

## Step 7: Merge `main` and count again

**Author:** review-fixes-2 builder

### Prompt Context

**Verbatim prompt:** Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it.
**Interpretation:** One merge at the end, and one run that counts what the engine's simulation reaches.
**Inferred intent:** Spare the machine, which many builders share.

### What I did

Merged `origin/main` at c0d1ad09, with cold open, foreign keys, and JSON. JSON had added a profile at slot 49 in the same places as `inserterrors`, so a script kept both sides, and the totals became 43 profiles and 413 planted bugs. Then I ran `S4QL_RECOUNT=1 go test -count=1 -run '^TestSimulation$' -timeout 180m ./internal/engine/`.

### Why

CI compares the counts of the simulation with the file and cannot write it.

### What worked

A script compared every count with those of `main`. Only `inserterrors` moved, and in the simulation the sums of `default` and `hammer` by exactly what the new profile adds.

### What didn't work

The first count failed after ten minutes in the profile `foreignkeys`: `and the advice is "leave one action out"`. I had reworded that message in the last round of the review, and `/internal/sql/stmt/stmttest/foreignkeys.go` expects a piece of it. I had run the tests of the statements and the engine's tests of the advice, and not the shard of `foreignkeys`. So the count ran twice.

### What I learned

A message is pinned in the generator too. A reworded refusal needs the shard of the profile that draws it.

### What was tricky

Nothing else.

### What warrants review

The generated statement after that refusal leaves the other action out, and not `on delete set null` as the message now says. Another statement there would change the sequences of `foreignkeys`. `TestEngine_foreignKeyRewrites` follows the message.

### Future work

Draw the statement that the message names when the sequences of `foreignkeys` change anyway.
