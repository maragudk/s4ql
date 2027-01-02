# Diary: what a read by key costs beside SQLite

A read by key took 3.4 times as long as on SQLite, and most of the rest was s4ql's own: many small calls into C, a statement for the position, and a build of the operators at each run. This work cuts that, and changes no answer.

## Step 1: One call into C for each statement, and a select that is kept whole

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: what a point read and a short range cost
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/point-reads`, on the branch `point-reads`, new from `main` at 03cd7664. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (SQLite's code and documents may be read). Scratch: `~/scratch/s4ql/point-reads/` only; delete only that. One other builder works on this machine (`rare-bugs`: it strengthens generated checks in `internal/sql/stmt/stmttest` and the models of planted bugs; you own the engine, the core, and the binding): run one test process at a time, with `GOMAXPROCS=4`, and hold your runs when the lead asks for a window to measure in. No full run at the nightly's sizes locally, and no mutation round: CI does both.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; JSON only with `encoding/json/v2`; nothing for state that no writer produces; formats and the public API break freely; compute is not free), then `docs/spec.md`.
> Then read `docs/todo/statement-cost.md` (six rounds of this work; its "Open" section), `docs/research/profiles-2026-12-29.md`, and `bench/README.md`.
>
> ## Where it stands
>
> The idle benchmark of 2027-01-01 at 0b22137e (`bench/results/2027-01-01-0b22137e-*`): every workload is at 2.0 to 2.8 times SQLite at the scale medium, and the group operations were cut last. What is left over 4 times, at small: `open-faults` 6.51, `stretch` 5.35, `trails-at-post` 5.14, `find` 5.03, `post` 4.61, `last-night` 4.55, `player` 4.50. `find` takes 11.2 µs, `player` 11.0, `post` 9.8 at medium, unchanged for three rounds. The Linux profile, share of CPU with callees: `find`: kernel file calls 22, engine 21, SQLite's C 15, allocation 9; `ReadTx.GetColumns` 24, `conn.position` 19, `engine.buildQuery` 16. `trails-at-post`: `engine.buildQuery` 16, `pread64` 15, `ReadTx.GetColumns` 15. `repaint` (a write): `Tx.Upsert` 32, `Tx.commitCache` 14, `Tx.GetColumns` 12.
>
> ## The task
>
> Cut what s4ql itself spends on a read by key and on a short range, and on the read inside a small write, without changing any answer. Profile first (`make bench-profile PROFILEOUT=<dir>` runs in a Linux container, Docker is in `~/.docker/bin`; or Go's profiler on the benchmarks of the packages), rank what you find by share, and take the costs in that order. Known candidates, to check, not to assume:
> - **`engine.buildQuery` on every run** of a plain select by key or range: what of it can be kept with the statement, as the kept plans of #475 do for statements with bodies (per text and parsing mode, per combination of argument types, value-dependent checks still run for each binding, a change of the schema drops what was kept).
> - **`conn.position`:** what reading the position at the start of each read costs and why it is read there.
> - **Allocation and the crossing into C** for each row of a point read.
>
> **Two things you do not build, and ask about instead** (write the question with what you measured and stop on that part):
> 1. Lending the connection that wrote last to a reader, or any other change to which connection reads (the open item at the end of `statement-cost.md`): that is a decision of architecture.
> 2. Taking a read's position from memory instead of reading it inside the read transaction. The position a read reports must be that of the snapshot it reads. If you see a way that keeps this by construction, describe it with its proof and its planted bug, and ask.
>
> Memory mapping stays off, and no pragma of durability changes.
>
> ## Checks
>
> - Each cut keeps every answer: the hand tests of the packages you touch, the shards of the profiles that run point reads and ranges and their neighbours at CI's size, and **planted bugs for everything you keep between runs** (stale after a change of the schema, kept for another argument type, kept across a transaction that rolled back), each found by its own violation by more than one in ten of 1,000 seeds in the normal and the no-crash build; say the fewest finds in any 100 seeds in a row.
> - A search of your own against SQLite: a few hundred thousand point reads and short ranges with changes of schema and argument types between them; none may give other rows.
> - Measure with profiles, allocation counts (`-benchmem`), and instruction counts where the project has them, not wall time on a shared machine. For a before and after in wall time, ask the lead for a quiet window and then run `make bench BENCHFLAGS='-scale small'` once each.
> - Record the round in `docs/todo/statement-cost.md` under a heading of its own, with what was cut, by how much, and what is left and why.
>
> The report: a table of each cost (function, share before, what you did, share or µs after), what you asked about instead of building, the planted bugs with their finds, the search's numbers, the review by family with model, commits.
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording). Write the first step of the diary with the diary skill. Before every push: the root package, `internal/sql/mutation`, `TestJobs`, `TestReachedFiles`, the replay suite (`TestSeedReplays`, `TestPinnedExamples`), lint. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-point-reads/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 350 words. Then wait in your tab: the lead runs CI and `premerge` and sends failed jobs back to you. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** Profile the reads by key and of short ranges, cut the costs in the order of their shares, prove that nothing kept goes stale, and ask about the two changes that decide which connection reads and where its position comes from.
**Inferred intent:** Bring short reads closer to SQLite's own cost without giving up trust in the answers.

### What I did

I profiled the workloads `cloakroom`, `trails`, `ladders`, and `ranges` on Linux with `make bench-profile`, and counted instructions and objects on macOS with a small program in `bench/` that ran one operation at a time and is not committed. `Reader.Read`, `getColumns`, and `buildQuery` were 65 % of `cloakroom/find`, so I took those three in that order.

In `/internal/sqlite`, `Stmt.Run`, `Stmt.Start`, `Stmt.StepRow`, and `Conn.RunAll` each do in one call into C what took a call for each bind, step, column, and reset. In `/internal/core/cache.go`, `conn.snapshot` runs `begin`, the read of the position, and the read of the version of the schema in one such call. In `/internal/engine/direct.go`, a select of stored columns with simple conditions is kept whole as a `directPlan` for the types of its arguments, and a run puts in only the values. The report of a text, the options of a span, and the key of a scan are kept too.

The plans that are kept have seven planted bugs, in `TestEngine_direct_plantedBugs`. After the review I deleted a check in `keepDirect` that could never be true, bounded the memory that a connection keeps for the arguments of a statement, and made the test compare every run with its text read anew, where it had compared only the refused ones.

### Why

The brief asks for the costs in the order of their shares and for no changed answer. A call into C costs the same whatever it does, and a read by key made 28 of them. A plan was already shared between runs, but each run still built its operators from it.

### What worked

Comparing a run with the same text read anew, under a comment that makes the text unique, finds a plan that has gone stale without a second implementation of the rules. Calls into C are exact and equal on every run, so they showed each cut at once, on a busy machine too: `find` went from 28 to 3.

### What didn't work

- The first form of the planted bug `resolvedValues` wrote the values into the kept plan, and `CheckTexts` failed at the end of each seed instead of the comparison. The bug now keeps the first values beside the plan.
- The bugs of a dropped index and of a rolled back schema failed `CheckTexts` too, before the comparison saw them. An instance with a planted bug now leaves out that check.
- simlint refused `context.Background` in the core. The binding now takes a nil context as one that never ends.
- `TestEquivalent` failed on the names of functions that I had renamed, and its list is updated.
- `make fmt` fails here because `goimports` is not on the path. `gofmt` finds nothing.
- `make test-browser` fails here with `browser: no Chromium found; set S4QL_CHROMIUM to its path`. I checked the browser build with `go vet` only, so CI is the first to run it. The codex reviewer found by reading that my test of a canceled `Start` would have failed there, because the browser's binding ignores a context during a step. It is now in `/internal/sqlite/sqlite_test.go`.
- The root package fails without the credentials of the test bucket. I ran it with `-short`.

### What I learned

Half of what `find` costs now is SQLite's own step, and much of that is page misses after another connection has committed. Half of the cost of `conn.snapshot` is SQLite starting the read transaction, which no change to the position read would save. A small write spends two thirds of its time in the commit, so a cheaper read barely shows in it.

### What was tricky

A plan may be kept only if nothing but the text, the schema, and the types of the arguments decided it. Lengths and the value of LIMIT are therefore checked at each run, in the order in which a fresh build checks them, because the first error is the one that a caller sees.

A statement is handed back either with `conn.rest`, which resets it, or with `conn.keep`, which trusts that it rests already. Only what `Stmt.Run` or the last `Stmt.StepRow` leaves may go to `keep`.

### What warrants review

- `/internal/engine/direct.go`: the conditions of `keepDirect`, which say what is kept whole, and the order of the checks in `directly`.
- `/internal/core/cache.go`: `conn.snapshot` and its errors.
- `/internal/sqlite/sqlite.go`: the C helpers, where a row that does not fit the buffer is read again in the old way.

To validate, run `S4QL_ENGINE_SIM_SEEDS=1000 go test ./internal/engine -run TestEngine_direct -v`, which prints what the runs reached and the finds of each planted bug.

### Future work

Two questions are open in `/docs/todo/statement-cost.md`: whether a reader may use the connection that wrote last, and whether SQLite's data version may stand in for reading the position. A comparison in wall time needs an idle machine.
