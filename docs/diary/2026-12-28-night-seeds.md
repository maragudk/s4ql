# Diary: Five seeds that failed on `main` at the nightly's sizes

A run of the planted bugs at the nightly's sizes failed on five seeds that also failed on `main`: one without a planted bug, and four that found their bug by a violation that its list lacked. The engine had no fault. One check was wrong, and three lists were short.

## Step 1: The five seeds, the state that an engine keeps, and the spools

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: five seeds that fail on `main` at the nightly's sizes
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/night-seeds`, on the branch `night-seeds`, new from `main` at 43854896. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/night-seeds/` only; delete only that. Another builder (`ordered-sums`) works in the engine's aggregates: keep your change narrow, and merge `origin/main` before you report. At most two test processes at once. Do not start the Nightly or Mutation workflows.
>
> Read first: `AGENTS.md` (Memory: the nightly entry: a symptom or an excuse is widened only when the planted bug is shown to cause exactly that symptom; "A test must not depend on timing"), `internal/engine/README.md` (planted bugs, symptoms, the control, replays), and the report that found the seeds: `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-night-seeds/bug-runs-report.md` (its first paragraph; nightly run 52332135648 has the logs: `gh run view 52332135648 --log-failed`). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief.
>
> ## The failures
>
> A nightly-size run of the planted bugs on a branch shows five failures that are also on `main` (they fail on bf0b23ec, the merge of pull request #448, and are not fixed by #449), so tonight's nightly fails on them:
>
> - **a clean seed, with no planted bug:** profile `selectlist`, workload hammer, seed 19569;
> - `noRowMatches`, seed 31180;
> - `orderPlainIndex`, seeds 4611686018427392811 and 4611686018427408715;
> - `orderFirstColumn`, seed 4611686018427416235.
>
> Pull request #448 ("Cut the fixed cost of a statement", merged today as bf0b23ec; `docs/research/statement-cost-2026-12-28.md`, its diary entry) is the first suspect and was not run against the engine's planted bugs at 1,000 seeds before it landed: it keeps the cache's prepared statements and tables, reads a row in one call into C, holds a small spool in memory, keeps temporary key tables, keeps plans by their text (bounded, shared by connections?), and sorts groups in Go. The same report notes that the bug `spoolFirstTerm` is found by 59 seeds where it was found by 178.
>
> **Take the clean seed first: it may be a fault of the engine.** Hammer is the workload with concurrent connections, and #448 added state that outlives a statement. Replay it at `main`, at bf0b23ec, and at the commit before #448 (9239c335 with the documents after it; `git log --first-parent`), and with each of #448's five cuts switched off if they can be (or by bisecting its commits on the merged branch's history), until you know which change causes it. Reduce it to the statements, the schema, the data, and the interleaving. Say whether s4ql gives another answer or state than SQLite, an error where SQLite answers, or whether the check is wrong. An engine fault is fixed with a test that fails first, without timing in the test (force the interleaving), and comes first in the report. Then ask what else of the kept state could go wrong in the same way and search for it (kept plans or prepared statements across a schema change by another connection, across a rollback, a failed statement, a closed transaction, a change of the lowered limits that tests set, two connections running one text at once), with tests by counts and forced orders, under `-race`.
>
> Then the four seeds of the three bugs: replay each with and without its bug at the same three commits. A seed that is clean without the bug and shows a symptom the list lacks gets the symptom only if you show that the bug causes exactly it (say how); if #448 changed what the bug does (for example a bug in a path that is no longer taken for small inputs), say so, and decide whether the bug still tests what its name says: a planted bug that the new code path makes unreachable needs a new place or a draw that reaches it, not a wider list. Look at `spoolFirstTerm` (178 to 59 finds) and at every bug whose finds fell by more than half between the last passing nightly and the run above (the report says 87 of 625 differ; get the counts from the two runs' logs) for the same reason: the in-memory spool up to 64 KiB may have taken the spool's bugs out of reach of most seeds. Where it did, make the generated checks reach the spool on disk again (for example by lowering the bound in a share of the runs, as the tests lower other limits), and show the finds are back.
>
> Proof: each of the five replays failing before and passing after (or the bug found again); the planted bugs you touched at 1,000 seeds; `TestSimulation` with 100 seeds and `TestDifferential -sequences 400` in full; the engine's hand tests and `go test -count=1 ./internal/sql/...` (it includes the register of equivalent mutants, which must follow every function you changed); `-race` on what shares state; lint.
>
> ## Review and report
>
> One Claude sub-agent **on Opus** and codex **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-night-seeds/report.md`, first line `STATUS: done` or `STATUS: question`, under 450 words: the clean seed first (cause, which change, engine or check, what a caller could have seen, the fix); each of the other seeds (class, cause, what you did); the bugs whose finds fell and what you did about the spool; what else of the kept state you searched and found; proof with numbers and durations; the review by family with model and commit; commits.

**Interpretation:** Find the change that starts each failure and say whether the engine or the check is wrong, search what #448 keeps between statements for faults of the same kind, and bring back the finds that its rows in Go took.
**Inferred intent:** The nightly fails only for a new fault, and the new kept state has a check of its own.

### What I did

- **The suspect was innocent.** All five start at f7480d41, the merge of #446 ("An ordered limit runs where pinned columns make its order total"), and not at #448. At its parent f847b7bd, seed 19569 passes, and the seeds of the bugs pass or find their bug by a listed violation.
- **Seed 19569: the check was wrong.** `Raised.firsts` in `/internal/sql/stmt/stmttest/raised.go` marks the operators that a statement computes before it reads a row, whose errors `judgeText` then requires. It counted the selects around an operator from 0 in an update or a delete too, so an overflow in the list of an `exists` counted as computed. No one computes that list, in s4ql or in SQLite. The rule is as old as ba0cb2b6 of 2026-12-25. #446 only moved the run of the seed. Reduced: `update r set r = 1.0 where exists (select -1.7976931348623157e308 - 1e308 from r where k <> 9 limit 0) and exists (select * from r)`.
  A neighbour that no seed had met, found in review: a constant that fails in a branch of a CASE that is not taken counted as computed too, as in `delete from r where case when 1 = 2 then 1 / (1 - 1) else 0 end = 1`. `Raised.collect` keeps a branch with its CASE now.
- **`noRowMatches` on 31180:** the bug makes an update change a row that it should not, the answer of the swap is lost, and the caller is told no count. Only the check of the commit sees it: "it upserts the row ... for its key after the statements of the commit". The trace without the bug has no commit there.
- **`orderPlainIndex` and `orderFirstColumn`:** since #446 an order can be total through a pinned column. The bugs take columns that can tie for a unique set, so the engine then thinks that the order needs no pin and draws no direction: `statement.direction ""` where the model has "forward or backward". The same statement without the bug has a direction. `pinPart` had this symptom already, and all three share a constant now.
- **The kept state.** `TestEngine_keptState` in `/internal/engine/texts_test.go` runs 16 texts and 15 changes of the schema over and over on three connections, with roll backs, failures, rows that end early, and changed limits, and compares with SQLite.
- **The spools.** #448 does explain the lost finds. Sorts of groups now hold their rows in Go, and `spoolFirstTerm`, `spoolEvictBest`, `spoolReverseTies`, and `spoolFirstDirection` were planted in the database alone, which a third of the runs always use. They are in both halves now (`/internal/core/spoolbuffer.go`). The generated checks also draw how much of a transaction's spool stays in memory (`coretest.SpoolMemoryOf`), since their commits never come near 64 KiB.

### Why

The bugs of a spool stand for a fault of its order or eviction, and the half in Go is the one that production uses for small sorts. Lowering the bound in more runs would have found the bugs again and left that half without a planted fault.

### What worked

Bisecting over built test binaries of each merge (`git archive` and `go test -c`), so that a replay took seconds. Comparing the counts of the last nightly that passed with those of the failing run by script: of 87 bugs of the engine that differ, only `spoolFirstTerm` (178 to 59) and `spoolEvictBest` (its own violation 242 to 78) fell by more than half.

At 1,000 seeds the four bugs of the spool are back: `spoolFirstTerm` 178, `spoolEvictBest` 452, and `spoolFirstDirection` 246, exactly their old counts, and `spoolReverseTies` 413 where it had 385, since it also reverses the rows of a RETURNING in Go. `noRowMatches` is found by 972, `orderFirstColumn` by 604, `orderPlainIndex` by 242, and `pinPart` by 727.

On a loaded machine, with the review's findings fixed: the 1,000 seeds of the control of `selectlist` with `hammer` passed in 2 min 38 s, `TestSimulation` with 100 seeds in 22 min 51 s, `TestDifferential -sequences 400` in 62 min 54 s, and the whole package of the engine in 60 min.

10,000 seeds of 150 steps of the first form of `TestEngine_keptState` found no fault in 53 s, and 5,000 of its last, which compares more, in 61 s. Three faults put in by hand each fail its 40 seeds: a `conn.refresh` that trusts the last schema, a rolled back transaction whose version of the schema stays, and a roll back that leaves `conn.free`.

### What didn't work

- The first 30,000-seed run of the search held 16 GB, since each seed's instance and its two databases of SQLite lived to the end of the test. Each seed closes its own now.
- The search first reported differences that were its own: SQLite prepares on a stale schema after an `alter table` that failed and a `rollback`, and gave `no such column: "v4"` for a table that was gone. The oracle now steps a read of `sqlite_schema` after each end of a transaction. s4ql reads the version of the schema at each start of a transaction and looks up every table with a step, so it does not meet this.
- `RollbackTo` without its restore of `conn.free` passes `TestEngine_keptState`: a temporary table is then lost to later statements, and nothing else happens. `TestTx_keyTables` holds that rule.
- `go test -count=1 ./internal/engine/` ended at Go's 10 minutes for a package on the loaded machine (`FAIL maragu.dev/s4ql/internal/engine 600.320s`). It passed with `-timeout 2h`.

### What I learned

A planted bug that sits in one of two implementations stops testing the other when the traffic moves. A generated test whose texts are all new does not test a cache of texts, however many it runs.

### What was tricky

The shared bugs had to do the same in both halves also when the rows move from one to the other, with a heap that is already ordered by the wrong rule. `TestBufferedReadSpool` compares both halves step by step with each bug planted.

### What warrants review

`Raised.firsts` for an update and a delete, `Raised.collect` for a CASE, and the added symptoms in `/internal/engine/simulation_test.go`.

**Self-review.** One Claude sub-agent on Opus and codex on `gpt-6.3-astra` with two narrow prompts, on be7b951c. No finding was a fault of the engine or the core. Fixed: the search compared too little (no count of a write, no error or row of a read that ends early, no order), and accepted any two constraint errors; its instances drew their directions at random; `spoolReverseTies` was missing in the rows of a RETURNING in Go; the symptom of the window functions was wider than what the seeds showed; the write benchmark drew its spool; and the CASE above. Left: with 32 sort terms or more, `spoolReverseTies` evicts another of two equal rows in the database than in Go, which matters to no check.

### Future work

- `judgeText` does not require the error of a constant in a subquery that runs before the first row, in an OR between constants, or in a RETURNING, though s4ql gives it. A select has had the first gap all along. A lost error there is found by hand tests alone.
- An engine with a planted bug keeps no plans of texts, so no planted bug of the engine tests them. `TestEngine_keptState` and `Engine.CheckTexts` do.
