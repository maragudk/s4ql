# Snapshots of the log, and listing the log in the store: a design study

Date: 2026-12-25. Asked by the lead, after Markus decided that day: "Yes, start the snapshots design study, but I think having both A and C might make sense." The question: **what is a snapshot of the log, who vouches that it is right, and how do a listing and a snapshot work together, so that opening a database stops costing one request after another for every commit ever made?**

**Letters.** This note uses the lead's: **A** is listing the log in the store, **B** is extra pointers in commit objects, **C** is snapshots. The table in `docs/todo/storage-core.md` on the branch `cold-open` uses others: there A is the walk that keeps its bytes, B the listing, C the pointers, and D snapshots.

**Studied:** s4ql `main` at 524bdcf7; the branch `cold-open` at 291722cc, its notes only; SQLite 3.54.1. The systems in [section 6](#6-what-other-systems-do) by their documentation and issues on 2026-12-25, and by the older notes [litestream-vfs.md](litestream-vfs.md), [slatedb.md](slatedb.md), [object-storage-architectures.md](object-storage-architectures.md), [tigris-probe-results.md](tigris-probe-results.md), [commit-identity.md](commit-identity.md), and [log-hunt-2026-12-25.md](log-hunt-2026-12-25.md).

**Marks:** **[M]** measured here. **[C]** read in code. **[D]** read in documentation, an issue, or an earlier note. **[I]** inferred or calculated. Web pages were read through a tool that extracts passages, so check a quote at its link before using it elsewhere.

## Summary

- **A snapshot should be the whole state in s4ql's own format:** the schema and every row, sorted by key, in the encodings of the commit objects, split into parts that are named by their checksums. It should not be the SQLite file of a cache.
- **The log should vouch for it.** Every commit object carries a digest of the whole state after it, computed by the writer from its cache. A snapshot is made by replay of the log, and must have the digest that its commit carries. So the two sides that must agree come from different code: the statements that wrote the cache, and the replay of what the log says they did.
- **That digest is worth having without snapshots.** Today nothing in production ever compares a writer's cache with its log [C]. With one instance, a commit object that says something else than the cache is found only when the cache is lost.
- **Replay is not deterministic to the byte in a way to rely on.** Two cold replays gave the same file; a replay in two parts differed in the header; the writer's own cache differed in 83 of 84 pages [M]. The logical form does not have this problem.
- **Listing (A) comes first and stands alone.** It needs no change of a format and no number in a name. It decides what to download, never what is applied.
- **Keys need no sequence number.** The listing's time of last change is a good enough hint for "newer than the snapshot". The price is that a listing reads every key of the log. If that matters, one extra pointer in each commit object is better than a number in the key: this is the reason to look at B again.
- **Keep every commit at first.** Deleting is a step of its own, last, and changes four promises of the spec.

| 10 ms a request, 32 at once | 2,000 commits | 100,000 | 10,000,000 |
|---|---|---|---|
| walk, two downloads each (`main`) | 40 s [D] | 33 min | 56 h |
| walk, one download each (`cold-open`) | 20 s [D] | 17 min | 28 h |
| listing (A) | 0.65 s | 31 s | 52 min |
| snapshot + listing, 1,000 commits after it | 0.33 s + load | 0.4 s + load | 3.5 s + load |

Latency only, calculated [I] unless marked. "Load" is the snapshot itself: 5.5 s for 200,000 rows on a machine under a load of about 50 [M].

**The strongest argument against the recommendation:** the digest is a new way for a healthy database to stop. If the writer and the reader compute it differently for equal data, the data is right and the instance refuses it. CockroachDB's checker met exactly that: equal data in two encodings [D]. So the digest runs in the simulation and the generated checks before anything rests on it, and its definition must be small.

## 1. How it works today

- **The manifest names one thing of the log:** the head of the branch `main`, beside the lease and a version. Fields that it does not know are kept and written back, at every level (`internal/format/manifest.go`) [C]. So a later field, such as a pointer to a snapshot, survives an older writer.
- **A commit object names its parent,** and holds a version, the wall-clock time, 16 random bytes, the changes, and the annotations (`proto/s4ql/v1/commit.proto`) [C]. It does not say how many commits came before it.
- **A commit object lives at `commits/<first two digits>/<name>`,** where the name is its SHA-256 (`DB.commitKey`) [C]. The 256 folders let a listing run in parallel.
- **Bytes are checked against the name on every download, and before anything is applied.** A mismatch is downloaded once more and then stops the instance [C].
- **What a commit object says is checked for fitting, not for truth.** Replay refuses a delete of a missing row, a second create of a table, or a value of a wrong type, with `ErrLogBroken` (`replay.go`) [C]. A row with a wrong but valid value passes. The hunt of today found no such fault, and nothing at run time would report one [D].
- **The cache records** its layout version (6), the name of the last commit applied, and the identity of the database, in one row of `s4ql_cache`, in the transaction that applies the commit [C].
- **A cache at the head is trusted without a look at the log.** `catchUp` returns at once if the position equals the head [C].
- **A leftover** is a commit object whose swap failed. It is well formed, its parent can be the position of a cache, and only the chain from the head shows that it is not in the log. A cache whose position the walk does not meet stops the instance with `ErrCacheNotInLog`. That also catches the cache of a database that was deleted and made again [C].
- **An instance that lost its lease during a commit walks the log too.** `Tx.inLog` goes back from the new head to the parent of its transaction, to learn whether its commit landed [C]. It needs those commit objects.
- **Nothing is ever deleted.** `store.Store` has `Get`, `Create`, and `Swap`, and neither a list nor a delete [C]. Leftovers stay too.

What the spec promises, in `docs/spec.md` [D]:

- S3 holds a log "with no snapshots in the first design".
- Names carry "no metadata", and the one pointer "identifies the whole history, and a reader can verify every commit object against its name".
- "The cache can be rebuilt from it at any time", and a cache whose position is not in the log "is refused loudly, not rebuilt silently".
- "Every version of s4ql reads what any older version wrote", from version 1 on. The schema's comment adds: "From version 1 on, commit objects are kept forever."
- S3 is strongly consistent for "a read or listing". So a listing needs no new demand on the store.

Why keys hold no number: on 2026-11-10 Markus asked that "no metadata should be in log key names". The answer that day said what it costs: "commit numbers in the names plus a listing, is off the table", and "the natural tool is extra pointers inside the files" [D].

## 2. What a snapshot is

### (a) The SQLite file of a cache

Measured on a log of 601 commits with random inserts, updates, and deletes of 3,000 keys [M]:

| compared with one cold replay | pages that differ | after `vacuum into` |
|---|---|---|
| a second cold replay | 0 of 84 | 0 of 73 |
| a cache that caught up in two parts | 1, only bytes 24-27 and 92-95 of the header | 0 |
| the writer's cache | 83 | 0 |
| the writer's cache, after one transaction that made and dropped an index | not compared | 1, the schema cookie |

- **The bytes depend on the history of the instance,** not only on the log: when it closed, which statements ran, and an index that never reached the log. The header also holds the version of SQLite that wrote it last (https://sqlite.org/fileformat2.html) [D], so an upgrade changes the bytes.
- **So nobody else can compute its checksum again.** Another instance would have to read the file and compare it row by row.
- **It holds what belongs to one instance or one layout:** the cache's own table, the identity, free pages. The layout had six versions in six weeks. A snapshot of an old layout is of no use to a new s4ql, unless every version reads every older layout for good.
- **It makes SQLite's file the truth in S3** once older commits go. The spec says that S3 holds the truth "in our own format".
- **It copies damage that a row-wise reader would meet,** such as an index that does not match its table. Litestream's issue #1164 is of this kind: a race with a checkpoint put torn pages in the backups, the source stayed sound, and only an integrity check after a restore showed it [D].
- **Its merit is speed.** A download is ready to use, with its indexes. That is worth keeping in mind as a disposable copy, never as a snapshot.

### (b) The state in s4ql's own format: recommended

A snapshot is a commit that creates everything: each table, its rows in the order of the key, and its indexes in their order.

- **It says the same on every instance and every version of SQLite,** since it is made from values. Two instances that write it with the same encoder get the same bytes and so the same name, which makes a second upload harmless [I].
- **The code that reads it exists.** An object with a create, 200,000 rows, and an index, written with today's `format.CommitWriter`, was replayed as one commit by today's reader, and gave the same state [M]. All checks of values come with it.
- **It falls under the compatibility rule** that commit objects are under, and adds no second one.

| 200,000 rows of about 115 bytes, one index [M] | |
|---|---|
| log of 201 commits | 21.8 MB |
| logical snapshot | 21.8 MB, 10.4 MB with gzip |
| SQLite file | 25.3 MB, 12.3 MB with gzip |
| writing the snapshot from a cache | 3.6 s |
| loading it into an empty cache | 5.5 to 5.9 s |
| replaying the 201 commits | 6.5 to 9.8 s |

The machine had a load of 40 to 50 on 12 cores, so compare the numbers with each other only. They show a limit: **for a database that only inserts, a snapshot saves requests, not work.** It saves work where rows were changed or deleted since.

### (c) Incremental forms

- **Merged commits,** as in an LSM tree or Delta's log compaction: one object with the net effect of commits x to y. It shortens the tail and never removes the need for a base. It would come after snapshots, if at all.
- **Parts that are shared between snapshots.** A snapshot is a small object that lists parts, each a range of one table, named by its checksum. If the cuts between parts depend on the keys and not on a count, an unchanged range gives the same part, and a new snapshot uploads only what changed. Git does this with trees.

**Recommended: (b) in parts from the start.** Parts solve the limit of 5 GiB for one write without multipart uploads, whose conditional behaviour differs between stores and was only probed on Tigris. They load in parallel, and a damaged one is downloaded alone. Cutting by keys can come later without a change of the format.

### What it holds, and what it costs

- **To describe itself:** a version; the commit it stands for and its number in the log; the first commit of the log, which tells two databases apart; the digest of the state; the parts with their names, tables, and counts of rows; and the snapshot before it.
- **Who writes it.** Inline at a commit would make one commit pay for the whole database. The holder in the background is right for the common case of one instance. A spare or a command could build one too, since the build only reads the log, but only the holder can put it into the manifest.
- **When.** By weight, not by a number of commits: when the commits since the last snapshot cost about as much to fetch as the snapshot itself, with a floor for small databases. Then opening costs at most about twice the state, and all snapshots together write a small multiple of what the log writes [I]. "Every 1,000 commits" would copy 10 GB again and again for a large database with small commits.
- **The name and the place.** A checksum, as for commits, and an entry in the manifest beside the head. It can travel with the next renewal or commit, so it needs no swap of its own.

Finding snapshots by listing alone was considered. It works, because the digest vouches and not the reference. But the manifest is read anyway, is changed only by the holder, and shows a snapshot only when it is complete. The manifest is better.

## 3. Trust

### Who can vouch

| option | catches | misses |
|---|---|---|
| **Only the manifest swap names it** | a snapshot by an instance that lost its lease | every wrong content: the lease says who wrote, not whether it is right |
| **The checksum in its name** | damage after it was made | content that was wrong when it was made |
| **A second instance builds the same one** | a fault of one machine | a fault of the replay, which both run; and there is often no second instance |
| **Sampling rows** | large faults | one wrong row |
| **A digest of the state in every commit** | see below | a fault that the writer's path and the replay share |

### The digest

- **What it is.** Each row is hashed with SHA-256, and the hashes of a table are added as 256-bit numbers. Rows are unique by key, so nothing cancels out by appearing twice. The sums, the schema of each table, and its indexes in their order are hashed into one digest of 32 bytes. The order of rows does not matter, so a commit updates it from the rows that it changed: the old hash is subtracted, the new one added.
- **What it covers:** every value with its type, NULLs, the names, types, defaults, and unique sets of columns, foreign keys when they come, and the definitions of indexes. **What it does not:** the content of SQLite's indexes, which each cache builds itself, and the annotations.
- **What it costs.** SHA-256 of a row of 115 bytes took 46 to 78 ns, a read of one row by its key 3 to 26 µs, and writing a row through a transaction about 60 µs [M]. So a commit pays for one more read of each changed row that existed. A full computation is a scan: 0.8 to 1.4 s for 200,000 rows [M].
- **Adding a column must not touch every row.** SQLite stores nothing for the old rows, so the digest should not have to either. The hash of a row can leave out the last columns whose value is their literal default, or NULL without one. An added column of a table with rows always has a literal default or NULL [C], so its old rows keep their hashes [I]. The price: an added column that gives old rows a wrong value is seen only by a full scan.

What each check finds [I]:

| fault | the digest in the commit, checked at replay | a full scan of the writer's cache against its running digest |
|---|---|---|
| the commit object garbles a value, or lacks a delete | yes | no |
| the writer changed a row and did not record that it did | no: the row is missing from both | yes |
| replay applies a change wrongly | yes, if the reader hashes what its cache holds and not what the commit says; for the old rows of an added column, only by a full scan | |
| the cache was changed on disk, or by another program | at the next change of that row, or by a full scan | the same |
| the statement computed a wrong value | no | no: the wrong value is the truth now |

The last row is the work of the oracle tests. A digest says that the log, the caches, and the snapshots are the same database, and nothing about whether it is the right one.

### How a snapshot comes to be trusted

1. **The builder makes it from the log,** not from the cache that serves: from the last snapshot and the commits since, in a scratch cache.
2. **Each commit that it replays must give the digest that the commit carries.**
3. **It scans the scratch cache in full** and compares again, writes the parts, reads them back from the store into a second pass of the digest, and compares once more.
4. **Only then** does the holder put it into the manifest.

So with one instance, each commit gets a second opinion within the time between two snapshots. Building from the serving cache would need no scratch file, and would lose exactly this. The cost is local disk for a second copy during the build, and the reads of the log.

### What a reader checks

- The name of each object that it downloads, and that the snapshot stands for the commit and the number that the manifest says.
- **That this commit is on the chain from the head.** The walk over the commits after the snapshot ends there, so it costs nothing extra.
- **That the state it loaded has the digest of that commit,** by a scan of what its cache holds after the load. The digest stands in a commit object, which the chain of checksums covers from the head.
- **The digest of every commit after it.**

**What it can never check without the older commits:** that the digest of that commit is itself what the log before it gives. It trusts the builder's replay for that. Only a replay from the first commit shows it, and only as long as the commits exist.

### When something is wrong

- **A snapshot is wrong or damaged, and the older commits are there.** The reader logs an error, takes the snapshot before it or the walk, and serves. That is safe, because what it then serves passes the same digests. The holder removes the entry at its next swap.
- **A commit's digest does not match.** The writer's cache and the log disagree, and nothing says which one is right. The instance stops with an error of its own, as for a broken log. A person must choose: this is the case that today goes unseen.
- **Neither may be repaired silently.** etcd raises an alarm for a person. CockroachDB logs an error or panics, since it cannot tell which side is at fault [D].

### Cases to design for

| case | what happens |
|---|---|
| Crash during the upload | Parts lie in the store without a reference. No reader sees them. The next build creates the same names or others. |
| The builder's instance loses the lease | The objects are still true, since they are of a commit on the log. Its swap is refused. The new holder may build its own. |
| The builder reads a commit that is not on the log | It cannot, if it takes the commit from the chain of a manifest that it read as the holder. The reader checks it again. |
| A build of s4ql with a bug in replay | The digest of the commit differs, and the build stops. If the writer has the same bug in code that both use (`conn.upsert`, `conn.delete`, `conn.create`), nothing at run time finds it. CI can: the simulation's model replays the log with code of its own (`mstate.apply`) and compares every cache with it [C]. The check on demand should use such a second implementation too. |
| Two snapshots of one commit that differ in bytes | Allowed, as after a change of the encoder. Both must give the digest. |
| A snapshot in a newer format than the reader knows | The reader takes an older snapshot or the walk if it can, and otherwise says that it needs a newer version. |
| A reader that is warm at a commit before the snapshot | Both ways must give the same state: the main invariant. It takes the commits if they are there and cheaper, and the snapshot otherwise, into a new cache file that replaces the old one when it is complete. |
| A cache at a leftover commit | While all commits are kept, the walk past the snapshot finds that the position is not in the log, and it is refused as today. After a deletion nobody can tell it from an old position: see section 4. |
| A crash while a snapshot is loaded | The load goes into a file that is not the cache yet. The next start deletes it and begins again. |

## 4. Retention

| option | storage | history | what else changes |
|---|---|---|---|
| **Keep everything** | grows with every commit, plus the snapshots | any commit can be restored, and the log can be checked from the start | nothing |
| **Delete commits before the newest verified snapshot** | about the state and its tail | none | everything in the list below; one wrong snapshot is final |
| **Keep commits back to a snapshot of a given age or number** | the state, some snapshots, and a window of commits | the window | the list below |

What a deletion breaks today:

- **`Tx.inLog`** may need commits back to the parent of an old transaction. A missing one leaves its outcome unknown, which the spec allows only for "a log that it cannot read" [C].
- **`ErrCacheNotInLog` loses its meaning for a cache that is older than the window.** An old position, a leftover, and the cache of a database that was deleted and made again look alike. The name of the first commit, recorded in the cache and in the snapshot, tells another database apart. A leftover it does not.
- **A reader in the middle of its downloads meets a missing object.** Before the newest snapshot this means "read the manifest again"; after it, a broken log. SlateDB has had several faults in this area, among them a collector that deleted files in use (#604) [D].
- **The spec's sentences** on the whole history, on verifying every commit object, and on rebuilding the cache from the log, and the schema's comment that commit objects are kept forever.

Rules for a deletion, if it comes: only the holder deletes; only commits before a snapshot that an instance has read back and checked, and that has been in the manifest for longer than any reader takes; at least two snapshots stay; a commit is deleted only if a replay has passed over it; and the manifest gets a new version, so that an older s4ql refuses instead of reporting a broken log.

**Backup and restore.** With everything kept, a backup is a copy of the manifest first and then of all that it reaches; in that order a commit made meanwhile does no harm. A restore puts the objects back and then the manifest. A cache that is ahead of a restored log is refused, as it should be [I]. Restoring an earlier point is a new manifest with an older head. With a deletion, a backup must also hold the snapshot, can lose objects while it copies, and restores only within the window.

**Recommended: keep everything until snapshots have been in use and checked for a while, and then a window that the application sets, with "forever" as the default.** The growth is real, but a wrong snapshot over deleted commits is the one fault here that cannot be undone. What is kept, for how long, and by which default is Markus's to decide.

## 5. Listing

### The operation

`List` gives the keys under a prefix, in pages, each with its size and its time of last change. It reflects every write and delete that completed before it started. A page can fail alone and is asked for again.

| store | what it promises for a listing [D] |
|---|---|
| Amazon S3 | "the results of a LIST will be an accurate reflection of what's in the bucket" (https://aws.amazon.com/s3/consistency/); 1,000 keys a request, in the order of the keys, but not in directory buckets, which also lack `start-after` (https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) |
| Cloudflare R2 | "the list operation will list all objects at that point in time" (https://developers.cloudflare.com/r2/reference/consistency/) |
| Google Cloud Storage | object listing is strongly consistent (https://docs.cloud.google.com/storage/docs/consistency) |
| Tigris | "A LIST immediately after a PUT includes the new object", within one region; global and dual-region buckets are eventual across regions (https://www.tigrisdata.com/docs/concepts/consistency/). Probed: 50 of 50 [D] |
| MinIO | "strict read-after-write and list-after-write", on xfs, zfs, or btrfs, and not on NFS (https://github.com/minio/minio/blob/master/docs/distributed/README.md) |

Promises are not always kept. NetApp documents that ONTAP's `ListObjectsV2` left out a new object for about 100 ms (https://kb.netapp.com/on-prem/ontap/da/S3/S3-Issues/CONTAP-736981) [D]. So the design should not need the promise.

### What a reader may conclude

- **A listing says what to download, and nothing else.** The reader downloads the objects in parallel, checks each against its name, takes its parent, and then walks the chain from the head in memory. It applies what is on the chain.
- **A key that is missing from the listing** is downloaded by the walk. **A key that does not belong,** a leftover or a planted object, is downloaded and dropped. A stale or hostile listing costs time and disk, and changes nothing that is applied. The disk needs a limit, such as the `CatchUpSpoolLimit` of `cold-open`, and an object that is too large is left to the walk.
- **It may never conclude that a commit does not exist,** nor that a cache's position is not in the log. Only the chain says that.
- **For deleting it is different.** There a listing finds the leftovers. An object that no chain names may be one that is on its way into the log, so its age counts.

### Without a number in the key

The names have no order. With a snapshot, only the commits after it are wanted, and the names do not say which those are. Four ways:

| | requests to find 1,000 commits after a snapshot, in a log of 10,000,000 | format | works for existing logs |
|---|---|---|---|
| **Walk** | 0 more, but 1,000 in a row: 10 s | no | yes |
| **List all, and take the keys that changed since the snapshot's commit** | 10,240 lists, 3.2 s, $0.05 at S3's prices | no | yes |
| **A number in the key** | 1 or 2 lists | keys, and the spec | no |
| **One or more extra pointers in each commit object (B)** | 0 more; 24 rounds | commit | no |

- **The time of last change is a hint,** by the store's clock, with a margin of some minutes. If it is wrong, the walk downloads what is missing.
- **A listing of the whole log is cheap up to about 100,000 commits:** 256 requests, 0.1 s, a tenth of a cent. At 10,000,000 it costs five cents and 320 MB of names for each open [I].
- **An instance should walk first,** for some dozens of commits, and list only when it has not reached its position or a snapshot by then. A warm instance then never lists.

### Does the study give a reason to look at B again?

Yes, one. A listing pays for the length of the log, also with a snapshot, for as long as everything is kept. Pointers pay only for what is missing. A single extra pointer to a well-chosen ancestor is enough: in a model, 1,000 commits were fetched in 0.44 s, 2,000 in 0.74 s, and 100,000 in 31.4 s, with 10 ms a request and 32 at once, against a best possible 0.31, 0.63, and 31.3 s [M, a simulation of requests]. The longest chain of requests was 24, 26, and 38. A pointer is a hint like a listing, it keeps the names free of metadata, and it needs no new operation. The digest changes the commit format anyway, so the pointer would come in the same change. It does not replace A: it does nothing for logs that exist, and it finds no leftovers.

### Latency

At 10 ms a request and 32 at once; the time to load and to apply comes on top. Applying a commit of 10 rows took about 0.1 ms on the branch `cold-open` [D], so 10,000,000 of them take about 17 minutes [I]. Real latency is higher: Tigris took 35 ms for a list of 100 keys at the median [D].

| cold open, or a cache that is n behind | 2,000 | 100,000 | 10,000,000 |
|---|---|---|---|
| walk, one download each | 20 s | 17 min | 28 h |
| listing | 0.65 s | 31 s | 52 min |
| one extra pointer | 0.74 s | 31 s | 52 min |
| snapshot, then a walk of 1,000 | 10 s | 10 s | 10 s |
| snapshot, then a listing for 1,000 | 0.33 s | 0.4 s | 3.5 s |
| snapshot, then pointers for 1,000 | 0.44 s | 0.44 s | 0.44 s |

For a cache that is 2,000 behind in a longer log, the walk takes 20 s whatever the length, a listing 0.7 s in a log of 100,000 and 3.8 s in one of 10,000,000, and pointers 0.74 s [I].

So listing alone solves the problem that uptime has now. Snapshots matter from some tens of thousands of commits on, and for databases that change the same rows often.

## 6. What other systems do

- **Litestream:** pages in files by level, numbered by transaction, with a full snapshot each day by default and retention of a day; at least one snapshot stays. Its file format can carry a checksum of the whole database before and after each file, and Litestream writes it with that switched off [D: litestream-vfs.md]. Issues #1164 and #1220 are backups that were restored and failed SQLite's integrity check; a race of the page reader with a checkpoint was named as the cause of the first, and the thread of the second does not confirm one (https://github.com/benbjohnson/litestream/issues/1164, /1220) [D]. **Lesson:** a backup that is never read back is not verified.
- **LiteFS:** the closest relative of the digest. Each transaction carries "a rolling checksum which represents a checksum of the entire database at every transaction", an XOR over pages. A replica whose checksum differs does not go on, and takes a new snapshot from the primary (https://github.com/superfly/litefs/blob/main/docs/ARCHITECTURE.md) [D].
- **Turso's bottomless:** the database file as a snapshot and then frames of the write-ahead log, under a generation named by a UUID (https://github.com/tursodatabase/libsql/blob/main/bottomless/README.md). Its page does not say how a restore verifies [D].
- **Neon:** delta layers with changes and image layers with "a snapshot of all the keys in a particular range, at one particular LSN". A layer goes when it is behind a horizon and a newer one covers it (https://github.com/neondatabase/neon/blob/main/docs/pageserver-storage.md) [D].
- **Delta Lake:** a checkpoint "contains the complete replay of all actions". Cleaning up must keep a checkpoint for the oldest version that is kept, and does nothing if there is none. A small file points to the last checkpoint and is a hint. A version checksum file for each commit is allowed, with counts, sizes, and optionally all files: on a mismatch the state "should be considered potentially corrupted" (https://github.com/delta-io/delta/blob/master/PROTOCOL.md). A user reported checkpoint files that were damaged now and then and stopped a job, and pointed to an older one by hand (https://groups.google.com/g/delta-users/c/cJE91iOxNcs; from a search result, not opened) [D].
- **Iceberg:** each commit names a full tree of metadata, and "an atomic swap of one table metadata file for another" commits it. Snapshots go when they are older than an age and outside a minimum number (https://github.com/apache/iceberg/blob/main/format/spec.md) [D].
- **SlateDB:** the manifest names all live files, and numbered keys let a reader probe for the next one. Its recorded faults cluster around deletion: #604, #1044, #2073 [D: slatedb.md]. **Lesson:** deleting is the dangerous half.
- **Kafka's compaction:** keeps at least the last value for each key, and never renumbers. A consumer that lags by more than a day by default can miss deletes (https://github.com/apache/kafka/blob/trunk/docs/design/design.md) [D]. **Lesson:** a slow reader must be told that it fell out of the window.
- **etcd:** version 3.5 could lose the changes of a transaction on one member after a crash. The postmortem says that no users turned the corruption check on, since it was experimental, and "For single member cluster it is totally undetectable" (https://github.com/etcd-io/etcd/blob/main/Documentation/postmortems/v3.5-data-inconsistency.md). It now can compare hashes made during compaction, without another scan [D]. **Lesson:** on by default, and one instance needs a second derivation of its own. This is the strongest support for building snapshots by replay.
- **CockroachDB:** replicas of a range compare SHA-512 checksums over a day's cycle. It found writes that went around the log, and equal data in different encodings (https://www.cockroachlabs.com/blog/trust-but-verify-cockroachdb-checks-replication/) [D].
- **Datomic:** a backup copies segments that are new, and `verify-backup` can read every one back (https://docs.datomic.com/operation/backup.html) [D].

Not found: a public incident in which a listing that was out of date led to wrong data in one of these systems after S3 became strongly consistent in 2020. Turbopuffer advises against a list on a critical path for its latency [D: object-storage-architectures.md].

## 7. The proposed design, in steps

Each step is built, checked, and merged alone. Formats break freely for now, but uptime has a real log: step 2 makes it unreadable, and Markus is to be told then.

### Step 1: listing (A)

- **Changes:** `List` on the store interface, its three implementations, and the conformance suite; catch-up walks a little, then lists and downloads in parallel. No change of the format, the manifest, the cache, or the spec.
- **Invariant:** with any listing, right, stale, empty, or hostile, the instance applies the same commits in the same order as the walk alone.
- **Checks:** the simulated store gives listings that leave out keys, repeat them, hold leftovers, and fail between pages. Planted bugs: apply in the order of the listing; apply a leftover whose parent is the position; take a missing key for the end of the log; skip the check against the name.

### Step 2: the digest

- **Changes:** each commit object gets its number in the log and the digest after it, and, if Markus agrees, one extra pointer. The cache records its number, its digest, the sum of each table, and the first commit, in a new layout. The spec gets a sentence.
- **Invariant:** at every commit, the digest in the log, the digest that a cache records, a full computation over that cache, and one over the simulation's model are the same.
- **Checks:** the existing planted bugs that change what a commit object holds must now be found by the instance itself and not only by the model: `forgetDelete`, `blobCut`, `nullZero`, `uniqueForgotten`, `addedReversed`. `addedNull` and `addedRecomputed` give old rows a wrong value without a change of them, so a full scan must find those two. New ones: a change that is not recorded; an old row that is not subtracted; a sum that is not reset when a table is dropped and made again; an index missing from the digest. A generated check that equal states reached by different histories have equal digests guards against a false stop.

### Step 3: the check on demand

- **Changes:** a function, and a command around it, that replays a log from its first commit, compares every digest, and then compares with a cache. It only reads. Nothing else changes.
- **Use:** by hand on the logs of real databases, and in the nightly on generated logs. It is cheap to run on demand and needs no blind schedule. It should apply the changes with a second implementation, such as the simulation's model.

### Step 4: snapshots are written, and nobody opens from them

- **Changes:** the format of a snapshot and its parts; an entry in the manifest; the builder in the background. The spec drops "with no snapshots in the first design".
- **Invariants:** a snapshot in any manifest is complete, is of a commit on the log, and gives the state of the model at that commit.
- **Checks:** at the end of each run, every snapshot that any manifest ever named is loaded and compared with the model. Crashes at each upload, each reading back, and the swap; a lost lease and late writes at each. Planted bugs: a state one commit too old; a missing table, index, default, unique set, or foreign key; a row with another type; a reference before the last part is uploaded; a snapshot of a leftover.
- **Why a step alone:** a fault here harms nobody, and real logs show whether the build ever disagrees.

### Step 5: opening from a snapshot

- **Changes:** catch-up chooses between commits and a snapshot; the load goes into a new file. The spec says when a cache may be replaced.
- **Invariant, the central one:** every reader, by whatever mix of snapshot, listing, and walk it came to a commit, and from whatever position, holds the same state there as a replay from the first commit.
- **Checks:** each reader in the simulation draws its way at random, and `verifyReplay` does all of them at the end. Planted bugs: apply the commits before the snapshot again; begin one commit too late; accept a snapshot whose digest differs; keep half a load after a crash; use the snapshot of another database.
- **On demand and at a release:** replay from zero against opening from the newest snapshot, on real logs.

### Step 6: retention, only if and when Markus wants it

- **Changes:** `Delete` on the store interface; a rule of what is kept; a new version of the manifest; the changes to the spec in section 4.
- **Invariants:** no object is deleted that the newest manifest, a snapshot that is kept, or an instance within its time still needs; and an instance that is too far behind finds a snapshot or a clear error, never a broken log.
- **Checks:** the simulation gets readers and transactions that sleep across deletions, and its model keeps the commits that the store no longer has. Planted bugs: delete a commit that a reader still needs; delete before the snapshot is in the manifest; delete the only good snapshot; delete a commit object whose swap is in flight.

## 8. Questions for Markus

1. **What is a snapshot?** (a) s4ql's own format, the schema and all rows; (b) the SQLite file of a cache. **Recommended: (a).** It is readable by every later version, and any instance can check it.
2. **Who vouches for it?** (a) Every commit carries a digest of the whole state, and a snapshot must match the one of its commit; (b) the lease holder's word alone. **Recommended: (a),** also without snapshots, because nothing compares a cache with its log today.
3. **What does an instance do when a commit's digest does not match?** (a) Stop, and say so; (b) log an error and go on. **Recommended: (a),** as for a broken log. A digest that is computed wrongly would then stop a sound database, which is why it is first checked at length.
4. **How do old commits and snapshots live together?** (a) Keep every commit; (b) keep a window that the application sets, and delete before it; (c) keep only the newest snapshot and what follows. **Recommended: (a) now, (b) later with "forever" as the default.** (b) and (c) change what the spec promises about history.
5. **May a cache that is far behind be replaced from a snapshot without asking?** The spec says that a cache is never rebuilt silently. (a) Yes, if its position is found in the log, or if it is of the same database and older than what is kept, with an event in the log; (b) never: the application must delete the cache. **Recommended: (a).** While every commit is kept, the position is always found or refused, so nothing is lost by it. After a deletion, a cache at a commit that never was in the log would be replaced too, without being noticed.
6. **How are recent commits found quickly in a very long log?** (a) A listing only, which reads all names; (b) also one extra pointer in each commit object; (c) a number in the key, against "no metadata in the name". **Recommended: (b), in the same change of the format as the digest.** You had set pointers aside; (a) is enough up to about 100,000 commits.

## Found on the way

- **Nothing compares a writer's cache with its log in production** [C]. For a single instance, a fault between the two stays unseen until the cache is lost. The tests cover it well; a running database does not.
- **The comment at the top of `commit.proto` says "commit objects are kept forever"** from version 1 on. The spec does not say so in these words. Question 4 decides which holds.
- **The manifest has no checksum** (known, in `storage-core.md`). A pointer to a snapshot adds no new risk, since the reader checks the snapshot against the chain. A damaged head remains the open point.
- **An object deleted by hand from the store, or by a lifecycle rule of the bucket, stops every cold open for good,** with `ErrLogBroken` [C]. The documentation for users should say that no such rule may cover the prefix.

## The experiments

In `~/scratch/s4ql/snapshot-study/`, outside the repository: `src/internal/core/study_test.go` in a copy of `main` (the bytes of caches, the sizes, the times; two runs, except the comparisons after an index, which ran once) and `model/walk.py` (the requests of a walk, a listing, and pointers). Not measured: a real bucket, a snapshot in parts, the digest inside a commit, and databases larger than 25 MB.
