# Snapshots

Status: all six [steps](#steps) are built: the format, the load, the holder that writes snapshots and names them in the manifest, the check of a real log, the open of an empty cache from a snapshot, and, since 2027-01-02, all of it by default. What becomes of older snapshots, which nothing deletes, is [open](#open-for-the-lead). What they decided is in [Steps 1 and 2](#steps-1-and-2-the-format-the-write-and-the-load-2026-12-25), [Steps 3 and 4](#steps-3-and-4-the-holder-writes-and-the-check-of-a-real-log-2026-12-30), [Step 5](#step-5-an-empty-cache-opens-from-a-snapshot-2026-12-31), and [Step 6](#step-6-on-by-default-2027-01-02). The plan of 2026-12-25, from the code of `main` at ee366010 and of the branches `cold-open` and `foreign-keys`, which both landed before it. The study behind it is [research/snapshots-2026-12-25.md](../research/snapshots-2026-12-25.md); its digest, its listing, and its extra pointers are rejected. Nothing in the plan is measured, except where a number names its source.

## Decided with Markus

On 2026-12-25. The rule is in the [spec](../spec.md) under "Constraints": "A snapshot shortens opening, and replaces nothing."

- **Every commit object is kept.** Commits before a snapshot might be discarded later. Nothing here assumes it.
- **No digest of the state in commits.** "We need to trust the snapshot because our engine wrote it. But obviously, we need to test it very thoroughly."
- **No listing of the store, no extra pointers in commits, and no metadata in names.** "Names are set": an object is named by the SHA-256 of its content.
- **The cache is a detail.** "we want the SQLite cache to be an implementation detail that can be swapped out if needed, not something we rely on as a format."

Everything below is decided by the lead's side and can change without him, except where [the last section](#for-the-product-owner) says otherwise.

## The format

A snapshot is one **head** and any number of **parts**. Each is an object of its own at `snapshots/<first two digits>/<name>`, named by the SHA-256 of its bytes, as a commit object is under `commits/`. The messages go in a new file, `proto/s4ql/v1/snapshot.proto`, in the package of `commit.proto`:

```proto
message Snapshot {              // the head
  SnapshotHeader header = 1;
  repeated SnapshotTable tables = 2;
}
message SnapshotHeader {
  uint32 version = 1;           // 0 while the format is a draft
  bytes commit = 2;             // the commit object that it stands for
  uint64 commits = 3;           // how many commit objects the log has up to it
  uint64 log_bytes = 4;         // the size of all of them
}
message SnapshotTable {
  CreateTable table = 1;        // as the table is at that commit
  repeated CreateIndex indexes = 2;  // in their order
  uint64 rows = 3;
  repeated SnapshotPartRef parts = 4;  // in the order of their rows
}
message SnapshotPartRef { bytes name = 1; uint64 rows = 2; uint64 bytes = 3; }
message SnapshotPart { repeated UpsertRows batches = 1; }
```

- **The schema is in the messages of the commit format.** `CreateTable` carries the columns with their types, `nullable`, and default trees, the key, the unique sets with `unique_before_primary_key`, and the foreign keys with `table_constraint`. `CreateIndex` carries the direction of each column and `unique`. What a commit can say about a schema, a snapshot can say, and a form added to one is in the other. An added column is a column of the table, and nothing says that it was added.
- **The rows are in `UpsertRows` batches** of up to 1 MiB that list every column, written by the `batch` of `CommitWriter` and checked by the checks of `CommitReader`. The rows of an added column hold its value, which the cache gives when it reads them. Rejected: a more compact row encoding, which would be a second one to trust.
- **A part holds rows of one table.** It ends with the batch that takes it to 64 MiB or more, so it is at most about 65 MiB, unless one row is larger (SQLite's limit is 1,000,000,000 bytes). The store's limit for one write is 5 GiB, so no multipart upload is needed. A table without rows has no part. Rejected: parts of several tables, which save requests for many small tables, but change when any of those tables does.
- **The cut depends on the rows alone,** from the start of the table. A table that only grows at the end of its key keeps every part but the last, with the same names. Cuts that follow the keys, which would keep more parts after changes in the middle, can come later without a change of the format.
- **No time, no random value, and nothing about the writer.** The random value makes a commit object one of a kind; a snapshot should be the opposite.
- **No compression.** The study measured half the size with gzip. But the bytes of Go's compressor can change between versions of Go, and commit objects are not compressed either.

**The order.** Tables in the order of their creation, as `conn.listCreated` gives them, since the actions of the foreign keys to a table run from the child that was created last to the first. The plan had them in the order of their names, which loses that; corrected on 2026-12-26. Rows in the order of the primary key, as the scan of the table gives them. Indexes in the order of their creation, which means something: it breaks ties. Foreign keys as `table.createTable` gives them, in the order that the cache declares.

**Why the bytes must be the same.** Two caches at one commit then give the same head name, and a head's name covers every byte of its parts. So one comparison of 32 bytes says that a writer's cache and a replay of its log hold the same database. SQLite's file cannot do that: 83 of 84 pages differed in the study. The promise is for one build of s4ql. A change of the encoder can change the bytes, and both snapshots are right. Production never compares names of different builds.

**What a reader refuses.** With `ErrNewerVersion`, a version above 0 and any field or enumeration value that it does not know. With `ErrMalformed`, everything that `CommitReader` refuses in the messages that they share, a commit that is `EmptyLog`, two tables or indexes of one name, an index on another table, a batch of another table or without every column, an empty part, and counts or sizes that do not add up. With `ErrNameMismatch`, bytes that do not match the name; as in `CommitReader`, this comes before any other refusal.

### The manifest

```json
"branches": { "main": { "head": "<name>", "snapshot": "<name>" } }
```

- **`snapshot` is optional and names the head of the newest snapshot** of that branch: a snapshot belongs to the log of its branch. In Go, it is `Manifest.Snapshot`, a `format.Name`, zero for none. A manifest with a snapshot and an empty log is malformed.
- **The manifest's version stays 0.** The spec says that drafts carry version 0. A new build reads an old manifest as one without a snapshot. A build from before the field keeps it and writes it back (`Manifest.unknownMain`), walks the whole log, and is right.
- **Only the name is there.** The commit and the counts are in the head, so no two places can disagree. Rejected: also the snapshot before it, which nothing would read while every commit is kept.

## Writing a snapshot

### When

- **The holder of the lease writes it,** in the background, one at a time.
- **`Options.SnapshotCommits`,** in the core and in `s4ql.Options`: the least number of commits between two snapshots, 1,000 by default, and negative for none. A MiB of log counts as one commit, so a few huge commits are due too. A snapshot is due when the commits plus the MiB of log since the last one reach the larger of the option and the size of the last snapshot in MiB.
- **Why by size too.** With a fixed count, a database of 10 GB with small commits would be copied every 1,000 commits. With this rule, what an open fetches after the snapshot stays in proportion to the snapshot. The first snapshot has no size before it and goes by the option alone.
- **The cache counts.** `s4ql_cache` gets the columns `commits` and `log_bytes`, which `conn.setPosition` moves in the transaction that moves the position, in a commit and in replay alike. Without them, an application that is deployed every day would never reach 1,000. The numbers are facts of the log, so the same on every instance. This changes the cache's layout: version 8, after the 7 of `foreign-keys`.
- **What the last snapshot counted** the holder reads from its head, once, when its own `commits` first reach the option, and then keeps in memory. If that head cannot be used, the holder counts from the start of the log, so it soon writes a new one.
- **An explicit call,** `DB.Snapshot(ctx)` in the core, writes one now unless the last one is of the same commit, and returns its name and commit. It is for tests and tools. The public package gets no such call, since the spec says that the driver is the only public API.

Looked at after each commit to the cache and when the instance starts to serve. With a negative number, nothing starts.

### How

1. **Start a task** through `host.Go`, the second goroutine of the package. `DB.Close` cancels it and waits for it. It remembers the snapshot that the manifest names now, the **base**.
2. **Open a reader and a read transaction.** It holds one state of the cache while writes go on, and `ReadTx.Position` is the commit. A read transaction checks the lease only at its start, which is right here: the cache is never ahead of the log, so its state stays the state of that commit whoever holds the lease.
3. **For each table, scan and write parts.** A part goes to a spool file first, as a commit object does, since the upload needs the checksum before the bytes. Then `Create` with the checksum. A part that the base's head lists is not sent again: a snapshot that a manifest named is complete, and nothing is deleted. This does not hold for a base that turned out unusable, whose parts are all sent.
4. **Upload the head** in the same way, after the last part is acknowledged.
5. **Name it in the manifest** with a renewal of the lease that is sent at once.

**Inline in a commit is rejected:** one commit would pay for the whole database.

**What it costs.** Memory: one batch, or one row if it is larger. Disk: one part. The open read transaction holds back the checkpoint of the write-ahead log, so the log grows by what is committed while the snapshot is written. If the store cannot be reached, no commit succeeds either, so the log does not grow then. Rejected: a copy of the whole database on disk, to end the read early.

### Naming it

- **A renewal carries it, and no commit does.** `newFlight` puts the snapshot that waits into the manifest of a renewal. So a commit's swap goes on to change the head and the lease alone, and the swap of a snapshot has the machinery that a renewal has: the manifest lock, the salt that recognises it after an unknown outcome, and `DB.observe`. The task takes the manifest lock, sends a renewal, and looks at `d.man.Snapshot`; it repeats this until the manifest names the snapshot, since a renewal of unknown outcome from before is sent again first, without it.
- **It is checked against its parent as a commit is,** under the manifest lock: this instance holds the lease, and the manifest still names the base. Otherwise another holder has written one meanwhile, and this one is dropped.
- **A race with a commit** is none: both hold the manifest lock around their swaps, and a snapshot of an older commit than the head is normal.
- **A race with a change of the lease:** the swap is refused, because another holder changed the manifest. `DB.lose` clears what waits, and the task gives up. A lease that was lost and won back while the parts were written does not matter, if the base is still named: the commit of the snapshot is still on the log.
- **Takes, releases, and commits carry the field on unchanged,** since each copies the manifest that it replaces.

### Failures

| When | What is left | What happens |
| --- | --- | --- |
| Crash or close before the head is uploaded | parts that nothing names | harmless; a later snapshot finds equal parts there |
| Crash after the head, before the swap | a whole snapshot that nothing names | the same |
| The swap has no answer | named or not | the lease task settles it as any renewal |
| The lease is lost | objects of a commit on the log | the snapshot is given up, at the next upload or at the naming |
| A request fails | | sent again with a longer wait each time, until the instance stops or loses the lease |
| An object is there already | | read back and compared, as `Tx.uploaded` does; if it differs, the snapshot is given up with an event that names the key |
| The store takes less than a part | | given up, and not tried again until the instance is opened again |
| The disk is full for the spool file | | given up; the next due snapshot is tried after another tenth of the option |
| Another failure of the spool file, or one of the cache | | the instance stops with `ErrLocal`, as the spec says of the cache, and as every spool file does |

**Nothing cleans up objects that no manifest names,** and nothing cleans up older snapshots, as nothing cleans up commit objects whose swap failed. A cleaner needs a listing and a delete, which the store interface does not have. It belongs to the decision about discarding commits.

## Opening from a snapshot

Only `DB.catchUp` changes, and only when the position of the cache is `EmptyLog` and the manifest names a snapshot. An instance that has a cache never looks at it.

1. **Fetch the head** and check it. It gives the commit C.
2. **Walk** from the manifest's head back to C, as `cold-open` does, keeping the bytes in the spool.
3. **Load.** One transaction of the cache: check that the position is still `EmptyLog`, create every table, then insert the rows, part by part and with a plain `insert`, then create the indexes, then set the position to C with `commits` and `log_bytes`, and commit. So the cache is empty or at C, and never in between.
4. **Apply** the commits after C, as today.

- **Parts are streamed into the transaction,** one after another, each in a savepoint. A download that breaks off or does not match its name rolls back to the savepoint and is made again. Nothing is committed before every part has matched its name, which is the rule of `replay`. No file is needed. Rejected for now: parallel downloads. A part is one request for 64 MiB, and in the study loading 21.8 MB took 5.5 s, so SQLite is the slower side.
- **What the load checks itself:** the values against the types and NULL of their columns, as replay does; that no row is there already, by `insert`; the counts of each part and table; and the unique sets and indexes, which SQLite builds. It does not check foreign keys, as replay does not.
- **A length limit.** A row that never was written with its added column can be longer with it than the cache takes. The load runs under SQLite's largest limit, as `conn.changeSchema` does. A row above 1,000,000,000 bytes makes the snapshot unusable, and the log is walked.
- **The lease** is renewed on the way through a function that the load is given, as `replay` has `tick`. The load needs no lease itself, and the manifest that it starts from can be any that was read. So a standby that catches up in the background can use the same code.
- **The checkpoint** runs after the load, as after each commit.
- **A crash while loading** leaves an empty cache, and the next start begins again. The transaction can take the size of the database once in the write-ahead log and once in the file. A full disk stops the instance, as the spec says.

### When the snapshot cannot be used

- **Fall back to the whole walk, and say so,** when the head or a part is not in the store, does not match its name after a second download, is malformed, does not load, or needs a newer version. The walk goes on from C to the start of the log. The event `snapshot_unusable` names the object and the reason, at the level Error, or Warn for a newer version.
- **Why not stop:** the log is the truth, and it is all there. An instance that stops for a bad copy would make opening depend on two things where one is enough. Every commit that the walk applies is checked against its name, so what the instance serves then rests on nothing of the snapshot. For a newer version the spec has the rule: an older version skips what it does not know "only where that cannot change the data", and here it cannot. If the log itself needs a newer version, the walk finds that and refuses.
- **The danger of a fallback** is that it hides a fault of ours. So in the simulation and in the engine's checks, a `snapshot_unusable` that no injected fault explains fails the run.
- **Stop with `ErrLogBroken`** when the walk reaches the start of the log without meeting C. This cannot happen while there is one writer and every commit is kept. It says that the manifest was changed by something else, such as a restore of an older head by hand, and then acknowledged commits may be missing from the log. That is a fault of the log, not of the copy, and serving would fork it.
- **An error of the store that is not an answer** is no reason to fall back: the request is sent again, as in the walk today.
- **After a fallback** the holder takes the manifest as naming no usable snapshot, and soon writes a new one. That puts missing objects back, also where the new one is of the same commit and so has the same name, and needs no swap. A damaged part that the new one needs too stays damaged, since `Create` does not overwrite. Each cold open then walks and logs the key, until a person deletes the object.

## Trust by testing

**Byte equality alone is not enough.** The snapshot of the writer's cache and that of a replay come from one encoder. If it forgets every unique set, both forget it, and the bytes agree. So the tests have a decoder of their own: the model of the core's simulation (`mstate` in `model_test.go`) reads the messages of a snapshot into a state, without `format`'s readers or the core's loader, and compares it with its own state at that commit.

### The invariants

| | Invariant | Carried by |
| --- | --- | --- |
| a | Every reader holds the same schema and rows at the same commit, whatever mix of snapshot and commits it used | `TestSimulation` of the core: `run.read`, `run.verify`, and `cacheDump`, which compare with `model.at` and run SQLite's integrity check. `run.verifyReplay` runs twice: from the newest snapshot, and with a view of the store whose manifest names none |
| b | The snapshot of a cache is, byte for byte, that of a replay of the log from its first commit to the same one | a new check in `run.verify`, for every snapshot that a manifest ever named; and `TestSnapshot_replay`, for generated logs |
| c | A snapshot says what the log says | the decoder of the model, on the same snapshots |
| d | Loading a snapshot and writing one gives the same bytes | `TestSnapshot_replay`, on each log |
| e | A manifest names only a snapshot that is whole, of a commit on the log at or before its head, and newer than the one before | `run.verifyHistory`, which walks every write of the store in order. It also checks that only a renewal by the holder changes the field |
| f | An unusable snapshot is never the snapshot's own fault | a counter in `traceHandler`, checked against the faults that were injected |

- **In the simulation of the core,** new cells with a snapshot every few commits and parts of a few hundred bytes, by an option that only tests set. Some instances start on an empty cache, also after a crash, where today every restart gets a copy. `damagingStore` damages the downloads of snapshots too. The faults of `simstore` cover every key already, and those of `faultvfs` reach the load.
- **At every point, not only at random ones:** `TestSnapshot_faults` counts the requests of one written snapshot and of one load, and then runs each again for every request n and every kind of fault of `scriptStore`: refused, lost, applied and lost, broken off, damaged once and twice, missing. It also closes the host at every request, and with `faultvfs` fails every write and sync of the cache during the load.
- **Logs for every form of the schema:** `TestSnapshot_replay` draws logs from a generator of its own, which reuses `randomIndex`, `randomColumn`, and `randomRow` of the simulation and draws the tables, which the simulation has as a fixed list: keys of several columns, unique sets before and after the key, unique and descending indexes, defaults as literals and trees, added columns with and without rows, foreign keys of one and several columns with every action, tables that reference each other and themselves, and drops. A test holds the list of the fields of `CreateTable`, `CreateIndex`, and what they contain, by reflection, and fails when a field is new or no log of the run sets it. So the planned renames and drops of columns bring their logs with them.
- **Old logs:** the commit objects and manifests in `internal/format/testdata`, the hand-made logs of `TestReplay` that are accepted, and from step 1 on a sample of each snapshot object. A sample is never written again once the formats are at version 1.
- **In the engine:** `differentialFind` restarts on an empty cache in half of its restarts. Half of those go through a snapshot, drawn from a stream of their own so that no statement moves: write one, sometimes run more statements, and restart. The engine's simulation gets the option in one cell. Both compare with SQLite after each restart, as they do now. So the plans, the ties by index order, and the defaults computed later are checked on a cache that came from a snapshot.

### Planted bugs

Each in `bugs.go`, run by `TestSimulation_plantedBugs` with a control that writes no snapshots, unless the last column says otherwise. The numbers of seeds are the builder's to set and record.

The bugs of what a snapshot says and of the load are built: `snapshotBugs` in `internal/core/snapshot.go` lists them, `TestSnapshot_replay` finds all of them, and `TestSimulation_plantedBugs` of the engine ten of them. The five below are built too, and `fallbackFromCommit`, which step 5 added:

| Bug | What is wrong | Found by |
| --- | --- | --- |
| `loadThenAll` | the commits before the snapshot are applied again | no instance serves in time, or the log is called broken |
| `loadPartTwice` | after a download that broke off, the savepoint is not rolled back | f: a row is there already |
| `fallbackFromCommit` | after a snapshot that cannot be used, only the commits after it are applied | the catch-up finds the cache at another position than its own |
| `namedEarly` | the manifest names the snapshot before its last part is there | `run.verifyHistory` |
| `namedOverOther` | the base is not compared | `run.verifyHistory`: an older snapshot replaces a newer one |
| `snapshotUnpinned` | each table is read in a transaction of its own | the decoder |

### On a real log

`internal/snapshotcheck`, a small program run with `go run` and a target in the Makefile, takes a bucket and a prefix. It only reads: it takes no lease and opens no instance. It replays the log from the first commit to the commit C of the newest snapshot in a scratch cache, loads the snapshot in another, writes the snapshot of each to nowhere, and compares the two names. So it holds also for a snapshot that an older build encoded in another way. It then compares with the name in the manifest, and says without failing if only the encoding differs. On a difference it names the first table, and the first key that differs. It also compares the two caches as a transaction reads them, since the two snapshots come from one encoder, and a fault in it could be in both. With `-snapshots` it checks the snapshots that are named, all in one replay. Run it by hand on real logs, and before a release.

`TestRealLog` writes such a log itself, to the bucket of the tests: see [the log of a real bucket](#step-4-on-a-log-in-the-real-bucket-2027-01-02).

## Telemetry

- **The event and span `snapshot`,** for each one begun: `outcome` (`written`, `superseded`, `lease_lost`, `failed`), `snapshot.name`, `commit.name`, `snapshot.previous`, `snapshot.tables`, `snapshot.rows`, `snapshot.parts`, `snapshot.parts_reused`, `snapshot.bytes`, `snapshot.uploaded_bytes`, `snapshot.commits_since`, `attempts`, `duration.upload`, `duration.swap`, and `duration.total`. A root span, with each request as its child. At Debug when written, because a healthy instance logs nothing above Debug while it serves; at Warn when it failed. The renewal that names it keeps its own span, inside this one.
- **The event `catch_up` stays the one event of an open.** It gets `catch_up.source` (`log` or `snapshot`), `snapshot.name`, `snapshot.rows`, `snapshot.parts`, `snapshot.bytes`, and `duration.snapshot`, beside the commits, downloads, and `duration.walk` that it has. So one line explains a slow open.
- **The event `snapshot_unusable`,** as above, with `reason` and `snapshot.object`.
- **Nothing for each part.** The requests have their spans.

## Steps

Each lands alone, with its checks, after `cold-open` and `foreign-keys`. The store interface does not change in any of them. The site's simulator writes no snapshots.

**The study's order is kept: snapshots are written and compared before any instance opens from one.** A fault in writing then harms nobody, and real logs can show it. One change: the code of the load comes in step 2, used by tests alone, because "load, write, same bytes" is the cheapest strong check of both.

1. **The format.** Built, but for `Manifest.Snapshot`, which moved to step 3: nothing could have set or read it.
2. **Write and load, for tests.** Built.
3. **The holder writes and names.** Built. `Manifest.Snapshot`, where a manifest without the field gives the bytes that it gave before; the key of an object in the store; the task, the rule of when, `SnapshotCommits`, `DB.Snapshot`, the renewal that carries the name, and the event `snapshot`. *Checks:* invariant e, the cells of the simulation with every fault, the first half of `TestSnapshot_faults`, `namedEarly`, `namedOverOther`, `snapshotUnpinned`, a test of the rule at its edges, `TestSpans`, and a benchmark of commits while a snapshot is written. *Uptime:* nothing, until it sets the option. Its manifest then has one field more, and an older build still opens the database.
4. **The check of a real log.** Built. `internal/snapshotcheck`, and `TestRealLog`, which runs it on a log in the real bucket: a small one in CI, and one of thousands of commits [on demand and on some nights](#step-4-on-a-log-in-the-real-bucket-2027-01-02). *Checks:* against logs with each planted bug of the content, and one clean one. The plan was to run it on the log of an application. The lead decided on a log of s4ql's own workloads instead, in the real bucket.
5. **Opening from a snapshot.** Built. `DB.catchUp`, the fallback, and the events. *Checks:* invariants a and f, the rest of the planted bugs and of `TestSnapshot_faults`, the engine's share, and the nightly's sizes of both simulations and of `TestDifferential`. Measure an open of 2,000 commits at 10 ms, which `cold-open` measured at 20 s, and one of a large database. *Uptime:* an open on an empty cache starts from the snapshot. One with its cache is as before.
6. **On by default.** Built. 1,000 commits, after step 4 had run on a real log and step 5 had passed some nights.

Formats still break freely, but no step needs it: every step reads the log and the manifest that were there.

## Steps 1 and 2: the format, the write, and the load, 2026-12-25

**What there is.** `proto/s4ql/v1/snapshot.proto`; `WriteSnapshot`, `ReadSnapshot`, `SnapshotPartWriter`, and `SnapshotPartReader` in `internal/format`; `ReadTx.writeSnapshot` and `loadSnapshot` in `internal/core/snapshot.go`, which other packages reach through `coretest` alone, since the exported functions take a `testonly.Key`. The cache has layout 9, which came with `on update cascade`; the snapshots brought layout 8.

**The rule.** The bytes of a snapshot are a function of the log up to its commit. Every cache at one commit gives the same head name, however it got there: by writing the commits, by a replay, by several catch-ups, or by a load and the commits after it.

### Decided while building

- **`Manifest.Snapshot` is not in step 1.** It comes with the step that sets it.
- **The head refuses more than the plan lists,** each with `ErrMalformed`: 0 commits, fewer bytes of log than commits, bytes of log above 63 bits (the cache keeps them in an `INTEGER`), and two tables or two indexes whose names differ only in the case of ASCII letters, which are one name.
- **A batch is never larger than the part size.** This matters in tests alone, whose parts are as small as a byte, so that each row is a part.
- **A part is written to a spool file first,** a file without a name, since its name is the checksum of its bytes. The write holds one batch in memory, and so does the load (`TestSnapshot_memory`, which counts what is allocated and measures no time).
- **A damaged part is told from a broken snapshot.** When a row of a part is refused, the load reads the part to its end first. If the bytes do not match the name, that is the error. Only a snapshot whose objects are whole and that does not fit together gives `ErrSnapshotBroken`.
- **The load is one transaction of the cache,** and it refuses a cache that is not at the empty log. So a missing, short, or damaged object, a canceled context, and a crash all leave the cache empty, and a later load into it works. Rows go in by a plain `insert`, so one that is there twice fails. The indexes are built after the rows. SQLite does not enforce the foreign keys meanwhile, and they are resolved at the end.
- **There is no second download, no savepoint per part, and no renewal of the lease during a load.** They came with opening, in [step 5](#step-5-an-empty-cache-opens-from-a-snapshot-2026-12-31), where an instance waits for the load.
- **Both look at the context themselves:** the write before each table, row, part, and the head, and the load before each batch and index and before its commit. A scan looks at it only at its first row, and a build of an index not at all.
- **A full disk costs the snapshot,** as the plan says, and any other failure of the spool file stops the instance, also a read that fails while the sink reads the part.
- **The load does not check that the rows come in the order of their keys.** The cache holds them in that order anyway, so such a snapshot, which no writer makes, loads and is written again under another name.
- **What the sink is given can be read once.** Step 3 sends a part again after a failure, so it needs a reader that seeks.
- **Layout 8** adds `commits` and `log_bytes` to `s4ql_cache`. Whatever moves the position counts the commit object in the same statement. A cache of layout 7 is refused with `ErrCacheVersion`. The next open with a new cache walks the whole log.
- **No telemetry.** Nothing in production writes or loads a snapshot, so an event would never be sent. The events of the plan come with steps 3 and 5.

### How it is checked

- `TestSnapshot_replay` in the core makes a log of random changes over every form that a commit object can hold, which it checks by reflection over the messages, and compares the snapshots of the writer, of a replay, of a cache that caught up in pieces, and of loads that go on with the log.
- `coretest.SnapshotObjects.Decode` is a reader of its own, which shares no code with `format`'s or with the load. The core compares it with the log, and the engine with SQLite.
- The profile `snapshots` of the generated statements brings SQLite in: [the README of `stmttest`](../../internal/sql/stmt/stmttest/README.md#snapshots). In `TestDifferential` and `TestSimulation`, instances write snapshots while the statements run, and go on from caches that one was loaded into. `FuzzSQL_core` writes and loads one after each text.

There is no difference from SQLite to list: a snapshot adds no statement, and changes none.

## Steps 3 and 4: the holder writes, and the check of a real log, 2026-12-30

**What there is.** `Manifest.Snapshot` in `internal/format`; `Options.SnapshotCommits` in the core and in `s4ql`; `DB.Snapshot`, the task, and the naming in `internal/core/snapshot_task.go`; one upload for commit objects and snapshots in `upload.go`; and `internal/snapshotcheck`, run with `make snapshot-check SNAPSHOTFLAGS='-bucket b1 -prefix p1 -region eu-north-1'`.

### Decided while building

- **The rule is in bytes.** A snapshot is due when the commits since the last one, each as 1 MiB, plus the bytes of their commit objects reach the larger of `SnapshotCommits` MiB and the size of the last snapshot. That size is the sum of its parts and its head.
- **The task reads the head of the snapshot before,** so no commit waits for that request. It starts once the whole log reaches the option. If the head then says that no snapshot is due, the look has a span with the outcome `not_due` and no event, and the holder keeps the numbers in memory. An explicit call for a commit that has a snapshot gives `unchanged` in the same way.
- **An unusable head counts as no snapshot,** at once when it is missing, malformed, or of a newer version, and after a second download when it does not match its name.
- **A failed snapshot is tried again after another tenth of the option,** whatever failed, and not only for a full disk: every try reads the cache from its start. One that lost the lease or was superseded is not a failure, and the next one goes by the rule alone. After `ErrTooLarge` none is tried until the instance is opened again.
- **The naming waits while the instance does not serve,** as when the outcome of a commit is unknown. It then leaves the snapshot for the next renewal of the lease task, which carries it too. A loss of the lease while it waits clears it, also when the lease comes back.
- **A content that the store refuses twice for its checksum stops the instance,** as it does for a commit object, because the two share the upload.
- **`DB.Snapshot` runs in the same task,** so there is one snapshot at a time, and a close ends it. Its span is a root too. If its context ends first, the snapshot is given up. A snapshot that ends for a stop gives the error of the stop, and one that was named before the stop is a success, as a commit is. A renewal that was sent before the end of the context can still name the snapshot, which is whole.
- **An explicit call that another snapshot took the place of gives `ErrSuperseded`,** which does not wrap `ErrNoLease`, since the lease may never have been lost: a renewal of an earlier call can be found applied late.
- **The levels.** `lease_lost`, `superseded`, and a snapshot that a close cut off are at Info, since an operator needs to do nothing. So are the request and the renewal that the close cut off, since 2027-01-01. `attempts` counts each request, and a renewal as one.
- **The keys of the store are functions of the core,** `ManifestKey`, `CommitKey`, and `SnapshotKey`, and `Scratch` is a cache without an instance, for the check of a real log and the checks of the simulation.
- **The check of a real log keeps the log up to the snapshot in one file,** since the log is read from its head back and replayed from its start. It downloads each commit object once, and each object up to five times after failures. The parts of a snapshot in another order hold the same rows, so that counts as another encoding.

### How it is checked

- `TestSnapshot_faults` runs one written snapshot again for every request and every kind of fault, and closes the instance at each. `TestDB_Snapshot_lease` and `TestDB_snapshots_failures` hold the rest of the table of failures.
- `TestSimulation` has three cells with snapshots: every fault, a failing disk, and a writer that is slower than its lease. The seeds of the other cells give the traces that they gave before. The engine's simulation writes its snapshots by the same `writeSnapshot`, which gives way before each table, so the seeds of its profile `snapshots` are scheduled anew and its counts were taken again. In every run, `run.verifyHistory` holds invariant e, and `run.verifySnapshots` holds b and c for every snapshot that a manifest ever named. A snapshot that fails while its instance goes on is a violation.
- `internal/snapshotcheck` is checked against a log with each planted bug of the content, a clean one, a server of S3 in memory, and the bucket of the tests.

| Planted bug | Seeds of 1,000 that find it | Symptom |
| --- | --- | --- |
| `namedEarly` | 1,000 | the manifest names a snapshot that is not whole |
| `namedOverOther` | 189 | the manifest names a snapshot of an older commit than before |
| `snapshotUnpinned` | 1,000 | the snapshot does not hold what the log does, or its write fails for rows that do not fit the schema |

The same seeds find nothing without the bug, and nothing with the bug where no snapshot is written.

### What was measured

`BenchmarkDB_Snapshot` with `-benchtime 5000x`: 5,000 commits, each an update of one row, over a table of 100,000 rows of 200 bytes. The counts depend on no clock. The commits a second are the lowest and the highest of three runs on an idle machine on 2027-01-01, at ac4af6a72, with a store in memory; the frames were the same in each of them.

| | Most frames in the write-ahead log | Commits a second, idle |
| --- | --- | --- |
| No snapshot | 1,048, which is the threshold of the checkpoint and one commit | 18,964 to 19,380 |
| One snapshot that is open for all 5,000 commits | 10,699, or 42 MiB | 7,542 to 13,494 |
| Snapshots one after another without a pause | 10,699: the log starts again only when no reader is open at a commit | 11,804 to 13,205 |

So the log grows by about two frames, or 8.4 KiB, for each such commit while a snapshot is written. SQLite keeps the file at its largest size until the last connection closes.

**An idle machine must measure:**

- the commits a second and the slowest commits with no snapshot, and beside one of 1 GB
- how long the writing of that snapshot takes to a real store, and how many commits come meanwhile, which gives the growth of the log
- parts of 16, 64, and 256 MiB, for the time of the write; [step 5](#what-an-open-takes) has a benchmark of the load and of the commits after it

## Step 5: an empty cache opens from a snapshot, 2026-12-31

**What there is.** `DB.catchUp` in `internal/core/catchup.go`, with the start from a snapshot and the fallback in `internal/core/snapshot_open.go`; a savepoint for each part in `snapshotLoad.part`; the event `snapshot_unusable`; and the attributes of `catch_up` that say where it started.

### Decided while building

- **The head is fetched before the walk, and the parts after it.** So the walk knows where to end, and nothing is loaded for a log that turns out not to hold the commit of the snapshot. After a fallback at the head the walk goes to the start at once, and after one at a part it goes on from the commit of the snapshot. No commit object is downloaded twice for it, as long as the spool holds the walk.
- **A snapshot is unusable** when the store does not have an object, an object does not match its name after a second download at once, an object is malformed or needs a newer version, or the objects are whole and do not fit together. Any other error is tried again or stops the instance, as for a commit object. The `reason` of the event is `missing`, `damaged`, `newer_version`, or `broken`; malformed is `broken`.
- **Damage is found by the store first.** `s3store` compares the content of a read with the checksum that S3 holds, so a damaged object ends with a failed read before the format sees that its name does not match. That read now gives `store.ErrChecksum`, which counts as damage as a wrong name does. Without it, an open from a damaged snapshot would have tried forever.
- **A stop of the instance is never the fault of a snapshot,** although its error can wrap `format.ErrNewerVersion` or `format.ErrMalformed`, of a manifest that a renewal read during the load.
- **A newer version is a Warn,** with the error `format.ErrNewerVersion` in the event. The instance then serves from the log, as the notes say, and refuses nothing.
- **The event `catch_up` has two attributes more than planned:** `snapshot.downloads`, the requests for objects of the snapshot, and `snapshot.unusable`, the reason. `catch_up.source` is `log` after a fallback, with the `snapshot.name` that could not be used. `duration.snapshot` has the head and the load, and `duration.walk` both parts of the walk.
- **The holder reads the head of the last snapshot through the same function** as an open (`DB.fetchObject`), so its second download of a damaged head comes at once too.
- **A cache that is busy is tried again,** and one that another instance on the same cache has filled meanwhile ends the catch-up as `errCacheMoved`, which the next one sees as a cache with a commit.
- **The checkpoint after the load leaves the write-ahead log at the size of the database** until the last connection closes, which would be as long as the instance lives. So every connection has `journal_size_limit` at 64 MiB: the first commit after the checkpoint gives back the rest. An instance that is never written to keeps the file. 64 MiB is chosen, not measured. A log above it is rare otherwise: it takes a commit that large, or a reader that stays open meanwhile.
- **Left as it is: one transaction for the load holds SQLite's write lock.** Where two instances share one cache file, and the one that loads is cut off from the store, the other waits for the lock until a renewal of the first gets an answer. Two instances on one cache that is empty, one of them cut off, is rare, and a load in several transactions would leave a cache between two states.
- **`coretest.LogAlone`** is the view of a store whose manifest names no snapshot. The tests and the check of the real bucket compare an open from a snapshot with one through it.

### How it is checked

- `TestDB_catchUp_snapshot` has each reason and each object of the fallback, the renewal of the lease, a lease that is lost during the load, and a cache that is busy or moves. `TestDB_catchUp_snapshot_faults` runs one open again with each kind of fault at each request, with a close at each request, and with each write, sync, and read of the cache that fails during the load, also between two batches of a part and at the rollback to the start of one.
- **The core's simulation** starts instances again on an empty cache in its three cells with snapshots, and damages downloads of snapshots. `run.verifyReplay` runs twice, from the newest snapshot and with `LogAlone`, for invariant a. For invariant f, an event `snapshot_unusable` is a violation unless its reason is `damaged` and the harness damaged that object twice.
- **The engine's profile `snapshots`** opens instances from the snapshots that its instances name, at restarts, after crashes, and at the end, in `TestDifferential`, `TestConn_differential`, and `TestSimulation`. There an event `snapshot_unusable` is always a violation. The instances make more requests for it, which moves the draws of the schedule, so the counts of the profile were taken again.
- `internal/snapshotcheck` and `TestOpen_realBucket` open from a snapshot on the real store in CI, and compare with the log.

| Planted bug | Seeds of 1,000 that find it | Symptom |
| --- | --- | --- |
| `loadThenAll` | 989 | the log is called broken, because a commit object creates what is there, or deletes what is not |
| `loadPartTwice` | 196 | a snapshot that no fault explains cannot be used; or, where the damage gave a row another key, a read or a new snapshot that has that row |
| `fallbackFromCommit` | 445 | a catch-up finds the cache at another position than its own; or, where no commit is left to apply, commits on an empty cache are refused |

The same seeds find nothing without the bug, and nothing with it where no snapshot is written. The bugs of the holder are found as before: `namedEarly` by 1,000, `namedOverOther` by 212, and `snapshotUnpinned` by 1,000. The rates of the ten bugs that the engine finds are in [its README](../../internal/engine/README.md).

**A search beyond the tests** compared, at every commit where a snapshot was named, an instance that opened from the snapshot at that commit, and one that opened from it and applied the rest of the log, with a replay of the whole log: tables, columns, defaults, keys, indexes in their order, and rows as text, and the name of the snapshot that each writes. 20,000 logs of the generated statements of ten profiles, with 533,103 commits and 102,709 named snapshots, gave 199,350 opens, and none was unlike. Another 2,000 logs after the replay had changed to write only what changed (#468) gave none either. How many of the logs held each kind of change:

| Change | Logs | Before a named snapshot | After one |
| --- | --- | --- | --- |
| column added | 8,540 | 8,207 | 7,600 |
| column dropped | 2,288 | 2,217 | 2,258 |
| column renamed | 1,979 | 1,942 | 1,944 |
| table renamed | 1,934 | 1,843 | 1,866 |
| table dropped | 13,679 | 12,296 | 12,987 |
| table created again under a dropped name | 11,148 | 9,609 | 10,706 |
| index created | 18,434 | 18,148 | 13,692 |
| unique index created | 6,932 | 6,585 | 4,475 |
| index dropped | 7,022 | 6,217 | 6,762 |
| unique sets | 13,188 | 13,097 | 6,123 |
| foreign keys | 9,907 | 9,868 | 5,372 |
| foreign keys with `on delete cascade` | 7,003 | 6,951 | 2,140 |
| foreign keys with `on update cascade` | 1,985 | 1,979 | 983 |

The core's own random logs were compared in the same way by the runs of the planted bugs without their bug: 1,000 seeds of its workload with snapshots, and no difference.

### What an open takes

With syncs on. A busy number is one run, on a machine with other builders at work (a load of 4 to 6 on twelve cores). An idle one is the lowest and the highest of three runs of `BenchmarkDB_catchUp_snapshot` and `BenchmarkDB_catchUp_large` on 2027-01-01, at ac4af6a72, with nothing else of s4ql running (a load of 0.9 to 2.2).

An open of 2,000 commits of one row each, with a store that takes 10 ms for a round trip:

| | Time, busy | Time, idle |
| --- | --- | --- |
| By the log | 23.5 s | 23.86 to 23.93 s |
| From a snapshot of the last commit | 0.04 s | 0.038 to 0.040 s |
| From a snapshot and the 500 commits after it | 5.9 s | 5.99 to 6.05 s |
| From a snapshot and the 1,000 commits after it | 11.5 s | 12.01 to 12.04 s |

So an open takes a round trip and about 2 ms for each commit after the snapshot, and the snapshot itself hardly counts while it is small. With the default of step 6 that is about 1,000 commits, or 12 s at 10 ms, for a database of up to a GiB. The idle machine confirms the conclusion drawn from the busy one, a round trip and about 1.5 ms, or 10 to 12 s, at its upper end: it was no faster. The 2 ms include what the benchmark's sleep of 10 ms takes beyond 10 ms, which was not measured. A larger one waits for a MiB of commits for each MiB of its last snapshot, so 10 GiB with small commits can have 10,000 commits after its snapshot, and 100 s of walk.

An open of a database of 1.1 GiB, 5,000,000 rows of about 200 bytes with one index, from files on the same disk behind 10 ms for each request:

| | Time, busy | Time, idle | At 100 MB a second, busy | At 100 MB a second, idle | Most of the cache's file | Most of the write-ahead log | Most of both |
| --- | --- | --- | --- | --- | --- | --- | --- |
| By the log, 1,000 commits of 5,000 rows | 132 s | 120.5 to 122.2 s | 146 s | 143.1 to 144.9 s | 1,150 MiB | 23 MiB | 1,173 MiB |
| From a snapshot in parts of 64 MiB | 42 s | 30.4 to 30.7 s | 31 s | 30.5 to 30.8 s | 1,145 MiB | 1,152 MiB | 2,296 MiB |
| From a snapshot in parts of 8 MiB | 36 s | 31.8 to 32.4 s | 42 s | 32.7 to 33.4 s | 1,145 MiB | 1,152 MiB | 2,294 MiB |

The sizes are of the busy run. The idle ones are the same, but for the most of both, which was 2,286 to 2,297 MiB from a snapshot.

- **The size of a part hardly shows:** on the idle machine parts of 64 MiB were 1 to 3 s faster than parts of 8 MiB in each run, always measured in that order. The larger differences on the busy machine were noise. SQLite is the slower side at both speeds.
- **A load takes twice the disk,** once in the write-ahead log and once in the file, until its checkpoint has ended and the next commit gives the log back. It matters for one thing: an instance whose disk holds the database but not two of it opens by the log and cannot open from a snapshot, where it stops for a full disk. That is worth a sentence in the documentation of `SnapshotCommits`, and not a second way to load.

## Step 4 on a log in the real bucket, 2027-01-02

**What there is.** `TestRealLog` of `internal/snapshotcheck` writes a log with many snapshots through `s3store`, and checks all of it:

1. **Four instances write the log in turn.** One writes while another waits for the lease and refuses every statement, and one of its snapshots is held in the middle of an upload until more commits are there. The one that waited takes over, and is closed in the middle of an upload. A process of its own takes over, and kills itself in the middle of an upload. An instance opens on the cache of that process, waits until its lease has run out, and writes the rest.
2. **Every snapshot that a manifest ever named is compared with the log,** not the newest alone, in one replay. The store of the test records the names, since the manifest has only the newest, and no object is ever deleted.
3. **An instance that opens from the newest snapshot is compared with one that applies the whole log:** position, schema, and rows. Each has a fork of the database, which reads the objects that are there and writes under a prefix of its own. Both then run the same statements, with the same clock and random numbers, and must give the same answers and hold the same. The snapshots that the first writes meanwhile are checked too.
4. **The test fails if the log is not what it is for:** without a snapshot written while commits went on, without a table in several parts, or without one of 21 kinds of changes, types, and values between two snapshots.

**The workload** is the generator of the engine's tests, `stmttest.Sequence`, with the 26 profiles that write most, in turn. It has every form of a schema and of a write that s4ql supports, and its seed is fixed. Its tables have few rows, and each sequence starts from an empty database. So its tables are renamed or dropped after each sequence, and a few tables of the test's own hold most of the bytes. `bench` has other workloads, but its schemas are plain, and it is a module of its own.

**When it runs:**

| | Size | Where |
| --- | --- | --- |
| Every CI run | 200 commits, parts of 16 KiB | the job `test`, on the fake server and on the real bucket |
| On demand, and on a night after a change to what it covers | 3,000 commits, 190 MB, parts of 64 MiB | the job `snapshot-log` of the workflow `Nightly`, on the real bucket: see [ci.md](ci.md) |

`go test ./internal/snapshotcheck -run TestRealLog -v` runs the small size, and the flags `-commits`, `-chunk`, `-snapshotcommits`, `-part`, and `-logseed` choose another.

**The prefix is deleted at the end,** also after a failure, except when what failed may come from a difference, such as a check, or an instance that stopped. Then the test says where it is, and the sweep of a later run deletes it after a day.

**The planted bugs:** `TestRealLog_plantedBugs` runs the check on a log that instances with each planted bug of a snapshot's content wrote to the fake server, and it fails for all 14 of them. With `snapshotIntInteger` no snapshot of this log can be written, since the format refuses it. With `snapshotNoColumn` the next instance cannot replay the commit after the snapshot. `loadPosition` is found by the comparison of the two instances. `snapshotPartOrder` and `loadReversed` give the same rows, and are accepted.

**A run of the large size passed on 2027-01-02,** in run 53315691978 of the job `snapshot-log`, in 62 minutes:

- 44 snapshots, each compared with the log
- instances that took over after one was closed and after one was stopped in the middle of an upload
- two instances, one from the newest snapshot and one by the log alone, which gave the same answers to 475 statements, and held the same after 150 commits more
- 3,393 creates, 10,858 reads, and 3,054 swaps of the manifest, with 1.9 GB up and 4.1 GB down, without those of the process that was killed

## Step 6: on by default, 2027-01-02

**What changed.** `SnapshotCommits` of 0 means 1,000, in the core and in `s4ql.Options`, and a negative number means none. Before it, the run above passed, and so did the nightlies of 2027-01-01 and 2027-01-02, the first two that had step 5.

### What a caller sees

- **The bucket gains `snapshots/` under the prefix of the database,** at the thousandth commit and then by [the rule](#when). Each mebibyte of log counts as a commit more, so a log of large commits gets there with fewer.
- **An open on an empty cache starts from the newest snapshot,** and its event `catch_up`, at Info as before, says so with `catch_up.source`.
- **Nothing else at the default level.** The event of a snapshot that was written is at Debug, as its requests are. A close during the write logs the cut-off request and the snapshot at Info, and nothing above it. Hand tests hold both with the default itself: one in `TestOpen`, and one in `TestOptions_Logger`.
- **An instance whose log stays below 1,000 commits and MiB together writes none,** and has neither an event nor a span for it. The log counts, and not what the instance does: one that starts to serve on a longer log, with a cache of its own, reads the head of the newest snapshot once, which takes one request and a span, and writes a snapshot if one is due. So the first open of a longer log that has none writes one, also in an application that only reads.
- **A commit takes about 1.5 µs longer,** for the read of the counts that says whether a snapshot is due: 34.2 µs for a commit of one row where it was 32.7, without syncs and with a store in memory. While a snapshot is written, commits go on at 40 to 70 % of their speed on an idle machine, the write-ahead log of the cache grows by about 8.4 KiB for each, and a part is on the disk, of up to about 65 MiB, or 64 MiB and its last row if that is larger than a MiB: see [what was measured](#what-was-measured).

**The counts are read before the instance says that it serves.** The lease task read them right after, so an instance could serve, and then stop for a cache that failed in the same open. It also took faults that a test of a scan had set for the scan, in one run of `TestCursor` of two on a loaded machine, which is how it was found. `DB.countLog` reads them now, before, and `DB.considerSnapshot` starts the task after.

### What the tests do with it

**The tests keep the default, and only these turn snapshots off:**

| What | Why |
| --- | --- |
| `bench` | Its results stay comparable with the earlier ones. A snapshot would be in the time and in the counts of whatever operation runs beside it. With the default, one count of `testdata/counts.json` moves at once: a statement more is prepared on a connection, the read of the counts. |
| `BenchmarkDB_catchUp`, `BenchmarkDB_catchUp_snapshot`, `BenchmarkDB_catchUp_large` | They measure the open by the log, or from a snapshot at a chosen commit. |
| `BenchmarkDB_Snapshot`, `BenchmarkDB_checkpoint`, `BenchmarkConn_trace` | They compare commits with and without a snapshot, which they write themselves, or measure commits without one. |
| The controls of the planted bugs of snapshots | They show that the bug needs a snapshot. |
| The instances that replay the log at the end of a run, in both simulations and in `TestRealLog` | They only read, and must come to the state without a snapshot of their own. |
| The site's simulator | Its pages show the log, and nothing of snapshots. |

**No count moved,** neither a floor of a simulation nor a file of `testdata/reached`, because a run of a simulation makes some ten commits, and no sequence of the generated checks reaches 1,000. So the default is never due there, and the cells and the profile that ask for snapshots write one every few commits, as before. Three hand tests of the engine make more than 1,000 commits on one instance and write snapshots now: `TestEngine_namesOfTheCore`, `TestEngine_orWrites`, and `TestEngine_delete`. The seeds of two cells of the core's simulation give other traces, those with a disk that fails and no snapshots: the read of the counts can meet a fault of the disk. The traces of the other nine are as before. CI's jobs cost the same: the first shard of `test-core` took 279 s before and 285 s with the default, and 565 and 551 s of processor time.

**For what the default itself would do there, the whole simulation of the core ran once with a default of 3 in place of 1,000,** at CI's size, with which instances of every cell write snapshots, and start from them on an empty cache:

- No cell had a violation.
- Every planted bug was still found.
- Two checks failed, and neither shows a fault. A floor was missed: no catch-up had a walk that its spool held in part, because catch-ups from a snapshot are short. And `spoolSkipped` was found by a symptom that its list does not have: a snapshot that counts fewer bytes of log than the log has, which is what the bug causes.

**The six planted bugs of the holder and of the open** are found with the default as before it, each by its own violation, in 1,000 seeds: `namedEarly` and `snapshotUnpinned` by all, `loadThenAll` by 989, `fallbackFromCommit` by 445, `namedOverOther` by 212, and `loadPartTwice` by 196. The fewest in any 100 seeds in a row were 100, 100, 96, 30, 14, and 9.

## Open, for the lead

- **Nothing deletes a snapshot that a newer one has replaced, and with the default that can cost far more than the log.** The plan left the cleaning to the decision about discarding commits, and had no numbers. Measured with the default, over 5,200 commits of one row of about 200 bytes each, by the size of a snapshot of the whole database:

  | Database | Log for 1,000 commits | Snapshots for 1,000 commits that update rows anywhere | Snapshots for 1,000 commits that add rows at the end |
  | --- | --- | --- | --- |
  | 1 MiB | 0.3 MiB | 1 MiB | 1.6 MiB |
  | 100 MiB | 0.3 MiB | 97 MiB | 35 MiB |
  | 1.1 GiB | 0.3 MiB | 993 MiB | 56 MiB |

  A table that grows at its end keeps its full parts, so only the last one is stored again. Where rows change anywhere, every part is new. A snapshot is due after as many commits as it has MiB, if that is more than 1,000, so a database that keeps its size stores about 1 MiB for each small commit at the most, however large it is. At one commit a second, a database of 1 GiB or more then stores about 85 GiB a day, and one of 100 MiB about 8 GiB. All but the newest snapshot is of no use to an open. Three ways out, none of them built: delete the parts that the newest snapshot does not have, which the store interface needs a delete for, and which an instance that is opening from an older snapshot must survive, as it does by the log; a rule that waits for a multiple of the size of the last snapshot; or parts cut by keys, which helps where the changes are close together. A caller can set a larger `SnapshotCommits`, or a negative one, and the doc comment says that nothing is deleted.

- **A link too slow for a part keeps a snapshot going forever.** Found by a review of step 6, and read in the code, not run. An upload has `ObjectTimeout`, 5 minutes, so a part of 64 MiB needs 1.8 Mbit/s for itself alone. Below that, each upload of the part is cut off and sent again from its start, since `DB.upload` ends only when the instance stops or loses the lease. Small commits go on meanwhile. So the link stays full, the read transaction stays open, and the write-ahead log grows by about 8.4 KiB for each commit until the disk is full, which stops the instance. Each cut-off request is logged at Warn, so it is not silent. It takes a database whose largest table is above what the link sends in 5 minutes. Before step 6 it took the option too. The remedy would be to give a snapshot up after some uploads that failed, and try again after another tenth of the option, as for a full disk, also after a lease that was lost on the way, since an instance that serves again starts at once now. Not built here, since it changes what step 3 decided.
- **An open takes a round trip for each commit after the snapshot,** since the walk downloads one commit object after another. With 1,000 commits between two snapshots that is 12 s at 10 ms, and more for a database above a GiB, whose snapshots are as many commits apart as they have MiB. That is [measured](#what-an-open-takes) on an idle machine. Parts of 64 MiB were 1 to 3 s faster than parts of 8 MiB, of about 30 s. A MiB for a commit stands for a round trip of 10 ms at 100 MB/s.
- **How long the write-ahead log gets** while a large snapshot is written under many commits: about two frames for each small commit, as [measured in step 3](#what-was-measured). How many commits come while a real snapshot is written needs an idle machine and a real store. If it is too long, the remedy is a snapshot copied to disk first.
- **Twice the disk during a load** is [measured](#what-an-open-takes), and the builder of step 5 proposes to leave it so: the peak ends with the load, and the disk is given back at the next commit. An instance needs room for two copies of the database at its first open. The alternative is a load into a file beside the cache that replaces it when it is whole, which needs a new way to switch files under open connections.
- **A holder with a cache never reads its snapshot,** so a damaged one is found only by the next cold open or by the check of step 4. Left so: the log is the truth.
- **A damaged commit object is downloaded forever from a real store.** `DB.download` tells damage by the name alone, and `s3store` reports it as `store.ErrChecksum` first, so the instance tries again without end where it should stop after the second download. This was so before snapshots, and only the error has its name now. Left so on 2026-12-31: s4ql writes no such object, and nothing is built for a store that is damaged. The remedy would be `damagedObject` in `DB.download`.
- **A renamed table** has its name in every batch, so all of its parts are new. Left so.

## For the product owner

Nothing. One reading of the spec he may want to hear: a snapshot is trusted as a commit is, but a damaged one does not stop the instance as a damaged commit does, since the log can take its place.

## From the review of the formats, 2026-12-25

A review of `internal/format` as an adversary of its reader found three things for the load of a snapshot, which are built in: the load resolves the foreign keys at its end, reads a part record by record, and refuses a batch whose columns are permuted.

Not built on purpose: a guard in replay against commit objects that no writer of s4ql produces. Markus on 2026-12-24: "How would it get into the log in the first place? Let's not build features around handling that while we're still building heavily. Maybe once everything is more stable." The same holds for the allocation of about 25 times a record's size before a check refuses it (`internal/format/check.go`, `make(map, len(columns))`).
