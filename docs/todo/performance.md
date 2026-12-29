# Performance measurement

- **Agreed on 2026-11-20, built in part: performance measurement.** It has two kinds.
  - Counts, which are exact: the rows read from the cache per query, the requests and bytes to S3 per commit, and allocations. They are pinned in tests and fail on a regression, and they never depend on timing. The first are built with slice 9 of the [roadmap](../roadmap.md): `TestEngine_rowsRead` pins the rows read from the cache for a point lookup, an equality, an equality with a range, and goqite's receive, without its `order by` and its `limit` and, since slice 13, with them, with and without an index, and the README of the engine has the tables. The allocations are not built, and the requests and bytes to S3 are in the suite below: `TestRun` of `bench/` pins the requests of each operation, and that each commit makes two.
  - Timings, which are noisy, each beside the same work on plain SQLite on the same machine, and reported as the ratio to SQLite. Those of statements and commits are built, in the [suite below](#a-benchmark-suite-of-our-own-decided-2026-12-27-built-2026-12-28), which also counts the requests and bytes to the store for each operation. That of replay is not built.
  - Not decided: whether a chart shows the timings over time, and where it lives.

- **Found with slice 13 on 2026-11-21, not built: three ways to make a query with `order by` cheaper.** None changes a result or a format. The decisions of the slice are in [its todo](slice-13.md).
  - A sort carries whole rows, and every row within the bounds of the access, also those that the filter then drops, because the cache's SQLite sorts and the filter is the engine's. SQLite's own plan for goqite's receive without goqite's index sorts three columns and keeps one row. A sort of the key and the ordered columns alone, with the rows fetched after it, or a limit pushed into the cache's statement where the conditions are exactly the pins and the bound of the access, would read the same rows and hold less.
  - The engine has the cache sort every row or none. Where the key of the access delivers the first columns of the `order by` and not the rest, SQLite could sort within the groups of the first columns and stop early under a `limit`. The rows read would then depend on the data in a way that the engine cannot say without counting in the cache.
  - An `order by` is not cut after the primary key, and with goqite's index and no message ready, goqite's receive reads every message of its queue, where an index on `(queue, timeout)` would read none. The rules have no statistics, so they cannot tell the two cases apart.

- **A goal for later, named by Markus on 2026-11-24, not agreed as wording in the spec: speed against SQLite.** Markus: "we're obviously focusing on correctness, but later we should be at least an order of magnitude as fast as SQLite for everything that doesn't involve network. And strive towards faster where possible, maybe because of our restrictedness." Read as: for work that does not touch the network, s4ql takes at most ten times as long as SQLite takes for the same work, and less where s4ql's restrictions allow a shorter path than SQLite has. Correctness comes first. The timings above, reported as the ratio to SQLite, are how this would be measured. Not decided: which work counts, and whether the bound becomes a test.

## A benchmark suite of our own (decided 2026-12-27, built 2026-12-28)

Markus on 2026-12-27: "What's important to us isn't the exact benchmarks but having some kind of benchmarking suite we can hillclimb slowly while maintaining correctness", and on the names and terms of the established benchmarks: "Just don't mention it unless we have to? It's our internal use anyway", "I'd rather not venture into a grey area."

So, decided by the lead from that:

- **The suite is our own, in this repository,** in a directory `bench/` with a Go module of its own, as the cross-check against SQLite has, so that s4ql's module gets no new dependency and the suite imports s4ql as an application does. Markus on 2026-12-27, once nothing in it came from elsewhere: "Should we maybe keep it in our own repo after all, but not hook into CI?" One commit then names the engine and the suite that measured it.
- **Nothing is copied or adapted from an established benchmark,** and none is named in the repository, its README, or any result: no code, statements, schemas, table or column names, or data generators. The workloads are generic shapes of small transactions, written anew: reads and writes of single rows by key; small reads and writes over a many-to-many relation; short transactions whose reads decide which rows they write; long write transactions whose length depends on what they read, with multi-row inserts and ordered `limit 1` reads beside them; range scans with a sort and a `limit`; aggregates over a key range. The research ([oltp-benchmarks](../research/oltp-benchmarks-2026-12-27.md), [benchmark-licenses](../research/benchmark-licenses-2026-12-27.md)) says which shapes the established benchmarks stress and stays as background.
- **Correctness is part of every run:** each operation goes to s4ql and to plain SQLite with the same seed, and the run fails if a result or the final state differs, before any time is reported. A statement that s4ql refuses fails the run too: a workload holds only what s4ql runs.
- **What a run reports:** per workload and operation, the ratio of s4ql's time to SQLite's on the same machine, latency percentiles, and the exact counts that do not depend on timing (rows read, key lookups and scans, requests and bytes to the store per commit). The store is local or faked, with its round-trips counted and reported apart, so that the engine's time shows.
- **When it runs:** on this machine when nothing else of s4ql runs, by hand, when performance is to be assessed, and before and after a change made for speed. Timings never run in CI. CI builds the suite and runs each workload once at a tiny size for correctness alone, without measuring or reporting a time (the lead's choice, so that the suite keeps compiling and its comparison with SQLite stays true). Results are kept as files beside the suite, each with the commit it measured.
- **First use:** a baseline, then the forms it shows as slow, which the research expects to be an ordered `limit 1` under columns pinned by `=`, `min`/`max` under a pinned prefix, a sort by another column within a key range, and an `or` of ranges.

Built on 2026-12-28 in [`bench/`](../../bench/README.md), with six workloads: `cloakroom`, `trails`, `ladders`, `kilns`, `ranges`, and `aggregates`. Decided by the builder:

- **The reference is the SQLite of `mattn/go-sqlite3`,** as in the cross-check, with the settings of s4ql's cache: a write-ahead log synced at every commit, a checkpoint from 1,000 frames on, foreign keys, and the default page cache. The run checks each setting. Statements are prepared once on both sides. s4ql keeps the plans of the texts that ran last, and resolves their names again at each run.
- **The store is the fake S3 server of the tests,** over local HTTP in the same process, so that s4ql is opened through its public API. The requests of an operation are timed by the spans that s4ql makes for them, and taken out of its time. The lease's renewals belong to no operation.
- **Counts and times come from different passes,** because spans that record would add to the times. Each repetition starts from a copy of the loaded databases, and the engines take turns after every 200 operations.
- **Two results are compared by the ratio to SQLite,** with a Mann-Whitney U test over the repetitions, written in the suite, since no module here has one.
- **A result in `bench/results/` is not code to CI** (`.github/scripts/changes.sh`), as a document is not, so committing one runs neither CI's jobs nor the nightly's planted bugs.

Open:

- **The baseline of 2026-12-28 and what followed from it** are in [statement-cost.md](statement-cost.md).
- **The baseline must be captured again for `aggregates`.** Since the `avg(late)` of `totals` and `by-pier-and-weather` states its order, s4ql holds the values of the call until their group ends, as SQLite does, also where the scan gives the rows in that order already. The results in `bench/results/` until 2026-12-28 are from before it.
- **One client only.** Reads in parallel, and reads beside a write, are not measured.
- **No real bucket.** The latency of a commit there is not measured.
- **Not measured:** replay, the load of a workload, and allocations.
- **An upsert does not say that it read the row that it updates.** The span of an `insert` with `on conflict` has no `statement.rows_read` where only the look for a conflict read a row, so `report-fault` counts none.
- **What looks slow, from single runs on a busy machine on 2026-12-28** (load 17 to 31, so only the order of size counts; the scales small and medium):
  - An `or` of two ranges of the key, `dusk-and-dawn`, reads the whole table: 350 times SQLite's time over 5,000 rows, and 10,000 to 19,000 times over 200,000.
  - `max` under a prefix of an index fixed by `=`, `last-night`, reads every row of the prefix: 84 to 115 times, over about 90 rows.
  - The joins `trails-at-post`, 55 and 40 times, `stretch`, 43 and 21, and `open-faults`, which filters on a state, 30 and 13.
  - A `group by` sorted by its sum, `fullest-days`, 32 and 48, and the aggregates without a group, `totals`, 31 and 33.
  - The update of a short range, `repaint`, 21 and 20. `rehouse`, whose update also moves the entries of an index, takes 13 and 4.
  - A read of one row by its key takes 18 to 34 times as long, and a small write 9 to 23 without the store. The ordered `limit 1`, `heaviest`, takes 23 and 16 times as long, because an index fits it.
- **An `update` whose `where` is `id in (select ...)` reads the whole table,** which a draft of `rabbits` showed on 3,000 rows. The workload gives no such statement now. [key-lookups.md](key-lookups.md) has the lookups by the values of a subquery as open.
- **Forms that a workload wanted and s4ql refuses:** a `limit` whose `order by` leaves out columns of the key that `=` fixes. `ranges` names the whole key instead: `order by volume desc, night, number limit 12` under `night = ?` for `order by volume desc, number limit 12`.
