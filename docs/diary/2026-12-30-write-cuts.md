# Diary: what a small write does beside its work

The profiles of 2026-12-29 left two costs of a small write that need no design, the touched keys in temporary tables and the check for unknown fields, and two things that nobody could explain: the many writes to files of two updates, and the pages that a read reads again after a commit.

## Step 1: The explanations and the cuts

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:**

> # Brief: what a small write does beside its work
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/write-cuts`, on the branch `write-cuts`, new from `main` at 18dfc6f6. Work only there. Commit; push; open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine). Scratch: `~/scratch/s4ql/write-cuts/` only; delete only that. Several builders work at the same time on this machine (`access-rules` rewrites how an access is chosen for reads; `query-pull` changes how a query's rows reach the caller; `returning-order` changes the order of `returning` rows; `no-negative-zero` finishes a change to writes of reals: keep to the core's write path, its spools, and the commit); at most two test processes at once, and report no times as results: the machine is loaded, and the lead has the benchmarks run when it is idle.
>
> **How the heavy checks run:** you run your hand tests, `go test -count=1 ./internal/sql/...`, `make lint`, the differential and simulation shards of the profiles you changed at CI's sizes (`S4QL_TEST_SHARD`, `S4QL_PROFILES`), and your own new planted bugs at 1,000 seeds. Nothing more at the nightly's sizes. When the branch is complete, reviewed, merged with `origin/main`, and pushed, write your report with first line `STATUS: question` and the line "ready for premerge", and wait in your tab: the lead runs the full `premerge` in CI and sends you its failures, which are part of this task. Start no workflow. After merging `main`, follow `TestJobs` and `TestReachedFiles` where they fail (`make test-costs`, `make recount PROFILES=<name>`); raise no time limit. A new profile takes the next free slot when you merge `main`; if another branch took it meanwhile, move.
>
> Read `AGENTS.md` first; its Memory section binds you (strict and refuse; a refusal names the form only; formats break freely; nothing for state no writer produces; no test depends on timing or skips itself; JSON through `encoding/json/v2`; an excuse, a floor, or a symptom changes only with the cause shown by a replayed seed).
>
> Read also: `docs/research/profiles-2026-12-29.md` (items 6, 7, and 9 of "What could be cut" with their notes, "Off the CPU", "Not explained", and the last section), `docs/research/statement-cost-2026-12-28.md` (the breakdown of a write of one row), `docs/todo/statement-cost.md`, `internal/core/README.md` (touched keys, spools, the commit object, checkpoints, the connections of the cache), `internal/format` (`checkKnown`), and what #448, #451, and #459 already cut and how they tested it. Use fabrik's `go`, `git`, `sql`, and `diary` skills; write the first step of the diary from this brief. A caller sees nothing new, and the commit format does not change unless you show a reason (then say so first; formats may break, with the version raised).
>
> ## What the profiles show
>
> - **Touched keys go through temporary tables and are read back** for the commit object (`core.(*Tx).touch`, `spoolRows`): 13 to 29 % of the CPU of small writes.
> - **`format.checkKnown` looks for unknown fields in messages that s4ql has just built:** 3 to 7 % of CPU and 6 to 18 % of the objects of small writes.
> - **A read after a commit rereads pages:** `cloakroom/find` reads 4.33 pages a run where SQLite reads 1.03. The inferred cause: s4ql reads through another connection than the one that writes, and SQLite empties a connection's page cache when another has committed. Not confirmed.
> - **Not explained:** `trails/repaint` writes to files 28 times for each run where SQLite writes 2, and `trails/inspect` 8 against 2.
>
> ## Build
>
> 1. **Explain the two unknowns first**, by counting and tracing, not by guessing: what the 28 writes of `repaint` are (checkpoints? spools? the journal of temporary tables?), and whether the reread pages come from the cause above (show it: count pages read by a read after a commit by the same instance, with one connection and with two).
> 2. **Touched keys:** hold the keys and rows that a small transaction touched in memory up to a bound, and go to the temporary tables only past it, with the same order and the same content in the commit object (to the byte: a test over the generated transactions that compares the commit objects before and after your change), the same limits and errors of the spools past the bound, and the bound tested as `TestEngine_texts` tests its own.
> 3. **`checkKnown`:** it guards against a message that holds a field this build does not know. For a message read from the log that is its purpose and it stays. For a message that this process has just built from its own types it can find nothing: say whether that is strictly true (walk every builder of a message), and if so skip it there, with a test that a message read from the log is still checked.
> 4. **Rereading pages:** if confirmed, find what removes it without weakening isolation between a read transaction and a later commit: for example reads on the writing connection where no write transaction is open, or a setting. Say what SQLite documents about the page cache across connections, and prove with the simulation's existing checks of snapshots (a read transaction sees the commit it began at) that nothing changed. If the fix is larger than a few hundred lines or changes how connections are used across the core, stop on this item with a note and the measured gain it would give.
> 5. **Whatever step 1 finds for `repaint`** that is avoidable work: cut it, or note it as open with its cause.
> 6. **That it worked, without a clock:** the suite's exact counts (statements prepared, calls into C, pages read, writes to files) and objects per operation before and after for the write operations of `cloakroom`, `trails`, `ladders`, and `rabbits`, and CPU shares from `make bench-profile`.
> 7. Planted bugs where kept or in-memory state is new: a touched key dropped at the bound, the order of touched keys changed, a row read back stale; found by the generated checks or the core's simulation at 1,000 seeds, more than one in twenty. Run the core's simulation shards and the engine's shards of the write-heavy profiles at CI's sizes on the final tree.
>
> ## Review and report
>
> Review with fabrik's `code-review` skill, two reviewers: one Claude reviewer **on Opus** and one codex reviewer **on `gpt-6.3-astra`** (plain correctness wording, one narrow topic per prompt). Fix what matters, each with a test that fails first (plant the fault, see the test fail, take it out). If something is undecided and changes what a caller sees beyond this brief, ask in the report and wait.
>
> Report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-write-cuts/report.md`, first line `STATUS: question` with "ready for premerge" (or a real question), under 400 words: the two explanations with their evidence; per cut: what changed, the proof that the commit object and the results are the same, the bound; counts, objects, and CPU shares before and after per operation; what you stopped on and why; planted bugs with rates; the review by family with model and commit; open points; commits.

**Interpretation:** Explain first by counting, then hold what a transaction touched in memory with the same commit object to the byte, drop a check that can find nothing, and stop where a fix changes how connections are used.

**Inferred intent:** Bring a small write near to what SQLite does for it, without a doubt about what is committed.

### What I did

**The writes of `repaint`.** I read the frames of the write-ahead log after each commit and looked up which b-tree each page belongs to. `trails/repaint` writes 11.1 pages for each run at the scale medium: 9.0 of the index `waymarks_post`, 1.0 of `waymarks`, and 1.0 of `s4ql_cache`. SQLite writes 1.1. The statement does not change the column of that index, but `conn.update` set every column, and SQLite deletes and inserts the entry of an index for each column that an update names. A page is two writes to the log, and the checkpoints are the rest of the 28.

**The pages that are read again.** I counted the misses of SQLite's page cache with the reads on a connection of their own, as now, and on the write connection: 4.33 against 1.00 for `find`, and so for the others. The cause is the one that the note of the profiles gave.

**The cuts.** `/internal/core/touched.go` holds what a transaction touched. `conn.compare` in `/internal/core/cache.go` finds the columns that an update need not set. `/internal/format` takes rows and keys that are marshalled already, and its writers no longer look for unknown fields in what this process built.

### Why

The bytes of a row, and not its values, are what is held: they are what the commit object takes, they keep nothing of the caller's, and their size is known. The key of the map is an encoding that sorts as SQLite sorts, so the order of the commit object needs no comparison of values.

I stopped on the pages. A read on the write connection holds up every write while its rows are open, and an application that writes while it reads the rows of a query would wait for itself. `/docs/todo/statement-cost.md` has the note with the gain.

### What worked

A hook in the writer that appends the hash of each commit object without its header to a file, in a copy of the tree before the change and of the one after. The same generated transactions then give two lists to compare.

### What didn't work

- A test that opened a second instance beside the first waited for its lease until the timeout: `panic: test timed out after 1m40s`. The first is closed before now.
- `TestLease_openTx` failed with `lease_test.go:1325: Expected "2", but got "1"`. SQLite ends a scan at a rollback only where the rollback takes back a change of the schema, which there were the temporary tables of the touched key. The test now gives the transaction no memory.
- My first test for the sign of a zero in a column that stays did not find a planted fault that ignores the sign: two zeros in a row for one key came too rarely. Half of the reals that it draws are zeros now.

### What I learned

`DropColumn` can refuse and leave the transaction as it was. My first version noted the table as changed before that, which would have moved the table in the commit object after a refusal.

### What was tricky

The rollback to a savepoint. The bytes only grow, so a copy of the slice header is enough for them, but the map is shared with the copy and needs the changes since the savepoint, undone from the last to the first.

### What warrants review

`Tx.hold` and `Tx.undoHolds` in `/internal/core/touched.go`, and the claim that a held row is always the row of the cache: every write of a row goes through `Tx.touch`, and a change of columns moves the keys out of memory first.

### Future work

`/docs/todo/statement-cost.md` has the page of the position of the cache at each commit, the replay of tables with an index that is not unique, and the keys that a statement collects.

## Step 2: The review, and the measurements after

**Author:** builder

### Prompt Context

**Verbatim prompt:** none of its own: the brief of step 1 asks for a review by two families, counts before and after, and planted bugs.
**Interpretation:** have the change reviewed, fix what matters with a test that fails first, and measure again.
**Inferred intent:** trust that the cuts change nothing but the cost.

### What I did

The `fabrik:code-review` skill reviewed commit 922b1d95 with a Claude reviewer on Opus and codex on `gpt-6.3-astra`, one topic for each prompt of codex. Neither found a wrong row, order, or byte. I fixed four things:

- An update made a statement for each set of columns that stay, up to 2^k for k indexed columns, and a transaction keeps them all. The new test in `/internal/core/cache_test.go` prepared 261 for eight indexes. `maxKeptSets` in `/internal/core/cache.go` allows 16 sets for a table.
- `UpsertMarshalledRow` and `DeleteMarshalledRow` in `/internal/format/writer.go` did not check the number of values, so a mistake in the core would have put a row of the wrong width into the log. They take the number now and check it.
- Three sentences said that the writers refuse unknown fields, in `/internal/format/README.md`, `CheckAnnotation`, and `SnapshotPartWriter.Row`.
- Two doc comments spoke about their callers.

I left these: a caller inside the module can set an unknown field on a value by reflection, which nothing does; a row that is too long for one index and a duplicate in another gives the error of the duplicate now, which is in `/docs/todo/statement-cost.md`.

Then I ran the profiles again. The table is in `/docs/todo/statement-cost.md`.

### Why

The review is the only look at this change by somebody who did not write it.

### What worked

One narrow question for each codex prompt. The answer on the order of two errors came from reading SQLite's source for exactly that question.

### What didn't work

- One codex prompt ended with `ERROR: This content was flagged for possible cybersecurity risk.` I asked the same two questions in plainer words, one for each prompt, and got both answers.
- `TestEquivalent` failed with `Expected "", but got "internal/core/tx.go Tx.touch condition: err != nil => false #3"`: the list of equivalent mutants names functions, and that one moved to `Tx.touchTemp`.
- I threw away the count of a run of 1,000 seeds with `tail` and had to run it again.

### What I learned

The checks of unknown fields that are left are each covered: with any one of those four in `/internal/format/check.go` and `/internal/format/snapshot.go` that read a header, a change, and rows taken out, a test of a reader fails.

### What was tricky

The bug `heldNotUndone`, a rollback to a savepoint that leaves the held rows as they were, needs a delete that a foreign key takes back. On the profile of foreign keys 104 of 1,000 seeds find it.

### What warrants review

`maxKeptSets`: the first 16 sets that a table meets keep their columns out of the update, and later ones do not, until the table is looked up anew.

### Future work

None beyond step 1.
