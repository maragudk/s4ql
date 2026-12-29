# Diary: Count files per profile

The counts and floors of the generated checks lived in a few files for a whole test, so a change of one profile rewrote files that every branch shared. Each profile gets files of its own, and a recount of one profile runs that profile alone.

## Step 1: Files per profile, the recount of one, and the move

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: count files per profile
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/profile-counts`, on the branch `profile-counts`, new from `main` at 77207254. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/profile-counts/` only; delete only that. Other builders work at the same time (`row-order` rewrites what the generated checks draw for every `select`; `shard-time` changes how CI splits its jobs); at most two test processes at once. Do not start the Nightly, Mutation, or `premerge` workflows: **you run no full run at the nightly's sizes, also not after merging `main`; the lead starts `premerge` once on your pushed branch** (`AGENTS.md`, Memory, the nightly entry). Locally you run your hand tests, the shards of your changed and neighbouring profiles (`S4QL_TEST_SHARD`), your own planted bugs at 1,000 seeds, and your own search against SQLite.
>
> Read first: `AGENTS.md` (Memory), `internal/sql/stmt/stmttest/reached.go` and the four writers of the count files (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), the files in `testdata/reached` (`*.tsv`, `*.kinds`), how a recount is made (`S4QL_RECOUNT=1`), `internal/engine/README.md` on floors and recounts, `docs/todo/ci.md`, and `.github/scripts/long-runs.sh` (the check that the count files are current). Use fabrik's `go`, `git`, and `diary` skills; write the first step of the diary from this brief.
>
> ## Why
>
> The count files pin how many statements of each kind the generated checks reach, with floors that fail a run when a kind is no longer reached. They are worth keeping: a recount on 2026-12-28 showed a fall from 62 to 26 that would have gone unseen. Their upkeep is not: every profile's counts live in a few whole-suite files, so a change to one profile rewrites them all. In pull request #446, 9,518 of 12,336 changed lines were count files; a recount is four full runs of 5 to 16 minutes each, repeated after every merge of `main`; two branches that each touch one profile conflict in every count file.
>
> ## Build
>
> 1. **One count file per profile and suite** (and per workload where the suite has workloads), so that a change to one profile's draws rewrites that profile's files alone and two branches on different profiles never touch the same file. Totals across profiles, where a check needs them, are computed when the check runs, not stored. Floors and their dated reasons move with their kinds into the profile's file. Keep exact counts where they are exact today (the counts of excused comparisons in particular) and floors where they are floors.
> 2. **A recount of one profile** runs only that profile's shard of each suite (`S4QL_RECOUNT=1` with `S4QL_TEST_SHARD` or a profile filter), and says so; a recount of everything stays possible and is what `premerge` and the nightly check against. `TestConn_differential` has no shards today: give it the same sharding by profile as `TestDifferential`, so that its recount and its CI run can be split too.
> 3. **A check that the per-profile files are complete and current:** every profile has its files, no file is left over from a removed profile, and the run of a shard compares against that shard's files only, so that a shard never fails for another profile's counts (today a run of some profiles alone fails the count check because the others are missing).
> 4. **Move the existing counts without changing a number:** show by a script or a test that the sum of the new files equals the old files exactly, kind by kind, before you delete the old ones. Then recount once in full and show that nothing changes.
> 5. **Rare kinds:** where a profile's size was raised only to keep a rare kind above its floor (for example `limittext` went from 80 to 120 sequences and from 40 to 90 hammer seeds on 2026-12-28), note in `docs/todo/ci.md` which, and what a pinned example for the kind would take; do not change sizes in this branch.
>
> Measure and report: the lines a one-profile change rewrites before and after (take #446 as the example: re-apply its profile's recount on your branch and count), the time of a one-profile recount against a full one.
>
> ## Review and report
>
> fabrik's `code-review` skill; Gemini is cancelled: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt; if its filter refuses, reword once and say so). Fix what matters, each with a test that fails first. Before you report: merge `origin/main` if it moved, and run `make lint`, `go test -count=1 ./internal/sql/...` (it holds the register of equivalent mutants, which names statements by function and must follow every function you changed, and a test that bounds the bytes of a parsed statement: do not grow `stmt.Expression`), and the engine's hand tests on the final tree. If something is undecided and changes what a caller sees beyond this brief, write the question in the report (`STATUS: question`) and wait in your tab.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-profile-counts/report.md`, first line `STATUS: done` or `STATUS: question`, under 350 words: the new layout (paths, what a file holds); proof that no number changed; how a one-profile recount runs and how long it takes against a full one; lines rewritten for the #446 example before and after; `TestConn_differential`'s shards; what CI, `premerge`, and the nightly check now; the review by family with model and commit; commits.

**Interpretation:** Split the count files and the floors by profile, let a recount and a check work on any part of the profiles, prove that the move changed no number, and measure what it saves.
**Inferred intent:** Two branches on different profiles should not conflict, and a change of one profile should not cost four full runs, without a floor getting weaker.

### What I did

Rewrote `/internal/sql/stmt/stmttest/reached.go`. A run has a file of counts, `testdata/reached/<Test>/<run>.tsv`, and the kinds are in `shared.kinds` and in a file for each profile or environment. `Reached.Check` takes any part of the runs, checks their rows, and checks what several runs reach together only where all of them ran. `Reached.Files` checks the files alone. A recount writes the files of the runs that ran and takes the others' counts from their files.

`stmttest.Chosen` picks the profiles of `S4QL_PROFILES`. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` use it, and `TestConn_differential` takes `S4QL_TEST_SHARD`. `make recount PROFILES=...` runs the four. The scripts `long-runs.sh` and `profiles.sh` read the new files, with their tests.

Moved the files with a script, recounted in full, compared the new files with the old ones by a second script, and then split the floors by which profiles reach each kind. A sub-agent rewrote the parts of the two READMEs.

### Why

The rows of sums were the first obstacle: `default` and `hammer` had rows of their own, which every cell changes. So no file holds a sum. An exact sum needs every count, also those of one and two, which had no row because a third of them requires nothing. They have a row with `-` now.

### What worked

The comparison: 66,350 rows and 18,088 floors the same, and the 9,117 old rows of sums equal to the sums of the new files, by kind. A recount of `limittext` in the four tests takes 13 s, against 17 minutes for all on the same loaded machine.

### What didn't work

The first check of the moved files, before the recount, failed for four kinds, such as a total of 7 with a floor of 8. The old files had no rows of one and two, so their sums fell short. The recount added those rows and the check passed.

The example of the brief is not a change of one profile. #446 added `limittext` and changed the draws of ten others, so its 9,518 lines only fall to 7,547. #449 changed `limittext` alone, and falls from 3,558 to 2,306.

### What I learned

Most kinds belong to one profile: 13,695 of the 17,670 floors moved into a file of one.

### What was tricky

What a rule means where only some runs ran. The least number of a total is checked only if every run that its file is about has run, and a kind of one profile is counted in that profile's runs alone. Otherwise a run of one profile would fail for the counts of another, or would silently check less.

The comments of the floors. Those that begin a section go with each file that gets a kind of it, and dated reasons go with the kind that follows them.

### What warrants review

`/internal/sql/stmt/stmttest/reached.go`, by which checks are left out when. Two rules changed: a kind needs three over its runs together, where it needed three in one run, and a shard checks the exact counts of its profiles too.

### Future work

Pin examples for the rare kinds that hold up a profile's size, and take the sizes back: the table is in `/docs/todo/ci.md`.

## Step 2: The reviews and their fixes

**Author:** builder

### Prompt Context

**Verbatim prompt:** the section "Review and report" of the brief in step 1.
**Interpretation:** Two reviewers, Claude Opus and codex on `gpt-6.3-astra`, with one narrow topic: where the new checks pass and the old ones failed, or the other way round.
**Inferred intent:** Splitting the files must not lose a check.

### What I did

Both reviewed `cd350a41`. Fixed, each with a test or a run that failed first:

- The driver check wrote its files before it checked the floors that no file holds (both reviewers). `Reached.Test` writes nothing for a test that has failed, and the tests make their other checks first.
- After a recount of one profile for a kind that is new in `shared.kinds`, the other profiles that reach it had no row, and nothing said so (Opus). A run that reaches a required kind three times without a row fails now.
- A kind of `json.kinds` that `windows` begins to reach got no floor for `windows` (Opus). A recount and a full run fail until the line moves to `shared.kinds`.
- The tests of `/internal/expr` no longer noticed a file of a seed that is gone (both). `Reached.Leftover` finds it.
- `long-runs.sh` compared its files with the last commit, so an edit of a floor or another profile's recount failed a recount that changed nothing (both). It compares the files before and after the run.
- The command that repeats a failed run left `S4QL_PROFILES` out (codex).
- With a `-run` filter that leaves out every sequence, the empty runs counted as whole, and with more seeds than the default a filtered simulation checked nothing, because a cell that did not run asks for more (codex).

### Why

Most of these are ways to check less without saying so, which is what the old files could not do.

### What worked

A narrow topic. Neither reviewer reported anything about style beyond two comments, and each finding came with a way to see it.

### What didn't work

I first gave the tests of `/internal/expr` the whole check of the files, and it failed: `the runs of testdata/reached/TestDifferential_function/shared.kinds reach "abs of integer: absolute value of the smallest integer" 4 times together, and it requires 6 of them`. Their files have no rows of one and two, since a recount changes over 300 other numbers there: they were out of date on `main`, and depend on SQLite's allocator. They stay as they were, and only a file that is left over is found.

### What I learned

`json` takes about two minutes for one profile, ten times what `windows` or `limittext` take.

### What was tricky

When a run of one profile may look at the files of others. A check must not, so that another profile's files never fail it. A recount must, for the totals and for a kind that has moved.

### What warrants review

The rule that a kind reached by a second profile must move by hand. It makes a branch touch `shared.kinds` when its draws overlap another profile's, and two such branches can meet there.

### Future work

The branch `shard-time` changes the same test functions, and adds a run that checks what all shards reached together. With these files it can give the merged counts to `Reached.Check` as they are. Whichever branch lands second has to join them.
