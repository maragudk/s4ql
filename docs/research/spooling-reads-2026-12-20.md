# Spooling reads: temporary files, full disks, and read-only deployments

Date: 2026-12-20. Tags: **[D]** documented by the project (docs, release notes, the project's blog), **[C]** read in code (the vendored SQLite 3.54.1 in `internal/sqlite/c/sqlite3.c`, s4ql at `main` 836d8f22, or the linked source), **[I]** inferred. Outside projects were only read.

Questions, from the open item "Before step 6" in [todo/aggregates.md](../todo/aggregates.md): (1) may a read (a `select`, also in a read-only transaction) write a temporary file of its own? (2) if the disk fills, or the file cannot be written, does only the statement fail, or does the instance stop? This note follows [memory-bounds.md](memory-bounds.md) (2026-11-24), which covered memory budgets per operator, and does not repeat it.

## Summary

**s4ql already has reads that write temporary files, and a full disk there already stops the instance.**

- A read whose sort no index gives is sorted by the cache's SQLite. Above about 2000 KiB, SQLite's sorter writes temporary files ([memory-bounds.md](memory-bounds.md)) [C].
- The binding sets neither `temp_store` nor a temporary directory. `DenyProcessPragmas` refuses `temp_store_directory` because it changes the whole process (`internal/sqlite/sqlite.go:53`). So SQLite puts these files in the first writable directory of `sqlite3_temp_directory`, `$SQLITE_TMPDIR`, `$TMPDIR`, `/var/tmp`, `/usr/tmp`, `/tmp`, `.` (`unixTempFileDir`, sqlite3.c:46918). That is not the cache's directory [C].
- A failure of such a write comes back as `SQLITE_FULL` or `SQLITE_IOERR`. `classify` counts both as local I/O failures (`internal/core/errors.go:165-195`), and `cacheError` then stops the instance [C]. The test "should sort more rows than SQLite holds in memory in temporary files of the cache, and fail as a local failure when it cannot write them" (`internal/core/index_test.go:2595`) pins `ErrLocal` for a sorted read.
- s4ql's own spool files, of the commit object and the annotations, go next to the cache and are unlinked at once. A failure of one stops the instance (`internal/core/spool.go`, `spoolError` in `core.go:586`) [C].
- The roadmap's decision of 2026-11-24 says that "a spool that fills the disk stops the whole instance" (roadmap, Limits of the core). That was written for spools in writes. Answering question 2 with "only the statement fails" revises it for reads.

**What other engines do.**

- Every general-purpose engine studied lets reads spill by default: SQLite, PostgreSQL, MySQL, SQL Server, Oracle, DuckDB, CockroachDB, and ClickHouse from 25.1. The spill also happens on read-only replicas and in read-only transactions. PostgreSQL's hot-standby docs say so outright: "Users will still write large sort temporary files ... so no part of the database is truly read-only during hot standby mode" [D].
- The exceptions make spilling opt-in: Trino (`spill-enabled` false, and called legacy), Velox and Presto C++ (`spill_enabled` false). These are cluster engines, where the fix for a query that is too large is more memory or retries.
- Where a spill fails or reaches its limit, the query fails and the server keeps running. This holds in every engine that documents it: PostgreSQL (`temp_file_limit` cancels the transaction), CockroachDB ("the query will return an error"), DuckDB ("an out-of-memory error is reported and the query is canceled"), DataFusion (an I/O error to the query), Oracle (ORA-01652 to the statement), SQL Server (1105 to the query), and ClickHouse (an exception).
- The process-wide failures come from other files. PostgreSQL panics when the disk of its WAL fills [D]. A tempdb or temp disk that fills the host's disk takes down whatever shares that disk.
- SQLite is the subtle case. A `SQLITE_FULL` or `SQLITE_IOERR` in a read-only statement rolls back the whole transaction of the connection, not only the statement. The code says why: the error may have come from the pager spilling pages of the main database (`sqlite3VdbeHalt`, sqlite3.c:90840-90870) [C]. Only a write with a statement journal gets a statement-level rollback, and only for `SQLITE_FULL` or `SQLITE_NOMEM`.
- Limits: most engines bound the spill's size, often by default. DataFusion caps it at 100 GB, Trino at 100 GB per node and per query, Presto C++ at 100 GB per query, CockroachDB at 32 GiB per node, and DuckDB at 90% of free disk. PostgreSQL (`temp_file_limit` -1) and ClickHouse (0) have none by default.
- Location: a directory of the engine, settable, and usually beside the data. Cleanup after a crash is either free (files unlinked at open: SQLite and MySQL on Unix, and s4ql's spool) or a sweep at startup (PostgreSQL 14+, ClickHouse `tmp` prefix, CockroachDB's record file, SQL Server recreates tempdb).
- Encryption: spilled data is user data in the clear unless the engine says otherwise. CockroachDB encrypts temp storage when its store is encrypted [C]. DuckDB encrypts temp files when the database is encrypted, or on request [D]. Trino has `spill-encryption-enabled`, off by default [D]. SQLCipher says its transient files "are not encrypted, so you must disable file based temporary storage" [D]. TiDB has an opt-in setting.

**Pitfalls.**

- Temp files filling the disk that the database or its host needs: PostgreSQL had no bound until 9.2 added `temp_file_limit`, and it still has none by default. SQL Server: "Running out of disk space in tempdb can cause significant disruptions and application downtime", so 2025 added governance of tempdb space. Trino: "The system drive should not be used for spilling ... Doing so may lead to cluster instability."
- Containers with a read-only root filesystem: SQLite skips a temp directory that `access(W_OK)` refuses. With none left, it returns `SQLITE_IOERR_GETTEMPPATH` (sqlite3.c:46967) [C]. In s4ql today that would stop the instance at the first sort that spills, on a host whose cache directory is writable [I].
- `/tmp` on tmpfs is memory. cgroup v2 counts it under `file` and `shmem` ("cached filesystem data that is swap-backed, such as tmpfs") [D]. A spill there moves the memory instead of bounding it [I].
- Serverless sandboxes give a small scratch disk: AWS Lambda's `/tmp` is 512 MB by default, up to 10,240 MB, and encrypted at rest [D]. Workers-based D1 has no disk for the caller at all, and caps results at 50 MB instead ([memory-bounds.md](memory-bounds.md)).
- Leaked files after a crash: PostgreSQL left `pgsql_tmp` files behind after a backend crash until 14 added `remove_temp_files_after_crash` (on by default). Engines that unlink at open have no such leak, but the space is invisible: MySQL's docs point to `lsof +L1` to find it [D].

**Alternatives to a spool.**

- Refuse with a memory-limit error. go-mysql-server stops there. CockroachDB did until v2.0, and DuckDB still does for operators that cannot spill. Every engine that changed went from an error to spilling, never back ([memory-bounds.md](memory-bounds.md)).
- Compute in the storage layer. For s4ql that means letting the cache's SQLite sort through its sorter, which is today's path for `order by` columns, or through a temporary table, which is the agreed plan for step 6. Then SQLite's handling of temp files applies, and the engine writes no file of its own.

**What it means for s4ql.** These are the options of the brief, set out in "Options for s4ql" below:

- (i) a Go spool file of the engine's own;
- (ii) the cache's temporary storage only;
- (iii) no spool, and a memory limit with an error.

None of them removes temp files from reads unless `temp_store = memory` is set. That setting removes the bound instead (131 MB measured for a sort of a million rows in [memory-bounds.md](memory-bounds.md)). So question 1 is already answered "yes" in practice, by SQLite. The real choices are where the files go, how large they may grow, and what a failure does.

**Recommendation.**

- Question 1: yes. Reads may write temporary files, by the cache's SQLite as today and for the step-6 spool.
- Question 2: a spill failure fails the read, not the instance. In SQLite that is the read transaction: for a statement outside a transaction, only that statement; inside a read-only transaction, the transaction, which can then only be closed.
- Build it as option (ii), with one addition: a thin VFS wrapper on the cache's connections. It puts every temporary file of SQLite in one directory that s4ql chooses (by default the cache's directory, which every deployment must already have writable). It counts their bytes against a limit, and returns `SQLITE_FULL` above it. It tags each failure with the kind of file, so that the core stops the instance only for a failure of the database, its WAL, or its journal.
- The wrapper also fixes today's dependence on `$TMPDIR` and gives a fault-injection point that `faultvfs` already has (`faultvfs.Temp`).

**The strongest argument against.** The rule "a local I/O failure stops the instance" is simple and is checked by the simulation. It protects the cache from a damaged state that nobody sees. Splitting it by kind of file puts new C code in the I/O path of the durable cache. A wrong tag that calls a failure of the database or its WAL "temporary" lets an instance serve from a cache that SQLite rolled back under an error. That is a worse failure than a stop. Two more points weigh against it:

- A full disk is rarely transient, and the cache's next write fails on the same disk anyway when the temporary directory shares it.
- SQLite's own semantics (the transaction rolls back) mean that "only the statement fails" is not literally what a caller gets inside a read-only transaction.

## Engines

| Engine | Spill by default | Size limit (default) | Where, and cleanup after a crash | Encrypted | A spill failure fails | Read-only / replica |
| --- | --- | --- | --- | --- | --- | --- |
| SQLite 3.54.1 | Yes (`SQLITE_TEMP_STORE` 1, pragma 0) | None but the disk | `SQLITE_TMPDIR`, `TMPDIR`, `/var/tmp`, `/usr/tmp`, `/tmp`, `.`; unlinked at open on Unix, so nothing leaks | No (SQLCipher: transient files are not encrypted) | The statement, and the whole transaction of the connection is rolled back [C] | Temp and transient files are opened read-write whatever the main file's mode; `query_only` refuses temp tables, not the sorter [C] |
| PostgreSQL | Yes (`work_mem` 4 MB) | `temp_file_limit` -1, none | `temp_tablespaces` or `base/pgsql_tmp`; removed after a crash since 14 | No (pg_vault_tde notes some spill files stay plain) | The transaction (`temp_file_limit`: "canceled"); a full WAL disk panics the server | Hot standby writes sort temp files [D]; temp tables refused in read-only transactions |
| MySQL 8.4 | Yes (TempTable `temptable_max_ram` 3% of RAM, 1 to 4 GiB; then InnoDB `ibtmp1`/session temp tablespaces) | `tmp_table_size` 16 MiB per table in memory; on disk none by default | `tmpdir`, files unlinked at open; tablespaces in the data dir | With InnoDB tablespace encryption (not researched) | Not documented for temp tables; "table is full" is the usual error | Not documented; `replica_load_tmpdir` only for `LOAD DATA` |
| SQL Server | Yes (tempdb) | Autogrow "until the disk is full"; governance of tempdb space since 2025 | tempdb, "re-created every time the Database Engine is started" | tempdb follows TDE (not researched) | The query (1105, Azure 1104 "ran out of space during spilling"); a full tempdb disrupts the instance | Readable secondaries use their own tempdb (not researched) |
| Oracle | Yes (temporary tablespace) | Size of the tablespace | Tempfiles; a standby "must be configured with ... one temp tablespace" to offload queries [D] | With TDE (not researched) | The statement (ORA-01652, "retry the operation") | Read-only standby sorts in its temp tablespace; temporary undo for global temp tables |
| DuckDB | Yes (`memory_limit` 80% of RAM) | `max_temp_directory_size` 90% of free disk | `<db>.tmp`, or `.tmp` in memory | When the database is encrypted, or `temp_file_encryption` | The query: "out-of-memory error ... and the query is canceled" | Not documented |
| CockroachDB | Yes (`workmem` 64 MiB per operator) | `--max-disk-temp-storage` 32 GiB | `--temp-dir`, by default under the first store; a record file and `TEMP_DIR.LOCK` let startup remove abandoned dirs [C] | "temporary data is encrypted if the store is encrypted" [C] | The query: "will return an error during execution" | Same on every node |
| ClickHouse | Yes since 25.1 (ratio 0.5) | `max_temporary_data_on_disk_size_for_query/_for_user` 0, none | `tmp_path` `/var/lib/clickhouse/tmp/`; with `tmp_policy`, `tmp`-prefixed files removed at start | Not researched | The query (exception; `NOT_ENOUGH_SPACE` for the cache) | Same |
| DataFusion | Yes (`OsTmpDirectory`) | 100 GB (`DEFAULT_MAX_TEMP_DIRECTORY_SIZE`) | OS temp dir or chosen dirs, `tempfile` crate (removed on drop) | No | The query: "Resources exhausted" or an I/O error naming `max_temp_directory_size` [C] | n/a; `Disabled` mode errors instead of spilling |
| Trino | No (`spill-enabled` false, "legacy") | 100 GB per node and per query; paths above 90% full skipped | `spiller-spill-path`, no default; not on the system drive | `spill-encryption-enabled`, off | Not documented | n/a |
| Velox / Presto C++ | No (`spill_enabled` false) | Presto C++ `max-spill-bytes` 100 GB per query | Configured spill path | Not researched | Not researched | n/a |
| Turso (Rust) | External sort and spilling hash joins since 2025-26 | Not documented | Ephemeral temp files, cleanup fixed in 0.6.0 | Not researched | Not researched | Not researched |
| Litestream VFS | As SQLite | As SQLite | A private temp dir made by the VFS (`openTempFile`) | No | As SQLite | Read-only replica still writes temp files [C, [litestream-vfs.md](litestream-vfs.md)] |
| LiteFS, rqlite, libSQL server | As SQLite | As SQLite; libSQL caps responses at 10 MB | As SQLite | No | As SQLite, returned per statement [I] | Replicas run SQLite reads locally, so they spill as SQLite does [I] |
| Cloudflare D1 / Durable Objects | No disk for the caller | Result 50 MB, Workers memory | n/a | n/a | The query; "isolate exceeded its memory limit and was reset" | n/a |
| turbopuffer | Nothing documented was found | | | | | |

## Details

### SQLite

- **What writes temp files.** [D https://sqlite.org/tempfiles.html] Transient indices for `ORDER BY` and `GROUP BY` without an index, materialised subqueries ("each stored in their own separate temporary file"), `TEMP` databases, statement journals, and `VACUUM`. "The temporary file is not opened and the information is not truly written to disk until the page cache is full."
- **Where.** [D tempfiles.html; C sqlite3.c:46918-46945] The first directory that exists and is writable and searchable, from the list in the summary. With none, `SQLITE_IOERR_GETTEMPPATH` (sqlite3.c:46967). `temp_store_directory` "is deprecated" and "not threadsafe". It writes a process-wide global ([pragma docs](https://sqlite.org/pragma.html#pragma_temp_store_directory)).
- **Unlinked at open.** [C sqlite3.c:47396-47407] A file opened with `SQLITE_OPEN_DELETEONCLOSE` is unlinked right after `open` on Unix, unless `SQLITE_UNLINK_AFTER_CLOSE` is set, which the binding does not set. The sorter opens its files so (`vdbeSorterOpenTempFile`, sqlite3.c:107862), and so does `OP_OpenEphemeral` (sqlite3.c:100979-100983). So a crash leaks no file. The binding's `SQLITE_MAX_MMAP_SIZE 0` (`internal/sqlite/options.h:70`) also keeps the sorter from memory-mapping its files, so a full disk comes back as an error code, not a signal [C].
- **Read-only connections.** [C] Temp and transient files are opened with `SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE` whatever the main database's flags, so `SQLITE_OPEN_READONLY` and `immutable=1` (which concern the main file) still spill [I from the flags]. `pragma query_only` makes `OP_Transaction` with a write flag fail with `SQLITE_READONLY` on any schema, the temp schema included (sqlite3.c:100544-100552). So a `create temp table` on a connection under `query_only` fails, and the sorter and ephemeral tables, which take no write transaction, do not. **s4ql's readers set `pragma query_only = on`** (`internal/core/read.go:57`). The step-6 spool as a temporary table therefore cannot be made on a reader as it is [C]; measured with the sqlite3 shell 3.55.0: `pragma query_only=on; create temp table x(a);` gives "attempt to write a readonly database".
- **Errors.** [C `sqlite3VdbeHalt`, sqlite3.c:90840-90870] For `SQLITE_NOMEM`, `SQLITE_IOERR`, `SQLITE_INTERRUPT`, and `SQLITE_FULL`: "Even if the statement is read-only, it is important to perform a statement or transaction rollback operation. If the error occurred while writing to the journal, sub-journal or database file as part of an effort to free up cache space ... the rollback is required". A statement with a statement journal and `SQLITE_FULL` or `SQLITE_NOMEM` is rolled back to its savepoint. Any other is rolled back with the whole transaction (`sqlite3RollbackAll`). The result code says nothing of which file failed: a temp file and the WAL both give `SQLITE_IOERR_WRITE` or `SQLITE_FULL` [I].
- **Encrypted forks.** [D https://www.zetetic.net/sqlcipher/design] "Other transient files are not encrypted, so you must disable file based temporary storage", with `SQLITE_TEMP_STORE=2`.

### s4ql today

- **Readers.** A reader is its own connection with `query_only` (`read.go:57`). Any error of a read is passed to `cacheError`, which stops the instance for `kindLocal`, `errTxEnded`, or `errRollbackOpen` (`core.go:572-583`) [C]. After a temp-file failure SQLite has rolled back the read transaction, so the core sees a local failure and, on the next call, a transaction that ended. Either one stops [C, I].
- **The write connection.** `KeySet` and the touched-key tables are temporary tables there. A failure of their temp file stops the instance, which the `Keys` tests pin (`internal/core/tx_test.go:4030-4090`) [C].
- **Fault injection.** `internal/sqlite/faultvfs` wraps the default VFS, knows each file's kind (`SQLITE_OPEN_TEMP_DB | TEMP_JOURNAL | SUBJOURNAL | TRANSIENT_DB` as `faultvfs.Temp`), and can fail chosen operations with a chosen code [C]. That is most of the wrapper that the recommendation needs, and the test harness for it.
- **There is no read-only instance or follower in s4ql.** A spare refuses reads until it holds the lease (spec, "An instance without a valid lease refuses and keeps trying"), and a serving instance writes its cache. So every deployment has a writable cache directory, but not necessarily a writable `$TMPDIR` [C, I].

### PostgreSQL

- `work_mem` 4 MB; `temp_file_limit`: "maximum amount of disk space that a process can use for temporary files ... A transaction attempting to exceed this limit will be canceled ... -1 (the default) means no limit". Explicit temp tables do not count [D [resource docs](https://www.postgresql.org/docs/current/runtime-config-resource.html)]. Added in 9.2 ([commit message](https://www.postgresql.org/message-id/E1QiVwV-0001aa-41%40gemulon.postgresql.org)) [D].
- Hot standby: "Users will still write large sort temporary files and re-generate relcache info files, so no part of the database is truly read-only during hot standby mode." Temporary tables are refused in read-only transactions. A `DROP TABLESPACE` on the primary cancels standby queries with temp files in it [D [hot-standby](https://www.postgresql.org/docs/current/hot-standby.html)].
- Disk full: relation and temp writes raise errors and the server keeps running; a full WAL disk can "panic and consequent shutdown" [D [disk-full](https://www.postgresql.org/docs/15/disk-full.html), [wiki ENOSPC](https://wiki.postgresql.org/wiki/ENOSPC)]. A PostgreSQL error aborts the whole transaction anyway, so "the statement fails" and "the transaction fails" coincide there [I].
- Crash: `remove_temp_files_after_crash`, on by default, since 14 ([commit](https://www.postgresql.org/message-id/E1lMvft-0006he-Iw%40gemulon.postgresql.org)) [D]. Before it, files stayed until a restart. One thread reported that the sweep delays recovery when there are many files ([thread](https://www.postgresql.org/message-id/4098560.1631309578%40sss.pgh.pa.us)).

### MySQL

- [D [internal temp tables](https://dev.mysql.com/doc/refman/8.4/en/internal-temporary-tables.html)] TempTable to `temptable_max_ram`, then InnoDB on-disk tables "in session temporary tablespaces that reside in the data directory"; `temptable_max_mmap` default 0. Temp files "are deleted immediately after they are created and opened".
- [D [temporary files](https://dev.mysql.com/doc/refman/8.4/en/temporary-files.html)] `TMPDIR` or `--tmpdir`, several paths round-robin. Unlinking means "you do not see a big temporary file that fills up the file system ... `lsof +L1` may be helpful". A sort needs up to "(length of what is sorted + sizeof(row pointer)) * number of matched rows * 2".
- [D [full disk](https://dev.mysql.com/doc/refman/8.4/en/full-disk.html)] For MyISAM and binary logs MySQL waits and retries each minute. For `REPAIR`, `OPTIMIZE`, and batch index builds "it removes the big temporary files". Behaviour with `read_only`/`super_read_only` was not found.

### SQL Server and Oracle

- tempdb holds "work tables ... for spools, cursors, sorts", "work files for hash match or hash aggregate operations"; it "is re-created every time the Database Engine is started"; data files "autogrow by 64 MB until the disk is full"; "Running out of disk space in tempdb can cause significant disruptions and application downtime"; SQL Server 2025 adds "tempdb space resource governance ... preventing runaway queries" [D [tempdb](https://learn.microsoft.com/en-us/sql/relational-databases/databases/tempdb-database)]. A spill that cannot allocate gives error 1105 to the query ([troubleshooting](https://technet.microsoft.com/en-us/library/ms176029(v=sql.105).aspx)) [D].
- Oracle: ORA-01652 "Failed to allocate an extent ... for a temporary segment"; "In a temporary tablespace, this can also happen because of concurrent use", action "retry the operation" [D [error help](https://docs.oracle.com/error-help/db/ora-01652/)]. A standby that serves queries "must be configured with the minimum of one temp tablespace with at least one temporary data file"; global temporary tables on Active Data Guard keep their undo in the temp tablespace [D [Data Guard 19c](https://docs.oracle.com/en/database/oracle/oracle-database/19/sbydb/managing-oracle-data-guard-physical-standby-databases.html)].

### DuckDB

- `temp_directory` "`database_name.tmp` or `.tmp` (in in-memory mode)"; `max_temp_directory_size` "90% of available disk space"; `temp_file_encryption` "Encrypt all temporary files" [D [configuration](https://duckdb.org/docs/2.0/configuration/overview.html)].
- "If the memory limit is exceeded and disk spilling cannot be used, either because disk spilling is explicitly disabled, the temporary directory size exceeds the provided limit, or a system limitation means that disk spilling cannot be used for a given query - an out-of-memory error is reported and the query is canceled." [D [memory management](https://duckdb.org/2024/07/09/memory-management.html)]
- "DuckDB automatically encrypts temporary files too" for an encrypted database [D [encryption](https://duckdb.org/2025/11/19/encryption-in-duckdb.html)]. Behaviour with `access_mode = READ_ONLY` is not documented.

### CockroachDB

- `--max-disk-temp-storage` 32 GiB, not counted against the store; `--temp-dir` under the first store [D [cockroach start](https://docs.cockroachlabs.com/docs/stable/cockroach-start)]. "If the `--max-disk-temp-storage` limit is reached, the query returns an error during execution" [D [vectorized execution](https://docs.cockroachlabs.com/docs/stable/vectorized-execution)].
- `pkg/storage/temp_engine.go`: "temporary data is encrypted if the store is encrypted" [C]. `pkg/storage/fs/temp_dir.go`: `RecordTempDir` records each temp dir "to facilitate cleanup of the temporary directory on subsequent startups", and `CleanupTempDirs` skips a dir whose `TEMP_DIR.LOCK` another node holds [C [temp_dir.go](https://github.com/cockroachdb/cockroach/blob/master/pkg/storage/fs/temp_dir.go)].

### ClickHouse, DataFusion, Trino, Velox

- ClickHouse: `tmp_path` default `/var/lib/clickhouse/tmp/`; with `tmp_policy` "All files with `tmp` prefix will be removed at start" [D [tmp settings](https://clickhouse.com/docs/reference/settings/server-settings/settings/tmp)]; per-query and per-user limits default 0 ([max temporary](https://clickhouse.com/docs/reference/settings/session-settings/max-temporary)) [D]; spilling on by default from 25.1 ([memory-bounds.md](memory-bounds.md)).
- DataFusion `disk_manager.rs` [C [source](https://github.com/apache/datafusion/blob/main/datafusion/execution/src/disk_manager.rs)]: default mode `OsTmpDirectory`; `DEFAULT_MAX_TEMP_DIRECTORY_SIZE = 100GB`; above it "The used disk space during the spilling process has exceeded the allowable limit of {}. Please try increasing the config: `datafusion.runtime.max_temp_directory_size`"; `Disabled` gives "Resources exhausted: Memory Exhausted while ... (DiskManager is disabled)".
- Trino [D [spill](https://trino.io/docs/current/admin/spill.html), [properties](https://trino.io/docs/current/admin/properties-spilling.html)]: "The spill to disk feature and implementation are a legacy functionality"; `spill-enabled` false; `max-spill-per-node` and `query-max-spill-per-node` 100GB; `spiller-max-used-space-threshold` 0.9; `spill-encryption-enabled` false, which encrypts "with a randomly generated (per spill file) secret key" to "protect spilled data from being recovered from spill files"; "The system drive should not be used for spilling ... Doing so may lead to cluster instability."
- Velox `spill_enabled` false; Presto C++ `max-spill-bytes` 100 GB per query [D [Velox configs](https://facebookincubator.github.io/velox/configs.html), [Presto C++ properties](https://prestodb.io/docs/current/presto_cpp/properties.html)].

### Sandboxes and containers

- cgroup v2 `memory.stat`: `file` "including tmpfs and shared memory"; `shmem` "cached filesystem data that is swap-backed, such as tmpfs" [D [cgroup-v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)].
- Lambda `/tmp`: "between 512 MB and 10,240 MB ... encrypted at rest with a key owned by AWS" [D [Lambda](https://docs.aws.amazon.com/lambda/latest/dg/configuration-ephemeral-storage.html)].
- Kubernetes `readOnlyRootFilesystem`: the usual fix is an `emptyDir` at `/tmp` and `TMPDIR` pointing at it ([Astronomer](https://www.astronomer.io/docs/astro-private-cloud/read-only-root-filesystem)). An `emptyDir` with `medium: Memory` is tmpfs and counts as memory [I].

## Options for s4ql

Common to all three: the cache's SQLite already spills sorts of reads to temp files. Turning that off means `temp_store = memory`, which removes the bound, and a heap limit that is process-wide and denied today. So "reads write no file" is not on offer without a memory regression [C, I].

### (i) Reads spool to a temp file of the engine's own (Go)

- **Read-only or sandboxed host.** Needs a writable directory; next to the cache is writable by construction. SQLite's own sorter still uses `$TMPDIR` unless that is also handled, so a read-only root still breaks large `order by` [I].
- **Full disk.** An `ENOSPC` from Go is unambiguous: it is the spool's, never the cache's, so failing only the statement is safe to classify [I]. SQLite's sorter failures still stop the instance unless (ii)'s wrapper is added too.
- **Configurable.** Directory, byte limit per statement and per instance.
- **Correctness and checkability.** It needs an external sort or grouping in Go, whose order must match SQLite's comparison of values, collations, and ties. That is new code that the oracle checks, statement by statement, but only at sizes that spill, so tests must lower the memory budget to force spills. A planted bug in the merge (lost run, wrong tie order) is cheap to add [I].
- **Telemetry.** Bytes spilled, runs, peak bytes, and spill time per statement on the read's span (the core already has `duration.spool`); a counter of limit hits.
- **Tests.** A spool-file wrapper like `local.spool` (`core.go:122-127`) that fails writes on demand.

### (ii) Reads spool only through the cache's temporary storage

- **What it needs.** The sorter, as today. For grouping by an expression, an ephemeral or temp table. Since readers run under `query_only`, either a second connection per reader without `query_only`, used only for temp tables, or `query_only` lifted while a temp table is written. Both reopen the guard that `query_only` gives the reader [C, I].
- **Read-only or sandboxed host.** As today, `$TMPDIR` decides unless a VFS wrapper fixes the directory. With the wrapper, it is the cache's directory or a configured one [I].
- **Full disk.** Without the wrapper, SQLite's error does not say which file failed, so the core must keep stopping the instance, which is today's behaviour. With the wrapper tagging temp-file failures, the read (in SQLite's terms: its transaction) fails, and the instance serves on. A full disk shared with the cache still stops it at the next write, which is the right outcome [I].
- **Configurable.** Directory and byte limit, in the wrapper; SQLite's `cache_size` for the in-memory part (already the default 2000 KiB).
- **Correctness and checkability.** Sorting and comparison stay SQLite's, which is the oracle, so the order of groups cannot drift from SQLite's. The new risk is in the wrapper's classification, which the simulation can attack with faults on each kind of file (`faultvfs` already distinguishes them) and a planted bug that tags a WAL failure as temporary.
- **Telemetry.** The wrapper can count temp bytes and files per connection: per-read bytes spilled, peak, limit hits, and the directory in use at open.
- **Tests.** `faultvfs` below the wrapper, failing `Temp` writes with `SQLITE_FULL`. Check that the read fails with a statement-level error, that the instance serves the next read and write, and that a failure of `WAL` or `MainDB` still stops it.

### (iii) No spool: a memory limit with a clear error

- Already agreed as the first step for operators that hold rows (roadmap, Limits of the core).
- **Read-only or sandboxed host.** Works for the Go operators, but the cache's sorter still writes temp files for `order by` without an index, as today [C].
- **Full disk.** Not reached by the Go operators; the sorter's failures still stop the instance.
- **Configurable.** The limit. **Telemetry.** Peak bytes per statement, limit hits.
- **Correctness and checkability.** The simplest: an error that SQLite does not give is s4ql's own refusal, which the differential tests must model by size. That is fragile where the size depends on encoding, so the limit must be computed deterministically from the values, not from Go's heap [I]. It is the complaint-generating design in other engines: each one that changed moved away from it.

### Recommendation

- Answer question 1 with yes.
- Answer question 2 with "the read fails, the instance does not stop", scoped to temp-file failures that the core can prove are temp-file failures.
- Build (ii) with a VFS wrapper on the cache's connections that fixes the temp directory (default: the cache's directory), enforces a byte limit, and tags failures by file kind. It removes today's dependence on `$TMPDIR` and today's stop on a spill failure, keeps comparison in SQLite (the oracle), and reuses `faultvfs`'s design for tests.
- The spec would need to say: reads may write temporary files in the directory of the cache (or a configured one); a failure to write them, or the limit, fails the statement, and a read-only transaction in which it happens; a failure of the cache's database, WAL, or journal still stops the instance.

**Strongest argument against:** keeping "every local I/O failure stops the instance" is simpler and proven. A misclassified failure of the database file, the WAL, or the journal would let a damaged cache keep serving, which is worse than a stop. A full disk is rarely transient. And the cache's next write on the same disk would stop the instance anyway.

## Not verified

- MySQL with `read_only`/`super_read_only`, SQL Server readable secondaries, and DuckDB `READ_ONLY` with temp files: no primary source found.
- What exactly ClickHouse, Trino, and Velox return when their spill limit is hit.
- Whether CockroachDB's temp-storage encryption covers every spill path, beyond the comment in `temp_engine.go`.
- turbopuffer: no documentation on spilling found.
