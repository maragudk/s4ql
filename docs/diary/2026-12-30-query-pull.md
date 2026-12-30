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

## Step 2: Cursors for most queries

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> Lead here. Build the partial design you recommend (1, 2, and 3), as the first step towards a cursor for every operator, not as a fork that stays. Conditions: (a) one function decides which queries have a cursor, by the operators alone, and the rule is written in the engine's README; (b) wherever a cursor form and a push form of one operator exist, the work on a row is one function that both call, and a test fails if an operator has a form that does not go through it; (c) the cursor path gets planted bugs of its own, since queries wrapped by a planted bug stay on the goroutine: a cursor that drops its last row, a limit off by one in the cursor form, a filter's error given at another call than before, a close that leaves the read transaction or a spool open, a sort's first next that stops its input early; each found by the generated checks or a hand test that fails with the fault planted; (d) the differential and simulation checks must run both paths: say how many of the generated queries take each, and make sure no profile takes only one where it could take both (for example by running a share of covered queries through the push form too, compared row for row); (e) cancellation, Close before the last row, and where errors come, tested for the cursor path as the brief's step 3 says, under -race with -count=50; (f) record in docs/todo/statement-cost.md what stays on the goroutine (group by first: it is a third of the generated queries) as open, in the order you would convert it. Then the rest of the brief: shares, goroutines and objects before and after, review, merge main, push, and STATUS: question with ready for premerge.

**Interpretation:** Give the scan, the operators that pass rows on, and those that hold all their rows a cursor. Keep the loop for the rest, and make the generated checks run both.

**Inferred intent:** Most of the gain for short reads now, in a shape in which each further operator can move alone, and without a second implementation that drifts from the first.

### What I did

The core has a `Cursor` in `/internal/core/index.go`, and its sequences loop over it. The engine has `/internal/engine/cursor.go`, whose `cursorOf` holds the rule. `Rows.Next` reads a row, and `Rows.All` loops over it where there is a cursor, so every generated check runs the cursor. The driver's `/rows.go` calls `Rows.Next` on the goroutine of the caller, and keeps its task for the other queries.

The hook `Options.loops` gives one in four of the queries with a cursor by a loop in the generated checks. The differential checks run one select in eight both ways and compare. `checkForms` logs the counts and fails for a profile that takes one form alone.

`TestRows_Next` in `/internal/engine/cursor_internal_test.go` drives both forms call by call and compares the row, the error, the panic, and what is still open. `TestCursorOf_oneImplementation` parses the package and fails for an operator with a second implementation. Six bugs are planted in the cursors.

### Why

`Rows.All` over the cursor means that the generated checks cover the path that the driver uses. A cursor of its own in the driver would have been checked by the driver's tests alone.

### What worked

Comparing the two forms at every call, with what they hold, found every planted bug, and later a difference that a reviewer named, after one field was added to what is compared.

### What didn't work

`go test -short ./internal/engine` ran into the limit of 10 minutes on the loaded machine. I ran the hand tests with `-skip` for the generated ones, and those by profile.

`make lint` failed once with `Error: parallel golangci-lint is running`, because another builder's was.

I took a `-race -count=50` run that I had started from inside a shell command for dead, because its log was empty and `pgrep` did not find it yet, and started it again. Both ran, beside a run of the generated checks, so three test processes ran where the brief allows two, and the generated checks were near their limit of 20 minutes. I stopped all three when the lead asked for one process with `GOMAXPROCS=3`, and ran them one after the other from a script.

### What I learned

An operator that reads all its input at its first `next` can run ordinary loops inside that call. So joins, groups, and compounds below a sort needed no change.

### What was tricky

A panic, an early stop, and an error each leave a loop by another path, and its defers do the closing. The cursor has to do the same work by hand and in the same order, since the budgets of the connection are a stack.

A sort, and an aggregate without `group by`, have left the scan below them when they give an error, where a loop stands in it until the next call. A sorted scan then counts its unread rows before the error and not after it. `database/sql` closes the rows as soon as `Next` gives an error, so I left it, and `/internal/engine/README.md` says so.

### What warrants review

`Rows.step`, `Rows.leave`, and `Cursor.release`, and the list of what differs in the section "Cursors" of `/internal/engine/README.md`.

### Future work

The operators that a loop still reads, in the order of `/docs/todo/statement-cost.md`. Once the last has a cursor, the task in `/rows.go` can go.

## Step 3: Review

**Author:** builder

### Prompt Context

**Verbatim prompt:** The same as that of step 2; the brief asks for "two reviewers: one Claude reviewer **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt)".

**Interpretation:** One reviewer of each family, codex with a prompt for each of the core, the engine, and the driver.

**Inferred intent:** Find what the comparison of the two forms cannot see.

### What I did

Fixed, the first three each with a test that failed first:

- After an error of the end of the read, as when the instance has stopped, `Conn.Close` closed the connection, where it had refused while the loop held the error. Both codex reviewers of the engine and the driver found it. Only the driver's own interfaces can reach it.
- `Rows.Next` inside a loop over `Rows.All` read on behind the loop's back.
- The core's cursor kept the connection when it was called again after an error.
- The comparison after a commit or a rollback threw away what it saw of that call.
- The comparison let every query end its scan early at an error, and not only an aggregate.
- Comments still said "that a loop reads" where the rule is now "being read". `access.scans` had no user left but a test. Two places stated the rule for a scan in different words.

Left: a log handler that panics also on the event of a panic, which leaves rows registered (the loop ended the process there); `core.ReadTx.ScanIndex`, which only tests call now and which is the sequence that the cursor is compared with.

### Why

Each fixed point is one that a later operator with a cursor would meet too.

### What worked

One narrow topic for each codex prompt. The two that shared a border found the same fault independently.

### What didn't work

The test of the core's cursor took 60 s to fail, because the next scan waits for the connection that the first one holds.

On the final tree two tests failed. `TestEquivalent` in `/internal/sql/mutation` listed mutants of `conn.scanIndex` that no longer exist, since its loop is now `indexSteps`. I moved the entries that still hold, with their reasons, and dropped the others. `cursorErrorEarly` failed at 1,000 seeds with "finds the bug by another violation" for 20 of the 364 seeds that find it: the bug reads one row ahead, so a query whose `limit` ends before the row that fails gives that row's error. All 20 are such queries, and the test now accepts that error only for a statement with a `limit` that SQLite answers.

`TestOpen_realBucket` fails here for want of credentials, as it should.

### What I learned

The loop held an error until it was resumed, and the state between the two calls is part of what has to stay.

### What was tricky

The panel's third point on the engine, the scan that ends before a sort's error, is true, and no caller through `database/sql` can see it.

### What warrants review

Whether that difference should stay.

### Future work

None beyond that of step 2.

## Step 4: Merge with `write-cuts` and the snapshots

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> Lead here. You land together with the branch write-cuts (origin/write-cuts at 135a0587, which holds main at 95bd017f with #461, snapshots): one tree, one CI and premerge run. Merge origin/write-cuts into query-pull. Expect a conflict in docs/todo/statement-cost.md (keep both branches' entries). write-cuts changes the core: touched rows held in memory as commit-object bytes up to 256 KiB, updates that leave out unchanged columns of indexes and foreign keys, writers that skip checkKnown; #461 adds a task that writes snapshots through a read transaction. Check that your cursor's hold on a connection and on a read's end still fits both. Then rerun, one test process with GOMAXPROCS=3: the core's tests, TestRows_Next, your six planted bugs, the engine shards your merge touches, TestJobs and TestReachedFiles (follow them with make test-costs or make recount PROFILES=<name>), lint. Push, add a line at the top of the report on what the merge needed, and wait again.

**Interpretation:** Merge, read the two changes of the core against the cursor, and run what the two branches together can break.

**Inferred intent:** One tree to land, checked once in CI.

### What I did

I merged, and kept the entries of both branches in `/docs/todo/statement-cost.md`, but for the item on the stack of a query's goroutine, which this branch has built. I counted the planted bug `heldNotUndone` in `/internal/engine/README.md`. No code needed a change.

### Why

A snapshot reads through a `Reader` of its own and by `ReadTx.Scan`, a loop over a cursor, so it holds that reader as before and none of a query. The rows that a transaction touched are copied to bytes at the write, and a cursor shares nothing with them.

### What worked

Every shard of the engine passes at CI's sizes on the merged tree, with the counts of what is reached as `write-cuts` has them.

### What didn't work

Nothing failed.

### What I learned

The tests in `/bench` check the statements and the calls of C of each workload against `/bench/testdata/counts.json`. They pass, so a cursor makes the same calls as the loop did.

### What was tricky

Nothing beyond reading the two changes.

### What warrants review

The merged section "Open" of `/docs/todo/statement-cost.md`.

### Future work

None beyond that of step 2.
