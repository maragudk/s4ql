# Diary: a read keeps its position while SQLite's data version is the same

Every read of s4ql read the position of the cache and the version of its schema, two statements and a page, also when nothing had been committed since the last read. This builds option 6 of `/docs/research/reader-pages-2027-01-02.md`.

## Step 1: Build it, plant four bugs, measure it, and have it reviewed

**Author:** data-version (builder)

### Prompt Context

**Verbatim prompt:**

> # Brief: a reader keeps its position while SQLite's data version stands
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/data-version`, on the branch `data-version`, new from `main` at 3277b1a3. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository (SQLite's code and documents may be read). Scratch: `~/scratch/s4ql/data-version/` only; delete only that. Another builder works on this machine (`range-reads`: the cost of ranges and reads through an index, in the engine, the core's cursors and index steps, and the binding's stepping; you own how a read transaction begins, `Reader.Read` and `conn.snapshot` in the core, and what the binding needs for it; keep out of its code): run one test process at a time, with `GOMAXPROCS=4`, and hold your runs when the lead asks. No full run at the nightly's sizes locally, and no mutation round: CI does both.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; nothing for state that no writer produces; formats and the public API break freely; compute is not free), then `docs/spec.md`, **`docs/research/reader-pages-2027-01-02.md`** (section 6, "SQLite's data version", is your task's design: what SQLite documents, what its source does, the one trap, the risks, and what to test; read the whole note for the context), and `docs/todo/statement-cost.md` (the round "reads by key" of #486, which put begin, position, and schema version into one call; under "Open", the question "Can a reader know that its position still holds without reading it?" with its proof and planted bug).
>
> ## The task
>
> The lead has decided to build option 6 of the note, and only that. At the start of a read, a read connection reads its position and the version of the schema from the cache, which is about 12 % of a read by key. Let it keep both from its last read and use them again when SQLite's data version of that connection, **asked inside the read transaction after something has fixed the snapshot**, is the one it had then. Any other number, and any error, has it read both as now and remember them anew.
>
> Rules:
> - The position a read reports is that of the snapshot it reads, by construction: write the argument down in the code's comment where it is used, in a few sentences, from what SQLite documents (`pragma data_version`: different if another connection committed in the interim). Rely on nothing that SQLite does not document; where the source shows more than the documents promise, do not build on it.
> - The trap of the note: the file control does not begin a read, and before the snapshot is fixed it gives the old number. Choose the way to ask (the pragma inside the one call that begins the read, or the file control after the first read) by what is provably right first, and cheapest second; say which and why.
> - Everything that is compared or checked at the start of a read today stays: the comparison with the write connection's position that finds a replaced file, both lease checks, the schema version's use by the engine's kept plans. An error while the position is read forgets what is remembered. A connection that is closed, reset, or handed to another use forgets too.
> - The write connection and reads inside a write transaction are not changed unless the same argument holds there; if you think it does, say so in the report and do not build it.
> - No other option of the note: not the connection that wrote last, no held snapshots, no mapping, no pragma of durability or of the page cache.
>
> ## Checks
>
> - **Planted bugs,** each found by its own violation by more than one in ten of 1,000 seeds in the normal and the no-crash build (say the fewest finds in any 100 seeds in a row): one that trusts the remembered position without comparing the number; one that asks for the number before the snapshot is fixed; one that keeps the remembered schema version across a change of the schema by another connection; one that does not forget after an error. The core's simulation must find a read at an older position than an acknowledged commit, and the engine's checks a statement run against an old schema.
> - **Hand tests** for each case of the note's "To test": a second instance on the same cache, a catch-up, a change of the schema, a replaced file, a checkpoint that truncates the log, a write of another connection that is open or rolled back, many reads with and without commits between. Under `-race -count=20`.
> - The hand tests of `internal/core`, `internal/sqlite`, and the root package; the core's simulations and all their planted bugs at CI's size; the shards of three engine profiles that read much; `make test-asan` for the packages of the binding you touched, since the binding changes.
> - Measure with instruction counts and profiles (`find`, `player`, `post`, with and without a commit between reads), not wall time; the lead measures on an idle machine after the merge.
> - Record the round in `docs/todo/statement-cost.md` under a heading of its own, and take the question out of "Open".
>
> Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording), and have fixes after the review looked at again by one of the two. Write the first step of the diary with the diary skill. Before every push: the root package, `internal/sql/mutation`, `TestJobs`, `TestReachedFiles`, the replay suite, lint. When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-data-version/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 300 words: how the number is asked and the argument in three sentences; instructions before and after; the planted bugs with their finds; what you did not build and why; the review by family with model; commits. Then wait in your tab. A question you cannot settle from the documents: the same file with `STATUS: question` and the question, and wait.

**Interpretation:** a read connection remembers position and schema version together with `pragma data_version`, and uses them again only when the number, asked in the read's own state, is the same. Every check at the start of a read stays.

**Inferred intent:** take out the one cost of a read that repeats without a reason, without loosening what the position is trusted for.

### What I did

`conn.snapshot` in `/internal/core/cache.go` runs `begin`, `pragma main.data_version`, the head, and `schema_version` as one call into C. `sqlite.Run` got `Ends` and `Until` (`/internal/sqlite/shared.go`, in both builds), by which the run ends after the pragma when its number is the one of the last read. Any other number, and any error, reads both again. `Reader.Read` is as it was, but for two planted bugs.

Four planted bugs are in the core's simulation, and `versionKept` also in the engine's, on `turns`. `TestConn_snapshot`, `TestReader_Read`, `TestConn_RunAll`, and the new `TestConn_dataVersion` have the hand tests. The round is in `/docs/todo/statement-cost.md`.

### Why

The pragma fixes the state and gives its number in one statement. The file control `SQLITE_FCNTL_DATA_VERSION` begins no read, and gives the old number until something else has begun one.

### What worked

Counting instructions of the process around each operation, split by whether a commit came before it, showed 2 % where the times of a profile showed noise. `find` takes 6 % fewer instructions without a commit, and 2 % more after one.

Over 1,000 seeds the bugs were found by 998 (`positionTrusted`), 246 (`numberEarly`), 757 (`versionKept`), and 559 (`errorKept`), with no find in the same seeds without them, and the same with `-race`. The fewest in any 100 in a row are 99, 13, 64, and 46. In the engine 998 seeds find `versionKept`, 253 by its own violation, at least 19 in any 100.

### What didn't work

- **Two calls into C.** The first version asked for the number in one call and read the rest in a second. A read after a commit took 3,000 instructions more. The end inside the run took this to about 2,000.
- **`numberEarly` was found by 3 of 1,000 seeds** on `singleWorkload`, since a commit has to fall between the number and the state. With reads held for a second before the check of the lease it is found by 246.
- **The first planted bugs panicked** with "N columns … out of range", because the tables they kept had another number of columns than the cache. They now leave such tables out, as `schemaKept` does.
- **The list of symptoms of `versionKept` in the engine was too short:** "seed 242 finds the bug by another violation: … no such column: p". A kept table can also name a column that is gone and give old result columns.
- **The planted failure took a path that no failure of SQLite takes.** It was returned after the run had succeeded. A reviewer changed the branch for real errors to keep the old position with the new number, and the hand tests passed. The failure now comes out of `conn.runOpening`, and the bug is in that branch. The seeds that find it are the same 559.
- `TestRun` in `/bench` failed with `Expected "        "prepared": 33,", but got "        "prepared": 35,"`: each reader prepares one statement more. The counts were updated.

### What I learned

No document says by name that `pragma data_version` starts the read transaction, and that it does so before it takes the number. `https://sqlite.org/lang_transaction.html` says that "a few PRAGMA statements" start none, and names none. The source does the two in this order, and `TestConn_dataVersion` checks it. I had first written the argument as if the documents carried all of it, and OpenAI's reviewer objected twice.

Asking for the number after a `select` has the reverse hole: a commit between the two is counted in the number and not seen in the state. So an order by documents alone needs a `select` in every read and a second full read after each commit.

### What was tricky

The order of what is remembered and what is given. A number that is older than the state is harmless, since the next number then differs. A number that is newer than the state gives an old position.

The first read of each reader forgets its kept position, because the schema is new to it. It costs one read more for each change of the schema. I left it, since forgetting everything is the simpler rule.

### What warrants review

The doc comment of `conn.snapshot`, and whether the step that the source alone shows is acceptable. `conn.keepOpening` and `conn.runOpeningEarly` in `/internal/core/bugs.go`.

**Self-review** with the panel, Claude on Opus and OpenAI on gpt-6.3-astra, no Gemini. Neither found a case of an old position. Fixed: the path of the planted failure and the argument (above), the aliasing of a pointer `Until` with the memory of a row, which the build for the browser read at another time than that with cgo, a test case that changed the schema although its name said that it changed neither, a test that knew when a reader forgets, a constant used once, and sentences of the README. OpenAI looked at the fixes again and found three sentences of the documents, which are changed. Left: the read that a change of the schema costs, and a guard for a `First` without room, which is documented instead.

Checked: `/internal/core` in full at CI's size with every planted bug, `/internal/sqlite` also under the address sanitizer and its fuzz tests for 20 s, the hand tests with `-race -count=20`, `TestEngine*`, and `TestDifferential` and `TestSimulation` of `ordered`, `joins`, and `keys`.

### Future work

None that this work needs. The pages that a reader loses at each commit are the larger cost, and stay open in `/docs/todo/statement-cost.md`.
