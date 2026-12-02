# Diary: the generated workload writes upserts

The generators of `stmttest` write upserts in both forms, and `TestDifferential` of the engine judges and counts every one, with kinds in `testdata/reached` that fail the test when the workload stops reaching them. Planted bugs of upserts, the driver's generated test, and mutation testing are later steps.

## Step 1: the generator, the judgement, and the kinds

**Author:** builder (upsert-workload)

### Prompt Context

**Verbatim prompt:** "the generated workload writes upserts, and the engine's differential test judges them" — with the parts: (1) the generators of `stmttest` write upserts in both forms (`do nothing`, `do update set ...`), with and without a `where` on `do update`, with `excluded.` references, with and without `returning`, and with parameters; a real share conflicts with an existing row, and a real share does not; at a low rate, the shapes that reach refusals and evaluation errors: types that differ in `set`, a NOT NULL broken by the row and by `set`, text too long, and arithmetic that overflows. (2) `TestDifferential` in `internal/engine` runs them and judges every one, through the judgement functions that exist (`pair.checkUpsert`, `pair.upsertParts`, `stmttest.UpsertRefusals`). A fault in the engine is fixed in the engine, with a hand-written test that fails without the fix. A judgement is loosened, or an excuse added, only when I can show the exact cause, and the cause is written in `docs/todo/upserts.md`. (3) The files in `internal/engine/testdata/reached/` get kinds for upserts, so the test fails if the workload stops reaching them: at least conflict and no conflict for each form, `do update` whose `where` is false, a refusal, an evaluation error, and `returning`. Not in this task: planted bugs of upserts in `TestSimulation_plantedBugs`; the driver's generated test; mutation testing. If TestSimulation or the driver's generated test start to generate upserts, they must still pass; if that needs more than a small change, switch upserts off for them with a flag of the generator, say so in the todo file as open.

**Interpretation:** add an area `upserts` to the generator with a focused profile and a share in `mixed`; route the upserts through the existing judgement; count outcomes by form, by whether the row meets a row, and by outcome; pin a third of each total.

**Inferred intent:** the engine's upserts get the same generated scrutiny against SQLite as every other statement, and the scrutiny cannot silently decay.

### What I did

- `internal/sql/stmt/stmttest`: the area `upserts` with its stream `rUpserts`, the field `Profile.Upserts`, the profile `upserts` at slot 16, and `Upserts: 6` in `mixed`. `Generator.Conflict` is a hook that gives the clause, and `Generator.conflict` writes it and its typed form (`on conflict (...) do nothing`, or `do update set` with `=` or `==`, and a WHERE through `Generator.conditions`). `givenTerm`, `givenText`, and `given` in `expression.go` write `stmt.ExprExcluded`. In `upsert.go`: `Sequence.upsertKey` decides whether an insert is an upsert and gives its key a stored value five times in eight, a `keyOfStep` value two times in eight, and the drawn one once; `Sequence.conflict`, `upsertValue`, `upsertCondition`, `excludedNode`, and `excludedOf` write the clause. `NewSequenceWithoutUpserts` gives a seed's sequence with the area off. `TestSequence_upsert` checks the typed form against `stmt.Check` and the parameters over 10 seeds, and requires each shape.
- `internal/engine`: `pair.reachUpsert` counts the kinds, from a probe of `stmttest.UpsertConflictQuery` before the statement; `pair.upsertProbe` and `pair.restoreChanges` put SQLite's `changes()` back after probes (also in `pair.upsertQuirk`). `tally.add` names an insert with a conflict "upsert". The profile `upserts` runs twice as many sequences in `sequencesOf`. Kinds in `TestDifferential.kinds` (26) and `TestConn_differential.kinds` (3), at a third of the totals of the day.
- `TestSimulation` and the driver check's `TestGenerated` take sequences from `NewSequenceWithoutUpserts` and skip the profile `upserts`.
- `docs/todo/upserts.md` (new heading "The generated workload", the two "Open" bullets rewritten) and the README of `stmttest`.

### Why

The judgement functions existed since the engine step but nothing generated an upsert, so the generated checks never reached `upsert.go`. Counting by the probe's answer (SQLite's), not by the generator's intent, makes "a real share conflicts" a measured fact.

### What worked

- The judgement found no difference from SQLite at the default size, nor at 400 sequences (see Step 2), and needed no loosening.
- `NewSequenceWithoutUpserts` reproduces the old `mixed` digest (`387bf78ce4d25fec`) exactly, because the area draws only from its own stream. That made switching the simulation and driver check off a one-line change each with no recount.
- Proving each kind by taking a shape out of the generator (a small script that patches `stmttest`, runs `TestDifferential` once, and restores): no stored key, no DO NOTHING, no DO UPDATE, no WHERE, no RETURNING on an upsert, no fault of the area, and no failing part each failed the test on the kinds of that shape.

### What didn't work

- The probes changed SQLite's `changes()`: the DO NOTHING insert of `UpsertConflictQuery` in a savepoint leaves the count at 1 where it inserts, so a later statement whose result reports SQLite's count differed. Fixed with `pair.restoreChanges`.
- `keyOf` clashed with a function of `access_test.go`: renamed mine `keyName`.
- The `valuefirst` perturbation subtest of `TestNewSequence` failed, since the WHERE of DO UPDATE draws from the turned stream; its `same` function now leaves out an insert whose conflict has a WHERE.
- With upserts, `TestSimulation` failed with "no environment runs the profile upserts", and with cells added, on its own judgement: the refusals of exact types, "committed statement ... is not in the log" for a DO NOTHING, and integer overflow. More than a small change, so it runs without upserts.
- The driver check `go test -count=1 -run '^TestGenerated$' ./drivercheck/` failed first with `s4ql gives prepare, exec: exec failed with 1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint and SQLite prepare, exec: prepare failed with 1/1: ...`; with that error in `prepareKinds`, then on seed 1600 of `mixed`: a `create table if not exists` run three times gives `0 affected` in s4ql and `1 affected` in SQLite, after an upsert that failed with an evaluation error. The likely cause, unchecked, is the probe of `pair.justifyUpsert`, which leaves SQLite's `changes()` at 1, the same fault the engine's pair had. Reverted and switched off.
- The first proof script ran under zsh without PATH (`command not found: git`), and a replacement matched twice (`case n < 7:`); and its `git checkout` of `stmttest` reverted my uncommitted README edit, which I wrote again.
- The first counts had too few conflicts (about 100 of 330 classified upserts) and too few DO UPDATE whose WHERE is false; I raised the stored-key share from 2 in 4 to 5 in 8, and added NULL for a NOT NULL column as a fault, so that "on a conflict NOT NULL constraint failed" is reached.

### What I learned

- The kinds without a conflict do not fall when the generator gives only stored keys: stored keys go stale (rows deleted, changed, or tables dropped), so many still miss. The share of conflicts is SQLite's answer, which is why the kinds are counted from the probe.
- The tally lines of `go test -v` hold every kind, while the `.tsv` holds only required and excused kinds, so totals for new kinds came from the verbose log.

### What was tricky

- Keeping the area's draws on `rUpserts` only, so that `NewSequenceWithoutUpserts` gives the old sequences, and so that the digests of the other profiles stay.
- The NOT NULL of `set` on a conflict is rare: it needs a conflict, DO UPDATE, a NOT NULL column, and NULL for it; at default size it is reached about 5 times, so its floor is 1.

### What warrants review

- `Generator.conflict` in `stmttest.go` and `TestSequence_upsert`: that the typed form matches `stmt.Check` for every shape.
- `pair.restoreChanges` in `internal/engine/upsert_test.go`: it inserts into a temporary table of SQLite's connection to set the count back.
- The floors of the new kinds, a third of one day's totals.

### Future work

- The simulation and the driver check judging upserts (the driver's probe and `changes()` first), planted bugs of upserts, and mutation testing of `stmttest/upsert.go`.

## Step 2: long runs, self-review, and the rebase onto main

**Author:** builder (upsert-workload)

### Prompt Context

**Verbatim prompt:** "self-review `git diff origin/main...HEAD` with the fabrik:code-review skill and fix what it finds", and the long checks of the brief.
**Interpretation:** run the nightly sizes that the change can affect, have two reviewers read the diff, fix what is real.
**Inferred intent:** the branch lands without a known fault, and what it leaves out is written down.

### What I did

- `go test -count=1 -v -timeout 60m -run '^TestDifferential$' ./internal/engine/ -sequences 400`: ok in 413.8 s, 541,972 calls compared with SQLite. Of the upserts: 2,904 on a conflict, 4,911 without, 1,235 whose row SQLite refuses, 4,260 that SQLite does not prepare (mostly a table that is not there), 534 whose arguments the engine refuses; 487 DO UPDATE whose WHERE is false; 652 refusals of DO UPDATE, 638 of the proposed row, 372 evaluation errors, 473 NOT NULL, 201 too big; 1,371 RETURNING that gives a row and 388 none.
- `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`: ok in 180.9 s.
- `TestSimulation_plantedBugs` at 1,000 seeds was not run: the simulation's sequences are those of before the step (`NewSequenceWithoutUpserts` reproduces the old `mixed` digest, and the profile `upserts` is skipped), so no planted bug's detection can change. `TestDifferential_plantedBugs` uses focused profiles whose digests are unchanged, and passed in the whole engine package.
- `go test -short .`, `go test ./internal/sql/...`, `make lint` (one staticcheck finding, S1038, fixed), `TestEquivalent`, and `go vet` of `./internal/simulator/engine` for the browser: no browser package imports `stmttest`, and only test files of the engine changed.
- Two reviewers on the diff. Fixed: `reachUpsert` labelled a refusal of the proposed row as "refused for DO UPDATE" where the row also had NULL for a NOT NULL column (both found it); the new `stmttest.UpsertRowRule` gives the rule with DO UPDATE's order, and `UpsertRefusals` uses it. The kinds "upsert with X in DO UPDATE" counted upserts where DO UPDATE never ran; they now count only on a conflict. A subtest of `TestPair_upsert` pins the labels, and fails with either fault planted back. Comments that named callers, the single-use `excludedSpellings`, the conflict shares in the README and the profile's comment, the doc of `upsertValue`, and the stale paragraph of the engine's README. A kind for RETURNING that gives a row, for `excluded.c` refused in DO UPDATE, and in `TestConn_differential` for a DO UPDATE on a conflict in a write transaction. Floors reset to a third of the totals after the changes.
- Rebased onto `origin/main`: #272 had extracted `oracle.setChanges` from the same lines of `pair.upsertQuirk`, so my `pair.restoreChanges` is gone and both probes use `o.setChanges`, which runs without the length limit. That also fixes a false failure that one reviewer reproduced on the branch for a too-long part of DO UPDATE.

### Why

The labels feed required kinds, so a wrong label lets a floor hold without the shape it names.

### What worked

The reviewers' reproductions were exact, which made each fix a one-line change with a test that fails without it.

### What didn't work

- `git rebase origin/main` stopped with `CONFLICT (content): Merge conflict in internal/engine/upsert_test.go` in "Judge and count the upserts of the workload"; resolved by keeping `keyName` and `pair.upsertProbe` and main's `o.setChanges`.
- After making the DO UPDATE kinds conflict-only, `TestDifferential` failed on their old floors, e.g. `mixed reaches "reached: upsert with text in DO UPDATE ok" 1 times, and at least 2 were expected`, as expected; floors recomputed.

### What I learned

Two floors had been taken from an earlier run than the committed `.tsv`; recomputing all floors from one verbose run at the end avoids that.

### What was tricky

The row rule depends on the action: with DO UPDATE every refusal comes before NOT NULL, so `TypeRule` (an insert's order) is the wrong reference for labelling.

### What warrants review

- `stmttest.UpsertRowRule` and the subtest "should count what an upsert reaches" in `internal/engine/upsert_test.go`.
- The open items in `docs/todo/upserts.md`: rare shapes without a kind, and the simulation and driver check without upserts.

### Future work

As in `docs/todo/upserts.md`: the simulation and the driver check judging upserts, planted bugs of upserts, mutation testing, and kinds for the rare shapes once their rate is raised or the runs grow.
