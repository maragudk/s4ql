# Diary: what sums and spools cost

A sum of reals with an order in its call held a clone of every value in a read spool, and a `distinct` opened a temporary SQLite database for each statement. This is the record of cutting both, without a change to any answer.

## Step 1: Read the code, and choose what to cut

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: what sums and spools cost
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/spool-cost`, on the branch `spool-cost`, new from `main` at c3549db3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/spool-cost/` only; delete only that. Other builders work on this machine (one on the core's `readRow`, the scan's buffers, and the per-row context check (leave those alone), one on the generated checks' shares of forms): one test process at a time, with `GOMAXPROCS=4` in its environment, and when the lead asks you to hold your runs for a benchmark, hold them.
>
> **How the work is checked.** You run your hand tests, the shards of the profiles you change and their neighbours at CI's size, your own planted bugs at 1,000 seeds and every planted bug that shares a check you change, your own search where the brief names one, `make lint`, `TestJobs`, `TestReachedFiles`, the replay suite and pinned examples (`TestSeedReplays`, `TestPinnedExamples`; `internal/engine/README.md`), and, before every push, the tests of the root package and of `internal/sql/mutation`. You run **no** full run at the nightly's sizes: when the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and second line `ready for premerge`, and wait in your tab. The lead runs CI and `premerge` once and sends you the failed jobs; fixing them is part of this task. A floor, an excuse, or a list of symptoms changes only with the replayed seed that shows why; raise no time limit (`make test-costs`, `make recount PROFILES=<name>`, each moved count explained).
>
> Read `AGENTS.md` first; its Memory section binds you (SQLite's answer or an error; strict and refuse; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself except under `-short`; JSON through `encoding/json/v2`; compute is not free). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. The spec (`docs/spec.md`) is not yours to edit: where it is silent or in the way, say so in the report with a proposed sentence.
>
> Where things stand: `bench/results/2027-01-01-ca121517-*` (read `bench/README.md`), and `docs/todo/statement-cost.md` for what the earlier rounds cut and how each was proven (commit objects hashed before and after, counters, Linux profiles by `make bench-profile`). Times on this machine are for orientation only, since it is not idle: measure with the suite's counters (objects, bytes, calls into C per operation) and the profiles' shares, before and after.
>
> ## Build
>
> In the Linux profile of `main` at ca121517, **`engine.(*orderedSums).add` with its callees is 37 % of the CPU of `totals` and 21 % of `by-pier-and-weather`;** in `totals` that includes `ReadSpool.Put` at 20 %, of which `proto.Size` is 13 %, and `cloneValues` at 12 %. And from `docs/todo/statement-cost.md`, "Open": **a `distinct`, and the rows of a body in the order of their arrival, still open a temporary SQLite database for each statement,** about 60 µs, because `ReadSpool.Held` and `ReadSpool.Replace` find an equal row by that database's index, and the buffer in Go has no such index.
>
> 1. **Ordered real sums** (read why they exist first: `docs/todo/aggregates.md` and pull request #453: a sum of reals is computed in a fixed order so that it does not depend on the order of reading): measure what `add` does per row, then cut: no spool and no clone for a sum that needs none (integers only so far; a single real; a sum whose order of reading is already the fixed order), values kept in a compact form in memory up to the budget without encoding each row (`proto.Size` per row is the cost of an encoding that is only needed when the spool leaves memory), one clone at most. **The sum must stay bit for bit what it is today** for every order of reading: the checks of #453 and its planted bugs are the judge, and they must still run both below and above the memory budget (say the shares).
> 2. **`distinct` and a body's rows in memory without a temporary database,** up to the budget: an index in Go over the buffered rows (a map by the encoded key, or what fits) for `Held` and `Replace`, and the temporary database only when the buffer overflows its budget, with the same answers on both sides of the boundary (equality of values is the dialect's: text by its collation, reals and integers that compare equal, NULLs, blobs; `distinct` over rows that tie on both zeros: read `docs/todo/distinct.md` and `negative-zero.md`).
> 3. Planted bugs: a sum that takes the order of reading; a sum that loses a value at the boundary of memory and spool; a `distinct` that treats two equal values as different (1 and 1.0, two texts equal under their collation) or two different ones as equal; a row lost or given twice when the buffer overflows; each found at 1,000 seeds by more than one in twenty by its own violation, controls clean. Every generated profile that has these forms must run both sides of the budget (a small budget in a share of the runs, as the spools' checks do today).
> 4. No answer, error, or telemetry changes (`statement.spool_rows`, `statement.spool_bytes`: say what they count now for rows that never leave memory, and keep the documented meaning or correct the document in `docs/todo/aggregates.md`), and your own search of 300,000 statements with sums, `distinct`, and bodies against SQLite.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** (not Fable) and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-spool-cost/report.md`, under 350 words: what `orderedSums.add` cost per row before and what it does now; which sums need no spool; how `distinct` and bodies find an equal row in memory and when the temporary database opens; objects, bytes, calls into C per operation and the shares before and after for `totals`, `by-pier-and-weather`, `fullest-days`, and the operations with `distinct` or a body; the shares of generated runs on each side of the budget; the search's numbers; the planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Cut what a sum with an order, a `distinct`, and the rows of a body cost while their rows fit in memory. The answers, the errors, and the counts stay, and the checks run on both sides of the budget.
**Inferred intent:** Bring the aggregates of the benchmark suite nearer to SQLite without giving up that a sum of reals is the same in the last bit under every plan.

### What I did

I read `/internal/engine/callorder.go`, `/internal/core/readspool.go`, `/internal/core/spoolbuffer.go`, pull request #453 in `/docs/todo/aggregates.md`, and the profiles of ca121517. For each row, `orderedSums.add` cloned the key and the value, built a row of protobuf values, computed the encoded size of that row with `proto.Size`, and put it in a read spool, which sorted the clones by a comparison of protobuf values.

I chose three cuts. A sum whose rows come in the order of its call holds nothing. Any other sum holds plain Go numbers and keys. A spool in Go finds an equal row by a map.

### Why

In the two operations of the suite that the brief names, the rows already come in the order of the call: `avg(late order by day, number)` reads the primary key `(day, number)`. The sort was pure cost there.

### What worked

The access of a scan already says which key it reads in and which columns it holds to one value, and `delivers` already decides whether such a key gives an ORDER BY. The test for a sum is the same one, with the terms of the GROUP BY held to one value too.

### What didn't work

Nothing was built in this step.

### What I learned

The size that a row counts against `SpoolLimit` is the size of its encoding, so the encoding can go only if the size is computed without it. `encodedSize` in `/internal/core/readspool.go` does so, and a test compares it with `proto.Size`.

### What was tricky

A zero of a real whose sign is open carries a mark in an unknown field of its protobuf value, so the size of a real is not always the same.

### What warrants review

`build.comesInOrder` in `/internal/engine/callorder.go`: a wrong yes there gives another last bit, and no error.

### Future work

None from this step.
