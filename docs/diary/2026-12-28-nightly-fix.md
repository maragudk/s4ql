# Diary: The three causes of the failed nightly of 2026-12-28

The planted bugs of the nightly on 76f0c22d failed in 12 of 28 shards. A triage found three causes and no wrong answer of s4ql: a model that was wrong on one seed, a panic in a model, and a panic in the engine under a planted bug. This work fixes them, and changes the harness so that one bad seed or one panic no longer takes a night down.

## Step 1: The three causes

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: the three causes of last night's failed nightly
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/nightly-fix`, on the branch `nightly-fix`, new from `main` at 541c7df5. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/nightly-fix/` only; delete only that. Two other builders work in the engine at the same time (`answers-4`: the order of bodies under groups, `level.passes`, `orderedLoop`, `level.sortedGroups`, the insert of a select; `limit-text`: the rules of `limit`): keep your changes narrow so the merges stay small. At most two test processes at once.
>
> Read first: `AGENTS.md` (Memory: the nightly entry; a symptom or an excuse changes only with the cause shown), `internal/engine/README.md`, `.github/workflows/nightly.yml`, `.github/scripts/planted-bugs.sh`, and the triage: `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-nightly-fix/triage.md` (run 52209539740 on 76f0c22d: 12 of 28 planted-bug shards failed; three causes; no wrong answer of s4ql; each with seeds and a reduced statement). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief.
>
> ## The three causes
>
> 1. **A wrong model, hit by one clean seed that 11 bugs then report:** seed 4611686018427399754 (`bodyjoins`, default). Reduced, on `l(k,g,s)` with g = 3,1,2,1: `with t as (select distinct g from l), x as (select g from t order by g limit 1) select t.g from t left join x on x.g = t.g`. Engine and SQLite give 3 1 2; the model gives 1 2 3: `BodyJoinModel.compute` misses that another reader's `limit` settles the shared CTE. Fix the model, with a test of the statement.
> 2. **A panic in a test's model:** `existsAlways`, seed 15665, workload hammer: `JoinModel.result` reads nil `values` while writing its message. Older than the last merges. Fix it, and see why the message is written at all for that seed (clean without the bug, the triage says: confirm).
> 3. **A panic in engine code:** `joinedGroupsSplit`, seed 4611686018427390986: index out of range in `groupOrder.of` (from #443). The triage thinks the planted bug lengthens the `group by` and so causes it, but did **not** prove that the index cannot go out of range without the plant. Establish it: read every caller, and search with statements against the engine (several thousand with long and repeated `group by` terms, expressions, and ordered bodies). If an unplanted statement can reach it, that is an engine fault: fix it with a test that fails first and put it first in the report. If only the plant can, make the plant keep the invariant, or make the code hold with the longer list, whichever is the truer statement of the code's contract, and say which.
>
> ## So that one bad seed or one panic does not take a night down
>
> - A panic in one seed's run must fail that seed with its name, seed, workload, and stack, and let the rest of the shard run; today it ends the shard and hides the bugs after it (the triage had to rerun nine bugs by hand). CI's log must print the seed of a panic.
> - A seed that fails without any planted bug should be reported once, as a failure of the clean run, not once per planted bug that draws it: run the clean control once per profile and workload for the seeds the bugs use, report its failures as their own test, and let a planted bug's run say "seed N fails without the bug (see the control)" instead of failing as if the bug lacked a symptom. Measure what the extra clean runs cost in the nightly (runner-minutes) and say so; if it is more than a tenth of the planted bugs' cost, propose a cheaper form and stop there.
>
> Proof: the three seeds replayed, each failing before and passing after; a planted fault for each of your changes to the harness (a panic injected in one seed: the shard goes on and names it; a clean seed made to fail: reported once), shown and removed; the affected shards (6 to 17 of 28) at 1,000 seeds locally if the machine allows, otherwise by one run of the Nightly workflow on your branch (`gh workflow run nightly.yml --ref nightly-fix -f force=true`: this one run is allowed; say its cost). The decision job of the nightly (which skips the planted bugs on unchanged nights) must still read a pass and a failure correctly: its cases are in `.github/scripts`: run them.
>
> ## Review and report
>
> One Claude sub-agent **on Opus** and codex **on `gpt-6.3-astra`** (plain correctness wording). Before you report, merge `origin/main` if it moved. A workflow change is merged locally by the lead: say if you made one. Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-nightly-fix/report.md`, first line `STATUS: done` or `STATUS: question`, under 400 words: an engine fault first if cause 3 is one; each cause, what you did, the proof; the harness changes and their cost; the nightly run on your branch with its result; the review by family with model and commit; open points; commits.

**Interpretation:** Fix each cause at its root and not by an excuse, prove whether a statement without a planted bug can reach the panic in the engine, and change the harness so that a panic or a clean failure is reported once and costs nothing else.
**Inferred intent:** A failed night should say what is wrong, once, on the morning after.

### What I did

- **The model of a join of bodies.** A shared CTE that one place reads by a settled reading, such as a `limit`, runs forward for every place. `BodyJoinModel` now marks these bodies from the text (`forwardBodies` in `/internal/sql/stmt/stmttest/bodyjoinmodel.go`) and passes them to `CompoundModel` and `BodyModel`. `TestEngine_joinedBodySettled` has the reduced statement and thirteen others, each under 16 directions.
- **The panic in `JoinModel.result`.** `Judge` wrote SQLite's text of the statement into its message. Where a scalar subquery gives two rows, the model has failed before any row and holds no values to write. The message now says so instead.
- **The panic in `groupOrder.of`.** Only the planted bug reaches it. It put the primary key behind the terms of a GROUP BY also where the key was a term, and a GROUP BY of a plan never holds a column twice. `groupedByKey` in `/internal/engine/bugs.go` keeps that, and what the plan says of each term.

### Why

Each fix is where the wrong assumption was. For the third, the engine's contract is one term for each column: `stmt` refuses a column that is named twice, and a merge drops the terms that repeat one. Code that held with a longer list would hold for a state that nothing but the plant makes.

### What worked

A search of about 520,000 generated statements without a planted bug. 300,000 of them ran with an assertion that no two terms name one column: 99,694 groupings, none with two. 100,000 had long and repeated GROUP BY terms: 238,118 groupings, 37,205 with repeated terms, and no panic.

### What didn't work

The first fix of the model marked the bodies by its own segments, and was wrong where the model merges shared bodies that the engine keeps apart. It was replaced by the walk over the text.

The seeds before the fixes, with a binary of 541c7df5:

- 4611686018427399754: `join of a held body with its rows in another order`
- 15665 with `existsAlways`: `panic: runtime error: index out of range [0] with length 0`, at `joinmodel.go:1779`
- 4611686018427390986 with `joinedGroupsSplit`: `panic: runtime error: index out of range [1] with length 1`, at `bodyorder.go:824`

### What I learned

Why the message of the second was written at all: `existsAlways` had changed the rows that earlier writes left, so the table held no rows where the rules have two. The difference is the bug's doing, and the seed is clean without it.

### What was tricky

What settles a reading depends on the whole statement, and not on the body: DISTINCT, a window function, a compound, and a `limit` around a shared CTE each do, in any place that reads it.

### What warrants review

`forwardBodies`, against `Engine.queryReading` and `reading.share`. A model that marks too much accepts one order where the engine may draw two, and then fails; one that marks too little fails as this seed did.

### Future work

With an index on `(a desc, b)`, 65 of 60,000 statements such as `where a = 1 group by k, b` gave a zero of the other sign than SQLite, which visits the rows by the index there. This looks like the known difference that `/docs/roadmap.md` has for the order that a new index gives, and was not studied further.

## Step 2: One bad seed or one panic no longer takes a night down

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1, its section "So that one bad seed or one panic does not take a night down".
**Interpretation:** A panic is a failure of its seed, and a seed that fails without a bug is reported once, by a control whose cost is measured first.
**Inferred intent:** One fault gives one red test, and hides nothing.

### What I did

- **Panics.** The simulation runs each task on a goroutine of its own, so a panic ended the process. `/internal/sim/sim.go` recovers it and fails the run with a `sim.PanicError` that holds the stack. The planted-bug tests of the engine and of the core treat it as a failure of the seed, also where another violation of that seed is on the bug's list.
- **The control.** `TestSimulation_plantedBugs` of the engine has 88 more subtests at night, `control <profile> <workload>`. A bug leaves out a seed that fails without it, and fails only after 20 of them. In a run without the control, the test itself reports the seeds that were left out.
- **The review.** One reviewer on Opus and one on codex with `gpt-6.3-astra` read b2fec665. Both found that the new model settled a plain `union all` that each reader merges, that a filter that names a control ran nothing, and that a shard alone can pass over a clean failure whose control is in another. The first two are fixed. The third is what reporting a seed once means, and such a shard now logs "NOT CHECKED". Codex also found a `recover` in the simulated consumer that would have hidden a panic of the engine, and it now takes only its own.

### Why

A night's red shards should name the fault. The control runs seeds that no bug detects, too, which nothing ran before.

### What worked

Two faults were planted and removed, in one run of all 730 subtests with 10 seeds each: a panic in one seed, which every `joined` bug named with its seed, workload, and stack while every other subtest ran, and a violation in one clean seed, which the two controls of `bodyjoins` reported, one for each workload, and no bug failed for.

### What didn't work

The first version of the model's fix passed its test, which had only a `union all` that computes, which is never merged. The case from the review failed with `join of a held body with its rows in another order: the engine gives the error "" and the rows [1 3 2 1], and the model the error "" and the rows [3 1 2 1] for the join held,held`.

### What I learned

The control was estimated at 240 runner-minutes before it was built, 9% of what `simulation-engine` ran before, and measured at 224 in run 52243482983, which passed on 42b5d300. The clean runs of each bug, which were there already, cost a third by the same estimate. One shard of that run took 147 of the 150 minutes that it has, so there are 32 shards now.

### What was tricky

A bug that only logs a clean failure must not lose it in a run that has no control: a default run, a filter on one bug, or a mutant that breaks every seed. The first two report through the test itself, and the last ends each bug after a few seeds.

### What warrants review

The condition `controlled` in `TestSimulation_plantedBugs`, and that the control in one shard and the bugs in the others agree on the seeds.

### Future work

- With the control, a bug needs its own clean run only for a seed whose find is not on its list. That would save about 880 runner-minutes a night.
- The model of a join of bodies does not count the held rows of a common table expression that only bodies read. Some statements of `TestEngine_joinedBodySettled` leave the event out for it.
- A panic with a `sync.Mutex` held makes the run hang where another task locks it, and one is lost if its instance crashes while a deferred call of the task waits.
