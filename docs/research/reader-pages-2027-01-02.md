# What a reader's pages cost after a commit, and the options

Written on 2027-01-02, for s4ql at d610793a with the vendored SQLite 3.55.0.

**The question.** After a commit by the write connection, the next read on a read connection reads its pages from the files again. What are the options to cut that, what does each risk for correctness and for concurrency, and what do others do? It was asked because the file reads and the start of the read are the largest costs left in a read by key.

**Marks.** *Documented*: SQLite's or the project's documentation says it. *Source*: read in the code, here `internal/sqlite/c/sqlite3.c` of the vendored version where only a line is given. *Measured*: from `bench/results/2027-01-02-c44cfc74-*`, or an earlier measurement that is named. *Run here*: a small C or Go program in scratch on this Mac, which counted pages and not time, because a builder's profile was running. *Inferred*: a conclusion of this note.

## Summary

- **At most 7 to 24 % of the CPU of the short reads can go by keeping pages warm**, 18 % for `cloakroom/find`. That is less than the 32.6 % that the question started from, which counts the locks too.
- **Three options look sound:** to skip reading the position by SQLite's data version; to run a read that ends within one call on the write connection while nobody writes; and to let a longer read borrow that connection while a second one stands by to write. The first saves the least and risks the least. The third costs the writer about five page reads each time it has to change connection.
- **Memory mapping saves about as much and keeps the connections as they are.** Its price is that a failed read of the disk kills the process, where the spec says that it stops the instance with an error. That is a question for the spec.
- **Shared cache, `read_uncommitted`, one connection for everything, and a page cache that ignores SQLite's order to empty itself look unsound** for s4ql.
- **A larger page cache, `cache_spill`, and another checkpoint size do not touch this cost.**
- **None of the systems studied keeps a reader's pages across another connection's commit.** They have one connection, or accept the loss, or make the read below SQLite cheaper.

## s4ql today

An instance has one write connection, `DB.w`, and one read connection for each `Reader` (`internal/core/core.go`, `internal/core/read.go`). A connection of the driver has a reader of its own, and the size of the `database/sql` pool sets how many there are. Readers run with `query_only = on`.

`Reader.Read` checks the lease, calls `conn.snapshot` (`begin`, the position in `s4ql_cache`, `pragma schema_version`, in one call into C), checks the lease again, and compares the position with what the write connection last committed. That comparison also finds a cache whose file was replaced. The read transaction stays open until the rows are closed.

`DB.Begin` takes the writer lock and holds it until the transaction ends. That includes the upload of the commit object and the swap of the manifest, so the lock is held across requests to S3. The cache commits after the swap. The core then runs a passive checkpoint on the write connection once the log holds 1,000 frames (`internal/core/checkpoint.go`).

The page cache of each connection is SQLite's default, 2,000 KiB. Memory mapping of the database and shared cache are compiled out (`internal/sqlite/options.h`).

**Why the pages go.** At the start of a read transaction, SQLite compares its copy of the header of the wal-index with the shared one (`walIndexTryHdr`, line 70907). If one byte differs, `pagerBeginReadTransaction` (63607) calls `pager_reset` (62115), which empties the whole page cache of that connection. SQLite does not look at which pages the commit changed. A connection's own commits do not do this to it.

## What can be gained at most

Two figures of the question need a correction, from the same result files.

- **32.6 % of `find` is all calls into the file system**, of which `pread64` is 22.8 % and `fcntl64`, the locks of the wal-index, 9.7 %. For `stretch` the 25.1 % has 22.1 % of `pread64`. No option that keeps pages warm saves the locks.
- **21.2 % is `trails/repaint`** (the cloakroom has no such operation), and it is nearly all `fsync` (11.0 %) and `pwrite64` (6.9 %). `pread64` is 1.4 %. The writes gain almost nothing from any option here.

The 24.2 % of `conn.snapshot` also overlaps with both: page reads and locks happen inside it.

SQLite in the benchmark uses one connection for reads and writes, so its page reads are the floor for a warm page cache of 2,000 KiB. If each page read costs the same, this is the most that warm pages can save:

| Operation | Pages read, s4ql | Pages read, SQLite | `pread64` | Saved at most |
|---|---|---|---|---|
| `cloakroom/find` | 4.33 | 1.03 | 2.69 µs, 23.4 % | 2.1 µs, 18 % |
| `trails/post` | 2.83 | 0.67 | 1.56 µs, 17.5 % | 1.2 µs, 13 % |
| `ladders/player` | 3.59 | 0.85 | 2.09 µs, 30.8 % | 1.6 µs, 24 % |
| `ladders/around` | 15.33 | 5.65 | 6.86 µs, 37.5 % | 4.3 µs, 24 % |
| `trails/stretch` | 14.73 | 6.86 | 7.89 µs, 22.5 % | 4.2 µs, 12 % |
| `trails/trails-at-post` | 5.56 | 1.59 | 2.83 µs, 15.4 % | 2.0 µs, 11 % |
| `trails/open-faults` | 38.25 | 21.49 | 21.77 µs, 16.5 % | 9.5 µs, 7 % |

The first four columns are measured and the last is inferred from them. These are CPU times under Linux in a container with the file in the kernel's cache, where one page costs about 0.6 µs.

**How the pages split** (run here). A table of 200,000 rows without rowid, a write of one row with the position, and then two reads by key, each with the position and the schema version:

| | Pages | Of them page 1 | From the log |
|---|---|---|---|
| First read after a commit, now | 6.00 | 1.00 | 1.06 |
| Second read after the same commit, now | 2.75 | 0 | 0.06 |
| First read on the connection that wrote | 1.00 | 0 | 0 |

The first read takes page 1, the page of the position, the path through the tree, and the leaf. The page from the log is the position, which every commit writes. The last page is the leaf, which the page cache of 2,000 KiB rarely holds. An application that writes rarely has a small share of the first kind, and gains little from all of this. In the workload of `find` about half the operations write.

## 1. Read on the connection that wrote last

**What it is.** The write connection's page cache survives its own commits. A read that runs on it finds the inner pages there. A second connection must stand by, because a `Rows` can stay open for as long as the caller likes, and nothing else may write on the lent connection meanwhile.

**What it gains at most.** The table above. The earlier measurement of 2026-12-30 (`docs/todo/statement-cost.md`) agrees: 4.33 to 1.00 pages for `find`.

**What a read sees while a write is open on that connection.** The uncommitted changes. *Documented*: ["there is no isolation between operations that occur within the same database connection"](https://sqlite.org/isolation.html), and whether an open `select` sees a later write on its own connection is undefined. Run here: with an update open, a read on the same connection gave the new value and a read on another the old one. So two rules are needed, and they are absolute:

1. No read of another caller runs on a connection that has a write transaction open, which in s4ql lasts through the requests to S3.
2. No write transaction begins on a connection that is lent.

With both, the lent connection holds a plain read transaction of SQLite's, and isolation is as documented. s4ql has to keep the rules itself. SQLite does not refuse a breach: a `begin immediate` on a connection with a read transaction open fails with an error, but an `insert` in that transaction works, and the open `select` then gave the new row too (run here).

**What a long `Rows` on it blocks.** With two connections, no write. The lent connection's snapshot holds back checkpoints as any reader's does. A checkpoint on a connection with an open statement is refused with `SQLITE_LOCKED` (run here), so the checkpoint has to run on the one that wrote.

**The cost moves to the writer.** When the writer has to use the other connection, that one's pages are stale. Run here, with the two changing places at every write:

| | Write | First read | Second read |
|---|---|---|---|
| Now | 1.99 | 6.00 | 2.75 |
| One connection | 1.98 | 1.00 | |
| The two always change places | 6.97 | 2.75 | |

The pages of a write include about one for each commit that the checkpoint reads from the log. So to change places at every write reads more pages in all than today, and it reads them under the writer lock. The gain is there only if the writer keeps its connection unless a read holds it at that moment.

**Two forms.**

- **1a: only reads that end within one call.** The read takes the writer lock if it is free, and uses its own connection if not. It runs on `DB.w`, copies its row, and ends its transaction before the caller gets the row. No `Rows` ever holds the connection, and no second write connection is needed. A writer waits for one such read, which is microseconds. This suits `find`, `post`, and `player`, and not ranges, unless a small result is copied first.
- **1b: a longer read borrows it too**, and a second connection takes the role of the writer until the rows are closed.

**Limits of both.** One read at a time can have the warm connection, so parallel reads gain little. While a transaction commits to S3, the lock is taken and reads use their own connections. Those are warm between commits, but not for the first read after each.

**Risks.** `DB.w` appears in nine files of the core. The catch-up, the load and the writing of snapshots, and the lease task use it under the writer lock, and the temporary tables of keys and the prepared statements belong to it. 1a leaves that as it is. 1b turns the write connection into a role that moves. The lease checks and the comparison of the position must stay on both paths. `query_only` no longer protects a lent connection, unless it is switched for each loan. `host.Semaphore` has no attempt without waiting, which both forms need, and a stream of short reads must not starve a writer.

**To test.** Planted bugs that lend during an open write, that begin a write on a lent connection, and that lend the connection that wrote before the last. Each must show in the simulation as an uncommitted read, a changed snapshot, or a stale one. Also the end of the instance, the loss of the lease, and a cancelled context during a loan, and `Rows` left open while the same caller writes.

**Documented by SQLite:** yes, both the isolation rules and that its own commits leave a connection's snapshot current. That the pages stay cached is source only. Correctness does not depend on it.

## 2. One connection for everything

**Gain at most.** The same table, and there is no second connection to keep.

**Cost.** A read waits for every write, here through the requests to S3, and a write waits for every open `Rows`. An application that writes before it closes its rows waits for itself. The spec says that reads run in parallel, "even while a write is in progress". The option contradicts that sentence.

**Documented by SQLite:** yes. The systems that do this (below) own the caller's model of execution too, which a `database/sql` driver does not.

## 3. Shared cache, or another page cache across connections

**Shared-cache mode.** *Documented*: it is ["an obsolete feature"](https://sqlite.org/sharedcache.html), its use "is discouraged", and builds are encouraged to leave it out, as s4ql's does. It replaces snapshots by locks on tables: a table has many read locks or one write lock, held until the transaction ends, and a statement that does not get its lock fails with `SQLITE_LOCKED`. A read of a table that an open transaction has written would fail for as long as that transaction takes, including its requests to S3. That breaks "reads run in parallel".

**In WAL mode in another form.** SQLite has none for pages. What connections share is the wal-index, which says where a page is, not what it holds. `SQLITE_CONFIG_PCACHE2` lets an application supply the page cache, but there is one cache object for each connection, and it is [documented](https://sqlite.org/c3ref/pcache_methods2.html) that on `xTruncate` "the cache must discard all existing cache entries" from that page on. To keep them breaks the contract, and the cache cannot know which version of a page is meant, since it sees page numbers only. This looks unsound.

**A cache below SQLite, in the VFS.** s4ql could keep pages of the file in memory under `xRead` and drop a page when a connection writes it. SQLite still decides the version, since the wal-index is asked first, so isolation stays SQLite's. The gain is at most the system call: a copy and a lock stay, and so does the work of SQLite. It is at most the whole `pread64` column, less the copies, and it also serves the leaf pages that a warm connection still misses.

- **Risk:** the cache must see every write. The write connection's checkpoints go through the same VFS. Another process does not, and s4ql allows a second instance on the same cache file, which writes while this one does not hold the lease. So the cache must be emptied at least whenever the lease was not held. A missed case gives wrong pages without an error, which is the worst kind of fault.
- **To test:** every page served compared with the file in the simulation, two instances on one cache, a file that grows, and a planted bug that misses a write.
- **Documented by SQLite:** the contract of `xRead` is. This use is not described. dqlite and LiteFS, below, do something of the kind.

**Drop only the pages that the commits changed.** The wal-index holds the page number of each new frame, so a reader could keep the rest. SQLite has no such mode. It would mean a change to SQLite's code, and the spec says that s4ql uses the official code at a pinned version.

## 4. Memory mapping for reads only

**What it is.** `pragma mmap_size` on the read connections alone, which needs a build with `SQLITE_MAX_MMAP_SIZE` above 0. SQLite then uses a page of the file where it lies. Two kinds of page are still read by `pread` (source, `getPageMMap`, 66014): page 1, and every page that is in the log.

**Gain at most.** On 2026-12-31 a mapping served 300 of 500 pages where the writer changed another row, and 200 of 500 where it changed the row that was read. In the count above, 76 % of the pages of the two reads together are neither page 1 nor in the log, leaf pages included. So the bound for `find` is about 18 % (inferred), less the cost of page faults, which was not measured. SQLite [says](https://sqlite.org/mmap.html) that performance does not always increase.

**Isolation and concurrency** do not change. A reader's snapshot is still chosen through the wal-index, and a checkpoint does not overwrite what a reader needs.

**The risk, exactly.** *Documented*: an I/O error on a mapped file "cannot be caught and dealt with by SQLite", and the signal "results in a program crash". For a local file that only this process writes:

| Case | With `pread` | With a mapping |
|---|---|---|
| The disk or the file system fails to read a page that is not in the kernel's cache, or the disk is gone | an error, and the instance stops | `SIGBUS` |
| The file is shorter than the mapping | a short read | `SIGBUS` ([mmap(2)](https://man7.org/linux/man-pages/man2/mmap.2.html)) |
| The page is in the kernel's cache | no error | no error |
| The disk is full | not a matter of reads | none: SQLite maps the file for reading only |
| The file is deleted or replaced by a rename | reads go on in the old file | the same |

s4ql itself does not cause the second case, by reading: a checkpoint cuts the file to the size of the database (`walCheckpoint`, 70516), and without `vacuum` and `auto_vacuum`, which the core does not use, that size never falls. Something outside the process that cuts or overwrites the file in place does cause it. So for a file that only this process writes, what is left is a failing disk, or a file system that finds a bad checksum.

Go cannot turn the signal into an error here. Run here with Go 1.27.5: a program mapped a file, cut it, and read it. In Go code, with `debug.SetPanicOnFault`, the fault was a panic that could be recovered. In C called through cgo it ended the process with `SIGBUS: bus error` and "signal arrived during cgo execution". SQLite reads the pages in C.

**What a crash would mean.** Commits are in S3 before they are in the cache, so no acknowledged commit is lost. But the whole application dies, the lease is not released, and the spec's "a local I/O failure stops the instance", with an error on every later call, would not hold for reads.

**The process has a mapping already.** The wal-index, the `-shm` file, is always mapped in WAL mode, as `options.h` says. The risk is there today for a small file that is in use all the time. A mapping of the database extends it to cold pages.

**Other cautions.** SQLite's documentation warns that the system needs a unified buffer cache and that some are buggy and "can lead to corrupt databases".

**To test.** The fault tests work through `faultvfs`, which cannot inject a fault into a mapping, so an I/O error of a mapped page could only be tested by a process that is meant to die. Before any decision: page faults and time on Linux, with and without the mapping.

**Documented by SQLite:** yes, with the risk.

## 5. Page cache size, `cache_spill`, the log, `read_uncommitted`

- **A larger page cache** does not help after a commit, since the whole cache is emptied. Run here: 6.00 pages with 2,000 KiB and with 64,000 KiB, as on 2026-12-31. On the connection that wrote, it does help: the first read went from 1.00 to 0.21 pages. So it would add to option 1, at the cost of memory for that one connection.
- **`cache_spill`** is *documented* as whether dirty pages may be written in the middle of a transaction. Readers have none.
- **The log and checkpoints.** Of a first read, 1.06 of 6.00 pages came from the log. On 2026-12-31 it was 100 of 500, and 200 of 500 when the row that was read had changed. A page costs one `pread` from either file, so a smaller log saves no page read. Checkpoints after every commit would add a sync of the database for each write. A passive checkpoint does not empty a reader's cache (run here).
- **`read_uncommitted`** is *documented* to have an effect only between connections that share a cache. It would do nothing in this build, and with a shared cache it would allow dirty reads.

None of these has a gain on the reads as they are now.

## 6. SQLite's data version

**What it is.** A number that each connection keeps. If it has not moved since the connection last read the position and the version of the schema, both still hold and need not be read.

**What SQLite guarantees.** *Documented* for [`pragma data_version`](https://sqlite.org/pragma.html#pragma_data_version): two values from the same connection "will be different if changes were committed to the database by any other connection in the interim", and the value is "unchanged for commits made on the same database connection". Values of two connections cannot be compared. For [`SQLITE_FCNTL_DATA_VERSION`](https://sqlite.org/c3ref/c_fcntl_begin_atomic_write.html#sqlitefcntldataversion) it says that the number changes with any change of the file, by the connection itself too. Both promise the direction that s4ql needs: a commit changes the number. Neither promises that the number stays when nothing was committed.

**What the source does.** The number is `Pager.iDataVersion`. It goes up in `pager_reset`, the function that empties the page cache, and when the connection itself commits. The pragma takes its own commits out again. So in WAL mode "the number is unchanged" and "the pages were kept" are one event, decided by the comparison of the wal-index header. That header holds a counter of the transactions, the salts of the log, and checksums. The number has 32 bits, and would have to go round completely between two reads of one connection to deceive it.

**Run here, on a reader:**

| What happened before the read | Number |
|---|---|
| Nothing; a passive checkpoint; a write of another connection that is open or was rolled back | unchanged |
| One commit, or three, of another connection | one higher |
| A checkpoint that truncated the log, with no commit | one higher |

**One trap.** The file control does not begin a read. After a commit by another connection it gave the old number before `begin` and after `begin`, and the new one only after the first read of the transaction. It must therefore be asked after something has fixed the snapshot. `pragma data_version` opens the read transaction itself (source: `OP_Transaction` comes before `OP_ReadCookie`), so `begin` and the pragma fix the snapshot and give its number.

**Gain at most.** `docs/todo/statement-cost.md` puts the two statements and the page of the position at 12 % of `find`. Only reads with no commit since the connection's last read gain, about half in this workload, and those already have the page in memory. What they save is the running of the statements. The reads after a commit, which are the dear ones, save nothing. Where reads are the most of the load, nearly every read gains.

**Risks.** Few. The remembered position must still be compared with the position of the write connection, as `Reader.Read` does, because that is what finds a file that was replaced. Run through that case: the reader's file does not change, so its number stays, the remembered position is the old one, and the comparison stops the instance as now. Both lease checks stay. An error while the position is read must forget what is remembered.

**To test.** A planted bug that trusts the position without the number, and one that asks for the number before the snapshot is fixed. A second instance on the same cache, a catch-up, a change of the schema, and a replaced file.

**Documented by SQLite:** yes. SQLite's own full-text search relies on it: FTS5 reads `pragma data_version` to know whether its cached structure holds (`fts5IndexDataVersion`, 258617).

## 7. Keeping read snapshots open

**A read transaction held across statements.** The reader keeps its transaction open when the rows are closed. At the next read, if the write connection has not moved the cache since, which the core knows from `DB.cache` without asking SQLite, the snapshot is still the newest state and is used again. It saves `begin`, `rollback`, the locks, and the position: at most the 24.2 % of `snapshot` and the 7.6 % of the end of the read for `find`, and again only where no commit came between. After a commit the reader must begin anew, with an empty page cache.

**What it does to checkpoints.** *Documented*: an open read transaction means that a checkpoint "cannot reset the WAL file", and with always one reader "the WAL file will grow without bound" ([wal.html](https://sqlite.org/wal.html#avoiding_excessively_large_wal_files)). Run here: with a snapshot held during two commits, a checkpoint copied 5 of 9 frames, and all 9 after its release. In a pool, an idle connection would hold its snapshot until somebody uses it. So every commit, or a timer, would have to end the snapshots of idle readers, and that touches a connection from another goroutine than its user's. Litestream holds such a transaction on purpose, in order to keep others from checkpointing.

**`sqlite3_snapshot`.** *Documented*: a handle to a state, with which another connection can begin a read of that older state, and which fails if a checkpoint has overwritten it. It needs `SQLITE_ENABLE_SNAPSHOT`, which the build does not set. It keeps no pages: where the connection's last state differs from the snapshot, the cache is emptied as always (source, `walBeginReadTransaction`). And an older state is not what s4ql may serve, since a read must see every acknowledged commit. It solves another problem.

**To test.** The size of the log with idle readers, a lease that is lost and taken again while a snapshot is held, and a planted bug that uses the snapshot after a commit.

**Documented by SQLite:** yes, with the warning about the log.

## 8. Doing nothing

`find` takes 11.5 µs of CPU in the Linux profile, 2.5 times SQLite's 4.6. SQLite pays for 1.03 pages and the same three locks, so with the pages of a warm connection `find` would be at about 9.4 µs, twice SQLite's (inferred). On the Mac the median is 9.3 µs at the scale medium and 8.8 at the scale small, against 3.1 and 2.2.

What is left either way: the locks, 9.9 %, the leaf page, and everything in Go. For writes the question does not matter, as shown above. The cost of doing nothing is a fixed number of page reads after each commit: the height of the trees, page 1, and the position. Nothing is at risk.

## What others do

Read in the code at the commits named, on 2027-01-02.

- **rqlite** ([`db/sources.go`](https://github.com/rqlite/rqlite/blob/40a7690ef341f5cc7fe2c3a83b126cce8c85c4f0/db/sources.go#L180-L262)): a writer limited to one connection, and a separate pool of read-only ones, up to 256 by default (`-db-max-ro-conns`). Idle readers close after 30 seconds. No mapping, no shared cache, and no handling of pages after a commit was found.
- **PocketBase** ([`core/db_connect.go`](https://github.com/pocketbase/pocketbase/blob/7f2773ec234b62d0b80ca47c508397cb3d0da3ea/core/db_connect.go), [`core/base.go`](https://github.com/pocketbase/pocketbase/blob/7f2773ec234b62d0b80ca47c508397cb3d0da3ea/core/base.go#L1265-L1273)), on modernc's driver: a pool of up to 120 connections, and a second pool of one for writes, each connection with a page cache of 32,000 KiB. Nothing more.
- **mattn's driver:** a collaborator [recommends](https://github.com/mattn/go-sqlite3/issues/1179#issuecomment-1638083995) the same two pools and advises against shared cache, which brings `SQLITE_LOCKED`. The [README](https://github.com/mattn/go-sqlite3/blob/bf5e1bc41596eafc6391401a47e14044abf7891e/README.md) still suggests `cache=shared` or one connection against "database is locked".
- **Durable Objects:** the runtime, workerd, holds one SQLite handle in an object's storage ([`actor-sqlite.h`](https://github.com/cloudflare/workerd/blob/8163594ee5ed57aa893f56ef5609473600e993f0/src/workerd/io/actor-sqlite.h#L110)), and an object is ["inherently single-threaded"](https://developers.cloudflare.com/durable-objects/platform/limits/). That is option 2, with an execution model that fits it. Its own VFS [refuses to map](https://github.com/cloudflare/workerd/blob/8163594ee5ed57aa893f56ef5609473600e993f0/src/workerd/util/sqlite.c++#L2282), for a reason of its own: a mapped in-memory file cannot grow.
- **D1:** a database is ["inherently single-threaded, and processes queries one at a time"](https://developers.cloudflare.com/d1/platform/limits/). How its connections are set up inside could not be found.
- **Bedrock** ([`SQLitePool.cpp`](https://github.com/Expensify/Bedrock/blob/6eb6fad7f4bfb6c382d8a7e64117a19f9a1ea887/sqlitecluster/SQLitePool.cpp), [`SQLite.cpp`](https://github.com/Expensify/Bedrock/blob/6eb6fad7f4bfb6c382d8a7e64117a19f9a1ea887/sqlitecluster/SQLite.cpp#L430-L451)): a pool of handles that read and write with `begin concurrent` on a branch of SQLite. It is the one that maps: with `-mmapSizeGB`, one mapping is shared by all handles of the process, by a change in its SQLite (`SQLITE_SHARED_MAPPING`). Without the flag it does not map. Its handler for `SIGBUS` logs a stack and aborts.
- **dqlite** ([`src/vfs.c`](https://github.com/canonical/dqlite/blob/15a911c0c43cff9cf6c915d292243e08c3eeef95/src/vfs.c#L1334)): a VFS of its own that keeps the database and the log in memory. A connection still loses its page cache, but each page read is a `memcpy` and not a system call. That is the cache below SQLite of option 3, where the memory is the only copy and so cannot be stale.
- **LiteFS** ([`db.go`](https://github.com/superfly/litefs/blob/062cff95225b072abd86897e7237bab7864d1a2c/db.go#L1112), [`fuse/file_system.go`](https://github.com/superfly/litefs/blob/062cff95225b072abd86897e7237bab7864d1a2c/fuse/file_system.go#L152)): a file system under an unchanged SQLite. It leaves pages in the kernel's cache and invalidates the range of each page that replication writes. SQLite's own caches work as always.
- **libSQL's server:** an experimental setting, `LIBSQL_EXPERIMENTAL_PAGER`, installs a page cache by `SQLITE_CONFIG_PCACHE2` ([`pager.rs`](https://github.com/tursodatabase/libsql/blob/b54f93694f31b8f77deeaa5b01f342051979c0a4/libsql-server/src/pager.rs)). Connections share its memory and not its pages: each has a map of its own, and `truncate` drops the pages.
- **Turso,** the engine written anew in Rust, empties the connection's page cache when another has committed, with the comment "this is default SQLite behavior, we can probably do better with more granular invalidation" ([`pager.rs`](https://github.com/tursodatabase/turso/blob/78f8f1e689d194ef62fa688bf4d2dbb25053f624/core/storage/pager.rs#L3548-L3559)). Its `Database` has a field `_shared_page_cache`; no use of it for reading pages was found.
- **Litestream** ([`docs/SQLITE_INTERNALS.md`](https://github.com/benbjohnson/litestream/blob/f5caac052965d1a328b6192fbafb4cc3c5a60328/docs/SQLITE_INTERNALS.md)): runs beside the application, holds a long read transaction against foreign checkpoints, and has nothing to say on the application's readers. Its [tips](https://litestream.io/tips/) do not mention page caches or mapping.

On mapping in general, [Crotty, Leis, and Pavlo (CIDR 2022)](https://www.cidrdb.org/cidr2022/papers/p13-crotty.pdf) name the same problem: any code that touches mapped memory "can now produce a SIGBUS that the DBMS must deal with via cumbersome signal handlers".

Not found anywhere: a system that lends its warm write connection to readers. That is absence in the code that was searched, not proof.

## Comparison

"Gain" is the bound for `cloakroom/find`. Bounds of different options overlap and do not add up.

| Option | Gain at most | Correctness | Concurrency | Relies on documented behaviour |
|---|---|---|---|---|
| 1a. One-call reads on the write connection | 18 %, short reads only | dirty reads if the lock rule is broken | a write waits microseconds; one warm read at a time | yes |
| 1b. Lend it to longer reads too | 18 %, and 7 to 24 % of the others | the same, and the writer's role moves | none waits; a displaced writer reads about 5 pages more | yes |
| 2. One connection | 18 % | none of its own | reads and writes wait for each other; against the spec | yes |
| 3a. Shared cache | not measured | other isolation rules | reads fail on tables being written | yes, and discouraged |
| 3b. A page cache that keeps pages | not measured | wrong pages | none | no, breaks the contract |
| 3c. A cache in the VFS | under 23 % | wrong pages if a write is missed | a lock in `xRead` | the VFS contract, not this use |
| 4. Mapping for readers | about 18 % | none, but a disk error kills the process | none | yes, with the risk |
| 5. Cache size, spill, log, `read_uncommitted` | 0 | none, but dirty reads for the last with a shared cache | none | yes |
| 6. Data version | 12 %, only without a commit between | a stale position if asked too early | none | yes |
| 7. Snapshots held open | 32 %, only without a commit between | a stale snapshot if kept too long | checkpoints are held back | yes, with a warning |
| 8. Nothing | 0 | none | none | |

## Where this leaves it

This is not a decision.

**Look sound:** 6, 1a, 1b, and, if the spec's rule on I/O errors were changed, 4. 6 and 1a complement each other: one helps a read without a commit before it, the other a read after one. 1b has the largest reach and the most to get wrong.

**Sound but doubtful:** 7, since it needs a second mechanism to let go of idle snapshots before the log grows, and 3c, since its faults would be silent.

**Look unsound for s4ql:** 2 and 3a, which break the spec's rule on parallel reads; 3b, which breaks SQLite's contract; and `read_uncommitted`. The rest of 5 is harmless and has no effect.

**The strongest case against acting at all:** the gain is at most about 2 µs for a read by key, only after a commit, in a workload where half the operations write. Each write there takes 40 µs and more, and its requests to S3 come on top.

### Open questions

1. How often does a read follow a commit in the use that s4ql is meant for? It decides between 6 and 1, and neither helps the other's case.
2. May a write wait for a read for some microseconds, as in 1a? The spec says that a second writer waits for the first, and nothing on a writer that waits for a read.
3. How many reads that are not by key fit into one call, if a small result is copied first? With an answer, 1a may make 1b unnecessary.
4. In 1b, what does a displaced writer cost in time, and how often is it displaced while reads run in parallel?
5. Is the death of the process on a failing disk acceptable, given that commits are safe in S3 and a spare can take over after the lease times out? If not, 4 is out.
6. What does a mapped page cost on Linux, with its page fault, beside a `pread` of 0.6 µs? Not measured.
7. What share of `find` do the two statements of option 6 really take in a read without a commit before it? The 12 % is over all reads, and includes page reads that only the others make.
