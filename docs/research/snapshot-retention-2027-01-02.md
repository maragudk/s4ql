# What becomes of superseded snapshots, and what others do

Written on 2027-01-02, for s4ql at 072bc6e07 on `main` and the branch `snapshots-default`, where snapshots go on by default.

**The question.** s4ql writes a snapshot of the whole database about every 1,000 commits, and nothing ever deletes an older one. What do other systems do about superseded snapshots and checkpoints in object storage, and what are s4ql's options?

**Marks.** *Documented*: the project's documentation says it. *Source*: read in its code or in an issue. *Measured*: by the builder of snapshots, in [docs/todo/snapshots.md](../todo/snapshots.md) on the branch. *Computed*: arithmetic from measured numbers. *Inferred*: a conclusion of this note, which nothing has tested. Nothing was run for this note but the arithmetic. The earlier study, [snapshots-2026-12-25.md](snapshots-2026-12-25.md), covers the format, trust, and the deletion of commits, and is not repeated here.

## Summary

- **Every system studied that writes full snapshots of its own accord also has a way to remove them.** Most remove them themselves. Delta Lake, Iceberg, restic, Borg, and FoundationDB leave the removal of data to a command.
- **Deleting is where such systems had their faults.** The two kinds are a reader whose files vanish under it (Litestream #1307, SlateDB #2073), and a collector that deletes what a writer has stored and not yet named (SlateDB #604, #1044).
- **s4ql is better placed than most, for as long as it keeps every commit.** Only the holder of the lease writes snapshots, and today only the holder loads one. If a part is missing, an open falls back to the log and is slow, and no data is lost. If commits before a snapshot were discarded, the same fault would lose data.
- **The hard part for s4ql is that names come from content.** A part that was superseded can come back with the same bytes and so the same name. A delete that arrives late can then remove a part that the newest snapshot needs. Backup tools with chunks named by content have this problem, and solve it with a lock, a wait, or two steps.
- **A bucket rule by age is wrong for s4ql,** because the oldest parts are the ones that the newest snapshot still shares.
- **A rule by bytes bounds the storage and makes an open very long,** up to 11 hours at 1 GiB with one-row commits, because s4ql downloads one object for each commit.

## The numbers

Measured over 5,200 commits of one row of about 200 bytes, with the default:

| Database | Log for 1,000 commits | Snapshots for 1,000 commits, random updates | Snapshots for 1,000 commits, appends |
| --- | --- | --- | --- |
| 1 MiB | 0.3 MiB | 1 MiB | 1.6 MiB |
| 100 MiB | 0.3 MiB | 97 MiB | 35 MiB |
| 1.1 GiB | 0.3 MiB | 993 MiB | 56 MiB |

At one commit a second with random updates, a database of 1 GiB gains about 85 GiB a day, and one of 100 MiB about 8 GiB. The log itself gains about 26 MiB a day (computed). So nearly all of the growth is snapshots that no open reads.

## s4ql today

- **What is written.** A snapshot is a head and parts, each an object at `snapshots/<two digits>/<name>`, named by the SHA-256 of its bytes. A part holds rows of one table, in the order of the key, and ends with the batch that takes it to 64 MiB (`internal/core/snapshot.go`).
- **When.** `snapshotDue` in `internal/core/snapshot_task.go`: when the commits since the last snapshot, each counted as 1 MiB, plus the bytes of their log reach the larger of 1,000 MiB and the size of the last snapshot.
- **What is shared.** `snapshotWork.put` does not send a part that the base, the snapshot that the manifest names, already lists. It relies on nothing being deleted.
- **Who reads one.** `DB.catchUp` in `internal/core/catchup.go`, for an empty cache. It requires the lease and the manifest lock, and looks at the lease between batches. So today **no instance loads a snapshot while another instance rightly holds the lease.** An instance that loses the lease during a load gives up at its next look. Other readers are `internal/snapshotcheck`, which takes no lease, and whoever copies the bucket.
- **If an object is missing.** The open falls back to the whole log and logs `snapshot_unusable` at Error (`internal/core/snapshot_open.go`). An instance that has a cache never looks, so it does not notice a missing part.
- **The store interface** has `Get`, `Create`, and `Swap` (`internal/store/store.go`), and neither a list nor a delete. The credentials need `s3:GetObject`, `s3:PutObject`, and `s3:ListBucket`, the last only so that a missing object gives 404. `s3:DeleteObject` is needed by the tests alone (`internal/store/s3store/README.md`).
- **What was decided.** The spec: "Every commit object is kept", "A snapshot shortens opening, and replaces nothing", "The log stays the truth". It says nothing of whether older snapshots are kept. Also decided on 2026-12-25: no listing of the store, and no metadata in names.

## What others do

### SQLite and Postgres with object storage

- **Litestream.** It keeps snapshots for `snapshot.retention`, 24 hours by default, and takes one every 24 hours. At least one always stays. The process that replicates deletes, on a timer. With `retention.enabled: false` it deletes nothing remotely, so a lifecycle rule can do it and the credentials need no `DeleteObject` ([configuration](https://litestream.io/reference/config/), documented; [compactor.go](https://github.com/benbjohnson/litestream/blob/main/compactor.go), source).
  - **What went wrong:** a restore plans its files once and then reads for many minutes. Retention deleted files of the plan meanwhile, and the restore failed. It was seen with an 856 MB database, snapshots every 10 minutes, and restores of 15 to 19 minutes ([#1307](https://github.com/benbjohnson/litestream/issues/1307)). The fix keeps the history back to one snapshot more ([#1325](https://github.com/benbjohnson/litestream/pull/1325)). A user objected that this only doubles the time a restore may take ([#1450](https://github.com/benbjohnson/litestream/issues/1450)). A restore now also plans again when a file is gone ([#1586](https://github.com/benbjohnson/litestream/issues/1586)).
  - **Listing cost a user 1.02 TB of traffic in 12 days,** since the check of retention listed a whole level every 15 seconds ([#1633](https://github.com/benbjohnson/litestream/issues/1633)).
- **Cloudflare Durable Objects.** The nearest relative of option 4. The storage service uploads batches of changes, of up to 10 seconds or 16 MB, and a snapshot "any time that the total size of logs since the last snapshot exceeds the size of the database itself". So a rebuild downloads at most twice the size of the database. What a snapshot supersedes is marked for deletion 30 days later, which gives point-in-time recovery for 30 days ([blog](https://blog.cloudflare.com/sqlite-in-durable-objects/), [API](https://developers.cloudflare.com/durable-objects/api/sqlite-storage-api/), documented). How a rebuild in progress is protected is not said; 30 days make it moot.
- **Neon.** A history window set for each project, of up to 6 hours, 7 days, or 30 days by plan ([docs](https://neon.com/docs/introduction/restore-window), documented). Garbage collection removes a layer file that is older than the horizon and covered by a newer one ([pageserver-storage.md](https://github.com/neondatabase/neon/blob/main/docs/pageserver-storage.md)).
  - **Against a deposed node that still deletes,** Neon writes the index without the object, then asks the control plane whether its generation is still the newest, and only then deletes. This is safe because every later generation starts from that index or a later one. The argument needs keys that carry the generation, so that no later generation writes the same key (inferred). If the check fails, the object leaks, and a scrubber finds it ([RFC 025](https://github.com/neondatabase/neon/blob/main/docs/rfcs/025-generation-numbers.md)).
- **libSQL bottomless.** Each generation has a snapshot and frames. An operator removes generations with `bottomless-cli rm`, also by age. Deleting all writes a tombstone object first, and a restore refuses a generation older than it ([README](https://github.com/tursodatabase/libsql/blob/main/bottomless/README.md), [replicator.rs](https://github.com/tursodatabase/libsql/blob/main/bottomless/src/replicator.rs), source). Turso's service offers recovery within 24 hours to 90 days by plan ([docs](https://docs.turso.tech/features/point-in-time-recovery)). How the service removes what is older was not found.
- **LiteFS.** It keeps transaction files on the local disk for 10 minutes by default, and a monitor removes older ones each minute ([store.go](https://github.com/superfly/litefs/blob/main/store.go), source). LiteFS Cloud, now retired, kept 30 days at 5-minute granularity ([docs](https://fly.io/docs/litefs/cloud-backups)). How it deleted was not found.
- **rqlite and dqlite.** Raft snapshots on the local disk, after which the log is truncated but for a tail for slow followers. rqlite removes old snapshots on its own once there are 8 by default. A lock of readers and the reaper keeps one from being removed while it is read, with a timeout for an idle reader. A plan file written first lets a restart finish an interrupted removal ([snapshot/store.go](https://github.com/rqlite/rqlite/blob/master/snapshot/store.go), source). dqlite takes a threshold and a trailing number of entries ([dqlite.h](https://github.com/canonical/dqlite/blob/main/include/dqlite.h)). Its rule for old snapshot files was not found.

### Table formats

- **Delta Lake.** Log entries and checkpoints older than 30 days are deleted by the writer after it writes a checkpoint. Cleanup must keep a checkpoint for the oldest version that stays, and does nothing if there is none ([PROTOCOL.md](https://github.com/delta-io/delta/blob/master/PROTOCOL.md), documented). Data files are deleted only by `VACUUM`, which an operator runs, with a threshold of 7 days. The documentation warns that a shorter one can fail readers or "worse, tables can be corrupted when VACUUM deletes files that have not yet been committed", and a check refuses a short threshold unless it is switched off ([docs](https://docs.delta.io/delta-utility/)).
  - **Checkpoints with shared sidecar files** are the closest match to s4ql's parts. Cleanup reads every checkpoint that stays, protects the sidecars that they name, and also protects every sidecar younger than a day, "to not break in-progress checkpoints".
- **Iceberg.** Snapshots stay until an operator runs `expireSnapshots`, by default those older than 5 days, with at least 1 kept. A data file goes when no kept snapshot refers to it. Files that no metadata names need `deleteOrphanFiles`, with a default age of 3 days. The documentation calls a shorter one dangerous, because files of a write in progress look like orphans ([maintenance](https://iceberg.apache.org/docs/latest/maintenance/), [configuration](https://iceberg.apache.org/docs/latest/configuration/)). The writer can delete old metadata files itself after each commit, which is off by default.
- **Hudi.** The writer cleans after each commit, by default, and keeps the files that the last 10 commits need. The documentation says to choose the number from the longest query ([cleaning](https://hudi.apache.org/docs/cleaning/)).

### Log-structured stores

- **SlateDB.** A collector runs in the client by default. It deletes files that no manifest and no checkpoint names and that are older than a minimum age ([gc.mdx](https://github.com/slatedb/slatedb/blob/main/website/src/content/docs/docs/design/gc.mdx)). The defaults are every 600 seconds and an age of 300 ([garbage_collector.rs](https://github.com/slatedb/slatedb/blob/main/slatedb/src/garbage_collector.rs)). A reader protects its files by a checkpoint in the manifest with an expiry, which it renews. A boundary file, raised before names are deleted, stops a stale writer from creating a deleted name again.
  - **What went wrong:** the collector deleted files that were needed ([#604](https://github.com/slatedb/slatedb/issues/604)); it deleted new files that the manifest did not name yet ([#1044](https://github.com/slatedb/slatedb/issues/1044)); it deletes files under a long scan, still open ([#2073](https://github.com/slatedb/slatedb/issues/2073)); and a reader retried a 404 forever ([#1215](https://github.com/slatedb/slatedb/issues/1215)). More are in [slatedb.md](slatedb.md).
- **WarpStream.** Its [post on this problem](https://www.warpstream.com/blog/taking-out-the-trash-garbage-collection-of-object-storage-at-massive-scale) rejects two easy ways. A bucket rule by age cannot tell live files from dead ones. Deleting at once orphans files after a crash, and breaks queries in flight. It names two that work: a queue of deletions, written in the same transaction that drops the file from the metadata, and a loop that lists the bucket and deletes old files that nothing names. WarpStream runs the loop, with a queue in memory in front of it to save listings. The delay also bounds how old a backup of the metadata can be and still be restored.
- **Kafka.** Segments go after `retention.ms`, 7 days by default, or by size, also from tiered storage. A file is removed 1 minute after it is dropped ([topic configuration](https://kafka.apache.org/41/configuration/topic-configs/), [tiered storage](https://kafka.apache.org/41/operations/tiered-storage/)).
- **Redpanda Cloud Topics.** Each temporary object has an epoch in its name, and is deleted once no partition can still use that epoch ([blog](https://redpanda.com/blog/cloud-topics-level-zero-garbage-collection)).
- **etcd.** Compaction of history runs by command, or automatically by time or revision if configured. A reader of an older revision gets a clear error, "required revision has been compacted". Giving the space back is a separate command, defragmentation ([maintenance](https://etcd.io/docs/v3.6/op-guide/maintenance/)).
- **FoundationDB backups.** A continuous backup writes snapshots over 10 days each by default, and keeps everything until an operator runs `fdbbackup expire` with a cutoff. The command refuses a cutoff that would leave the backup unrestorable, unless forced ([backups](https://apple.github.io/foundationdb/backups.html)).
- **turbopuffer.** Its architecture page describes the write-ahead log and the indexes, and nothing on removing old files. Not found.

### Stores with parts named by their content

- **restic.** `forget` removes snapshots, and `prune` the data that nothing names. Prune takes an exclusive lock, so no backup runs meanwhile. A lock older than 30 minutes counts as stale ([forget](https://restic.readthedocs.io/en/stable/060_forget.html), [design](https://github.com/restic/restic/blob/master/doc/design.rst)). By default up to 5 % unused data stays, to avoid rewriting packs.
- **Borg.** `prune` removes archives, and `compact` frees the space, both by command ([compact](https://borgbackup.readthedocs.io/en/stable/usage/compact.html)). Its repository has shared and exclusive locks ([internals](https://borgbackup.readthedocs.io/en/stable/internals/data-structures.html)).
- **Kopia.** Maintenance runs on its own, for one owner, a full one every 24 hours. Its safety rests on "the passage of time", so a blob can take several cycles to go. Switching that off "can introduce repository corruption" if a snapshot is being made ([maintenance](https://kopia.io/docs/advanced/maintenance/)).
- **Duplicacy.** The problem stated most clearly: a backup in progress may have found a chunk and decided not to upload it, and the deleter does not know. Its answer has two steps. First an unused chunk is renamed to a fossil, which a restore can still read and a backup does not count as present. The fossil is deleted only after later backups have finished without needing it ([lock-free deduplication](https://github.com/gilbertchen/duplicacy/wiki/Lock-Free-Deduplication)).
- **Dolt.** `dolt_gc()` blocks writes and breaks every open connection, so that no writer can refer to a chunk that is being collected ([procedures](https://docs.dolthub.com/sql-reference/version-control/dolt-sql-procedures)).

### The pattern

| System | Who removes | Trigger | Protection of a reader | Protection of a write in progress |
| --- | --- | --- | --- | --- |
| Litestream | the writer | timer, age | one snapshot more; plans again | the writer itself deletes |
| Durable Objects | the service | a newer snapshot, then 30 days | 30 days | not said |
| Neon | the writer of that generation | horizon | the horizon | generation in the key, checked before the delete |
| Delta Lake | writer for the log, operator for data | checkpoint; command | age of 7 days | age |
| Iceberg | operator | command | age of 5 days | age of 3 days |
| Hudi | the writer | each commit | the last 10 commits | the writer itself deletes |
| SlateDB | background job | timer | checkpoint with expiry | minimum age |
| WarpStream | background job | loop and queue | delay | delay |
| restic, Dolt | operator | command | exclusive | exclusive |
| Duplicacy | operator | command | fossils can be read | two steps |

## The two hazards that every option with a delete shares

**A name that comes back.** Snapshot 1 has part P. Snapshot 2 does not, so P is superseded. The rows then change back, and snapshot 3 has P again, byte for byte. That is no rare case for a small table in which a value switches between two states. Two orders of events are wrong:

1. The writer of snapshot 3 creates P, is told that it exists, reads it back, and counts it as stored (`DB.upload`). Then somebody deletes P, because it was superseded earlier.
2. A delete of P was sent and got no answer, and was sent again. The second one removed P, and snapshot 3 created it anew. Then the first one arrives.

The deleter can be the same instance, one that has lost the lease, or an operator's tool. In each case the manifest names a snapshot without one of its parts. Checking the lease before the delete does not exclude this, because a request can arrive after the check; the package comment of `internal/store` says the same of writes. `If-Match` on the delete does not help either: the same bytes give the same ETag ([tigris-probe-results.md](tigris-probe-results.md)). Neon's check is enough for Neon because its keys are never written twice.

**What would exclude it** (inferred, and to be checked by a model or the simulation):

- **Keys that never come back,** such as a directory for each snapshot that first stored the part, with the reference naming the directory. The bytes and their checksum stay as they are. The decision "no metadata in names" would have to be looked at, and a part that comes back is stored again.
- **Never trusting an object that the base does not list.** `ErrExists` for such a part is the sign of the first order of events. The writer would have to avoid the key.
- **Never sending a delete again** whose outcome is unknown, which excludes the second order for one instance. The object then leaks.
- **Deleting one version,** with `versionId`, in a bucket with versions. It is exact, but not every store has versions: [Tigris' table](https://www.tigrisdata.com/docs/api/s3/) lists them as working on a bucket created with them, and not for R2.
- **Accepting it.** While every commit is kept, the next open on an empty cache walks the log and logs an error. But the holder goes on reusing the missing part from its base, so each later snapshot that lists it is unusable too, until such an open.

**A part that is stored and not yet named.** A snapshot in progress has parts that no manifest names. A deleter that lists the bucket and compares with the manifest would remove them. This is SlateDB #1044, and the reason for the ages in Delta and Iceberg. It does not arise if the holder itself deletes, between two snapshots, and only what an old head lists.

**Code that would have to change with any delete:** `snapshotWork.put` and `DB.upload`, whose comment says that an object that exists "stays there: s4ql deletes no object". If the object goes between `ErrExists` and the read back, that loop reads a missing object again and again, as in SlateDB #1215.

## The options

### 1. Keep everything, and say so

- **What it is:** today's behaviour. The doc comment of `SnapshotCommits` already says that nothing is deleted.
- **What it bounds:** nothing. About 1 MiB for each small commit with random updates.
- **Risk for a reader and after a crash:** none.
- **What it needs:** nothing from the store. Snapshots on by default turn a log of 26 MiB a day into 85 GiB a day for the worst case above, without the application having asked.
- **Tests:** none.
- **Who does this:** Graft, which has no collector yet ([graft.md](graft.md)); Iceberg and FoundationDB until an operator runs the command.

### 2. The writer removes what a newer snapshot supersedes

- **What it is:** after the manifest names the new snapshot, and that is known, the holder reads the old head, takes the names that the new head does not have, and deletes them. It deletes the old head last.
- **What it bounds:** the snapshots in the bucket, to about the size of the database times the number kept, and one more while a snapshot is written. Keeping the newest 2 gives at most about 3 times.
- **A reader of the older one:**
  - Another instance that loads rightly holds the lease, so nobody else names or deletes then. An instance that lost the lease can find a part missing before it notices. It would log `snapshot_unusable` at Error for a snapshot that was fine. It should look at the lease and the manifest again first.
  - `internal/snapshotcheck`, a copy of the bucket, and a standby that catches up without the lease, if one is ever built, have no protection. They would need to read the manifest again when an object is missing, or find the snapshot before the newest still there.
  - Keeping one more snapshot needs no clock: the delete comes one snapshot later. A wait in time can be measured by the holder's own clock, and starts again after a restart. Litestream shows the limit: it helps as long as a load is shorter than the interval.
- **After a crash in the middle:** some of the old parts are gone, and the newest snapshot is whole. Nothing says what is left, unless it is written down. The manifest could name the snapshots whose objects are still to be removed. That is WarpStream's queue in the metadata, and it changes in the same swap that names the new snapshot. The next holder reads that head and goes on, without a listing. The head must go last, since it is the list.
- **What it does not remove:** the parts of a snapshot that never got a head, from a crash, a close, or a lost lease. Each can be up to the size of the database. Finding them needs a listing, or a record written before the upload. Equal parts are found again by a later snapshot, which limits this for tables that grow at their end.
- **What it needs:** `Delete` in the store interface, with its own rule for an unknown outcome, in every implementation of it; `s3:DeleteObject`; a field in the manifest; and an answer to the name that comes back. No `List`, unless leftovers are to go too. Credentials without the permission must give a clear event, and not stop the instance. The permission could also delete commits: a policy can limit it to `snapshots/`.
- **Tests:** in the simulation, deletes that are lost, late, and applied twice; a takeover between the swap and the deletes, and in their middle; values that switch back, so that parts come back; a load that overlaps a deletion. The invariant: every object of the snapshot that the manifest names is there, at every moment. Planted bugs: delete before the swap is known; delete a shared part; delete the head first; an instance that deletes after it lost the lease. `run.verifySnapshots` and `TestRealLog` compare snapshots that are old by then, so they would have to take a copy.

### 3. Leave it to the bucket

- **By age it is wrong.** A rule counts from the creation of the object. A part that is shared is never sent again, and a create of an existing object changes nothing. So the older a part is, the more snapshots share it. In a table that grows at its end, the rule would delete the full parts of the newest snapshot first. It would also delete the only snapshot of a database that is not written to for a while. The data stays safe in the log, but each such open walks all of it, and a running holder does not notice.
- **By prefix it is the same rule,** limited to some keys. It works only if superseded objects are under a prefix of their own. Objects cannot be renamed in S3, so they would be copied and then deleted, which needs the delete that the option was to avoid. A rule must never cover `commits/` or the manifest.
- **By tag it is possible on AWS.** The writer tags an object as superseded, and a rule expires objects with the tag. AWS looks at the tag again when it acts, and does not delete if it is gone ([expiring objects](https://docs.aws.amazon.com/AmazonS3/latest/userguide/lifecycle-expire-general-considerations.html)). So a part that comes back can be saved by removing its tag, as long as that comes before the rule acts. Three limits:
  - The days of the rule count from the creation of the object, and not from the tag. A part older than that can go the next day, so the tag gives no grace period (inferred from the documentation, which gives no other start for the days).
  - Tagging needs `s3:PutObjectTagging` and a new call in the store interface, and has the same crash in the middle as a delete.
  - Other stores differ. Tigris has tags on objects, but the filter of its rules is documented for prefixes only ([lifecycle rules](https://www.tigrisdata.com/docs/buckets/object-lifecycle-rules)), and it has at most 10 rules for a bucket. R2's tagging is listed as not supported in Tigris' table.
- **Renewing the age** of the parts that are in use, by a copy onto themselves, would make a rule by age right. It needs an instance that runs often enough, a clock, and a request for each part. A database at rest would still lose its snapshot.
- **What it bounds:** the age, and so the storage at a given rate of writes. It depends on a rule that s4ql cannot see or check.
- **Tests:** the simulation would need a bucket that deletes by itself. The real behaviour of each store cannot be tested in CI, since rules act within days.
- **A useful form of it:** a bucket with versions, where s4ql deletes (option 2) and a rule removes old versions after some days. An operator can then undo a wrong deletion. s4ql needs to do nothing for it.

### 4. Snapshots less often, by bytes

- **What it is:** a snapshot is due when the log since the last one has as many bytes as that snapshot. Durable Objects does this. The study of 2026-12-25 leaned this way, for the cost of an open.
- **What it bounds:** the bytes of all snapshots together stay at about the bytes of the whole log, plus the newest snapshot. Since the log is kept anyway, the bucket holds at most about twice the log and one copy of the database (computed). At one commit a second that is about 26 MiB of snapshots a day on average, where it is 85 GiB now.
- **What it costs:** the walk. One-row commits of 0.3 KiB need very many to fill the size of the database, and each takes a round trip and 2 ms:

| Database | Commits between two snapshots | Longest walk, 10 ms round trip | Longest walk, 50 ms round trip |
| --- | --- | --- | --- |
| 1 MiB | 3,300 | 40 s | 3 min |
| 100 MiB | 333,000 | 67 min | 4.8 h |
| 1 GiB | 3,410,000 | 11.4 h | 49 h |

  Today's rule gives 12 s at 10 ms for all three. The average is half of the longest.
- **Why it works for Cloudflare and not here:** they put up to 10 seconds or 16 MB of changes in one object. s4ql has one object for each commit, and the links between them allow no parallel download.
- **The weight of a commit is the dial.** Today a commit counts as 1 MiB. For 1 GiB with random updates, at one commit a second and 10 ms:

| A commit counts as | Snapshots a day | Commits between two | Longest walk |
| --- | --- | --- | --- |
| 1 MiB, as today | 84 GiB | 1,000 | 12 s |
| 256 KiB | 21 GiB | 4,100 | 49 s |
| 64 KiB | 5.3 GiB | 16,400 | 3.3 min |
| 16 KiB | 1.3 GiB | 65,500 | 13 min |

  The product of the two is constant, so no value is good for both. Only a cheaper walk or a cheaper snapshot changes that.
- **Risk for a reader and after a crash:** none that is new, since nothing is deleted. A lease of an instance that walks for hours is renewed all the way, and the application waits.
- **What it needs:** nothing from the store or the bucket. A caller can do a part of it today with a larger `SnapshotCommits`.
- **Tests:** the rule at its edges.

### 5. Snapshots that cost less

- **How far the parts go today.** With appends at 1.1 GiB, 56 MiB for 1,000 commits where a whole copy is about 1,100: the full parts are shared. With random updates, 993 MiB: nothing is shared.
- **Why random updates share nothing.** At 1 GiB there are 16 parts, and 1,000 updates at random places hit every one. The cut is a second reason: it goes by the count of bytes from the start of the table, so a row that is inserted, deleted, or changes its length moves every later cut of the table.
- **Cuts that follow the keys** repair the second reason. Dolt's trees cut by a hash of the key alone, so a change of a value never moves a cut, and take the size of the chunk into account to avoid very large ones ([prolly trees](https://docs.dolthub.com/architecture/storage-engine/prolly-tree)). restic, Borg, and Duplicacy cut by a rolling hash over the bytes. The format of s4ql allows other cuts without a change. They help where changes are close together, and not where they are spread.
- **Smaller parts** repair the first reason. Computed for 1 GiB and 1,000 updates at random places, if no cut moves:

| Part | Parts | Parts that change | Stored again |
| --- | --- | --- | --- |
| 64 MiB | 16 | all | 1,024 MiB |
| 8 MiB | 128 | all | 1,024 MiB |
| 1 MiB | 1,024 | 62 % | 639 MiB |
| 256 KiB | 4,096 | 22 % | 222 MiB |
| 64 KiB | 16,384 | 6 % | 61 MiB |

  Parts small enough to help mean thousands of objects, which an open downloads one after another today. 16,384 of them take 164 s at 10 ms, without parallel downloads. Dolt and SQLite's pages work at 4 KiB, where a tree of hashes and many small reads are normal.
- **Deltas.** A small object holds the net changes since the last snapshot, and a whole snapshot comes only when the deltas add up to its size. Litestream's levels, rqlite's snapshots of a database file and WAL files, Neon's delta and image layers, and Delta's log compaction are forms of this. A delta for each 1,000 one-row commits is at most about 0.3 MiB. So an open fetches a whole snapshot, the deltas, and fewer than 1,000 commits, and storage is bounded as in option 4 (inferred). At 1 GiB there could be 3,400 deltas between two whole snapshots, or 34 s of round trips at 10 ms, unless they are merged in levels. It is the only option here that bounds both the storage and the walk without a delete.
- **Risk for a reader:** an open depends on more objects, and one bad delta spoils all after it. The log stands behind all of them.
- **What it needs:** nothing from the bucket. Key-based cuts need only a new writer. Deltas need a new kind of object, a way to know which rows changed since the last one, and rules for changes of the schema. The study of 2026-12-25 listed merged commits as something that could come after snapshots.
- **Tests:** for cuts, that they depend on the rows alone, and the same checks as now. For deltas, a second reader of its own in the model, the comparison of every chain with the log, and planted bugs for a forgotten delete and a changed schema.

### 6. An operator's command

- **What it is:** a tool, or a call, that removes what is superseded. Nothing happens by itself.
- **What it bounds:** nothing, until somebody runs it. Iceberg, Delta's `VACUUM`, restic, Borg, and FoundationDB work like this.
- **What speaks for it:** the application's credentials need no permission to delete. The tool can list the bucket, so it finds leftovers too. A dry run is natural.
- **Risk:** a tool beside a running holder has both hazards above. It can see unnamed parts of a snapshot in progress as waste. It can also delete an old superseded part just when the holder finds that it exists and counts it as stored. An age protects only the first, since the second part is old. To be safe, the tool must hold the lease, which stops the application for that time, or the holder must do the work when asked, as restic's lock and Dolt's broken connections do.
- **After a crash:** run it again. It lists, so nothing is lost track of.
- **What it needs:** list and delete in the tool, which can use the SDK as the tests do, and the store interface unchanged if the tool stands alone. The spec has the driver as the only public API, so a call for applications would change it.
- **Tests:** the tool against a holder that writes, at every step; a dry run that equals the run.

### 7. Combinations that others use

- **Delete on the way, and a listing now and then for leftovers:** WarpStream, and Neon with its scrubber. For s4ql: option 2 with the list in the manifest, and option 6 for what crashes leave.
- **A writer that deletes, and a switch to leave it to the bucket or the operator:** Litestream's `retention.enabled`.
- **A rule by bytes, and a delayed delete:** Durable Objects.
- **Whole snapshots rarely, small ones often, and a delete of both:** Litestream, rqlite, Neon.
- **A larger weight and a delete:** with option 2 the storage no longer depends on the weight of a commit, but the uploads do. 85 GiB a day would still be sent, and deleted later. So option 2 bounds what is stored and not what is written, and options 4 and 5 bound both.

## Comparison

| Option | Bounds stored bytes | Bounds uploaded bytes | Longest walk, 1 GiB, 10 ms | Main risk | Store and bucket |
| --- | --- | --- | --- | --- | --- |
| 1. Keep everything | no | no | 12 s | the bill | nothing |
| 2. Writer deletes | 2 to 3 times the database | no | 12 s | a late delete of a part that came back | `Delete`, `s3:DeleteObject`, a field in the manifest |
| 3. Bucket, by age | by age | no | the whole log, after a wrong deletion | deletes parts in use | a rule |
| 3. Bucket, by tag | roughly | no | 12 s | no grace period; differs between stores | tagging call and permission, a rule |
| 4. By bytes | about the log, and one copy | the same | 11.4 h | an open that takes hours | nothing |
| 5. Cuts by key | only for changes that are close together | the same | 12 s | no gain for random updates | nothing |
| 5. Deltas | about the log, and one copy | the same | 12 s, and the deltas | a new format to trust | nothing |
| 6. Command | when it is run | no | 12 s | a race with a running holder | list and delete for the operator |

## Which look sound

**Sound, with conditions:**

- **Option 2,** if only the holder deletes, only what an old head lists, only after the swap is known, and with a rule for names that come back. That commits are kept is what makes a mistake here harmless. If they are ever discarded, this has to be proven again.
- **Option 5 with deltas,** as the one that removes the cause. It is the most to build and to trust.
- **Option 6,** if the holder does the work or the tool takes the lease.
- **A moderate form of option 4,** a smaller weight for a commit, as a dial and not as a solution.
- **Option 1,** for small databases and for tables that grow at their end. It is a cost and not a fault, and the cost must then be easy to see before snapshots go on by default.

**Not sound:**

- **Option 3 by age,** because shared parts are the oldest ones.
- **Option 4 in full,** with one object for each commit, for databases above some MiB.
- **A tool that lists and deletes beside a running holder,** guarded by an age alone.
- **Smaller parts alone,** for random updates, as long as downloads go one after another.

**In between:** option 3 by tag works on AWS alone as far as documented. Cuts by key are sound and help only some workloads.

## Questions that a decision needs answered

1. **May a superseded snapshot be deleted at all?** The spec promises to keep commits and is silent on snapshots. Would it get a sentence?
2. **May s4ql need the permission to delete?** Or must it work without, with the deletion switched off or left to the operator?
3. **How many older snapshots stay, and for whom?** One is enough for the code of today. A standby without the lease, a check, or a backup by copy would need more.
4. **May the key of a part carry more than its checksum?** That decides how a name that comes back is handled.
5. **Is it enough that a missing part costs a slow open and an error in the log,** while every commit is kept?
6. **Which databases must the default suit?** With random updates at 100 MiB or more the growth matters. What do real workloads look like, between appends and random updates?
7. **Is the traffic a concern too, or only the storage?** Only options 4 and 5 lower the uploads.
8. **How long may an open on an empty cache take?** That fixes the weight of a commit.
9. **Must leftovers of crashed snapshots go?** That needs a listing, which was decided against, or a record before the upload.
10. **Would commits before a snapshot be discarded later?** Then a deletion of snapshots, and of commits, should be one design.

## What was not found

- How turbopuffer, LiteFS Cloud, and Turso's service remove old files.
- dqlite's rule for old snapshot files.
- How long WarpStream waits before it deletes.
- Whether Tigris counts a tag in a lifecycle rule. Its documentation names prefixes only; nothing was tried.
