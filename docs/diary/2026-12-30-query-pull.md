# Diary: a query without a goroutine of its own

Each query runs its loop over the rows in a goroutine and hands each row to the caller. For a short read that is about a third of its CPU time. The goal is to produce the rows on the caller's goroutine.

## Step 1: Why the goroutine is there, and a design

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: a query without a goroutine of its own
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/query-pull`, on the branch `query-pull`, new from `main` at 18dfc6f6. Work only there. Commit; push; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/query-pull/` only; delete only that. Several builders work at the same time on this machine (`access-rules` rewrites how an access is chosen; `returning-order` changes the order of `returning` rows; `write-cuts` works on the core's write path; `no-negative-zero` finishes a change to writes of reals); at most two test processes at once, and report no times as results: the machine is loaded, and the lead has the benchmarks run when it is idle.
>
> **How the heavy checks run:** you run your hand tests, `go test -count=1 ./internal/sql/...`, `make lint`, the differential and simulation shards of the profiles you changed at CI's sizes (`S4QL_TEST_SHARD`, `S4QL_PROFILES`), and your own new planted bugs at 1,000 seeds. Nothing more at the nightly's sizes. When the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and the line "ready for premerge", and wait in your tab: the lead runs the full `premerge` in CI and sends you its failures, which are part of this task. Start no workflow. After merging `main`, follow `TestJobs` and `TestReachedFiles` where they fail (`make test-costs`, `make recount PROFILES=<name>`); raise no time limit. A new profile takes the next free slot when you merge `main`; if another branch took it meanwhile, move.
>
> Read `AGENTS.md` first; its Memory section binds you (strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself; JSON through `encoding/json/v2`; an excuse, a floor, or a symptom changes only with the cause shown by a replayed seed).
>
> Read also: `docs/research/profiles-2026-12-29.md` (item 3 of "What could be cut", its note with the experiment on `iter.Pull`, "Against the stage clock", and the last section: on an idle machine the hand-over is 29 to 34 % of the CPU of a short read, and the growth of the goroutine's stack 4 to 12 % more), `docs/todo/statement-cost.md` (the design question on reading a one-row query to its end; the goroutine's stack), `docs/research/statement-cost-2026-12-28.md`, the driver's and the engine's README on how rows reach the caller, on the read transaction's life, on cancellation by context, on the spools and their limits, and on telemetry (when a statement's span ends). Use fabrik's `go`, `git`, `observability`, and `diary` skills; write the first step of the diary from this brief. A caller sees nothing new: same rows, same errors at the same call, same spans and attributes, same behaviour of `Close` and of a cancelled context.
>
> ## Why
>
> Each query runs its loop over the rows in a goroutine of its own and hands each row to the caller's goroutine: two hand-overs and a wake of a thread for each row, and a new stack that grows for each query. For a read by key that is about a third of its CPU. The note's experiment shows that `iter.Pull` saves little, since its coroutine grows a stack too; a plain loop in the caller's goroutine costs nearly nothing.
>
> ## Build
>
> 1. **Find out why the goroutine is there** (history and code): what it gives (cancellation while SQLite steps? a push-style loop that is easier to write? keeping the cgo calls on one thread? ending the transaction when the caller walks away?), and for each reason, how the same is had without it.
> 2. **Produce the rows in the caller's goroutine, at `Next`,** with no goroutine and no channel for a query. If the engine's evaluation is written as loops that push rows (a scan calling a function for each row), it has to become something that can be resumed at `Next`: say how large that change is before you make it. If it means rewriting every operator of the engine (joins, groups, sorts, windows, compounds, bodies), stop after step 1 with a design note in `docs/todo/statement-cost.md` and `STATUS: question`: describe the smallest sound design, which statements could go first (reads of one table by key or by a range, which are the short reads that pay most), and what stays on the goroutine meanwhile; the lead decides. Two paths side by side are acceptable only with one rule that says which statement takes which, and tests of both.
> 3. **Keep what must hold:** a cancelled context ends a long step (how is SQLite interrupted today, and does that still work from another goroutine while the caller's is inside C?); `Close` before the last row ends the read transaction and releases every spool and kept statement; a caller that never calls `Close` leaks what it leaked before and no more (say what); errors come at the same call as before (the first row's errors at the first `Next` or at `Query`: record which, and keep it); the span of a statement ends where it ended; nothing is shared between goroutines without the lock it had. Tests for each, under `-race`, run with `-count=50`; none may depend on timing.
> 4. **That it worked, without a clock:** CPU shares of the hand-over and of the stack's growth for `cloakroom/find`, `ladders/player`, `trails/post`, `ranges/around`, and one scan of many rows, from `make bench-profile` before and after; goroutines created per query (0 after); objects per operation.
> 5. The existing generated checks are the proof that rows and errors are unchanged: run the shards of every profile at CI's sizes once on your final tree (this change touches every statement), and the driver's `TestGenerated`.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first (plant the fault, see the test fail, take it out). If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-query-pull/report.md`, first line `STATUS: question` with "ready for premerge" (or a real question), under 400 words: why the goroutine was there and how each reason is met now; the size of the change and what, if anything, still runs on a goroutine, by which rule; the tests of cancellation, `Close`, leaks, and where errors come; CPU shares, goroutines, and objects before and after; the review by family with model and commit; open points; commits. Or, if you stopped after step 1: the design note in a few lines and the question.

**Interpretation:** Find what the goroutine gives, and remove it if the engine does not have to be rewritten for that. If it does, stop with a design note.

**Inferred intent:** Make short reads cheaper without a change that a caller can see, and without a rewrite that nobody has decided on.

### What I did

I read `/rows.go` and its history, the operators in `/internal/engine`, the scans in `/internal/core/index.go`, and `StepContext` in `/internal/sqlite/sqlite.go`. Every operator pushes its rows through an `iter.Seq2`, so a query without a goroutine for every statement means 26 operators, and 10 planted ones. That is the case in which the brief says to stop. The design note is in `/docs/todo/statement-cost.md`, and no code has changed.

To see what a smaller design covers, I printed the operators of each query with a temporary file in the engine, which is not committed, and ran the benchmark suite (`go run ./cmd/bench run -dry-run -operations 60 -repetitions 1`) and a quarter of `TestGenerated` in `/internal/sqlite/crosscheck/drivercheck` (`S4QL_TEST_SHARD=1/4`, 60,595 queries).

### Why

The lead decides whether two forms of an operator side by side are worth it, and needs to know which statements would profit.

### What worked

Printing the operators. A sort reads all its input before it gives a row, so a cursor over a sort can run ordinary loops below it. With that, five operators that pass rows on, the scan, and those that hold their rows cover every benchmark statement but three.

### What didn't work

The first run of the driver's test failed with `main module (maragu.dev/s4ql) does not contain package maragu.dev/s4ql/internal/sqlite/crosscheck/drivercheck`: the cross-checks are a module of their own, and the test runs from `/internal/sqlite/crosscheck`.

### What I learned

Nothing depends on the goroutine but the form of the engine. SQLite is stopped for a context by its progress handler, on the goroutine that steps, and not by an interrupt from another.

### What was tricky

The generated checks of the engine range over `Rows.All` and do not use the driver. A cursor that only the driver used would miss them, so `Rows.All` has to use it too. `Rows.reading` also has to stay set between two calls, because the end of a transaction reads it.

### What warrants review

The rule in the note that says which query has a cursor, and its list of what is easy to lose.

### Future work

The lead's decision on the design, and then the build.
