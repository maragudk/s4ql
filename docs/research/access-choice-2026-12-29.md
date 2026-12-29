# How engines choose the access path of a statement

Date: 2026-12-29. s4ql at 4d354af1 (`main`), SQLite 3.55.0 for what was run. Question: should s4ql choose its access by fixed rules from the statement and the schema, by cost with statistics, or in some other way?

This builds on [index-selection.md](index-selection.md) (2026-11-20), cited as [IS], which has SQLite's cost formulas and a measured case where either of two indexes is about 400 times slower. That note assumed that the choice never shows in results. It does show, in errors and limits (part 3).

A linked claim was read in that source in this run. **[I]** is my inference, and **[R]** was run here. Vendor pages are the current versions on this date unless a version is given.

## Short answer

- **Every cost-based server engine lets a plan change when the data changes, and nearly every one later added a way to stop it.** SQLite is the exception: without `analyze`, its costs are fixed guesses.
- **The documented reason to leave rules that is closest to s4ql's case** is CockroachDB's: rules added one by one began to conflict.
- **OLTP-first stores often do without a planner's guess:** the caller names the index, or a query without one is refused.
- **Errors that depend on the plan are allowed by the SQL standard and documented by PostgreSQL and SQL Server.** I found no engine that promises the opposite for a whole statement.
- **Refusing a scan above a size exists** in CockroachDB and, since 9.0, in MongoDB. Both have it off by default.

## 1. Cost-based engines

| Engine | The choice depends on | Can data change it? | Against that |
| --- | --- | --- | --- |
| SQLite 3.55 | Text, schema, version, `sqlite_stat1`; `stat4` if compiled in; some bound values | Only through `analyze` or `pragma optimize` | The guarantee below; [`indexed by`](https://www.sqlite.org/lang_indexedby.html), a requirement and "not a hinting mechanism" |
| PostgreSQL 19 | Sampled statistics, costs, sizes | Yes: estimates "can change after each ANALYZE", from "a randomized sample" ([docs](https://www.postgresql.org/docs/current/using-explain.html)) | [`pg_plan_advice`](https://www.postgresql.org/docs/19/pgplanadvice.html) and [`pg_stash_advice`](https://www.postgresql.org/docs/19/pgstashadvice.html), new in 19, for "stabilization of plan choices" |
| MySQL 8.4, InnoDB | Sampled index pages, 20 by default | Yes: statistics are recalculated after changes to more than 10 % of the rows ([docs](https://dev.mysql.com/doc/refman/8.4/en/innodb-persistent-stats.html)) | Statistics kept on disk for "plan stability" (same page); `force index` [IS] |
| SQL Server | Statistics, parameter values | Yes: plans "evolve over time" as statistics change ([Query Store](https://learn.microsoft.com/en-us/sql/relational-databases/performance/monitoring-performance-by-using-the-query-store)) | Plan forcing. Automatic return to the last good plan [since 2017](https://learn.microsoft.com/en-us/sql/relational-databases/automatic-tuning/automatic-tuning), [on by default in Azure SQL Database](https://learn.microsoft.com/en-us/azure/azure-sql/database/automatic-tuning-overview) |
| Oracle 19c | Statistics, bind values, settings | Yes: "system and data changes can affect plans" ([docs](https://docs.oracle.com/en/database/oracle/oracle-database/19/tgsql/overview-of-sql-plan-management.html)) | Baselines: "only known or verified plans" (same page); hints |
| CockroachDB 26.4 | Statistics | Yes: frequent collection can lead to "unpredictable query plan changes" ([docs](https://www.cockroachlabs.com/docs/stable/cost-based-optimizer)) | [`FORCE_INDEX`, `NO_FULL_SCAN`](https://www.cockroachlabs.com/docs/stable/table-expressions); hints kept outside the statement |
| TiDB | Rules first, then cost ([docs](https://docs.pingcap.com/tidb/stable/choose-index/)) | Yes: automatic `analyze` after half of the rows changed ([docs](https://docs.pingcap.com/tidb/stable/statistics/)) | [Bindings and baselines](https://docs.pingcap.com/tidb/stable/sql-plan-management/); `LOCK STATS` since 6.5 |
| Spanner | Optimizer version, statistics package | Yes: when statistics are updated, "it's possible for Spanner to change the query plan" ([docs](https://cloud.google.com/spanner/docs/query-optimizer/overview)) | [Both can be pinned](https://cloud.google.com/spanner/docs/query-optimizer/manage-query-optimizer) for a database or a query. The default is the latest |
| DuckDB 2.0 | Statistics in the tables ([joins](https://duckdb.org/docs/2.0/guides/performance/join_operations.html)). The index threshold is `max(2048, 0.001 * table_cardinality)` ([indexes](https://duckdb.org/docs/2.0/guides/performance/indexing.html)) | Yes, by that formula [I] | Optimizers can be switched off (joins page) |

**SQLite's guarantee, exactly.** [With the QPSG enabled](https://www.sqlite.org/queryplanner-ng.html), "SQLite will always pick the same query plan for any given SQL statement as long as" the schema does not change significantly, `analyze` is not rerun, and "the same version of SQLite is used". It is off by default. The switch makes the plan the same ["regardless of values of bound parameters"](https://www.sqlite.org/c3ref/c_dbconfig_defensive.html).

**With no statistics,** SQLite 3.55.0 still takes 10, 9, 8, 7, and 6 rows per value for the first columns of an index (`sqlite3DefaultRowEst` in `internal/sqlite/c/sqlite3.c`). So its cost model acts as a fixed rule [I]. For plans that must not vary between customers, its documentation says never to run `analyze` in the application, and to ship [a `sqlite_stat1` made in development](https://www.sqlite.org/lang_analyze.html).

**Why Oracle moved.** The [9i manual](https://docs.oracle.com/cd/B10501_01/server.920/a96533/rbo.htm) says that partitioned tables, star queries, and materialized views "are only available with the CBO". OLTP applications tuned to the rules might stay on them. [10g ended support](https://docs.oracle.com/cd/B14117_01/server.101/b10752/whatsnew.htm).

**PostgreSQL's makers do not recommend pinning by default:** changing plans with the data "is a feature, not a bug", and advice is for queries with "a significant risk of planner error" ([`pg_stash_advice`](https://www.postgresql.org/docs/19/pgstashadvice.html)).

## 2. Engines that use rules, refuse, or let the caller choose

| Engine | How it chooses | Why, and what went wrong |
| --- | --- | --- |
| Oracle's rule-based optimizer, to 9i | 15 ranked paths; the lower rank always wins ([docs](https://docs.oracle.com/cd/B10501_01/server.920/a96533/rbo.htm)) | See above. Users tuned statements to the rules |
| CockroachDB before 2.1 | Heuristics [IS] | Rules "were beginning to conflict with one another, with no clear way to decide between them", and each new one had to be checked against all the others ([post](https://www.cockroachlabs.com/blog/building-cost-based-sql-optimizer/), 2018) |
| Neo4j before 3.2 | A rule planner that saw indexes but no statistics | Removed "owing to inferior query execution performance" ([docs](https://neo4j.com/docs/cypher-manual/3.5/query-tuning/how-do-i-profile-a-query/)) |
| Couchbase | Rules, also today where statistics are missing; cost in the Enterprise Edition | Rules do "not always lead to the optimum query plan". Cost can "better differentiate between similar indexes" ([docs](https://docs.couchbase.com/server/current/n1ql/n1ql-language-reference/cost-based-optimizer.html)) |
| FoundationDB Record Layer | Scores in the old planner [IS]; an ordered list of tie-breaks in the new one | See below |
| DynamoDB | The caller [names the index](https://docs.aws.amazon.com/amazondynamodb/latest/APIReference/API_Query.html); a scan is another call | A PartiQL `select` [can scan](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/ql-reference.select.html), and an [access policy can deny that](https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/ql-iam.html) |
| Cassandra, ScyllaDB | Refuse a query that must filter, unless it says `allow filtering` | So that time is "proportional to the amount of data returned" ([ScyllaDB](https://docs.scylladb.com/manual/stable/cql/dml/select.html)). With it, performance ["can be unpredictable"](https://cassandra.apache.org/doc/latest/cassandra/developing/cql/dml.html) |
| Firestore, Standard edition | Requires "an index for every query". A compound query without one fails, and the error helps to create it ([docs](https://firebase.google.com/docs/firestore/query-data/indexing)) | To ensure query performance (same page) |
| MongoDB | Trial runs, then a cache by query shape; since 8.3 with a cost-based backup ([docs](https://www.mongodb.com/docs/manual/core/query-plans/)) | The choice depends on the data and on what ran before [I]. [Query settings](https://www.mongodb.com/docs/manual/reference/command/setQuerySettings/) restrict the indexes for a shape or reject it |
| Datomic | Runs `:where` clauses [in the order written](https://docs.datomic.com/reference/best.html) | The caller must put the most selective one first |
| Convex | The caller names the index with `withIndex` | It "intentionally doesn't provide an unpredictable query planner" ([post](https://stack.convex.dev/queries-that-scale), 2024) |

**The Record Layer is the closest relative of fixed rules in s4ql.** Its 2019 paper prefers "fast and predictable transaction processing", calls the old planner "ad-hoc", and gives extensibility and modular rules as the reason for the Cascades one, which "paves the way" to costs ([paper](https://ar5iv.labs.arxiv.org/html/1901.04452), section 3.1 and appendix C). Seven years later the ["cost model"](https://github.com/FoundationDB/fdb-record-layer/blob/main/fdb-record-layer-core/src/main/java/com/apple/foundationdb/record/query/plan/cascades/costing/PlanningCostModel.java) is still a written list of tie-breaks: first the largest number of rows that can be proven statically, then unsatisfied filters, then the number of accesses, and near the end the hash of the plan. I saw no statistics in that file. So a planner can enumerate every access and still choose by a fixed total order [I].

**TiDB puts rules in front of costs.** A unique index matched in full is taken or shortlisted by rule. "Skyline pruning" then drops an index that is no better than another in any dimension and worse in one. The reason given is wrong estimates ([docs](https://docs.pingcap.com/tidb/stable/choose-index/)).

**Users of SQLite.** [Cloudflare D1](https://developers.cloudflare.com/d1/best-practices/use-indexes/) advises `pragma optimize` after a new index. rqlite blocks it, because each node could get "slightly different table-related statistics", which "risks different data on each node" where a write depends on a query ([docs](https://rqlite.io/docs/guides/performance/)). Its leader has every node apply the same `analyze` statements instead ([`store.go`](https://github.com/rqlite/rqlite/blob/master/store/store.go)). It is the one system found that treats statistics as a determinism problem.

## 3. Incidents, errors, and limits

**Plans that flipped:**

- **Clerk, 2026-02-19.** An automatic `analyze` flipped a plan in PostgreSQL. Its sample held only nulls in a column that is 99.9996 % null. Over 95 % of traffic got a 429 for about 90 minutes, until `analyze` was run again. Clerk raised the statistics target and rewrote the query so that the planner takes "a deterministic approach" ([post-mortem](https://clerk.com/blog/2026-02-19-system-outage-postmortem)).
- **Neon, 2025-05-16.** A changed plan used a poor index and saturated the control plane's database. The fix was `analyze`, then a materialized CTE as a fence ([post](https://neon.com/blog/delayed-start-compute-operations-triggering-event)).
- **PlanetScale** describes a customer's query that suddenly stopped using its index ([post](https://planetscale.com/blog/when-the-postgres-query-planner-goes-rogue)).

**What makers advise for OLTP.** Spanner is the clearest: for critical queries, "Google advises you to use `FORCE_INDEX` directives" ([docs](https://cloud.google.com/spanner/docs/secondary-indexes)). No maker found recommends hints in every query. PostgreSQL's community lists the case against: a hint that is right for a small table "is likely to be wrong when it gets larger" ([wiki](https://wiki.postgresql.org/wiki/OptimizerHintsDiscussion)).

**The pain of rules** is in the table: rules that conflict, similar indexes that they cannot tell apart, and statements tuned to them. I found no public outage report that blames a rule-based planner. Few such engines are in wide use, so that says little [I].

**Errors that depend on the plan:**

- **The standard allows it.** SQL-92, 3.3.4.4: if evaluating "inessential parts" of a condition would raise an exception, "it is implementation-dependent whether or not that condition is raised" ([draft](https://web.archive.org/web/2020id_/http://www.contrib.andrew.cmu.edu/~shadow/sql/sql1992.txt)). I did not read the current edition.
- **PostgreSQL** calls `where x > 0 and y/x > 1.5` "untrustworthy". Only `case` forces an order, with exceptions ([docs](https://www.postgresql.org/docs/current/sql-expressions.html#SYNTAX-EXPRESS-EVAL)).
- **SQL Server** has said it outright: "a query plan that is changed because of changing statistics potentially could lead to an exception" ([2005 documentation](https://learn.microsoft.com/en-us/previous-versions/sql/sql-server-2005/ms188295(v=sql.90))).
- **SQLite does it too, without documenting it that I found.** With `t (k integer primary key, a int not null)` and the rows (1,1) to (4,4), `select a from t where abs(-9223372036854775807 - (k = 1)) > 0 order by a desc limit 2` fails with `integer overflow`. After `create index ta on t (a)` it gives 4 and 3 [R].
- **The opposite** is promised only inside an expression: GoogleSQL's conditional expressions evaluate left to right, and ignore errors in the parts not chosen ([Spanner](https://cloud.google.com/spanner/docs/reference/standard-sql/conditional_expressions)).

**Limits that depend on the plan:** in MongoDB, a sort that no index serves fails above 100 MB if the query sets `allowDiskUse` to false, and otherwise spills to disk ([docs](https://www.mongodb.com/docs/manual/reference/method/cursor.sort/)). The Record Layer's old planner refuses an `order by` without an index at planning time, unless a sort is allowed [IS].

## 4. How a caller sees or refuses the choice

The SQL engines above have forms of `explain`; s4ql has the access in its statement event. Refusals:

| Mechanism | When | By what |
| --- | --- | --- |
| Cassandra `allow filtering`; Firestore; Vitess [`--no-scatter`](https://github.com/vitessio/vitess/blob/main/go/flags/endtoend/vtgate.txt) (a query sent to every shard) | Planning | Text and schema [I] |
| SQLite `indexed by` | Prepare | An unusable index is an error. A full scan of the named index is allowed [IS] |
| CockroachDB [`disallow_full_table_scans`](https://www.cockroachlabs.com/docs/stable/session-variables), off by default | Planning | A full scan of a table above `large_full_scan_rows` estimated rows |
| MongoDB 9.0 [`maxEstimatedScanBytes`](https://www.mongodb.com/docs/manual/reference/parameters/), off by default | Planning | An unbounded scan of a collection above a size. A query with a `limit` is exempt, a `$natural` hint overrides it, and a dry run only logs. `notablescan`, without a size, is documented as not for production |
| MySQL `sql_safe_updates`, or [`--i-am-a-dummy`](https://dev.mysql.com/doc/refman/8.4/en/mysql-tips.html) | When run [I] | An `update` or `delete` without a key condition or a `limit`. `max_join_size` refuses a join by the estimate |
| [`pg_plan_filter`](https://github.com/pgexperts/pg_plan_filter), SQL Server's [query governor](https://learn.microsoft.com/en-us/sql/t-sql/statements/set-query-governor-cost-limit-transact-sql) | Before execution | Estimated cost. `pg_plan_filter` warns that estimates can be unrelated to the actual cost |

PostgreSQL itself can only [discourage a sequential scan](https://www.postgresql.org/docs/current/runtime-config-query.html). SQLite [counts the steps of full scans](https://www.sqlite.org/c3ref/c_stmtstatus_counter.html).

## What this suggests for s4ql

These are options and not a choice. All in this section is [I] unless linked above.

**A. Fixed rules from the statement and the schema.**

- For: the access, and with it the error and the limit, changes only with the text, the schema, or the version of s4ql. So the plan tested is the plan in production, which is SQLite's stated reason for its guarantee.
- Against: rules cannot tell which of two filters leaves fewer rows, and the bad case can be very slow [IS]. Rules grown case by case are what CockroachDB abandoned. The Record Layer's form has lasted: list every access, then compare by one written order.
- A new index or a new version can still turn rows into an error. "The same data" has to include the indexes, or the error has to be made independent of the access. No engine was found that does the latter for a whole statement.

**B. Costs with statistics.**

- For: better choices between similar indexes, and for joins once their order or method is a choice. Today s4ql joins in the written order.
- Against: with sampled statistics refreshed in the background, the same statement on the same data can give rows on one instance and an error on another. That breaks the spec's rule. The incidents above are of this kind, and the makers' answers are further systems beside the planner.

**C. Rules, with the caller able to name the index.**

- For: it answers the main weakness of A, and Spanner advises it even with costs. The choice stands in the text, so the determinism rule holds. SQLite's dialect already has `indexed by`.
- Against: SQLite's authors call it a last resort and not for tuning. A statement fails when its index is dropped. Agents that write queries may add it without need, or name the wrong index.

**D. Rules, with refusal of a scan that no index serves.**

- By text and schema alone, as in Cassandra and Firestore: deterministic, and found at the first run in a test. But it refuses harmless scans of small tables, unless the caller can allow one. SQLite's dialect has no such word.
- Above a size, as in CockroachDB and MongoDB: only costly scans fail. But a statement that passed in tests starts to fail in production as its table grows. With an exact size it is still a function of the data. Both makers leave it off, and MongoDB's dry run shows the milder form, a warning.

**E. Statistics that are an exact function of the data.**

- Either exact counts kept with each commit, or statistics written to the log as part of the state, as rqlite replicates its `analyze`, or a pinned set, as in Spanner and SQLite's fixed `sqlite_stat1`.
- For: every instance chooses the same, so the letter of the determinism rule holds, with some of B's gain.
- Against: one inserted row can still flip the plan, and with it the speed, the error, or the limit. No engine was found that keeps exact statistics for this purpose. A pinned set avoids the flip but goes stale.

A, C, and D combine freely. E can be added later to an ordered list of rules as one more tie-break, but from then on the data decides, and what A promises is lost for the statements that reach it.

## Not verified

- How early MySQL chose, and whether TigerBeetle or stores on LMDB document a planner.
- What users of Cassandra, DynamoDB, and Firestore complain about.
- What Firestore's Enterprise edition does with a query without an index.
- MySQL's quotes against the raw page: a fetch tool read it.
