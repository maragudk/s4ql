# Diary: Fuzz tests whose checks are wrong

Two fuzz tests of the nightly failed because their checks predicted another answer than SQLite gives. This work corrects the checks, commits the inputs, and fuzzes until nothing more comes up.

## Step 1: Correct the two checks, and what the fuzz runs found after them

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: two fuzz tests whose checks are wrong
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/fuzz-checks`, on the branch `fuzz-checks`, new from `main` at 77207254. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/fuzz-checks/` only. Other builders work in the engine and its generated checks; you touch the two tests below and their seed corpora. One test process at a time. Run no full run at the nightly's sizes; do not start workflows.
>
> Read first: `AGENTS.md` (Memory: the nightly entry; an excuse changes only with the cause shown; "A test never skips itself"), the Makefile's fuzz targets, and the triage of last night's nightly: `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-fuzz-checks/triage.md` (run 52434638401: two `asan-fuzz` jobs failed; no sanitizer report; both inputs are in the file and reproduce in under a second without the sanitizer). Use fabrik's `go`, `git`, and `diary` skills.
>
> ## The two faults, both in the checks
>
> 1. **`FuzzCheck`** (`internal/sql/stmt`): `selectAlone` (`insertselect_test.go:157`) blanks a trailing comment that s4ql, like SQLite, keeps in the name of a result column. Confirm against SQLite what the column's name is for the failing input, and make the helper keep what the name keeps (or stop comparing that text if the comparison cannot be made right).
> 2. **`FuzzGenerate`**: for `rollback like null and row is not null` SQLite and the engine both name `row` as the missing name, and the test wants `rollback`: `checkMissing` (`stmt_test.go:3445`) must treat `like` as it treats `is null`. Confirm against SQLite which name it reports and why (the order in which it resolves names), and check the neighbours: every operator and function for which SQLite resolves the right operand first or skips an operand (`glob`, `in`, `between`, `case`, `coalesce`, `and`/`or` with a constant side), with a table test against SQLite, so that the fuzz test does not find the next one tomorrow.
>
> Commit both failing inputs as seed corpus files of their fuzz tests. Then run each of the two fuzz tests for five minutes locally, and the six fuzz tests that were queued behind them in those jobs and did not run last night (`FuzzExpr` and the five of the engine: the triage names them) for two minutes each; fix what they find by the same standard (the check wrong: fix the check with the cause shown; the engine wrong: fix with a test that fails first and put it first in the report). `go test -count=1 ./internal/sql/...` and `make lint` on the final tree.
>
> ## Review and report
>
> One Claude sub-agent **on Opus** and codex **on `gpt-6.3-astra`**. Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-fuzz-checks/report.md`, first line `STATUS: done` or `STATUS: question`, under 250 words: each fault with SQLite's answer and the fix; the neighbours checked; what the fuzz runs found; commands with results; the review by family with model and commit; commits.

**Interpretation:** Correct the test code so that it says what SQLite does, show the cause for each correction, and look for neighbouring faults before the fuzzer does.

**Inferred intent:** A failed nightly should mean a fault in s4ql. A check that is wrong costs a day each time.

### What I did

All changes are to tests, and to one sentence in `/docs/todo/slice-07.md`. The two given faults are in commit 1b41b007:

- `selectAlone` in `/internal/sql/stmt/insertselect_test.go` blanked the text from the end of the select. SQLite names an unaliased last value by the text up to the next token, with comments, so the helper now blanks from that token.
- `checkMissing` in `/internal/sql/stmt/stmt_test.go` wanted the first missing name. LIKE is a function in SQLite. A missing column inside the arguments of a function or under a test for NULL does not end SQLite's search for names, so a later error replaces it.

The second fault was one case of a rule that three checks each modelled in part. They now share one model, `nameWalk`. `TestMissingError` compares it with SQLite over triples of operators, shapes, and missing columns, and `TestWithoutFromError` does so for operators inside operators.

I then fuzzed, and corrected what came up, in several rounds (below). Beside the fuzz tests I ran a search of my own with generated statements, which was not committed.

### Why

The engine named the same column as SQLite in every case, so the checks had to change. One model replaced three because each had other gaps.

### What worked

Comparing the model with SQLite exhaustively over small shapes showed at once that the first proposed correction was wrong. Generating statements of the kind that the fuzzer had just failed on found the neighbours faster than the fuzzer did.

### What didn't work

- The triage proposed to treat LIKE as a test for NULL. That is wrong: for `a is null and b like 'x'` with both missing, SQLite names `a`, because the literal ends the search. NOT LIKE ends it too.
- The fuzz runs found eight more inputs, each of them a check or a harness that was too narrow:
  - `FuzzGenerate/605db90ea370349e`: a `--` comment before a position in ORDER BY was read as a minus.
  - `FuzzCheck/990412d5b06953a9` (`select ? as n from A group by 2,n`): the canonical text had the position 0.
  - `FuzzExpr/1ad4a7dfcd9905fb` (`?1*0`): the number met those that the oracle gives the row.
  - `FuzzCheck/0c515a2d51a05fb9` (`INSERT INTO A(A)VALUES(A)RETURNING''`): SQLite's message differs for a quoted name, which the canonical text has.
  - `FuzzExpr/52c2b68ebecfb966` (`MAX(0)`): an aggregate, which is no case for the evaluator.
  - `FuzzCheck/53a206ab97338471` (`seleCt A*? ,Count(0)from A group BY 1`): `the canonical text ... is not supported: s4ql: not supported: column outside GROUP BY (at offset 7)`, since the canonical text wrote the `?` a second time.
  - `FuzzCheck/0c28c36ccbc8262b` (`SELECT((A||'')->'$')`): `the expression call with the aggregate`. The checks of `stmt` did not know `->` and `->>` at all.
  - `FuzzCheck/496b1f3ab2195ed8` (`SeLECt( selECt*from"0"WHERE A=00)`): `sub-select returns 2 columns - expected 1`, which the check did not expect.
- My first correction of `FuzzExpr` rewrote the parameters for s4ql too, which lost the cover of `:x - :x`. Now only the oracle gets the rewritten text.

### What I learned

SQLite takes each operator before its operands, and an error inside a function's arguments waits for the next operator, literal, or parameter. CAST, a parenthesis around AND or OR, and a one-element constant list count as such.

### What was tricky

A check can be corrected by making it accept more, and it then no longer sees a fault. The second review found two such places: after a subquery that fails alone, the rows left in the table were not compared, and LIKE and OR were accepted under the AND of a CASE.

### What warrants review

`nameWalk` in `/internal/sql/stmt/stmt_test.go`, with `TestMissingError`, `TestWithoutFromError`, and `TestCheckMeaning_names`. Each new row of these was a failure before its correction.

The self-review ran twice, with a Claude sub-agent on Opus and codex on `gpt-6.3-astra`. The first, of 1b41b007, found that `checkMisusedAggregate` still had a model of its own, without CAST and parentheses. The second, of 1b41b007..37678098, found a regression, which both reviewers named: `max(b) in (select * from A)` was predicted as `row value misused`. It also found the two wide places above, the lost cover in `FuzzExpr`, a canonical text that could pass the limit of 100 parentheses, an IN in HAVING that the model left out, and a GROUP BY term that no text compared. All are corrected in 3b9c50d9.

### Future work

None that the work calls for.
