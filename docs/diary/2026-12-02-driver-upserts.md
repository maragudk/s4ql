# Diary: the driver check's generated test judges upserts

`TestGenerated` in `internal/sqlite/crosscheck/drivercheck` ran without upserts since #283: it took `stmttest.NewSequenceWithoutUpserts` and skipped the profile `upserts`, because switching them on failed. This step switches them on, finds the cause of each failure, and gives the driver check kinds of upserts in `testdata/reached`.

## Step 1: switch upserts on, and settle the count of changes

**Author:** builder (driver-upserts)

### Prompt Context

**Verbatim prompt:** "Your task: the driver's generated test runs with upserts. 1. Switch upserts on in `TestGenerated`: the normal sequences (not `NewSequenceWithoutUpserts`) and the profile `upserts`. 2. Find the cause of every failure that follows, starting with the two above. The rows-affected difference at seed 1600 comes first and must be settled with certainty, not by the guess: show whether it is the test's probe or s4ql. Reproduce it in a hand-written test through `database/sql` without any probe: a failed upsert, then `create table if not exists` on an existing table, and compare `RowsAffected` with what SQLite's `changes()` gives for the same calls on a plain connection of the oracle. If s4ql differs from SQLite, that is a fault in s4ql: fix it in the driver or the engine, with that hand-written test, which must fail without the fix. 3. A fault in s4ql is fixed in s4ql with a hand-written test that fails without the fix. A judgement of the test is changed only where you can show the exact cause, and the cause is written into `docs/todo/upserts.md`. [...] 4. The driver's pair judges an upsert through `pair.justifyUpsert` [...] 5. [...] upserts through the driver get kinds where such a record exists [...]"
**Interpretation:** the "root package" of the brief is the driver check in `internal/sqlite/crosscheck/drivercheck`, its own module; its pair compares s4ql with mattn's SQLite. Switch the sequences, run, trace each failure.
**Inferred intent:** upserts get the same scrutiny through the public API as through the engine, and the one open difference is settled with evidence rather than a guess.

### What I did

- `generated` takes `stmttest.NewSequence`, and `TestGenerated` no longer skips the profile `upserts`.
- Ran `go test -count=1 -run '^TestGenerated$' ./` in the driver check's directory. The first failure was not the one #283's builder saw: an upsert whose target is `"FILTEr"`, in double quotes and no column. s4ql gave the pinned build's `no such column: "FILTEr" - should this be a string literal in single-quotes?`, mattn's SQLite (built with double-quoted strings on) read it as a string and gave `ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint`. `pair.checkQuoted` handled the list of an insert and its RETURNING but not the clause of an upsert. It now walks the clause in SQLite's order (`upsertMissingName`): the target, each assignment's value before its column (whose error never asks about quotes), the WHERE of DO UPDATE. `stmttest.UpsertColumns` is exported for it, so that `excluded.c` resolves.
- Added `ON CONFLICT clause does not match ...` to `prepareKinds` and `messageKind`, as #283's builder found.
- With those two, every sequence passed; only the counts of `testdata/reached` failed. Seed 1600 of `mixed` passed 40 times in a row: the generator changed after #283's builder tried (the share of stored keys and a fault of NULL were added later), so the sequence it saw is gone.
- To settle the count, `TestChanges`: s4ql and a plain mattn connection, pinned, no probe of the pair. Three upserts that fail in both (NOT NULL of DO UPDATE on a conflict, NOT NULL of the proposed row with DO NOTHING and with DO UPDATE without a conflict), then twice `create table if not exists` of the table: s4ql's rows affected is 0, as mattn's `changes()`. Three upserts that fail with s4ql's evaluation error (overflow in DO UPDATE after a count of 1 and of 0, a division by zero of a part without a column without a conflict): s4ql leaves the count, which `docs/todo/arithmetic.md` decides for every evaluation error, and which is SQLite's count of the calls before, where the upsert is not run.
- Then a subtest of `TestPair`: after an update that changes nothing (count 0), an upsert that s4ql fails with an evaluation error, judged by `pair.justifyUpsert`, then `create table if not exists`. It failed with exactly the symptom of seed 1600: `s4ql gives exec: 0 affected ... and SQLite exec: 1 affected`. Both probes set the count: the DO NOTHING insert of `stmttest.UpsertConflictQuery` where the table has no row of the key, and the quirk query's DO UPDATE on the row of the conflict; each case fails alone. `keepChanges` sets the count back after the probes, as the engine's `oracle.setChanges` does, by an insert into a temporary table WITHOUT ROWID.

### Why

The brief asked for certainty on the count. The hand-written test without probes shows s4ql gives SQLite's count; the pair test shows the probe moves SQLite's count and gives the exact symptom.

### What worked

- Trying the documented candidates by hand (`zz_scratch_test.go`, deleted) before writing the tests: a scratch run printed both sides' rows affected after each failing upsert, which showed at once that s4ql leaves the count after an evaluation error and sets 0 after a constraint error, matching the decisions in `docs/todo/arithmetic.md` and `docs/todo/slice-05.md`.

### What didn't work

- The first scratch run used `create table if not exists t (k int primary key)` without STRICT and WITHOUT ROWID, which s4ql refuses (`s4ql: not supported: table without STRICT and WITHOUT ROWID (at offset 48)`), so the counts after it were not comparable.
- A combined shell command with a here-doc was refused by the harness's worktree check ("this command is too complex to verify that it stays inside the worktree"); edits went through the editor instead.

### What I learned

- mattn's `Exec` of a statement that sets no count gives `sqlite3_changes` of the connection, so any probe that writes on SQLite's connection between two calls shows in the next create table's rows affected, also when the probe is rolled back.
- The failure that #283's builder saw cannot be replayed: the generator moved since.

### What was tricky

- Telling the two candidate causes apart needed a test without the pair (s4ql right?) and one through the pair (probe wrong?); either alone would not settle it.

### What warrants review

- `upsertMissingName` and the insert case of `pair.checkQuoted`: the order of the names of an upsert's clause is that of `docs/todo/upserts.md` ("The errors of the names").
- `keepChanges`: it does nothing through the pool, where the count of a statement that sets none is not compared.

### Future work

- The kinds of upserts in `testdata/reached/TestGenerated.kinds` (next step).

## Step 2: the kinds, and a tighter judgement of a success

**Author:** builder (driver-upserts)

### Prompt Context

**Verbatim prompt:** "4. The driver's pair judges an upsert through `pair.justifyUpsert`, which is looser than the engine's `pair.checkUpsert` [...]. Tightening it is welcome where it is small and falls out of your work; otherwise record what is loose as open. Do not rebuild it. 5. [...] upserts through the driver get kinds where such a record exists (conflict, no conflict, `do update` with a false `where`, a refusal, an evaluation error, `returning`, an upsert in a read-only transaction, a prepared upsert run more than once), so the test fails if the workload stops reaching them."
**Interpretation:** count upserts in the driver check's tally, require the counts in `TestGenerated.kinds`, and take the one check of `pair.checkUpsert` that is cheap to carry over.
**Inferred intent:** the driver check cannot silently stop reaching upserts, and does not accept a success that the engine's pair would reject.

### What I did

- `pair.reachUpsert`, called from `pair.reach` for an insert with ON CONFLICT, modelled on the engine's: the first run by situation (a probe of `stmttest.UpsertConflictQuery`, wrapped in `keepChanges`), action, and outcome; RETURNING; a DO UPDATE whose WHERE is false (0 affected, or a query of RETURNING with no row); a DO UPDATE on a conflict in a write transaction; and "upsert prepared and run again" for the later runs of `callPrepareExecRuns`.
- The probe of `pair.justifyUpsert` became `upsertProbe`, and its loop `pair.upsertQuirk`, which takes a nil error for "any operator, any kind", as the engine's `pair.upsertQuirk` does. `pair.dueEvaluation` in `pair.compare` uses it: a first run that succeeded where SQLite shows a quirk where the rule evaluates it fails. Two checks in the subtest of wrong answers pin it (a division by zero on the row of the conflict, where SQLite gives NULL and the same rows affected; a part without a column that divides by zero, without a conflict, where SQLite inserts), and each fails without `dueEvaluation`.
- `upsertProbe` runs in a savepoint on any connection and in a transaction of its own only through the pool: a pinned call beside the transaction (`callBeside`) would otherwise begin a second transaction on the connection.
- `generatedOf(stmttest.Upserts)` is 60: at the default 13 the evaluation errors on a conflict and the false WHEREs came 1 to 3 times.
- 25 kinds in `TestGenerated.kinds` at a third of the totals of one run, `S4QL_RECOUNT=1` for `TestGenerated.tsv`. The name of the excuse of a name in double quotes now says "an upsert" too.

### Why

The kinds are the guard that the workload keeps reaching the shapes; the due evaluation error closes the gap where SQLite's outcome equals s4ql's and so cannot reveal a missing error.

### What worked

- The counts under `-race` and without were identical for every upsert kind, so the floors do not depend on the scan directions that s4ql draws.

### What didn't work

- The first proof script used bash's `;;&`, which macOS's bash 3.2 does not have: `prove.sh: line 33: syntax error near unexpected token '&'`. Rewritten with a loop.

### What I learned

- The recount moved 207 rows of `mixed` in `TestGenerated.tsv`, since upserts in `mixed` change its tables, and dropped four rows of kinds that `mixed` now reaches fewer than three times; each kind keeps its floor in `TestGenerated.kinds`, which the run passes.

### What was tricky

- Telling "WHERE is false" from a query call: a call through Query has no rows affected, so the kind also counts a RETURNING query that gives no row.

### What warrants review

- `pair.dueEvaluation` runs probes for every upsert whose first run succeeds; it is skipped in a read-only transaction and for arguments that s4ql refuses.

### Future work

- What stays loose against `pair.checkUpsert` is in `docs/todo/upserts.md` under "Open after the driver check".

## Step 3: self-review, and the fixes it led to

**Author:** builder (driver-upserts)

### Prompt Context

**Verbatim prompt:** "self-review the whole diff (`git diff origin/main...HEAD`) as the `fabrik:code-review` skill describes, fix what you find"
**Interpretation:** two independent reviewers over the diff, then fix every finding that is real, each with a test that fails with the fault planted back.
**Inferred intent:** the branch should not land a judgement that fails right answers or lets wrong ones through.

### What I did

- Two reviewers read the diff; both found the same false alarm, and reviewer A also ran 4,840 extra sequences (upserts 160 to 2,999, mixed 128 to 2,127) and found six failures, all of the test.
- `upsertMissingName`: a target of columns that are not the key gets SQLite's `ON CONFLICT clause does not match ...` before any later name, in both builds, so it is not quotable. Four statements in the quoted subtest.
- `pair.poolAffected`: through the pool, the rows affected of a statement that sets none are dropped for every run, not only the first, also in `pair.checkEvaluation`. A probe on another pool connection had moved mattn's count.
- `pair.dueEvaluation` now takes one run, treats a QueryRow's "no rows" as a run of the statement, checks that SQLite prepares the statement, and is also called for each run beside an evaluation error in `pair.checkEvaluation`.
- `excusedOutside` path: a statement with RETURNING prepared outside the transaction through the pool now runs in mattn through `execByQuery`; through Exec mattn gave the count of the statement before. Older than this branch; the upserts reached it.
- `pair.upsertQuirk` returns at once without sites and probes the conflict only where a site has a column, as the engine does.
- Comment fixes (engine internals named in the driver check, a caller named in `upsertProbe`, the pool claim of `keepChanges`).
- Open items in `docs/todo/upserts.md`: `openWrite` and `severalWalk` are not judged by `dueEvaluation`; the probes are copied from the engine; "WHERE is false" counts NULL too.

### Why

- Each finding was reproduced by hand before it was fixed; none was a fault of s4ql.

### What worked

- Planting each fix's fault back (`/Volumes/990/s4ql/driver-upserts/plant.sh`): every one failed its subtest of `TestPair`.
- The 4,840 sequences pass after the fixes (180 s, no `-race`).

### What didn't work

- My first `upsertMissingName` walked on past a non-key target; the pinned build stops there.

### What I learned

- Through the pool, `RowsAffected` of a select is the count of whichever connection database/sql takes, so any probe on another connection can move it; only a statement that sets the count can be compared there, and that holds for every run of a prepared statement, not only the first.

### What was tricky

- `pair.reachUpsert` only probes when the pair has a tally, so a test without a tally could not see the count its probe moves. The count subtest now has one.

### What warrants review

- `pair.poolAffected` changes what is compared through the pool for every statement, not only upserts.
- The `excusedOutside` change touches statements with RETURNING of slice 14.

### Future work

- Moving the probes and `upsertMissingName` into `stmttest`, as recorded in `docs/todo/upserts.md`.
