# Grouping in other engines, and how s4ql's grouping operator should hold its groups

Date: 2026-12-16. Tags: **[V]** = read in a primary source in this run (documentation, source code, release notes, or the project's own blog), or measured. **[I]** = inferred from what was read. **[U]** = not confirmed.

Question 3 of [aggregates-2026-12-08.md](aggregates-2026-12-08.md): how does s4ql's grouping operator hold its groups? The options are (a) stream over rows that the cache's SQLite delivers sorted by the `group by` columns, hold one group, and refuse the forms that need every group at once until a memory limit exists, (b) a hash table in Go with a memory limit built now, and (c) a hash table in Go without a limit for now. This note builds on [memory-bounds.md](memory-bounds.md), which has the memory budgets, defaults, and spilling of each engine, and does not repeat them. Where this note relies on a claim from it, the claim was checked again here.

Sources were read at these commits: SQLite in the vendored amalgamation `internal/sqlite/c/sqlite3.c` (3.54.1), go-mysql-server `361aadcc9`, Turso `a7f93c511`, CockroachDB `11147ab57`, DuckDB `bbd8f5568`, DataFusion `b1556e760`. The measurements used the Homebrew `sqlite3` shell 3.55.0, with s4ql's defaults of `temp_store` and `cache_size`.

## Short answer

- **Every engine that groups rows in bounded memory does it by sorting at the bound.** SQLite and its Rust rewrite only sort. PostgreSQL before version 13 picked the sort whenever a hash table might not fit. CockroachDB's disk-backed hash aggregator falls back to "the external sort + ordered aggregator". DataFusion spills by sorting the groups and merging them in a streaming aggregate. Option a is the spill path of these engines, with the cache's sorter as the external sort.
- **Every engine that has a hash table added the bound or the spill afterwards, because the table grew without one.** PostgreSQL 7.4 to 12, CockroachDB before v21.1, DuckDB before 0.9.0. go-mysql-server still has no spill, and its hash table merges groups whose keys share a 64-bit hash.
- **No engine refuses `order by` an aggregate or `group by` an expression.** Each runs a second sort, which spills where the first one does. Here the evidence speaks against one part of option a: refusing these forms is not what anyone does, and it is not needed, because the cache can sort the finished group rows as SQLite does.
- **A further option, d, is feasible in this codebase:** stream the groups as in a, and put the finished group rows, or the rows with their computed `group by` or `order by` values, through a temporary table of the cache that SQLite sorts and spills, as `Tx.KeysBy` already does for the keys of an update. Nothing is held in Go but one group and one row. The application's SQL never runs in SQLite: only s4ql's own statements over values that the Go evaluator computed. Two things must be built for it: a temporary table on the reader's connection, which refuses one under `query_only` today, and a decision on what a full disk during the sort does.
- **Recommendation:** a now, with d as the way to lift its refusals, not a memory limit and not a hash table. See [Recommendation](#recommendation-for-s4ql).

## Comparison

| Engine | How it groups | How it chooses | `order by` an aggregate | `group by` an expression | Bound on grouping |
| --- | --- | --- | --- | --- | --- |
| SQLite 3.54.1 | Sort and stream only | Rows already in group order (an index) skip the sort | A second sorter; with `limit`, only limit + offset rows kept | Sorter on the expression's value | Sorter spills to a temporary file |
| Turso (Limbo) | Sort and stream only, as SQLite | The same | Sorter | Sorter | External sort since 0.1.3 |
| PostgreSQL | Hash (`HashAggregate`) or sort (`GroupAggregate`), also mixed | Cost; hash only if estimated to fit, until 13 | Sort node; top-N heapsort under `limit` since 8.3 | Either | `work_mem` × `hash_mem_multiplier`; hash spills since 13 |
| MySQL 8.4 | Index scan (loose or tight), else an internal temporary table | Index preconditions | Filesort over the temporary table | Temporary table | Temporary table goes to disk at `tmp_table_size` |
| DuckDB | Hash; perfect hash for small integer ranges; partitioned aggregate for single-value partitions | Statistics and partition info | Order or Top-N operator over the result | Hash | Spills since 0.9.0 |
| CockroachDB | Ordered (streaming) or hash | Hash unless every group column is in the input's order | Sort or top-k over the result | Hash | Hash spills since v21.1, falling back to external sort + ordered aggregator |
| DataFusion | Hash; clustered (streaming) when the input is ordered; grouped top-k | Input ordering | Sort, or grouped top-k | Hash | Spill: sort groups, write runs, merge into a streaming aggregate |
| ClickHouse | Hash; in order of the sorting key when `optimize_aggregation_in_order` is set | Setting | Sort over the result | Hash | External group by above a threshold |
| go-mysql-server | Hash on a `uint64` of the key, no equality check | Always | Sort of every row in memory | Hash | Error if `MAX_MEMORY` is set; no spill |
| chai | Sort through a temporary tree, then stream | Always | Temporary tree | Temporary tree | The tree spills to its Pebble store |

## Per engine

### SQLite 3.54.1

- **Algorithm.** [V `sqlite3.c` 158240-158255, [select.c](https://github.com/sqlite/sqlite/blob/b0bd9841a/src/select.c)] "If the optimizer is able to deliver rows in group by order so we do not have to sort." Otherwise: "Rows are coming out in undetermined order. We have to push each row into a sorting index, terminate the first loop, then loop over the sorting index in order to get the output in sorted order". There is no hash aggregation in the source. [I]
- **Plans.** [V, measured with `explain query plan` on `t(k integer primary key, a, b, v)` with an index on `a`]

  | Statement | Plan |
  | --- | --- |
  | `group by a` | `SCAN t USING COVERING INDEX ta`, no sorter |
  | `group by b` | `USE TEMP B-TREE FOR GROUP BY` |
  | `group by a+1` | `USE TEMP B-TREE FOR GROUP BY`, also over the index on `a` |
  | `group by a order by count(*) desc limit 10` | index, then `USE TEMP B-TREE FOR ORDER BY` |
  | `group by b order by count(*) desc` | a sorter for the groups, and a second for the order |
  | `count(distinct v) ... group by a` | `USE TEMP B-TREE FOR count(DISTINCT)` |

- **Top-N.** [V `sqlite3.c` `pushOntoSorter`, 150286-150400] Under a `limit`, the sorter keeps at most limit + offset records: when it already has that many, it deletes the largest after inserting a smaller one.
- **Memory measured** [V], a table of 1,000,000 rows with a 90-byte text `v` and a unique integer `b`, so a million groups, peak of "Memory Used" from `.stats`, and "Temporary data spilled to disk":

  | Statement | Peak, `temp_store` file | Spilled | Peak, `temp_store = memory` |
  | --- | --- | --- | --- |
  | `select b, count(*) from t group by b order by count(*) desc, b limit 10` | 4.7 MB | 6.0 MB | 34.6 MB |
  | `select b, count(*) from t group by b order by count(*) desc, b` | 6.7 MB | 12.9 MB | 34.5 MB |
  | `select v, count(*) from t group by v order by count(*) desc, v` | 6.9 MB | 378 MB | 114.5 MB |
  | `select v\|\|'x', count(*) from t group by v\|\|'x'` | 5.1 MB | 376 MB | 226.5 MB |
  | `select a, count(*) from t group by a order by count(*) desc, a` (1,000 groups, by the index) | 2.6 MB | 0 | 2.6 MB |

  So SQLite runs both forms that option a would refuse in a few megabytes, by spilling. This agrees with memory-bounds.md's 4.9 MB for a plain `group by` over a million rows.

### Turso (Limbo, the Rust rewrite of SQLite)

- [V [core/translate/group_by.rs](https://github.com/tursodatabase/turso/blob/a7f93c511/core/translate/group_by.rs)] "Source of rows for the GROUP BY operation - either a sorter or the main loop itself, incase the rows are already sorted in GROUP BY required order". It compares each row's group values with the previous row's to find the end of a group, as SQLite does. No hash aggregation was found [I].
- [V in memory-bounds.md, not rechecked here: [CHANGELOG.md](https://github.com/tursodatabase/turso/blob/main/CHANGELOG.md)] External sorting arrived in 0.1.3, so the sorter that grouping uses spills from then on. A rewrite that started from nothing chose SQLite's design for grouping, and added the spill to the sorter, not a hash table.

### PostgreSQL

- **Both algorithms, chosen by cost.** [V [runtime-config-query](https://www.postgresql.org/docs/current/runtime-config-query.html)] `enable_hashagg` "Enables or disables the query planner's use of hashed aggregation plan types". The page does not describe the cost model; that the choice is by estimated cost is [I] from the enable flags being "a crude method of influencing the query plans chosen by the query optimizer".
- **History: sort only, then hash only when it fits, then hash that spills.** [V [7.4 release notes](https://www.postgresql.org/docs/release/7.4.0/)] "In previous releases, rows to be grouped had to be sorted first. The 7.4 code can do GROUP BY without sorting, by accumulating results into a hash table with one entry per group. It will still use the sort technique, however, if the hash table is estimated to be too large to fit in sort_mem." [V [13 release notes](https://www.postgresql.org/docs/13/release-13.html)] "Previously, hash aggregation was avoided if it was expected to use more than work_mem memory. Now, a hash aggregation plan can be chosen despite that. The hash table will be spilled to disk if it exceeds work_mem times hash_mem_multiplier." The reason: "the old behavior, in which once hash aggregation had been chosen, the hash table would be kept in memory no matter how large it got — which could be very large if the planner had misestimated."
- **Lesson.** From 2003 to 2020, PostgreSQL's bound on grouping was the sort, and the hash table's bound was an estimate made before the query ran. The estimate was wrong often enough that the hash table had to learn to spill. s4ql has no planner statistics, so a hash table in s4ql could not even make the estimate. [I]
- **`order by` an aggregate.** [V [8.3 release notes](https://www.postgresql.org/docs/release/8.3.0/)] "ORDER BY ... LIMIT can be done without sorting ... by sequentially scanning the table and tracking just the 'top N' candidate rows, rather than performing a full sort of the entire table." Without a `limit`, a sort node over the aggregate's output, bounded by `work_mem` like any sort ([memory-bounds.md](memory-bounds.md), `tuplesort.c`). [I] that the sort node is what the planner places there.

### MySQL 8.4 and InnoDB

- **Algorithm.** [V [GROUP BY optimization](https://dev.mysql.com/doc/refman/8.4/en/group-by-optimization.html)] "The most general way to satisfy a GROUP BY clause is to scan the whole table and create a new temporary table where all rows from each group are consecutive, and then use this temporary table to discover groups and apply aggregate functions". With an ordered index on the group columns, a Loose or Tight Index Scan avoids the temporary table. How the temporary table finds a group's row (a hash or a b-tree index on the group key) is not said in the documentation [U].
- **`order by` an aggregate.** [V [internal temporary tables](https://dev.mysql.com/doc/refman/8.4/en/internal-temporary-tables.html)] A temporary table is used for "statements that contain an ORDER BY clause and a different GROUP BY clause". The temporary table becomes an on-disk InnoDB table at `tmp_table_size` (memory-bounds.md, rechecked on the same page).
- **History.** [V [MySQL blog](https://dev.mysql.com/blog-archive/removal-of-implicit-and-explicit-sorting-for-group-by/), [WL#8693](https://dev.mysql.com/worklog/task/?id=8693)] MySQL used to sort the result of a `GROUP BY` implicitly, and 8.0 removed that, and the `GROUP BY ... ASC/DESC` syntax (deprecated in 8.0.12). Applications that had relied on the order of the groups got another order. A lesson for s4ql's rule on row order: the order of groups without an `order by` is part of what a caller sees. [I]

### DuckDB

- **Hash only, with spilling.** [V [external aggregation post](https://duckdb.org/2024/03/29/external-aggregation.html)] Thread-local pre-aggregation, then partition-wise aggregation; "Since the 0.9.0 release, DuckDB's fully parallel aggregate hash table can efficiently aggregate over many more groups than fit in memory."
- **Other operators.** [V [src/execution/operator/aggregate](https://github.com/duckdb/duckdb/tree/bbd8f5568/src/execution/operator/aggregate), [plan_aggregate.cpp](https://github.com/duckdb/duckdb/blob/bbd8f5568/src/execution/physical_plan/plan_aggregate.cpp)] A perfect hash aggregate for small integer ranges known from statistics, and since 2024-09 (commit `29f4f3659`, "Add dummy operator for partitioned aggregate") a partitioned aggregate, used only when the source's partitions each hold one value of the group columns, and not for distinct aggregates. No aggregate over input sorted by the group columns was found [I].
- **History.** [V, as memory-bounds.md] Out-of-memory error for large group-by hash tables before 0.9.0 (2023).

### CockroachDB

- **Both, chosen by the input's order.** [V [execagg/base.go](https://github.com/cockroachdb/cockroach/blob/11147ab57/pkg/sql/execinfra/execagg/base.go)] `NeedHashAggregator` returns true as soon as one group column is not among the `OrderedGroupCols` of the input. [V [ordered_aggregator.go](https://github.com/cockroachdb/cockroach/blob/11147ab57/pkg/sql/colexec/ordered_aggregator.go)] "an aggregator that performs arbitrary aggregations on input ordered by a set of grouping columns". [V [hash_aggregator.go](https://github.com/cockroachdb/cockroach/blob/11147ab57/pkg/sql/colexec/hash_aggregator.go)] "The output row ordering of this operator is arbitrary."
- **The spill is a sort.** [V [colexecdisk/external_hash_aggregator.go](https://github.com/cockroachdb/cockroach/blob/11147ab57/pkg/sql/colexec/colexecdisk/external_hash_aggregator.go)] "It uses the in-memory hash aggregator as the 'main' strategy for the hash-based partitioner and the external sort + ordered aggregator as the 'fallback'."
- **History.** [V commit [5724df5ba](https://github.com/cockroachdb/cockroach/commit/5724df5ba), 2020-12-11, "colexec: add the disk-spilling to the hash aggregator"] This settles the [U] in memory-bounds.md: the hash aggregator of the vectorized engine could not spill before this commit, so before v21.1 [I from the date]. Before it, a hash aggregation over too many groups failed with "memory budget exceeded".

### DataFusion (Apache Arrow, Rust)

- **Hash, streaming for ordered input, grouped top-k.** [V [aggregates/](https://github.com/apache/datafusion/tree/b1556e760/datafusion/physical-plan/src/aggregates)] `hash_stream.rs`: "2-stage hash aggregation". `clustered_single_stream.rs`: "If the input is ordered by `k` ... Completed groups can be emitted as soon as the next group is observed. Thus, only the current group remains active". `grouped_topk_stream.rs`: "A memory-conscious aggregation implementation that limits group buckets to a fixed number", for `order by` an aggregate with a `limit` [I that this is its use, from the name and the comment].
- **The spill is a sort.** [V [spill.rs](https://github.com/apache/datafusion/blob/b1556e760/datafusion/physical-plan/src/aggregates/spill.rs)] "Each spill event drains all currently buffered groups as intermediate state ..., sorts them by the full group key, and writes them to one spill file. After the original input ends, all files are merged and replayed through a [`ClusteredFinalAggregateStream`]", the streaming aggregate.

### ClickHouse

- [V [GROUP BY](https://clickhouse.com/docs/sql-reference/statements/select/group-by)] Hash aggregation, "dumping temporary data to the disk to restrict memory usage during GROUP BY" above `max_bytes_before_external_group_by`, and "The aggregation can be performed more effectively, if a table is sorted by some key", switched on by `optimize_aggregation_in_order`, which "reduces memory use" but "can slow some queries down". Spilling by default from 25.1 is in memory-bounds.md.

### go-mysql-server (Dolt)

- **Hash on a 64-bit key, no equality check.** [V [sql/rowexec/agg.go](https://github.com/dolthub/go-mysql-server/blob/361aadcc9/sql/rowexec/agg.go), [sql/cache.go](https://github.com/dolthub/go-mysql-server/blob/361aadcc9/sql/cache.go)] `groupByGroupingIter.groupingKey` returns `hash.HashOf(...)`, a `uint64`, and the groups live in a `map[uint64]interface{}`. Two different group keys with the same hash share one group [I: no comparison of the values was found]. The groups come out in the order in which each was first seen.
- **Bound.** [V `historyCache.Put`] `ErrNoMemoryAvailable` when `MAX_MEMORY` is set and the heap is over it; nothing otherwise, and no spill (memory-bounds.md, rechecked). No ordered or streaming grouping was found [I].
- **Lesson.** The one pure-Go engine with a hash table chose speed over two things s4ql treats as the point: exact results (a collision silently merges groups) and a bound.

### chai (formerly genji), a pure-Go embedded engine

- [V via memory-bounds.md, [temp_tree_sort.go](https://github.com/chaisql/chai/blob/e53516f/internal/stream/rows/temp_tree_sort.go#L23-L24)] "It creates a temporary index and uses it to sort the stream"; GROUP BY sorts through such a tree, which spills into its Pebble store above 512 KB. This is option d's shape in another engine: the store's own sorted structure, not memory, holds what grouping needs.

## Lessons

1. **The sort is the bounded path.** Where an engine is bounded, grouping that does not fit is a sort followed by a streaming aggregate. The engines that start with a hash table reach a sort when the table is full. s4ql gets the sort from the cache, already spilling, and already trusted for `order by` of columns.
2. **Hash tables arrive unbounded, and the bound comes years later.** PostgreSQL (17 years), CockroachDB, DuckDB, and go-mysql-server, which has none still. Option c repeats the first half of that history; option b is the second half, as new code whose count of bytes can be wrong.
3. **Nobody refuses the forms.** `order by` an aggregate and `group by` an expression run in every engine through a second sort, or a heap under a `limit`. A refusal is a choice that s4ql may make while building, but it is not an end state.
4. **A hash table's order is arbitrary.** CockroachDB says so; go-mysql-server gives first-seen order; MySQL's change of the order of groups broke applications. A sorted stream gives the groups in key order, forward or backward, which is what SQLite gives, and fits the rule on row order of [the spec](../spec.md) without a new rule.
5. **Exactness costs something in a hash table.** go-mysql-server keys groups by a hash alone. An exact hash table in s4ql must hash and compare values as SQLite compares them (`0.0` and `-0.0` are one group, as they compare equal), which is new code to check. A sorted stream compares neighbours with the comparison s4ql already has. [I]

## A further option: d, stream and spool to the cache's sorter

**What it is.** Group as in option a. For the forms that a ordered scan cannot serve, write rows to a temporary table of the cache and let SQLite sort them:

- **`order by` an aggregate.** Each finished group row, its aggregate values as computed in Go, and a sequence number in group order, goes into a temporary table. After the last group, the rows are read back in the `order by` of the statement, then the sequence number, so the order is total, and ties fall in group order forward or backward.
- **`group by` an expression.** Each row that passes the `where`, with the value of each `group by` expression computed by the Go evaluator, goes into a temporary table, and is read back sorted by those values and the primary key, into the same streaming operator.
- **Sorting by a computed expression** (`sortRows` today, which holds every row in Go): the same, with the sort keys computed in Go.

**Does the codebase allow it?**

- **There is a precedent in a write transaction.** [V `internal/core/tx.go`, `Tx.KeysBy` and `createKeyTable`] A set of [Tx.KeysBy] is a `strict` temporary table with typed columns; `KeySet.numbered` fills a second table with `row_number() over (order by ...)` and `numberedAfter` reads one row at a time with a statement that has ended before the row is given, also with `conn.unlimited` for records longer than the length limit. Option d needs the same with columns for any value of the result, not only keys of one table.
- **A read transaction cannot do it today.** [V `internal/core/read.go`:57, `sqlite3.c` 100544-100548, measured] A reader's connection runs `pragma query_only = on`, and SQLite then refuses a temporary table: `create temp table x(a any) strict` gave "attempt to write a readonly database". So a read needs a connection or file of its own for the spool, or `query_only` lifted for the `temp` schema, which SQLite does not offer [I]. A connection to the empty file name is one way: "a new temporary file is created to hold the database", "parts of a temporary database might be flushed to disk", and it is "automatically deleted when the connection that created them closes" ([V inmemorydb.html](https://sqlite.org/inmemorydb.html)).
- **The spec allows it.** [V [spec.md](../spec.md)] "SQLite does not run the application's SQL." The statements are s4ql's own, fixed in shape (create, insert values, select ordered by columns), over values that the Go evaluator computed, as `KeySet` and the ordered scan already are. No expression of the application runs in SQLite.
- **Memory.** One group and one row in Go; the spool's page cache is 2000 KiB per temporary table (memory-bounds.md), and SQLite spills past it.
- **A full disk.** [V memory-bounds.md, `classify` and `tx.fail`] In a write transaction, `SQLITE_FULL` in the cache stops the instance. A spool on a connection of its own could fail only the statement, with new code that classifies its errors apart [I]. This must be decided before d is built.

**Correctness and checking.**

- The grouping and the aggregates stay in Go, so the oracle stays independent for them, as decided on 2026-12-08.
- The order comes from SQLite's comparator, as it does today for every `order by` of columns. The oracle shares that comparator, so a fault in it would not show; this trust already exists and d does not widen its kind. d removes Go's `compareKey` from `sortRows`, which is one less copy of SQLite's order to keep exact [I].
- When errors come matches SQLite: SQLite computes every group (or every row's `group by` value) before it gives the first row of such a statement, and so does d, so an error of any group comes before any row, as in SQLite. [I from the two-sorter plans above; to be checked by the generated checks.]
- New things to check: a value survives the spool unchanged (a real stays a real, text keeps its bytes, a value of 1,000,000,000 bytes), ties break by the sequence number, and the spool is dropped on every path. Planted bugs for each: a lost type, ties broken forward on a backward scan, a spool not dropped, a row lost at the boundary of a spill. A test that forces the spill (many groups, or a lowered page cache in tests) is needed, since the differential tables are small.

## Recommendation for s4ql

**Build a now, and lift its refusals with d, not with a hash table.** The reasons:

- **Correctness.** A streaming aggregate over sorted input compares each row with the one before by the comparison s4ql already has, and gives the groups in key order, as SQLite does. A hash table needs an exact hash of s4ql's values, which go-mysql-server shows is easy to get wrong, and an arbitrary order that the rule on row order must then cover.
- **Verifiability.** a and d have one shape of operator, whose errors come where SQLite's do. b adds an error that SQLite never gives, and its count of bytes is code that the oracle cannot check.
- **Risk.** Every engine's bounded path for grouping is a sort, and s4ql's cache already has one that spills and that the engine already relies on. c is the unbounded state that PostgreSQL, CockroachDB, and DuckDB each had to leave.

Where the evidence speaks against the lead's option a: the refusal of `order by` an aggregate and `group by` an expression is not what any engine does, and "until a memory limit exists" names the wrong way out. The memory limit decided on 2026-11-24 is still needed for what no sort serves, such as the rows of a `returning` and a single huge group state of `group_concat` later, but grouping need not wait for it. d needs one design decision from Markus, since it touches the core's read path: may a read transaction spool to a temporary file of its own, and does a full disk during a read's spool fail the statement or stop the instance?
