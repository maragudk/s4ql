# Diary: `group by` and `distinct` give their rows by a cursor

Since #463 the rows of most queries come from a cursor on the goroutine of the caller. A `group by` and a `distinct` still had a loop in a goroutine of its own, and paid a hand-over between two goroutines for each group.

## Step 1: One implementation of the work, driven by a loop or a cursor

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> # Brief: `group by` and `distinct` give their rows by a cursor
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/group-cursor`, on the branch `group-cursor`, new from `main` at c79147d3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/group-cursor/` only; delete only that. Three other builders work on this machine (one in the engine's scans (which columns a scan reads), one in the sizes of the generated checks, one in the mutation runner: you own `cursor.go` and the operators' row hand-over; leave which columns a scan reads and the profiles' sizes alone): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, and the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`). You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Read also: `internal/engine/README.md`, "Cursors" (the rule, `cursorOf`, how both paths are checked, the six planted bugs); `docs/todo/statement-cost.md`, "What is still read by a loop" (it is your list, in order) and "Open"; pull request #463 (`gh pr view 463`) for how the first cursors were built and reviewed; `bench/README.md`; `bench/results/2026-12-31-3f1fd901-*` for where things stand: the short reads lost the hand-over between goroutines entirely, and the two `group by` operations still spend 14 % and 26 % of their CPU in it, and `aggregates` is the one workload that did not move (5.1 and 4.4 times SQLite).
>
> ## Build
>
> Items 1 and 2 of "What is still read by a loop", as the notes describe them: **`group by` whose groups come as the access gives them**, and **`distinct`** (with the arms of a `union` that go through it). If these land cleanly and your context allows, go on in the notes' order (joins, bodies, `union all`, windows) and stop at a clean boundary: say exactly which forms have a cursor and which still have a goroutine. Do not start a form you cannot finish with its checks.
>
> What #463 established holds for every new form:
> - **One deciding function** (`cursorOf`); the per-row work is shared between the loop and the cursor, not written twice.
> - **A caller sees no difference:** the same rows in the same order, the same error at the same row, the same behaviour on cancellation, `Close`, a panic, a commit or rollback under open rows, and the same telemetry (`rows_read`, `statement.reads`). `TestRows_Next` compares cursor and loop call by call: extend it to the new forms, under `-race -count=50`.
> - Since #467 a group or a `distinct` over rows that tie can meet both zeros of a real and fail with `ErrOpenZero` (`openTies` has no cursor yet): the cursor must give that error at the same row as the loop, or such queries keep the loop; say which.
> - **The generated checks run both paths** for every new form, and no profile takes one form only: say the shares.
> - **Planted bugs of the cursor's path for each new form** (a group given before its last row, the row that begins the next group lost, a `distinct` that gives a row twice across the boundary of two reads, state kept across `Close`), found at 1,000 seeds by more than one in twenty by their own violation, controls clean.
>
> Measure with the suite's counters and the Linux profiles (`make bench-profile`), before and after, for `by-pier`, `by-pier-and-weather`, and the `aggregates` workload; times on this machine are for orientation only (it is not idle).
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first. If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-group-cursor/report.md`, under 350 words: which forms have a cursor now and which still have a goroutine; the hand-over share and objects before and after for the group operations; the shares of generated queries by path; the planted bugs with rates; what holds for open zeros; the review by family with model and commit; open points; commits.

**Interpretation:** Take the first two items of the list, and the ties on both zeros with them if the same mechanism carries them, with one implementation of the work on a row and the generated checks on both paths.

**Inferred intent:** No query of the benchmark suite pays for a second goroutine, and nobody has to trust two versions of the grouping.
