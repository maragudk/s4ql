# Diary: the engine's simulation runs upserts, and has planted bugs for them

`TestSimulation` and `TestSimulation_plantedBugs` in `internal/engine` ran on `stmttest.NewSequenceWithoutUpserts` and skipped the profile `upserts` since #283, because the simulation's own judgement failed on upserts for causes nobody had traced. This task switches upserts on, finds the cause of every failure, and adds planted bugs of the upsert code (`internal/engine/upsert.go`).

## Step 1: switch upserts on, and the causes of the failures

**Author:** builder (simulation-upserts)

### Prompt Context

**Verbatim prompt:** "Your task: the engine's simulation runs upserts, and has planted bugs for them. 1. Switch upserts on in `TestSimulation`: the normal sequences and the profile `upserts`. 2. Find the cause of every failure that follows, starting with the three above. The one that says a committed statement is not in the log comes first and must be settled with certainty [...] Reproduce it in a hand-written test without the simulation [...] A judgement of the simulation is changed only where you can show the exact cause, and the cause is written into `docs/todo/upserts.md`. 3. Planted bugs for upserts [...] 4. The list of accepted symptoms of each planted bug [...] holds only symptoms that the bug is shown to cause."

**Interpretation:** take the sequences of `stmttest.NewSequence` in `workload.do`, add cells of the profile `upserts`, trace each violation to its cause, and only then decide whether the engine or the model is wrong.

**Inferred intent:** upserts get the scrutiny of the simulation (faults of the store, crashes, the log and its replay), and the planted bugs show that this scrutiny finds faults of the upsert code.

### What I did

- `workload.do` takes `newSequence(t, seed)`; the unused `newSequenceWithoutUpserts` of `differential_test.go` is gone. `simEnvironments` has cells `{stmttest.Upserts, 8}` in the default and `{stmttest.Upserts, 12}` in the hammer environment; `TestSimulation` skips only the profile `selectlist`.
- A scratch test (`internal/engine/scratch_sim_test.go`, never committed) ran a range of seeds of a profile and logged every violation without stopping, which `TestSimulation` does not (it stops at the first seed). With upserts on, 37 of 40 seeds of `upserts` had violations, of three classes: "the committed statement ... is not in the log" (36), "gives ..., and the rule for the type of a value ..." (56), and "the statement N, ..., with N arguments: s4ql: not supported: ..." (16).
- "Not in the log": every one was an upsert that changed no row, DO NOTHING on a conflict or a DO UPDATE whose WHERE was false. A hand-written subtest of `TestEngine_upsert` ("should write no commit object for an upsert that changes nothing ...") runs such upserts of their own, alone in a transaction, and beside a write of a transaction, beside an update and a delete that find no row, and reads the log with `logAnnotations`: no commit object for any of them, alone or of their own; the annotation of each beside a write; and the replay into an empty cache holds the rows of the write alone. It passed at once: the engine does as for an update that finds no row, and as `core.Tx.Commit` says ("A transaction that changed nothing writes no commit object"). The model's cause: `run.classify` and `run.logged` set `attempt.unchanged` only for `isChange(s)`, an update or a delete, so an upsert with 0 changes went into `r.committed`, which `run.verify` requires in the log. `isUpsert` now joins `isChange` there, and in the two comparisons of the count of changes with SQLite.
- The two other classes: a refusal or an evaluation error of an upsert went through `typeRule`, the rule of a plain insert, which gives "" for every refusal of DO UPDATE and every evaluation error, and `run.classify` did not take a refusal of DO UPDATE (`compared with the column excluded.x`, `in a concatenation`, ...) as one of the types, since `expressed` covers only selects, updates, and deletes. `run.upsert` builds a `pair` on the oracle of the state the statement saw and judges with `pair.checkUpsert`, the differential test's judgement; `run.dueRefusal` and the refused paths of `run.verify` and `run.verifyTxs` call it for an upsert, and `run.classify` takes any refusal of an upsert as one to judge there. The integer overflow that #283's builder saw was of this class: a part without a column of DO UPDATE (`9223372036854775807 + 3`, `-9223372036854775808 / -1`) that s4ql computes before the insert, which `pair.upsertParts` requires.
- With that, 60 seeds of `upserts` and the whole `TestSimulation` pass. `tallyOf` counts upserts by action and outcome, and the events count what is compared; 13 kinds in `TestSimulation.kinds` at a third of their totals, and the recount of `TestSimulation.tsv`.

### Why

The brief demanded certainty on "not in the log": either s4ql drops a write or the model expects one. The hand-written test reads the log directly, without the simulation, so its answer does not depend on the model.

### What worked

- The scratch test that logs every violation of a range of seeds gave the classes in one run; `TestSimulation` stops at the first violating seed of each environment.
- Reusing `pair.checkUpsert` meant no new rule: the simulation judges upserts exactly as the differential test does.

### What didn't work

- A shell heredoc that appended to a file in the worktree was refused by the harness ("this command is too complex to verify that it stays inside the worktree"); the Edit tool did it.
- The first state string of the hand-written test was a guess: `Expected "t (k INT, v INT): 1 10, 2 20\n", but got "t (k INT, v INT NULL): 1,10 2,20\n"`.

### What I learned

- `TestSimulation` at its own size takes about 25 s on the Mac Mini; with `S4QL_ENGINE_SIM_SEEDS=10`, about 20 s.
- No evaluation error of an upsert on a conflict (an operator with a column that SQLite's quirk justifies) occurred in the full run; the 17 evaluation errors were all parts without a column.

### What was tricky

- `pair.leafTooLong` reads `p.i.limit`, so the pair needs an `instance`; an empty one has SQLite's default limit, as the simulation's engines.

### What warrants review

- `run.upsert` and the calls of it in `simulation_test.go`, and `isUpsert` in `run.classify` and `run.logged`.

### Future work

- `stmttest.NewSequenceWithoutUpserts` has no caller now but its own test.

## Step 2: the planted bugs of the upserts, and the self-review

**Author:** builder (simulation-upserts)

### Prompt Context

**Verbatim prompt:** "3. Planted bugs for upserts, in the way the existing ones are made, each a fault a real change could introduce, each alone found by the simulation: at least [seven, listed] [...] Pick others where you see the code is thinly covered, and drop one of these if it cannot be expressed as a small fault in the code; say which and why. For each: the number of seeds of 1,000 that find it." And: "For self-review, use the `fabrik:code-review` skill over `git diff origin/main...HEAD`; if you spawn reviewers for it, at most two, on Opus, not Fable."

**Interpretation:** a field of `bugs` for each fault, switched on at the place where the right decision is made, also handed to a write transaction in `Conn.writeIn`; an entry in `TestSimulation_plantedBugs` with the violations each bug causes; the count of 1,000 seeds.

**Inferred intent:** show that the simulation finds faults of `upsert.go`, so that its passing means something.

### What I did

- Seven bugs: `nothingWrites`, `whereIgnored`, `excludedOld`, `countNoInsert`, `returnProposed` in `upsert.run`; `partsOnConflict` in `build.doUpdate` (handed through a `bugs` value of its own, so that the bugs of an update stay out of DO UPDATE); `anyTarget` in `conflictNames`, which takes the bugs now. All seven are in `writeIn`'s `planted`.
- Dropped two of the brief's: an old index entry after DO UPDATE (the cache's indexes are SQLite's, written by `insert or replace` in `core`), and a partial change of a failed upsert in a transaction (an upsert writes one row in one call, last, so it has nothing partial to leave; the savepoint of every statement is `keepFailed`'s).
- The scratch test ran each bug on 200 seeds of `upserts` in both environments (hammer found each more often), and a script over its output listed the violations each caused; the lists of `finds` hold those. Then each at 1,000 seeds: `-run '^TestSimulation_plantedBugs$/^(nothingWrites|...)$'` with `S4QL_ENGINE_SIM_SEEDS=1000`, 695 s for the seven.
- Two reviewers on Opus. Both found the same two gaps: an upsert of its own that wrote a row was never judged by `run.upsert` (only by `typeRule` on its note of the log), and a refusal of an upsert that SQLite does not prepare passed, since `pair.checkUpsert` returns nothing there and leaves the comparison to its caller. Both also found that an upsert succeeding in a read-only transaction would reach the probes under `query_only` and stop the run with `t.Fatalf`. Fixed: `run.verify` calls `run.upsert` on each upsert of its own in the log; `run.upsert` reports a refusal or evaluation error of an unprepared text and a success in a read-only transaction; `TestRun_upsert` pins it, and `TestDueRefusal` gets an events map, which `run.upsert` writes. Stale comments of the model, the tally label, and a docs claim fixed.

### Why

The bugs show that the simulation's judgement of upserts finds real faults; the review fixes close the paths where an upsert outcome was excused but not judged.

### What worked

- `TestSimulation` at its own size takes about 30 s, so the recount after each change was cheap.
- Both reviewers independently found the two judgement gaps, with exact paths.

### What didn't work

- My classification script of violations split seeds wrongly where a violation (the replay of the log) holds raw newlines; the test itself was the reliable judge, so I ran it per bug.
- The first run of the review fixes failed only on the renamed kind: `testdata/reached/TestSimulation.tsv has no row of "upserts refused by s4ql's rules", which is required`; recounted.
- `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 150m -run '^TestSimulation_plantedBugs$' ./internal/engine/` timed out at 150 minutes after the 48 old bugs, each found and none by a foreign violation. The nightly runs the planted bugs in two shards; in one process on this machine the 55 need more. I ran the seven new ones on their own afterwards.
- That run of the seven failed once: `anyTarget` at seed 464 was found by "and SQLite gives", the check of an unprepared text that the review added (the engine refuses where SQLite's error of the target comes first). Added to its `finds`; rerun at 1,000 seeds: 484 found, 420 by ", and in SQLite", 201 s.

### What I learned

- `partsOnConflict` was found before the fix only through transactions and through statements that changed no row, because an upsert of its own that inserted its row was judged by nothing but the plain insert's rule. The reviewers saw this from the code.

### What was tricky

- `partsOnConflict` leaves the whole values without a column to `update.evalConstants` before the insert, so it changes only parts inside an expression with a column; its comment says so.

### What warrants review

- `run.upsert` and its call on the notes of the log in `run.verify`.
- The lists of `finds` of the seven bugs.

### Future work

- `stmttest.NewSequenceWithoutUpserts` could go, with its subtest; I left it, since `stmttest` is near another builder's work.
- Mutation testing will find survivors in the bugs' branches, as for every planted bug before.
