# Diary: a benchmark suite of our own

s4ql had no measurement of its speed. This piece of work adds a suite in `/bench` that runs workloads of small transactions on s4ql and on plain SQLite, compares every answer, and only then reports times.

## Step 1: Requirements

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-bench/brief.md and carry it out.

**Interpretation:** The brief asks for a module of its own in `/bench` with six workloads: "single rows by key", "many small reads and few small writes over three or four related tables", "transfers", "order entry", "range scans with a sort and a `limit`, and point reads through a secondary index", and "aggregates over a key range with `group by`". Correctness is part of every run: "a difference fails the run before any time is reported." A run measures times as ratios to SQLite, percentiles, and counts that do not depend on time, with the store's round-trips apart, and writes a JSON file and a table. A command compares two results. CI builds the suite and runs each workload once at the smallest size without measuring. Nothing is copied from an established benchmark, and none is named. The baseline is not part of the task, and no engine code changes.

**Inferred intent:** Markus on 2026-12-27: "What's important to us isn't the exact benchmarks but having some kind of benchmarking suite we can hillclimb slowly while maintaining correctness".

### What I did

I read the spec, the dialect, the notes on performance and CI, the research on method, the telemetry of the engine and the core, the driver check that opens s4ql beside mattn's SQLite, and the fake S3 server.

### Why

The suite needs s4ql as an application opens it, a fair SQLite, and counts that s4ql already makes.

### What worked

Everything the counts need is already on s4ql's spans: `statement.rows_read`, `statement.access`, `commit.bytes`, and a span for each request to the store. The context of a call reaches every span that the call causes, also those of a commit, because the driver keeps the context of the begin. So a value in the context assigns each request to its operation, and a renewal of the lease in the background to none.

### What didn't work

Some first reads were larger than the tool returns at once, and had to be read again in parts.

### What I learned

mattn's driver is compiled with `SQLITE_DEFAULT_WAL_SYNCHRONOUS=1`, so a database in WAL mode syncs less than s4ql's cache unless `_synchronous=FULL` is set. Without it SQLite would have looked faster at every commit. mattn's driver also starts a goroutine for each statement whose context can end, so the operations of both engines run with a context that cannot.

### What was tricky

The cache of s4ql records the endpoint of its store, so a copy of a loaded database works only against a server at the same URL. The fake server therefore got a snapshot of its objects and a restore.

### What warrants review

Whether the settings in `sqliteSettings` of `/bench/engines.go` are those of s4ql's cache.

### Future work

None from this step.

## Step 2: The suite, its records, and the review

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Build the module, run it at the small and the medium scale once, wire it into the Makefile and CI for correctness alone, write the README and the notes, and review the work with one Claude reviewer on Opus and codex on `gpt-6.3-astra`.

**Inferred intent:** A measurement that can be trusted: fair to both engines, wrong about no answer, and honest about noise.

### What I did

I wrote the six workloads, the runner, the counts from spans, the statistics, the result files, and the comparison in `/bench`, and added `s3test.StartServer`, `s3test.Server.Snapshot`, and `s3test.Server.Restore` to `/internal/store/s3test/fake.go`. `/Makefile`, the job `crosscheck` of `/.github/workflows/ci.yml`, and `/.github/scripts/changes.sh` know the suite. A sub-agent wrote `/bench/README.md`. I ran the small scale in 1:28 to 2:29 and the medium scale in 7:44 and 10:43, at loads from 5 to 17.

### Why

Every answer is compared before a time is reported, because a fast wrong answer is worth nothing here. The ratio to SQLite is compared between commits and not the time itself, because SQLite's time moved by up to 57% between two runs of one commit on the busy machine, and the ratio by less than the test can tell.

### What worked

All six workloads gave SQLite's answers in every run, so no fault in s4ql was found. Two runs of one commit showed no significant change in any of 38 lines, and no changed count. After the review, planting 14 faults in the suite by hand found four that no test saw; three have tests now.

### What didn't work

- The pinned counts failed on the second run of the test, because `commit_bytes` and `store_bytes` hold the time of the commit. They are left out of the pinned file, and `compare` allows them a byte for each commit.
- `is.Equal` on the whole JSON gave an unreadable failure, so the test compares line by line.
- The first test of the comparison from an empty cache took 30 seconds: it took the snapshot of the store while s4ql held the lease, so the next open waited for the lease to end. The test closes s4ql first now.
- The first medium run after the review refused to write its result, with `the working tree has changes, so no commit names what would be measured`, because I had edited files while it ran. That is the check doing its work.

### What I learned

The review by codex found that a comparison of the caches says nothing about what the commits left in S3. The pass that counts now opens s4ql once more from an empty cache and compares the tables again.

### What was tricky

The workloads had to be designs of our own in every detail. Several of them were redesigned afterwards (step 3).

### What warrants review

- `/.github/scripts/changes.sh`, where `bench/results/` and `bench/README.md` are no code from now on.
- The comparison is with SQLite's own checkpoint at 1,000 frames, and s4ql checkpoints its cache by itself at the same number.

**Self-review:** one Claude reviewer on Opus, twice, and two codex reviewers on `gpt-6.3-astra` with effort `xhigh`, on the correctness of the comparison and of the measurement. Fixed: a stream that deletes every row counted inserts as deletes; two results of different workloads could be compared; the final state was not read back from the store; a table file could be overwritten; a clock that stands still could hang the comparison; the names of columns were not compared; the last row was in no range; requests and bytes were given for each operation and not for each commit; no percentiles for a whole workload; 0.05 as the threshold for 38 comparisons; warnings for a load that rose during the run and for too few repetitions; a program built from another commit; constants with one use, and comments that named callers. Left: the declared types of columns and the results of `create table`, which the driver check of `/internal/sqlite/crosscheck` compares, and a program built from uncommitted changes, which `go run` cannot be.

### Future work

The baseline, on an idle machine. Then the forms at the top of the list in `/docs/todo/performance.md`.

## Step 3: Workloads redesigned

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-bench-2/brief.md and carry it out.

**Interpretation:** Replace `order-entry` with a workload from a domain of our own, redesign `lookups`, and change the ranges in `ranges` and `aggregates`. Keep every shape of statement that the first runs showed to be slow, and everything else of the suite.

**Inferred intent:** The owner wants no grey area about where the suite's designs come from.

### What I did

`trails` replaces `lookups`, and `rabbits` replaces `order-entry`. `cloakroom` replaces `single-rows`, `ladders` replaces `transfers`, and `ranges` and `aggregates` got other tables, keys, and widths, which went beyond the two that the brief named. The tests, `/bench/testdata/counts.json`, `/bench/README.md`, and `/docs/todo/performance.md` follow. No engine code changed.

### Why

A reader whose only question was whether the designs are our own read the suite after each change, six times, until two rounds in a row had nothing to say.

### What worked

- Letting the domain decide the shape. A pedigree that has to be walked makes a long transaction whose length depends on what it reads, and a rung that holds one player makes a unique index that every change of places writes.
- Invariants that follow from the domain: the rungs of a ladder have no gap, and a kit is of the generation after its parents. Faults planted by hand in the code of `rabbits` and `ladders` failed the run.
- All six workloads gave SQLite's answers in every run, at every scale.

### What didn't work

- A first long transaction, about the firing of pottery in kilns, was rewritten twice and then dropped for `rabbits`.
- A draft updated its pieces with `where id in (select piece from placings where firing = ?)`, which s4ql answers by a full scan: 3,418 rows read for each firing.
- `select number, volume, heard from recordings where night = ? order by volume desc, number limit 12` gave `s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset 96)`, so the `order by` names `night` too.
- Numbers reserved for kits of a birth that did not come about left gaps, so `rehouse` moved fewer rabbits than it said. It draws from the rabbits of the load now.

### What I learned

s4ql needs only the primary key in an `order by` with a `limit`, not the columns of the index that `=` fixes, so `order by grams desc, id desc limit 1` uses the index on `(hutch, female, grams)`.

### What was tricky

A task runs on both engines and in every repetition, so a row that it completes from what it read is copied first, as `birth` does with its kits.

### What warrants review

- Nothing draws skewed keys any more, because the workload that did was replaced.
- `dusk-and-dawn` takes most of the medium run of `ranges`: 49 of 5,000 operations, at about 0.4 to 0.6 s each on the busy machine. A full run at medium took 22:29 with twice as many of them, and `ranges` alone 6:51 with the weights as they are.

**Self-review:** one Claude reviewer on Opus and codex on `gpt-6.3-astra`, twice each, on the correctness of the workloads. No serious finding. Fixed: a medium scale that fitted in the page cache; a column that was named for the last match and held the last change of places; ranges that ran past the last night; two hutches that could be the same; the overshoot of the load; a check that did not see a litter without kits; a dead parameter; constants with one use; comments and README sentences that promised more than the code does. Left: `move` can hang a coat on the hook that it was on, and at the scale `tiny` a kit can become a parent.

### Future work

The baseline, on an idle machine.
