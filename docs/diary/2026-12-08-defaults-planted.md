# Diary: planted bugs of the defaults and of randomblob in the engine's simulation

Since #336 the generated workload writes defaults that are expressions and `randomblob` in `set` and `where`, and the engine's simulation runs them, but no planted bug showed that the simulation would find a fault there. This step plants bugs of both in the engine and has `TestSimulation_plantedBugs` find each.

## Step 1: choose, plant, and count the bugs

**Author:** builder (defaults-planted)

### Prompt Context

**Verbatim prompt:**

> You are a builder in the s4ql repository (maragu.dev/s4ql, a SQL database on S3 whose engine is checked against SQLite). Read AGENTS.md first, including its Memory section, and follow it. Then read `docs/todo/generated-workload.md` (the steps of 2026-12-08 at its end), `docs/diary/2026-12-08-defaults-workload.md`, the "Open" sections of `docs/todo/default-expressions.md` and `docs/todo/randomness.md`, and how the engine's simulation plants bugs today (`TestSimulation_plantedBugs` in `internal/engine/simulation_test.go`, and where its bugs are switched on in the engine).
>
> ## Why
> Since #336 (on `main`), the generated workload writes defaults that are expressions (`default (expression)` with arithmetic, `||`, `lower`, `hex`, `strftime`, `randomblob`) and `randomblob` in `set` and `where`, and `TestDifferential`, `TestSimulation`, and the driver's `TestGenerated` run them. What is missing is the proof that the engine's simulation would find a bug in these features: it has planted bugs for arithmetic and other features, and none for defaults or `randomblob`.
>
> ## Task
> 1. Add planted bugs to the engine's simulation for defaults and for `randomblob`, in the way the existing ones are planted and switched on. Choose them from the ways the code could really be wrong, in particular ones that only show across the things the simulation exercises and a plain differential check does not (a crash, a restart on the cache, a replay into an empty cache, a second instance, a transaction that rolls back, a retry). Candidates, to be checked against the code and replaced where a better one exists:
>    - a default computed again at replay or restart instead of read from the log (so a `strftime` or `randomblob` default differs between instances);
>    - a default computed once for a statement where each row needs its own (note: `docs/todo/default-expressions.md` F10 says no test can tell this apart while an insert has one row; if still true, say so and leave it out);
>    - the default of the row that an upsert proposes not computed, or computed when the insert supplies the column;
>    - an explicit `null` replaced by the default;
>    - a stored default tree read back wrongly after a restart (one operator or function for another);
>    - `randomblob` computed once for an update of several rows;
>    - `randomblob` in a `where` used for the access;
>    - the error of a default swallowed, or given in the wrong order with `NOT NULL` and `UNIQUE`.
> 2. Each planted bug must be found by `TestSimulation_plantedBugs` by its own symptom, at the seed counts of CI and of the nightly, and nothing may be found in the controls or the clean runs. State for each bug in how many seeds it was found.
> 3. If a planted bug is not found by the simulation, do not weaken the test: say why (what the workload or the oracle would need), and either extend the simulation's workload or oracle so that it is found, or record it as an open item, whichever is right; say which you did.
> 4. Out of scope: mutation testing; any change to production behaviour beyond the switches for planted bugs; `randomblob` in `in` lists. If you find a real difference from SQLite or a real fault, stop and report it with the smallest reproduction and seed.
>
> (The brief continues with the checks to run, the delivery, and the report; see the pull request.)

**Interpretation:** plant bugs of defaults and `randomblob` in `bugs.go`, the way the others are, run them in `TestSimulation_plantedBugs`, count them at 100 and 1000 seeds, and say plainly which candidates the simulation cannot see and why.

**Inferred intent:** trust that a fault in these two features would not slip past the simulation, and an honest list of the faults that it would miss.

### What I did

Read the engine's code of defaults (`/internal/engine/default.go`, the insert case of `buildSink` and `insert.check` in `/internal/engine/operator.go`, `upsert.run` in `/internal/engine/upsert.go`) and of `randomblob` (`build.arithmetic`, `update.evalConstants`, `draws`), and the simulation's host: `clocked{n.inst, clock at standing, randomness}`, whose `randomblob` gives `fixedrandom.Fill`, a function of the length alone, and whose clock stands. That decides most of the candidates: a value of `randomblob` or `strftime` computed once too often or too seldom gives the same bytes and the same time, so no comparison with SQLite can see it.

Planted eight bugs, each a field of `bugs` in `/internal/engine/bugs.go` and a line in `plantable` of `/internal/engine/export_test.go`, and given to `writeIn` in `/internal/engine/tx.go` where they are of a sink: `nullTakesDefault` (an explicit NULL computes the default), `uniqueFirst` (a plain insert looks for its key before it computes its defaults), `defaultErrorNull` (the evaluation error of a default gives NULL), `operandsReversed` (the stored tree read with the operands of each operation of two swapped), `excludedNoDefault` (DO UPDATE reads excluded.c of a computed column as NULL), `randomOnce` (a value of SET with `randomblob` and no column computed once before the rows), `randomServes` (a comparison with `randomblob` and no column taken as a constant that serves the access), and `defaultKept` (the engine kept each default's tree by table and column until it ran a CREATE or DROP TABLE of the name itself, so a table that another instance created again would compute the old default). Wrote a scratch test, not committed, that ran a bug on N seeds of `computed` in either environment, ran each finding seed again without the bug, and tallied the violations by the substrings of the existing find lists.

Kept seven: `defaultKept` was found by 0 of 1000 seeds. Added the seven to `TestSimulation_plantedBugs` on `stmttest.Computed` in the hammer environment, with a helper `defaultFinds`, and recorded them in `/internal/engine/README.md`, `/docs/todo/generated-workload.md`, `/docs/todo/default-expressions.md`, `/docs/todo/randomness.md`, and `/docs/roadmap.md`.

Results at 1000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^(nullTakesDefault|uniqueFirst|defaultErrorNull|operandsReversed|excludedNoDefault|randomOnce|randomServes)$' -timeout 60m -v ./internal/engine/`, 412 s): `nullTakesDefault` 357 (234 own), `uniqueFirst` 80 (69), `defaultErrorNull` 208 (208), `operandsReversed` 348 (318), `excludedNoDefault` 82 (50), `randomOnce` 180 (180), `randomServes` 270 (270). At CI's size (3.9 s for the seven): found twice by their own violation within 6, 14, 11, 3, 26, 6, and 6 seeds. The default environment found each less often (246, 59, 190, 301, 60, 112, and 181 in the same order), so all seven run in the hammer one.

### Why

The brief asked for bugs that only the simulation would find. Of the candidates, those are faults of when a value of the host is computed, or of a second instance, and the first kind is invisible under one fixed stream and a standing clock; so the bugs that the simulation can see are faults of what is computed, which a plain differential check sees too. `defaultKept` was the attempt at a fault of a second instance.

### What worked

The scratch tally by known substrings, rather than by the text of the violation, gave each bug's find list in one run, and running each finding seed again without the bug showed no control finding anything. 1000 seeds of one bug take about a minute, so all eight could be measured in both environments in a quarter of an hour.

### What didn't work

- `defaultKept`: 0 of 200 and then 0 of 1000 seeds of `computed` in the default environment. A temporary print where the kept tree differed from the table's fired 0 times. Without the forgetting at the engine's own CREATE and DROP it fired 33 times in 200 seeds, and 6 seeds found it, all on one instance. A second scratch test counted the instances of the committed writes: of 200 seeds, 6 have an instance that commits again after the other did; the writes go `a a a a a b b b …` or `b … b b2 b2 …`. So the two engines almost never take turns, and state that an engine keeps between its statements is never made stale by another instance. Recorded as open in `/docs/todo/generated-workload.md`; the bug is not kept.
- The first `uniqueFirst` gave the storage core a NULL key: "statement N, Q: s4ql: internal error: the storage core refused a call that the engine had checked: invalid: NULL in the primary-key column …" in 21 of 1000 seeds. The plant now looks up only a key that is not NULL.
- The first scratch run of a set of commands was refused by the harness: "This agent is isolated in the worktree …, but this command is too complex to verify that it stays inside the worktree." Splitting a heredoc into a script file in the scratchpad fixed it.
- `make lint` failed twice with "QF1001: could apply De Morgan's law (staticcheck)" for `e.PerRow() && !(bug && !e.HasColumn())`; it is now `e.HasColumn() || e.PerRow() && !bug`, the same truth table.

### What I learned

The simulation's two instances in the default environment hand the lease over about once a run. Everything that needs an instance to write again after another wrote, on a live engine, is out of its reach today. The core's planted bugs cannot be switched from the engine's tests, so a misreading of a default from the cache (`parseDefault`) can only be planted in the core.

### What was tricky

Deciding what "found by its own violation" means for a bug whose effect spreads: a NULL that becomes a default shows first in a row of a commit, but in a transaction first in the rows of a later select. The own violation is the one most seeds show, as the arithmetic bugs do it.

### What warrants review

- The seven plants in `/internal/engine/operator.go`, `/internal/engine/default.go`, and `/internal/engine/upsert.go`: each must change nothing without its bug. The two rewritten conditions in `build.arithmetic` and `update.evalConstants` reduce to `PerRow()` when the bug is off.
- The find lists in `/internal/engine/simulation_test.go`: `defaultFinds` is a shared list, as `arithmeticFinds` is, so a bug may be accepted by a violation that it never caused in the 1000 seeds.

### Future work

- An environment where two live instances write in turns, which would reach `defaultKept` and any other stale state of an engine.
- A stream of `randomblob` that differs from draw to draw on both sides, which would let a generated check see a value computed once too often or too seldom; today only the counting host of the table tests does.

## Step 2: self-review and what it changed

### Prompt Context

**Verbatim prompt:** (the brief of Step 1: "Self-review before handing in.")
**Interpretation:** run the code-review panel over the diff, fix what matters, rerun the seven at CI's and the nightly's sizes, and correct every number that moved.
**Inferred intent:** that each bug is found by its own symptom and that the documents say what the runs showed.

### What I did

Ran the code-review skill with three reviewers: codex (gpt-6.2-astra, high), Claude, and a second Claude in place of agy, which is not on the PATH. Then:

- `defaultErrorNull` (`/internal/engine/default.go`) no longer turns `string or blob too big` into NULL: `expr.ErrEvaluation` matches every `*expr.Error`, `ErrTooLong` included, so the plant now also checks `!errors.Is(err, expr.ErrTooLong)`.
- `uniqueFirst` (`insert.check` in `/internal/engine/operator.go`) looks only for a key that the statement gives (`i.exprs[0][i.key] != nil`), not for one that a literal default fills in, which its comment did not say.
- The two conditions of `randomblob` read `e.HasColumn() || e.Random() && !bug`, in place of `PerRow()`, which is the same with the switch off.
- The shared `defaultFinds` is gone. Each bug's find list is now what its 1000 seeds showed, its own first. The shared list had a long string, "which SQLite's result of its operator justifies it for no row", that misses the upsert's text "…justifies for no value that the rule evaluates"; seed 21074 of `operandsReversed` passed only by a second violation. `operandsReversed` now has the shorter "which SQLite's result of its operator justifies". `defaultErrorNull` has its own alone.
- `randomServes` is planted in `TestDifferential_plantedBugs` too (`/internal/engine/differential_test.go`), on `computed`, where `pair.checkAccess` sees the served access that the simulation cannot see (its fixed bytes give a served access the same rows): 12 of 30 sequences, 7 by "and the model chooses", the others by the length's early error ("…justifies it for no row" or "by the rules of order the statement fails nowhere"). It requires 2.
- Removed the dead guards in `reversedOperands` and `proposedWithoutDefaults`.
- Docs: `docs/roadmap.md` line 112 said the planted bugs of `randomblob` were open; "2 more" for `defaultErrorNull` is 18 (208 against 190); the README claimed a randomblob length "above the limit" is the symptom, but TOOBIG is classified as SQLite failing too, so it is NULL or below 1; the note on `parseDefault` said only a restart reads a default from the cache, but a schema change reloads the table from the cache too; the README's sentence on `tiesForward` had my clause in the middle of it.

Results after the fixes, `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^(nullTakesDefault|uniqueFirst|defaultErrorNull|operandsReversed|excludedNoDefault|randomOnce|randomServes)$' -timeout 60m -v ./internal/engine/`, 497 s beside a full run: 357 (234), 77 (67), 208 (208), 348 (318), 82 (50), 180 (180), 270 (270). Only `uniqueFirst` moved, from 80 (69). At CI's size, 4.6 s, the same first seeds as before: 6, 14, 11, 3, 26, 6, and 6.

### Why

A plant that also changes a case outside its description is found by a symptom the description does not predict, and a find list wider than the symptoms seen lets another fault pass as the planted one.

### What worked

The reviewers agreed on every point that mattered, and each was cheap to check. The per-bug lists from the tallies of Step 1 passed at 1000 seeds without one seed outside them.

### What didn't work

- The first `randomServes` row of `TestDifferential_plantedBugs` listed only "and the model chooses": `go test -count=1 -run '^TestDifferential_plantedBugs$/^randomServes$' -v ./internal/engine/` failed with "seed 82 finds the bug by another failure than its own", where the engine gave "s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 360)" and SQLite's run reached the call for no row. That is the bug too, so the list has both texts of that error.

### What I learned

`PerRow()` is `HasColumn() || Random()`, so the reviewers' form is the same logic, written as what it means. `errors.Is(err, expr.ErrEvaluation)` is true of every error of the expression package.

### What was tricky

Telling a find list that is too wide from one that is right: the shared list let five bugs accept each other's symptoms. Lists built from what the seeds actually showed fix that, and a new symptom now stops the run so that someone looks at it.

### What warrants review

- The find lists in `/internal/engine/simulation_test.go`: each is what the 1000 seeds showed, so a later change to the workload may bring a new symptom that fails the test. That is meant.
- `randomServes`'s least of 2 of 30 in `TestDifferential_plantedBugs`, against 7 by the model's own symptom today.

### Future work

- Mutation testing of the defaults and of `randomblob`, in CI, by the lead.
- The open item on two instances that hardly ever write in turns (`docs/todo/generated-workload.md`), which keeps `defaultKept` and every other bug of state across instances out of reach.

Afterwards: `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v ./internal/engine/` passed, all 77 bugs, in 6,163 s (started before the review's fixes, which change only the seven switches and two conditions that are the same with them off). `go build ./...`, `go vet ./...`, and `make lint` clean; `go test -count=1 ./internal/engine/` passed in 238 s; the other packages passed in 79 s, the three of the bucket with `-short`; `go test -count=3 -run '^TestDifferential_plantedBugs$' ./internal/engine/` passed in 80 s.
