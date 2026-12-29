# Diary: what a kept statement still works out again at each run

The engine keeps the plans of the texts that ran last since #448, but each run still resolved the names, tested whether the order is total, and chose the access, all from the text and the schema. This work keeps that too, without anything stale.

## Step 1: Keep the resolved names and the chosen access

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** the brief of the lead:

> # Brief: what a kept statement still works out again at each run
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/kept-access`, on the branch `kept-access`, new from `main` at 42081c89. Work only there. Commit; push when done; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/kept-access/` only; delete only that. Another builder works at the same time (`no-negative-zero` changes writes of reals, the rules of ties in `sequence.go` and `pins.go`, and every profile's generated checks; stay out of those rules and out of the generators); at most three test processes at once. Start no workflow: **the lead starts `premerge` once on your pushed branch, and you run no full run of every profile at the nightly's sizes.** What you do run, on your final tree, before you report: the hand tests, `go test -count=1 ./internal/sql/...`, `make lint`, the differential and simulation shards of every profile whose draws, models, or rules you changed, and **every planted bug of those profiles at 1,000 seeds with its control** (on 2026-12-29 a branch that ran its bugs before its last commits failed 68 jobs of the full run, and then 2 more). After merging `origin/main`, follow `TestJobs` and `TestReachedFiles` where they fail (costs in `testdata/costs.tsv` by `make test-costs`, counts by `make recount PROFILES=<name>`); raise no time limit.
>
> Read first: `AGENTS.md` (Memory: "Performance is measured on an idle machine", "A test must not depend on timing", the nightly entry), `docs/research/profiles-2026-12-29.md` (the table "What could be cut", items 4, 12, and 13, and the last section, the rerun on an idle machine), `docs/research/statement-cost-2026-12-28.md`, `docs/todo/statement-cost.md`, `bench/README.md` (`make bench`, `make bench-profile`, `profile share`, the exact counts), and how #448, #451, and #459 keep state between runs and bound and test it (`TestEngine_texts`, `TestEngine_keptState`, the planted bugs of a stale schema: `tableKept`, `accessKept`, `indexesKept`, `columnsKept`, `schemaStale`, `schemaRolledBack`, `scansAlike`). Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. You change no rule of what a statement does or which statements run: a caller sees nothing new.
>
> ## Why
>
> The profiles show that resolving names and choosing the access takes 14 to 30 % of the CPU of most short statements and 39 to 52 % of the objects of short reads, at every run, although the engine keeps plans since #448. With it go the message of a table built again (2 to 3 % of CPU, 13 to 15 % of the objects of a read by key) and names lowercased again (7 to 13 % of the objects). And since #458 (the stated order of rows, merged today) point reads take 5 to 10 % longer than before it (`cloakroom/find`, `trails/post`, `ladders/player`, from `bench/results/2026-12-29-9ba32ed7-*` to `2026-12-29-1821c3a5-*`, both captured on an idle machine): probably the test of a total order runs at each run too.
>
> ## Build
>
> 1. **Find out exactly what a kept statement still computes at each run** that depends only on its text and the schema: from a CPU and an allocation profile of the short reads and writes (`make bench-profile` restricted to those workloads, and `profile share`), a list of each such piece of work with its share, including what #458 added. Say for each what it depends on (the text, the schema's version, a parameter's value or type, the transaction's state, the data).
> 2. **Keep what depends on the text and the schema alone**, with the statement, so that a run of a kept statement does none of it: the resolved names, the chosen access, the test of a total order and the other refusals of the statement pass, the message of each table, lowercased names. What depends on a parameter's value or type or on the data is computed as before; where a result depends on a parameter only in a few cases (a pin by a parameter that is NULL), say how you split it. Everything kept is dropped when the schema changes, by the same means the kept plans use, and its memory is bounded and tested as `TestEngine_texts` does.
> 3. **Proof that nothing stale is used:** for each kind of kept state, what invalidates it, and a test. Planted bugs that the generated checks find at 1,000 seeds by a narrow symptom, more than one seed in twenty, where the existing ones do not already cover it (say which do): a refusal kept across a schema change that lifts it (an index or a unique set added makes an order total), an access kept after its index is dropped, a table's message kept after a column is added, a kept result used for a statement with the same text in another schema state within one transaction (a `create index` and a `select` in one transaction, and its rollback).
> 4. **That it worked, without a clock:** the machine is loaded by another builder, so report CPU shares, objects and bytes per operation, and the suite's exact counts before and after for the short reads and writes, and no times: the lead has `make bench` run when the machine is idle. One profiling run at a time.
>
> Update `docs/todo/statement-cost.md` (remove what is built, keep what is open) and the engine's README where it describes what is kept.
>
> ## Review and report
>
> fabrik's `code-review` skill with two reviewers: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first; findings about state that no writer produces are recorded as left. If something is undecided and changes what a caller sees beyond this brief, write the question in the report (`STATUS: question`) and wait in your tab.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-kept-access/report.md`, first line `STATUS: done` or `STATUS: question`, under 400 words: the list of what a kept statement computed at each run, with shares before and after; what is kept now, what invalidates each, and its bound; how values that depend on parameters are split; planted bugs with rates and which existing ones cover what; objects, bytes, and CPU shares per operation before and after; whether #458's cost on point reads is gone, by the profile; the runs on the final tree with durations; the review by family with model and commit; open points; commits.

**Interpretation:** Profile first, keep what depends on the text and the schema with the kept plan, split off what an argument decides, prove that nothing stale is used with tests and planted bugs, and report shares, objects, and counts, without times.
**Inferred intent:** Make short statements cheaper where the profiles say that the time goes, and take back what the stated order of rows (#458) added to point reads, without giving up trust in the answers.

### What I did

I profiled five workloads at 42081c89 and listed what each run did again: the names (up to 37 % of CPU), the positions of the columns, the message of each table, lowercased names, and the test of a total order (5 to 9 % of CPU and 15 to 23 % of the objects of reads by key).

In the core, `/internal/core/definition.go` gives one message for one definition of a table or an index, to every connection of an instance. In the engine, `/internal/engine/kept.go` keeps a `resolution` with each planned text: the messages it was made from, the resolved names, and up to four choices by the types of the arguments. A run looks its tables up in its own transaction and takes the resolution only if it gets the same messages. `/internal/engine/named.go` holds the types and their copies. The build in `/internal/engine/operator.go` is split into resolving names and the rest.

`TestEngine_kept` counts how often a statement is resolved, runs statements with arguments of changing types, changes the schema on its own, by another connection, and in a transaction with its rollback, and bounds the memory. `TestEngine_keptState` became a function of a seed and of planted bugs, and also compares each select with the same text read anew. Four planted bugs run on it.

### Why

A comparison of pointers needs no version of the schema and nothing that tells the engine of a change. It also handles a rollback on its own: the message of before comes back, and what was kept for it holds again.

### What worked

Profiling before designing. `bytesLeft` and `Engine.CheckTexts` of the first round could be extended: the second now builds every resolution again and compares.

Reads of a few rows now allocate about half of what they did: `cloakroom/find` 88 objects in place of 165, `trails/post` 85 in place of 163. The exact counts of the suite did not change.

### What didn't work

- `go test -short ./internal/engine` hit the default limit of 10 minutes on the loaded machine. A compiled binary with `-test.timeout 90m` took 10:40.
- `proto.Equal` for the shared definitions. See the next step.
- The first planted bugs panicked: with `resolvedTableKept` on a table that had lost a column, `panic: runtime error: index out of range [3] with length 3`. The bug is now of a table that got a column, which is also the narrower fault.
- `resolvedIndexKept` was found by 32 of 1,000 seeds. A unique index on the column of an `order by`, drawn twice as often, and an `on conflict` on it made that 59.

### What I learned

No rule of the access or of a total order looks at the value of an argument, only at its type, with NULL as a type. The one exception is an expression that gives NULL for a value, such as `nullif(?, 1)`, so each run tests its own values for NULL before it takes a kept access, and an access of no row is never kept.

### What was tricky

The copies. A run writes bound expressions into the conditions, the select list, and the keys, and some of these point into each other (`sortKey.item` into the items of the list).

### What warrants review

The clones in `/internal/engine/named.go`, and `build.access` in `/internal/engine/operator.go`, which takes the kept access. `S4QL_ENGINE_SIM_SEEDS=1000 go test -run TestEngine_keptState_plantedBugs -v ./internal/engine` gives the rates.

### Future work

Statements with a subquery, a CTE, a compound, a `distinct`, a window function, or an `insert ... select` still resolve everything at each run, and so does the check of the expressions. `/docs/todo/statement-cost.md` has both.

## Step 2: Self-review

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** "fabrik's `code-review` skill with two reviewers: one Claude sub-agent **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first; findings about state that no writer produces are recorded as left."
**Interpretation:** Two families, with codex on two topics: another answer with kept state than without it, and state that runs share.
**Inferred intent:** Find what the tests of the author do not think of.

### What I did

I fixed what both families found, and the smaller ones that I judged worth it.

- **`proto.Equal` takes 0.0 for -0.0** (both, serious). A table dropped and created again with the other default could get the message of the first, and so the wrong default for its rows. Definitions are now compared by their encoded bytes. The test failed first.
- **A `group by` ordered by an aggregate kept nothing** (codex). The keys of the grouping inputs were shared with the list whose keys a run binds. The size count refused the function in them. The test failed first.
- **A text that runs once paid for a resolution** (Claude). The second run now leaves it.
- **The test's own count of the memory did not follow the atomic pointer** (codex), so it checked nothing of the new state. It does now.
- **The names of dropped tables stayed in the map of definitions** until its next sweep (codex). It is now by a hash of the name.
- **The rows of a query held the plan of their text** through the report (codex). They let go of it.
- A few comments named callers, and one variable was used once.

I also ran every select of the differential test three times, at the size of the hand tests, and compared the answers. One in eight now always does.

### Why

The comparison of pointers rests on one claim, that the same message means the same definition, so its one hole was worth more than all other findings.

### What worked

Two families on narrow topics. Both found the sign of the zero on their own.

### What didn't work

My tests of the definitions changed names, columns, and indexes, and never a definition that is nearly the same.

Three checks failed late, on the tree that I thought was the last one:

- `TestScan` of `/internal/sql/stmt/refusaltest`: `recognize.go:204: "count(*)" has no entry in stmt.Refusals`, and twenty more. `stmt.asciiLower` returned its argument where nothing changes, and the scan follows strings through a function that returns one. It now goes through `strings.ToLower`, which copies nothing either.
- `TestEquivalent`: the list of equivalent mutants named conditions of `buildSink`, `build.ordered`, and `build.change` that had moved. Two entries still named a condition, but another one, so I checked each number by hand.
- The runs of a select three times also took `select strftime('%f')`, which reads the clock, and a `with` in front of an insert. Both are left out now.

### What I learned

The core knew this trap already: the comparison of rows in `/internal/core/cache.go` tests the sign beside `proto.Equal`.

### What was tricky

To count the bytes of a message without the shared description of its type, which its state points to.

### What warrants review

`identical` in `/internal/core/definition.go`.

### Future work

None beyond the first step.
