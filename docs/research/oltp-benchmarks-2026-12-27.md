2026-12-27. s4ql at ff41ad2f (`main`), SQLite 3.55.0. Input for a performance baseline and for the index work after it. Public repositories were cloned and read, and nothing was sent to any outside project. No benchmark was run.

# OLTP benchmarks for a performance baseline

Marks: [M] measured here by running statements, [C] read in source code, [D] read in documentation or a paper, [I] inferred. A statement without a mark in the tables on fit is [M] unless the text says otherwise.

## Summary

- **s4ql already runs most of the simple OLTP benchmarks.** YCSB (6 of 6 workloads), SmallBank (6 of 6 transactions), and pgbench (3 of 3 scripts) run with their statements as written, once the tables are declared in s4ql's types. TATP runs 6 of 7 transactions, sysbench 6 of 8 scripts, and TPC-C 2 of 5 transactions, which are 88% of its mix.
- **With rewrites that keep the result, all of these run in full.** What is left without an equivalent is at the edges: `offset`, `group_concat`, and a sleep function.
- **The form that blocks most, and that is worth building, is agreed already:** a `limit` whose `order by` leaves out key columns that `=` pins ([key-lookups.md](../todo/key-lookups.md), rules 1 and 2). It is what refuses Order-Status and Delivery of TPC-C. The other frequent refusals, the comma join and `between`, are spelling.
- **No existing tool fits as it is.** Recommended: a harness of our own in Go, over `database/sql`, that sends the same seeded operations to s4ql and to plain SQLite.
- **Adopt first:** a workload in the shape of TATP, then one derived from TPC-C, then sysbench's scripts as single-shape measurements.
- **Pin counts, not times.** Rows read, lookups, sorts, S3 requests, and commit bytes are exact and can be asserted in CI. Times are taken on the idle Mac Mini only.

## How the fit was checked

About 240 statements, taken from the benchmarks below, were run through s4ql at ff41ad2f on the in-memory store, with small literals in place of the parameters and with tables of a few rows. A second small test counted the S3 requests of a commit against the fake S3 server of `internal/store/s3test`. Both ran for under a second through `go test -overlay`, so nothing was written to the checkout. They show what is accepted, which access is chosen, and how many rows are read. They say nothing about speed, and results were not compared with SQLite's.

"As written" means the text of the statement, with these adaptations of the tables and the program, which every benchmark needs:

| Adaptation | Reason in s4ql | A purist's objection |
| --- | --- | --- |
| `varchar`, `char`, `decimal`, `timestamp` become `text`, `integer`, `real` | Exact types only | Money in `real` is not exact. Integer cents are, but change the arithmetic. Padding of `char` is lost, so rows are smaller unless the generator fills them |
| `strict, without rowid`, and a primary key on every table | The only kind of table | History tables have no key in pgbench and TPC-C. A made-up key adds bytes and an ordered insert |
| No autoincrement; the client makes the ID, or a `default` does with `returning` | No generated integer keys | The insert is no longer at the end of the table if the ID is random |
| `begin` and `commit` through `sql.Tx` | Transactions as text are refused | None; most drivers do so |

## Candidates

### Ranked by fit and use

"Today" counts transactions, scripts, or workloads whose every statement is accepted as written.

| Benchmark | Measures | Tables | Today | After rewrites |
| --- | --- | --- | --- | --- |
| YCSB A to F | Single-row reads, updates, inserts, short scans, under a skewed choice of keys | 1, with 10 text fields | 6 of 6 | 6 of 6 |
| SmallBank | Short transactions over two or three rows; made to show anomalies of isolation | 3 | 6 of 6 | 6 of 6 |
| pgbench (`tpcb-like`, `simple-update`, `select-only`) | Small write transactions with a hot row | 4 | 3 of 3 | 3 of 3 |
| TATP | Telecom lookups: 80% reads, short keys, a secondary key, some calls that fail by design | 4 | 6 of 7 (90% of the mix) | 7 of 7 |
| sysbench `oltp_*` | One shape of statement at a time, or a fixed mixture | 1 or more, alike, with one secondary index | 6 of 8 | 8 of 8 |
| TPC-C | Order entry: long write transactions over many tables | 9 | 2 of 5 (88% of the mix) | 5 of 5 |
| LinkBench | A social graph: lists of edges in time order | 3 | Not counted: it needs an upsert and an `order by` changed throughout | 10 of 10, at offset 0 only |

The rest of BenchBase:

| Benchmark | Today | After rewrites | Note |
| --- | --- | --- | --- |
| Voter | 1 of 1 | 1 of 1 | Its views are refused; the transaction does not need them |
| SIBench | 1 of 2 | 2 of 2 | `order by value limit 1` can tie, and reads and sorts the whole table |
| Twitter | 2 of 5 | 5 of 5 | The refused ones include `GetUserTweets`, 90% of the weight |
| Epinions | 6 of 9 | 9 of 9 | Comma joins, ties under `limit` |
| Wikipedia | 2 of 5 | 5 of 5 | Comma joins, `limit 1` without an order, generated keys |
| SEATS | 2 of 6 [I] | 6 of 6 [I] | Representative statements tried, not all |
| AuctionMark | Not counted | All forms tried have a rewrite | Representative statements tried, not all |
| ResourceStresser | Runs without `SLEEP` | The same | SQLite has no `SLEEP` either, and BenchBase's SQLite dialect drops it [C] |

### Sources, licenses, and SQLite

The repository of s4ql is under the MIT license. The column "Reuse" is a reading of the license texts, not legal advice.

| Benchmark or tool | Read at | License | Language and driver | On SQLite | Reuse in this repository |
| --- | --- | --- | --- | --- | --- |
| [BenchBase](https://github.com/cmu-db/benchbase) | 33c00473, 2025-12-13 | Apache-2.0 | Java, JDBC | Yes: configurations for 19 benchmarks in `config/sqlite/`, one terminal, "SQLITE only supports one writer thread" | SQL may be copied with the notice |
| [YCSB](https://github.com/brianfrankcooper/YCSB) | ae02b31f, 2026-10-20 | Apache-2.0 | Java, JDBC and others | Through JDBC | Yes, with the notice |
| [go-ycsb](https://github.com/pingcap/go-ycsb) | f030f994, 2025-12-31 | Apache-2.0 | Go | Yes, `db/sqlite/db.go`, through mattn's driver | Yes, with the notice |
| [go-tpc](https://github.com/pingcap/go-tpc) | 24ca1715, 2026-11-21 | Apache-2.0 | Go, `database/sql` | No, MySQL and PostgreSQL | Yes, with the notice; also bound by the TPC's rules on names |
| [py-tpcc](https://github.com/apavlo/py-tpcc) | db36d72d, 2023-03-20 | MIT-style header | Python | Yes, `sqlitedriver.py` | Yes, with the notice |
| [sysbench](https://github.com/akopytov/sysbench) | 3ceba0b1, 2025-03-09 | GPL-2.0 | C and Lua | No, only MySQL and PostgreSQL drivers | Do not copy code; write our own statements of the same shape |
| [sysbench-tpcc](https://github.com/Percona-Lab/sysbench-tpcc) | f110afa8, 2025-07-03 | Apache-2.0 | Lua on sysbench | No | Not needed |
| [pgbench](https://github.com/postgres/postgres/blob/master/src/bin/pgbench/pgbench.c) | 9a96fa1f, 2026-12-27 | PostgreSQL License | C, libpq | No | Yes, with the notice |
| [LinkBench](https://github.com/facebookarchive/linkbench) | ac67d54b, 2015-12-11, archived | Apache-2.0 | Java, MySQL | No | Yes, with the notice |
| [TATP](https://tatpbenchmark.sourceforge.net/) | The site | Common Public License 1.0 | Not read | Yes, in the [SQLite paper](https://www.vldb.org/pvldb/vol15/p3535-gaffney.pdf) and in Turso's harness | Write our own statements, or take BenchBase's |
| [Turso `perf/`](https://github.com/tursodatabase/turso) | c1021adc, 2026-12-25 | MIT; its TATP keeps the CPL text | Rust, C | Yes, it compares itself with SQLite | Method only |
| [CockroachDB `pkg/workload`](https://github.com/cockroachdb/cockroach) | 11147ab5, 2026-12-02 | CockroachDB Software License | Go, pgx | No | No: neither copy nor build on it |
| [SQLite `speedtest1.c`, `kvtest.c`](https://github.com/sqlite/sqlite) | 8a76202d, 2026-12-27 | Public domain | C, SQLite's API | It is SQLite's own | Freely |

Where the SQL is:

- **BenchBase:** `src/main/java/com/oltpbenchmark/benchmarks/<name>/procedures/*.java`, and the tables and dialects in `src/main/resources/benchmarks/<name>/`.
- **YCSB:** `jdbc/src/main/java/site/ycsb/db/flavors/DefaultDBFlavor.java`, and the mixtures in `workloads/`.
- **sysbench:** `src/lua/oltp_common.lua`.
- **pgbench:** `builtin_script` in `pgbench.c`.
- **LinkBench:** `LinkStoreMysql.java`, and the tables in `README.md`.
- **go-tpc:** `tpcc/*.go`; its `check.go` has the consistency checks of the specification.

### Considered and set aside

- **TPC-E.** The specification (v1.14.0) gives ten transactions in the mix and two beside it as frames of pseudo-code, not as SQL, and its data comes from EGen, under the TPC's own license [D]. Broker-Volume, Market-Watch, and Security-Detail need joins over many tables. It is not assessed by statement.
- **TPC-B.** Obsolete since 1995 ([tpc.org/tpcb](https://www.tpc.org/tpcb/)). pgbench's default script is loosely based on it.
- **TPC-H, SSB, TPC-DS, CH-benCHmark, ClickBench, JOB.** Analytic. They measure scans and large joins, and would test aggregates, not lookups. Out for an OLTP baseline.
- **BenchBase's hyadapt, otmetrics, noop, templated.** Analytic, narrow, or empty.

### What comparable systems publish

| System | What was found |
| --- | --- |
| SQLite | `speedtest1` under cachegrind, counted in CPU cycles: "repeatable to 7 or more significant digits", where wall-clock time is "scarcely repeatable beyond one significant digit". It leaves I/O out. [cpu.html](https://www.sqlite.org/cpu.html) [D] |
| Turso | TATP, TPC-C, Mobibench, and others against SQLite, in `perf/` [C] |
| mvSQLite | All YCSB workloads with go-ycsb, a million rows, 200 seconds each, against rqlite: throughput and tail latency. [Post](https://su3.io/posts/mvsqlite-bench-20220930) [D] |
| dqlite | A tool of its own: `insert or replace` by key and `select` by key, writes only or half and half. [`benchmark/worker.go`](https://github.com/canonical/go-dqlite/blob/HEAD/benchmark/worker.go) [C] |
| LiteFS | One figure: FUSE limits writes to about 100 transactions a second. [FAQ](https://www.fly.io/docs/litefs/faq) [D] |
| rqlite | A range, 10 to hundreds of requests a second, without a method; batching gains about two orders of magnitude. [Performance](https://rqlite.io/docs/guides/performance/) [D] |
| Cloudflare D1 | [Comparisons](https://blog.cloudflare.com/d1-turning-it-up-to-11/) with its own earlier version. No standard benchmark found [D] |
| Neon | A guide that measures [cold and warm latency apart](https://neon.com/docs/guides/benchmarking-latency). ClickHouse's [PostgresBench](https://clickhouse.com/blog/postgresbench) runs pgbench over managed PostgreSQL, 256 clients for 10 minutes [D] |
| DuckDB | TPC-H and LDBC data, with the note that the results "do not constitute official TPC or LDBC benchmark results". [Guide](https://duckdb.org/docs/2.0/guides/performance/benchmarks.html) [D] |
| go-sqlite-bench | Compares Go drivers for SQLite on bulk inserts and full reads of a blog's tables. Unlicense. [Repository](https://github.com/cvilsmeier/go-sqlite-bench) [D] |

The [SQLite paper of 2022](https://www.vldb.org/pvldb/vol15/p3535-gaffney.pdf) (Gaffney and others, PVLDB 15) chose TATP, whose transactions it calls "better suited for modeling a SQLite workload than the more complex TPC-C".

## Fit, statement by statement

### YCSB: 6 of 6 as written

| Statement | Workloads | s4ql |
| --- | --- | --- |
| `select * from usertable where ycsb_key = ?` | A, B, C, D, F | As written, one row by the key |
| `update usertable set field0 = ? where ycsb_key = ?` | A, B, F | As written |
| `insert into usertable (...) values (...)` | D, E, loading | As written |
| `select * from usertable where ycsb_key >= ? order by ycsb_key limit ?` | E | As written, order delivered, rows read equal to the limit |

The mixtures are A 50% reads and 50% updates, B 95 and 5, C reads only, D 95% reads of the latest and 5% inserts, E 95% scans of up to 100 rows and 5% inserts, F 50% reads and 50% read-modify-write.

go-ycsb's SQLite driver differs, and is refused in two places: its scan has no `order by`, and it inserts with `insert or ignore`. It also sends `[]byte` values, which s4ql stores only in `blob` columns. Its workload files are not the canonical ones either: a uniform choice of keys, and scans of one row [C].

### SmallBank: 6 of 6 as written

Balance, DepositChecking, TransactSavings, Amalgamate, WriteCheck, and SendPayment consist of a lookup of the customer by name through an index, then reads and updates by the key. BenchBase gives SendPayment 25% and each of the others 15% [C]. It was made to show the anomalies of snapshot isolation. With one writer there are none to show, so for s4ql it is a small mixture of reads and writes, much like pgbench.

### pgbench: 3 of 3 as written

`tpcb-like` is three updates by key, one select by key, and one insert into the history; `simple-update` leaves out the teller and the branch; `select-only` is the one select. The history table needs a key, for example `id text primary key default (hex(randomblob(16)))`. Contention on the branch row, its main feature, does not exist with one writer: writers wait for each other in any case.

### TATP: 6 of 7 as written, 7 of 7 after one rewrite

| Transaction | Share | s4ql |
| --- | --- | --- |
| GetSubscriberData | 35% | As written |
| GetAccessData | 35% | As written |
| GetNewDestination | 10% | Refused for its comma join |
| UpdateLocation | 14% | As written, lookup by the unique `sub_nbr` |
| UpdateSubscriberData | 2% | As written |
| InsertCallForwarding | 2% | As written; key and foreign key failures are errors, as in SQLite |
| DeleteCallForwarding | 2% | As written |

The rewrite, which gives the same rows:

```sql
select cf.numberx
from special_facility as sf
  join call_forwarding as cf on cf.s_id = sf.s_id and cf.sf_type = sf.sf_type
where sf.s_id = ? and sf.sf_type = ? and sf.is_active = 1
  and cf.start_time <= ? and cf.end_time > ?
```

Objection: the specification gives the text of the statement. The join is the same one, so little is lost.

InsertCallForwarding is expected to fail in about two thirds of its calls [D, Turso's README], so a harness counts those failures as results, not as errors.

### sysbench: 6 of 8 as written, 8 of 8 after `between` is spelled out

With `--auto-inc=off`, so that the client gives the IDs.

| Script | s4ql |
| --- | --- |
| `oltp_point_select`, `oltp_insert`, `oltp_delete`, `oltp_update_index`, `oltp_update_non_index`, `oltp_write_only` | As written |
| `oltp_read_only`, `oltp_read_write` | Refused for `between`; run with `id >= ? and id <= ?`, which means the same |
| `select_random_points` | Runs, by `in` lookups of the index |
| `bulk_insert` | Runs |
| `select_random_ranges` | Runs after the rewrite, but an `or` of ranges reads the whole table |

The four range statements are a plain range, `sum(k)`, `order by c`, and `distinct c ... order by c`, each over a range of the key.

### TPC-C: 2 of 5 as written, 5 of 5 after rewrites

BenchBase's text with its SQLite dialect, which drops `for update`.

| Transaction | Share | s4ql | What refuses it |
| --- | --- | --- | --- |
| New-Order | 45% | As written | |
| Payment | 43% | As written; the customer by last name comes in order from its index | |
| Order-Status | 4% | After a rewrite | `where o_w_id = ? and o_d_id = ? and o_c_id = ? order by o_id desc limit 1` "can tie" |
| Delivery | 4% | After a rewrite | `where no_d_id = ? and no_w_id = ? order by no_o_id limit 1` "can tie" |
| Stock-Level | 4% | After a rewrite | The comma join, and the inner parentheses of `count(distinct (s_i_id))` |

The rewrites:

- **Order-Status:** `order by o_w_id, o_d_id, o_id desc limit 1`. **Delivery:** `order by no_w_id, no_d_id, no_o_id limit 1`. The added columns are pinned by `=`, so the result cannot change. Both read one row. Rule 1 of [key-lookups.md](../todo/key-lookups.md) would make the original text run.
- **Delivery, another way:** `min(no_o_id)` runs too, but reads every undelivered order of the district.
- **Stock-Level:** `select count(distinct s_i_id) from order_line join stock on s_w_id = ? and s_i_id = ol_i_id where ...`. It reads a range of order lines and looks each item up by the key.

go-tpc's text needs more: `for update` dropped, which loses nothing with one writer, and `(s_w_id, s_i_id) in (...)` changed to `s_w_id = ? and s_i_id in (...)`, which holds when all items come from one warehouse. For orders with remote items it takes one statement for each warehouse.

Objections: `real` for money is not exact, where the specification asks for decimals; the history table gets a key; and terminals, think times, and keying times are left out. A result can therefore not be called TPC-C ([names](#names-and-licenses)).

### LinkBench: 10 of 10 after rewrites, at offset 0

- `insert ... on duplicate key update` becomes `on conflict (...) do update`.
- The list of edges, half of the mix, needs a full key in its order: `order by time desc, id1, link_type, id2 desc limit ?`. It then comes in order from the index `id1_type`.
- An `offset` other than 0 is refused. Continuing after the last row is the usual replacement, but is another query.
- `addnode` relies on `auto_increment`, so the client gives the ID.

### SQLite's own programs

Of the 32 tests in `speedtest1`'s main set, 14 run as written and about 9 more after rewrites that keep the result; five others run only without their `group_concat`; and the remaining four are refused: `vacuum` (200), a subquery in the result set that uses `rowid` and `and` as a value (320), `pragma integrity_check` (980), and `analyze` (990). This is a classification by reading, partly checked. It measures bulk work: large transactions, full scans, and index builds.

`kvtest` reads blobs by key, which runs. Its update uses an SQL function of its own.

### Transactions, clients, and loading

- **Isolation.** s4ql's write transactions run one at a time, which satisfies the serializable level that TPC-C asks for (specification v5.11.0, 3.4). BenchBase's SQLite configurations are serializable with one terminal, too.
- **Several statements in a transaction** run through `sql.Tx`, with reads between the writes. This covers every benchmark above.
- **Retries.** The tools retry on deadlock and on serialization failures of MySQL and PostgreSQL. One writer has neither. A harness still has to handle a lost lease and a commit whose outcome is unknown, and neither occurs in a run of one instance on a healthy store.
- **Clients.** Only readers scale. More than one writing client measures the queue for the writer. This is the same for SQLite, so a comparison stays fair.
- **Loading.** Inserts of several rows in one transaction run. A commit is one object in the store, so the size of a loading transaction decides both the time and the size of the objects. Loading should be measured apart, and the measured runs should start from a copy of a loaded database.

## What blocks the rest

Counted over the benchmarks above.

| Refused form | Where | Equivalent | What to do [I] |
| --- | --- | --- | --- |
| `limit` where only pinned columns are missing from the `order by` | TPC-C (2 transactions, 8% of its mix), LinkBench | Name the pinned columns | Build: agreed as rule 1, not built on `main` |
| `limit` without any `order by` | Twitter, Wikipedia, go-ycsb | Add an order, or drop `limit 1` where a unique key is pinned | Rules 1 and 2 decide some; the rest stays refused |
| `limit` under an order that ties | SIBench, Epinions, SEATS, AuctionMark | Add the key to the order | Refuse: the answer is not determined |
| Comma join | TATP, TPC-C, Epinions, Wikipedia, SEATS, AuctionMark | `join ... on` | A refusal that names the rewrite |
| `between` | sysbench, AuctionMark, speedtest1 | `>= and <=` | The same |
| `insert or ignore`, `replace` | go-ycsb, dqlite, speedtest1 | `on conflict` | The same |
| Row values in `in` | go-tpc | `=` and `in` | The same |
| Generated integer keys | sysbench by default, Twitter, Wikipedia, LinkBench | IDs from the client | The same |
| `offset` other than 0 | LinkBench | None for a page by number | Leave |
| `group_concat`, `%`, `&`, `vacuum`, `analyze` | speedtest1 | Partly | Leave |

**The smallest set:** with rule 1 alone, TPC-C goes from 2 to 4 of 5 transactions as written, 96% of its mix [I]. Comma joins and `between` as well would bring TATP and sysbench to all, and TPC-C to all but the parentheses in one `count`. They need not be built for a baseline, since the rewrites are exact.

## Method

### How others report

- **Throughput with percentiles, for each kind of transaction.** BenchBase, Turso, and YCSB all report latency percentiles beside throughput.
- **A load that does not wait.** A client that sends its next request only after the last answer hides stalls. Turso's `perf/latency` sends at random arrival times for this reason [C]. For s4ql this matters once latency on a real bucket is measured, not for the first baseline.
- **Long runs, repeated.** pgbench's [documentation](https://www.postgresql.org/docs/current/pgbench.html) says never to believe a test of a few seconds, and to repeat it. The SQLite paper and Turso warm up for 10 seconds and measure for 60, three times, on 10,000, 100,000, and 1,000,000 subscribers.
- **The configuration in full.** A study of SQLite benchmarks found [differences of up to 28 times](https://www.cs.utexas.edu/~vijay/papers/apsys17-sqlite.pdf) from settings that papers often left out: journal mode, `synchronous`, and the size of the log.

### A run on the Mac Mini

- **Alone.** No builder, test, or other work of s4ql; the load of the machine is read before and after, and written down with the result.
- **A fixed number of operations from a fixed seed**, not a fixed time. Both engines then do the same work, and the counts can be compared between runs.
- **From a copy of a loaded database** for each repetition, after a warm-up that is thrown away. Checkpoints and growth then start from the same place.
- **At least 10 repetitions, better 20, alternating between s4ql and SQLite**, or between the old and the new build, so that heat and background work hit both. [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) asks for this, and warns against repeating a run until it is significant.
- **Two sizes:** one that fits in SQLite's page cache and one well beyond it. SQLite's default is about 2 MB (`cache_size = -2000`), and no other setting was found for s4ql's cache, so read the value from an open cache before choosing the sizes.
- **Performance cores.** macOS chooses the cores, and no supported way to pin a process was looked for. A run in the foreground with nothing else beside it is the control there is.

[cache-checkpoints.md](../todo/cache-checkpoints.md) recorded a spread of 15 to 50% on this machine at a load of 17 to 25. That is the reason to wait until it is idle.

### Separating the engine from the store

Four levels, each of which adds one thing:

| Level | Store | What it shows |
| --- | --- | --- |
| 1 | None: a read | Engine and cache. A read sends no request [M] |
| 2 | In-memory store (`internal/store/simstore`) | The write path without a network |
| 3 | Fake S3 over local HTTP (`internal/store/s3test`) | Adds encoding, signing, and HTTP |
| 4 | A real bucket | Latency that a user sees; decided by the network |

A write commit is two requests: a `PUT` of the commit object and a `PUT` of the manifest. The transaction of pgbench's `simple-update` made exactly these two, with 2 changes and 383 bytes, three times out of three, and a transaction of one `select` made none [M]. Renewals of the lease come beside them in the background and depend on time, so a count leaves them out.

So a commit on a real bucket takes at least two round trips to the store, one after the other, and with one writer the commits of a database cannot overlap. **A ratio to SQLite at level 4 says nothing about the engine.** Report levels 1 to 3 as a ratio, and level 4 as latency, with the commits in a second. The telemetry of a commit already splits its time into `duration.spool`, `duration.upload`, `duration.swap`, and `duration.cache`, so the store's part can also be subtracted.

### The SQLite to compare with

- **The same SQLite 3.55.0, in the same process, through `database/sql`.** `mattn/go-sqlite3` v1.14.55, which `internal/sqlite/crosscheck` already uses, bundles 3.55.0. Its compile options were not compared with those of `internal/sqlite`; compare them first, and build both alike or name the difference.
- **WAL, `synchronous = full`, `foreign_keys = on`, and the same `cache_size` and `page_size` as s4ql's cache.** `synchronous = normal` in WAL can lose the last commits on a power failure ([pragma.html](https://www.sqlite.org/pragma.html)), which s4ql's commit does not.
- **The same tables,** `strict, without rowid`, with the same indexes and the same rewritten statements, prepared once.
- **`begin immediate` for write transactions,** and checkpoints at the same number of frames.
- **A second reference with `synchronous = off`** for level 2, where s4ql's authoritative copy is in memory.

On macOS `fsync` does not flush the drive's own cache unless `fullfsync` is on, which it is not by default. Neither side is then as durable as on a Linux server, and a comparison is fair only while both leave it off. The result should say so.

The goal named on 2026-11-24, at most ten times SQLite's time for work without a network ([performance.md](../todo/performance.md)), fits levels 1 and 2.

### Exact counts to pin

These do not depend on time, so a test can assert them, in CI as well:

- **For each statement:** the access and its index, `rows_read`, the rows returned, `in` and join lookups, and whether the order was delivered or sorted. `TestEngine_rowsRead` pins such counts already.
- **For each transaction:** requests to the store by method and object, `commit.bytes`, and `commit.changes`.
- **For each operation:** allocations and bytes from Go's benchmarks. They can vary slightly with the version of Go and with pools, so pin them with a margin [I]. benchstat takes `assume=exact` for metrics without noise.
- **CPU instructions** are what SQLite counts. Cachegrind was not looked into for Apple silicon.

`rows_read` counts an updated row twice, once to find it and once to read it again, so its numbers are not SQLite's.

## Recommendation

### The form: our own harness in Go

| Option | For | Against |
| --- | --- | --- |
| Drive an existing tool through `database/sql` | Its fidelity is not in question | Only go-ycsb and go-tpc are Go. Both need changed statements, so a fork. Neither records exact counts or alternates two engines |
| BenchBase through a wire protocol | Nineteen benchmarks | s4ql has no wire protocol and no JDBC driver |
| Our own in the repository | One generator and one seed for both engines, the counts beside the times, no dependency | We answer for the fidelity, so each workload states its source and every deviation |

Our own is the better fit. The statements are few, and what makes a workload is its data, its mixture, and its choice of keys, which the sources describe. TPC-C's consistency checks double as a check of the harness: they must hold on both engines after a run, and both databases must be equal.

### What to adopt first

1. **TATP's shape.** It is what the SQLite paper and Turso use to measure SQLite. All seven transactions run. It tells the cost of the smallest statement: parsing, choosing an access, one lookup by a key, a secondary key, and a two-table join. Nothing hides overhead here, so it is the strictest test of the goal of ten times.
2. **Order entry derived from TPC-C.** The only candidate with long transactions: New-Order reads and writes many rows in one commit. It shows whether the cost of a commit is spread over its statements, how commits grow, and how ordered lookups with `limit 1`, a join, and `count(distinct)` behave as tables grow.
3. **sysbench's shapes, one at a time.** Point select, range, sum, sorted range, distinct, update of an indexed and of a plain column. When one of the other two moves, this says which shape moved. It is also where index work shows.

YCSB C and E are a cheap addition for comparison with what others publish, but C repeats the point select, and E adds only the ordered scan. SmallBank and pgbench add little with one writer. `speedtest1` is the later choice for bulk work.

### First targets for index work

All seen at ff41ad2f with few rows [M]; the cost at size is inferred.

| Shape | From | Today |
| --- | --- | --- |
| `where a = ? and b = ? order by c limit 1`, key `(a, b, c)` | TPC-C Delivery, Order-Status | Refused; one row read when all key columns are named |
| `min(c)` or `max(c)` with `a` and `b` pinned | TPC-C, `kvtest`, AuctionMark | Reads every row of the prefix, or the whole table without one |
| `where id >= ? and id <= ? order by c` | sysbench | Reads the range and sorts whole rows ([performance.md](../todo/performance.md) has three known costs of the sort) |
| `where k >= ? and k <= ? or k >= ? and k <= ?` | sysbench `select_random_ranges` | Reads the whole table, though `k` has an index |
| `count(distinct ...)` over a range and a join | TPC-C Stock-Level | One lookup for each order line |
| `order by f_depart_time desc, f_id limit n` with an index on `f_depart_time` | SEATS | Reads and sorts the whole table; with `f_id desc` the index gives the order |
| `where item = ? and user = ?` with the key starting at another column | AuctionMark | Reads the whole table: an index is missing in the benchmark's own schema |

### Names and licenses

- **TPC-C.** The TPC's [policies](https://www.tpc.org/TPC_Documents_Current_Versions/pdf/Policies_v6.20.pdf) (v6.20, 8.1.4 and 8.1.5) ask that derived work put "Derived from" before the name, not use tpmC, get written permission to use the name of the benchmark, and carry this text: "This workload is derived from the <…> Benchmark and is not comparable to published <…> results, as this implementation does not comply with all requirements of the <…> Benchmark". Simplest is to call the workload "order entry" and name the source in its documentation with that text. HammerDB calls its own TPROC-C.
- **TATP.** The original is under the Common Public License. Write the statements from the shape, or take BenchBase's with the Apache notice.
- **sysbench.** GPL-2.0. Write our own statements and generator, and copy nothing.

If numbers are published, permission for the name TPC-C and the wording are questions for Markus.

## What could not be established

- **Any speed.** Nothing was timed.
- **The cost at size.** The accesses were seen on tables of a few rows. s4ql chooses by fixed rules without statistics, so the access should be the same at size [I].
- **Equality with SQLite** for these statements. Only acceptance was checked.
- **The specification of TATP itself.** The download gave an empty file. The mix and tables are from BenchBase, Turso's README, and the site.
- **The paper on SmallBank** (Alomari and others, ICDE 2008) was not read; the workload is BenchBase's.
- **TPC-E by statement,** and all statements of SEATS and AuctionMark.
- **Standard benchmark results from LiteFS, rqlite, dqlite, or D1 themselves.** None were found, which does not show that there are none.
- **Whether the branch `answers-3` changes the rule on `limit`.** It was not read.
- **The legal side.** The readings of the CPL and of the TPC's policies are a layman's.
