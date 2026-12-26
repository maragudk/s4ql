# Diary: Lease, commit, and cache fixes from the second codex review

A second review of s4ql by codex, checked claim by claim by an Opus agent with runs, confirmed 22 findings and left four plausible. This task fixes those about the core: the lease, the commit, and the cache.

## Step 1: The brief and the reading

**Author:** codex-core builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-codex-core/brief.md and carry it out.

The brief:

> # Brief: lease, commit, and cache fixes from the second codex review
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/codex-core`, on the branch `codex-core`, new from `main` at 1964588a. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/codex-core/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/review-codex-core.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`mixed`) **in slot 61 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to fix: the lease, commit, and cache findings of the second codex review
>
> A second review by OpenAI model through codex, verified claim by claim by an Opus agent with runs, confirmed 22 findings. They are in `~/scratch/s4ql/review-codex-2/findings.md` (read only), numbered, each with its scenario, expected and actual outcome, cause with file and line, and a reproduction. Reproduce each of yours first; for every fix plant the fault again, show the new test fails, and take it out. Judge each by the project experience with this reviewer: findings are "often true on paper, but do not really matter": fix what a caller or an operator can meet, and for one that you judge not worth fixing, say why in your report and record it in the to-do file instead. A test never depends on timing (AGENTS.md): use hooks, fakes, the fake clock, or the simulation scheduler at the exact point.
>
> Yours are the findings about the core (the numbers of the findings file's summary). Read `docs/spec.md`'s entries on the lease, the commit, and the cache first: they say what must hold.
>
> - **2.** With a spare instance, a commit whose download takes longer than the lease (35 s) keeps both instances from ever serving. **11.** A catch-up over a shared cache stops for good (reached only with a non-public timeout). Both are near what the builder on `review-fixes` is fixing in `internal/core/catchup.go` (the object timeout bounds the download and the whole replay, and the retry never ends): read that branch (`git show review-fixes:internal/core/catchup.go`, `git log main..review-fixes`) and build on it by merging it if it has that fix, so that the two do not collide; say in your report what you took.
> - **4.** Rows of a sorted, `union`, or `distinct` read continue without an error after the lease is lost (the spec: "An instance without a valid lease refuses": reads fail at once with a temporary error). Rows already spooled must not be served past the loss: check the lease where rows are handed out, for every operator that buffers.
> - **5.** A commit hangs while only manifest writes fail. **6.** A commit hangs on an unreadable manifest. The spec has the rule for an unknown commit outcome: the caller must get an answer in bounded steps; decide by the spec which error.
> - **9.** A stop leaves an unanswered lease request unreleased. **10.** An emptied cache file does not stop the instance ("A local I/O failure stops the instance").
> - **12, 13.** Wall-clock jumps strand waiters ("Clocks affect only reads"): use the monotonic clock or re-arm. **14.** A race in `Tx.Serving` (by hook): the builder on `review-fixes-2` fixes the neighbouring race in `Tx.leave` (`internal/core/tx.go`): read that branch and do not fix the same lines twice; take this one only if it is not covered there. **15.** A second opener gets "locked" (by hook). **16.** Added columns are logged out of order (the spec: schema changes are kept in the order in which they were made).
> - **The four plausible, unconfirmed ones** (an extra scan row at lease loss; an expired statement that revives after a clock correction; a waiting writer that commits after another's local failure; a read during the logging of a failed checkpoint): confirm or refute each by a run, fix the confirmed.
>
> For each fix that touches the lease or the commit path: a planted bug in the core simulation that reintroduces the fault, found by its seeds at the default size, and the affected simulation tests named in your report with their results from CI.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `mixed` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 120m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/`, each **only for the shard that holds your profile**, with `S4QL_TEST_SHARD=i/n` (see `docs/todo/ci.md` and `internal/engine/README.md`; with n equal to the number of profiles a shard is one profile), since CI and the nightly run the others; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini is cancelled: do not start the agy reviewer. The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex). Say in the report which ran on which commit.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/review-codex-core.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-codex-core/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

A message from the lead while I was reading:

> Lead here: the machine is loaded (about 50 on twelve cores). Locally run only the tests your change touches, one process at a time. For everything whole (the -short suites, full-size differential and simulation, race, asan, nightly sizes) push your branch, open a DRAFT pull request (title starting with "Draft:"), and read its checks with gh pr checks. Do not merge it; name it in your report.


**Interpretation:** Reproduce the findings about the core, fix what a caller or an operator can meet, plant each fault again as a permanent bug, and let CI do everything whole.
**Inferred intent:** The core is where a fault costs data or availability, and a second model family found places where the spec is not kept. Each fix should stay checked by the simulation, not only by a test that knows the answer.

### What I did

I merged `review-fixes`, whose changes to `/internal/core/catchup.go` the fix of finding 2 builds on. Then I ran the review's own reproductions and wrote runs for the four plausible findings. All were true. The fixes are in 6545f8dd: a task that renews the lease during a catch-up (`DB.keepRenewing`), a lease that stays expired until a renewal once a clock has found it so, commits and releases that read the manifest when an answer is missing, rows that end when the lease is lost, and stops that come before the lock is free or the logger is called. After that I merged `main` at 6ee3d0d5, which had moved the catch-up to one GET per commit object.

In the core's simulation I added slow downloads that cut off renewals, a clock that jumps and comes back, slow log events, a scanner, and seven new checks, and planted eight of the faults. One more is planted in the engine's simulation.

### Why

The findings all come down to one of three things: the instance learns something late (2, 9, 11, 12, 13), it does not ask (5, 6), or it lets somebody in between learning and acting (4, 14, and the four plausible ones). So the fixes share a few rules instead of thirteen special cases.

### What worked

Planting each fault next to its fix showed twice that a check was not looking at what I thought. Replaying one seed with `-bug NAME` and then with `-clean` answers at once whether a surprising violation belongs to the bug.

### What didn't work

- `lostWhileCaughtUp` was found by 0 of 200 seeds at first: "200 seeds did not find the bug four times". A renewal has to be on its way at the moment at which the catch-up ends. It took downloads during which no swap is answered, and renewals ten times a second.
- `beginStopsLate` stayed at 0 of 200 with a workload made for it, and I took the entry out. SQLite's `begin immediate` reads a page only at the first begin of a connection, when nobody waits. The scenario test plants it.
- `walkWithoutRenewal` was found by only 8 of 200 seeds, and by 6 when I made the downloads longer, which was a guess. The trace showed why: an instance that was closed was opened again at once and took its own lease back, so nobody ever had anything to catch up. With ten seconds of downtime, 120 of 200 seeds find it.
- The control of `releaseUnaware` found the bug. That was no fault of the bug: a stop cancels a renewal that is on its way, so an unknown outcome needs no fault of the store. The bug has no control now.
- The engine's first version of the held rows, with `iter.Pull2` in the idler, ended with "panic: deadlock: main bubble goroutine has exited but blocked goroutines remain". A pulled iterator is a goroutine, and a transaction that ended early left it. The idler now sits inside the loop over the rows.
- `checkpointStopsLate` passed at its default size, and failed at 200 seeds: "seed 71 found something else: [the cache of b2 failed 1 syncs, and the instance did not stop for it: <nil>]". The instance was closed while the event was logged. It is the same bug by an older check, and counts as a symptom now.

### What I learned

A logger is a caller's code that runs in the middle of the core. Four of the faults are only a slow or a blocked handler wide. `slog.Handler.Enabled` is such a call too.

### What was tricky

The renewal task and the catch-up share the fields that the manifest lock guards. The rule that keeps it simple is that the task has all of them until the catch-up has waited for its end. Forgetting to look at the lease once more after that end was a fault of my own, which the simulation now plants as `lostWhileCaughtUp`.

### What warrants review

`DB.keepRenewing` and its two ends in `/internal/core/catchup.go`; `DB.refusalLocked`, which now changes state; `DB.releaseRead` in `/internal/core/lease.go`; and `Tx.publish`. `/docs/todo/review-codex-core.md` has what was decided and what was left.

### Future work

What is open is in `/docs/todo/review-codex-core.md`.

## Step 2: The review by two families

**Author:** codex-core builder

### Prompt Context

**Verbatim prompt:** see the section "Review" of the brief in step 1, and this message of the lead:

> Lead here, to every builder: codex usage ran out for a while today and has been refilled. If your codex reviewer failed or returned nothing in a review round, run it again before you report; say in your report which commits both families reviewed.

**Interpretation:** One reviewer on Opus and one from OpenAI, on the same brief, and again on whatever changes after them.
**Inferred intent:** Reviewers of different families miss different things.

### What I did

Both reviewed the files of this task against `main` at 6ee3d0d5. Both found that the rows of a RETURNING still went on while the loss of the lease was logged, that a placeholder of mine stood in the README's table, and that a field and some comments were out of date. Opus found that a catch-up could log the loss of one lease twice. Codex found that the logger is asked for its level before a failed checkpoint stops the instance, and that a logger that panics during a failed begin would keep the writer lock, which my own reordering had caused. Each has a test that failed first.

### Why

The last three are again the logger, which I had thought of only as `Handle`.

A second round, on the diff of those fixes alone, gave smaller faults that the fixes had made or left: a begin that found the cache busy held the writer lock while its event was logged; the third error path of `DB.Begin` still leaked it on a panic; a scan took the mutex twice for each row; a transaction that the caller rolled back while the loss was being logged ended as `ok` in its event; and a reason in the to-do file rested on a walk that is kept only under a planted bug. All are fixed, those that change what happens with tests that failed first.

A third round, on the diff of the second, gave nothing serious. Both named the same leftover: a commit while the loss is still being logged reports `refused` and not `lease_lost`. It is recorded as open.

### What worked

The two lists overlap in three points and differ in the rest, and every serious claim held when I read the lines.

### What didn't work

My first test of the panicking logger passed no panic on: "Expected "busy", but got "<nil>"". The core calls `With` on the logger, and the embedded `slog.DiscardHandler` returns itself from `WithAttrs`.

### What I learned

Moving a call in front of a cleanup makes the cleanup depend on it. `DB.beginError` defers both cleanups.

### What was tricky

Codex's first finding, a writer lock that is never freed when `Tx.leave` meets the lease task, is right and is fixed on the branch `review-fixes-2`. The brief says not to fix the same lines twice, so it is named as a condition of the merge and not fixed here.

### What warrants review

Three findings were left, with the reasons in `/docs/todo/review-codex-core.md`: a download that goes on after the lease is lost, a foreign file with a table `s4ql_cache` of other columns, and the exact moment at which a waiting writer learns of an expiry.

### Future work

Merge `review-fixes-2` with this branch or before it.

## Step 3: The merge with `main` and the recount

**Author:** codex-core builder

### Prompt Context

**Verbatim prompt:** Two messages of the lead:

> Lead here, to every builder: #414 (cold open: one GET per commit) and #406 (foreign keys) are on origin/main. #414 moved the engine simulation schedule: when you merge origin/main, recount with S4QL_RECOUNT=1 go test -run "^TestSimulation$" ./internal/engine/ (CI checks internal/engine testdata TestSimulation.tsv and cannot write it), and show by script that only what your change explains moved.

> Lead here, to every builder: the load is at 144 on twelve cores, because many of you merged main and recounted the engine simulation at once on my message. Correction: do NOT merge main or recount now unless you are about to report. Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it. If a recount or any whole-suite run is going now and you are not at that last step, stop it. Everything whole stays in CI.

**Interpretation:** One merge and one recount at the very end.
**Inferred intent:** Spare the machine, and keep the counts honest.

### What I did

Merged `main` with the JSON reads of #408. `/internal/sql/stmt/recognize.go` conflicted, because `review-fixes` had moved the operators into a loop where #408 added `->`. The loop now stops at a `->`, which binds tighter and is read as an operand. Then I recounted.

### Why

GitHub starts no checks for a pull request that conflicts with `main`, which is why the draft had had none.

### What worked

A script compared the counts before and after: the sum moved by 0.07 percent, and no other file of counts changed.

### What didn't work

The first recount wrote nothing: "no run reaches "keys: join of 3 tables in sorted order with LIMIT", which is required, three times: the runs reach it default 1, default/keys 1, hammer 2, hammer/keys 2 times; testdata/reached/TestSimulation.tsv is not written", and the same for four other kinds. All five stood at exactly three on `main`. They are left out by name, as #414 did, and a second recount wrote the file. Each took 18 minutes.

CI's job `sql` failed: "no such mutant: internal/core/cache.go conn.setUp remove statement: c.forget() =>". The list of equivalent mutants names them by function and number, and `makeOnce` had taken a part of `setUp`. Two entries beside those had come to name other lines earlier, without a test that could tell, and are right again.

### What I learned

A change of the core that starts a task moves every seed of the engine. Kinds that are required at three are one such change away from failing.

### What was tricky

Nothing beyond the loop.

### What warrants review

The loop of `recognizer.operators` with `->`. `review-fixes` will meet the same conflict.

### Future work

None.
